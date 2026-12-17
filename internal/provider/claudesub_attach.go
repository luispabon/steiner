package provider

import (
	"context"
	"errors"
)

// errClaudeSubEmptyDelivery reports a request that adds nothing to the CLI
// record it matched: with no user message and no tool result to write, a
// delivery would wait on an idle CLI for a turn that was never started.
var errClaudeSubEmptyDelivery = errors.New("claude_subscription request adds nothing to the conversation")

// errClaudeSubRetryNeedsReseed reports that a retry attempt would have to reseed
// instead of fork-resuming the stored checkpoint. A retry never reseeds, so the
// caller ends the call with its original failure and keeps the reseed marker for
// the next user request.
var errClaudeSubRetryNeedsReseed = errors.New("claude_subscription retry would need a reseed")

// claudeSubAttach is the per-call input to the attach state machine.
type claudeSubAttach struct {
	key         string
	spec        claudeSubStartSpec // spawn spec for a new process, without resume
	fingerprint string             // prompt and tools fingerprint of this request
	msgs        []Message          // non-system request messages
	stored      claudeSubBackendState
	hasState    bool
	// resume is the restore target for a new process; it is valid only when
	// restorable is true.
	resume     claudeSubResume
	restorable bool
	// partial is the index in msgs of the assistant partial the agent kept from a
	// stopped turn, or -1 when the request suffix carries none (see
	// claudeSubInterruptedTail).
	partial int
	// retired is set once a live process for this key was retired in this call.
	retired bool
	// stopped is set when the retired process was abandoned by a stopped turn,
	// which the recovery measurement reports as a stop recovery.
	stopped bool
	// compaction is set when the request follows a compaction this runtime
	// performed for key. It survives into the result only for the ordinary
	// no-resume spawn, because every other branch reseeds for its own reason.
	compaction bool
	// restoreReason is the branch claudeSubRestoreFor took when the request has
	// no restorable stored state; only claudeSubReseedNoState is a routine
	// replay after a compaction.
	restoreReason string
}

// claudeSubAttachResult is how claudeSubAttachSession settled a request: the
// locked process to deliver on, whether the request must go to it as a rendered
// transcript, and the folded delivery a resume with a kept partial uses.
type claudeSubAttachResult struct {
	session *claudeSubSession
	reseed  bool
	// compactionReseed marks a reseed that answers a compaction this runtime
	// performed: it is routine, so it reports no flattened-replay warning.
	compactionReseed bool
	// fold is set when a resume sends the stopped turn's partial as a note
	// instead of plan's plain delta. It already carries the record the delivery
	// leaves behind.
	fold *claudeSubDelta
}

// claudeSubAttachSession returns the process req runs on, locked (the caller
// releases it) and how req must be delivered. forkOnly allows one outcome: a
// fork resume of the stored checkpoint. It is set for a retry attempt, which
// must never reseed, start a fresh conversation or deliver on a pooled live
// process, and fails with errClaudeSubRetryNeedsReseed otherwise. The reseed
// marker is checked again once the process is leased, so a marker another call
// recorded while this attempt waited cannot slip through.
//
//   - A process a cancelled delivery left unsafe is retired before anything is
//     planned on it, because the CLI may still produce that turn's events (see
//     claudeSubSession.abandon). Its replacement resumes the stored checkpoint
//     when req can restore it and that process is provably gone.
//   - A live process is reused only when it accepts req as an append (see
//     claudeSubLiveAccepts); the drained record of a proven stop is one such
//     shape. Otherwise it is retired: a request that can restore the stored
//     state resumes it, forking the session because a process for this key was
//     writing it, and any other mismatch reseeds.
//   - A new process resumes the stored state when that state is restorable for
//     req. Otherwise it starts fresh, and a request with history is reseeded.
//   - A process that exited is evicted, and its successor resumes the stored
//     state when that state is restorable (D3).
func claudeSubAttachSession(ctx context.Context, pool *ClaudeSubscriptionPool, req ChatRequest, a claudeSubAttach, forceReseed, forkOnly bool) (claudeSubAttachResult, error) {
	reseedPending := pool.reseedPending(a.key)
	var err error
	a, forceReseed, err = claudeSubAttachPrepare(ctx, pool, a, forceReseed, forkOnly, reseedPending)
	if err != nil {
		return claudeSubAttachResult{}, err
	}
	spawn := a.spec
	if a.restorable && !forceReseed {
		// Every resume forks: a fork never appends to the transcript file an old,
		// orphaned or just-retired process may still hold open.
		spawn.Resume = a.resume
	}
	if forkOnly && spawn.Resume.SessionID == "" {
		// A retry resumes the stored checkpoint in a fork and never starts a fresh
		// conversation, so it ends here before a process exists. Every reseed
		// branch above already returned.
		return claudeSubAttachResult{}, errClaudeSubRetryNeedsReseed
	}
	s, err := pool.acquire(ctx, a.key, spawn)
	if err != nil {
		// The record stays: a failed spawn has not reseeded anything yet.
		return claudeSubAttachResult{}, err
	}
	if forkOnly && pool.reseedPending(a.key) {
		// Another call recorded a reseed requirement while this attempt waited for
		// the process. The lease makes this the deciding read: a retry never
		// reseeds, so it fails instead. The lease is released with the marker left
		// for the next user request.
		pool.release(s)
		return claudeSubAttachResult{}, errClaudeSubRetryNeedsReseed
	}
	if reseedPending {
		pool.clearReseedKey(a.key)
	}
	if res, handled, err := claudeSubAttachUnsafeSession(ctx, pool, req, a, s, forceReseed, forkOnly); handled {
		return res, err
	}
	if res, handled, err := claudeSubAttachLiveSession(ctx, pool, req, a, s, forkOnly); handled {
		return res, err
	}
	return claudeSubAttachSettleSession(ctx, pool, req, a, s, spawn, forkOnly)
}

// claudeSubAttachPrepare applies the reseed requirements the pool recorded for
// a.key before a process is planned. reseedPending is the pool's requirement
// for a.key, read by the caller so it can clear the marker once it leases the
// process that requirement forced it to start fresh. It returns the updated
// attach input and forceReseed, and refuses a fork-only retry that would have
// to reseed.
func claudeSubAttachPrepare(ctx context.Context, pool *ClaudeSubscriptionPool, a claudeSubAttach, forceReseed, forkOnly, reseedPending bool) (claudeSubAttach, bool, error) {
	if reseedPending {
		if forkOnly {
			// A retry never reseeds, so the requirement recorded by another call
			// ends this attempt instead of being satisfied silently.
			return a, forceReseed, errClaudeSubRetryNeedsReseed
		}
		// An earlier call could not prove its process gone. Retire whatever is
		// still pooled (usually nothing, because that call already evicted it),
		// then reseed on a new session instead of resuming the stored one.
		claudeSubMetricsFrom(ctx).noteReseed(claudeSubReseedUnconfirmed)
		a.compaction = false
		forceReseed = true
		pool.retirePooled(a.key)
	}
	if evicted, confirmed := pool.evictDead(a.key); evicted {
		claudeSubMetricsFrom(ctx).noteReseed(claudeSubReseedExited)
		// An exit is not a compaction's doing, so its reseed keeps the warning.
		a.compaction = false
		// The stored session resumes on a new process, which is safe only once
		// the dead one was provably taken down.
		if !confirmed {
			if forkOnly {
				return a, forceReseed, errClaudeSubRetryNeedsReseed
			}
			claudeSubMetricsFrom(ctx).noteReseed(claudeSubReseedUnconfirmed)
			forceReseed = true
		}
	}
	return a, forceReseed, nil
}

// claudeSubAttachLiveSession plans a primed live process s for req. It reports
// whether the primed process settled the attach; an unprimed process is left to
// claudeSubAttachSettleSession.
func claudeSubAttachLiveSession(ctx context.Context, pool *ClaudeSubscriptionPool, req ChatRequest, a claudeSubAttach, s *claudeSubSession, forkOnly bool) (claudeSubAttachResult, bool, error) {
	if !s.primed {
		return claudeSubAttachResult{}, false, nil
	}
	if forkOnly {
		// A primed process already served a turn, so reusing it is not the fork
		// resume a retry must perform. It is left pooled for the request it
		// belongs to and the call ends with its original failure.
		pool.release(s)
		return claudeSubAttachResult{}, true, errClaudeSubRetryNeedsReseed
	}
	if res, handled, err := claudeSubAttachStalePending(ctx, pool, req, a, s, forkOnly); handled {
		return res, true, err
	}
	accepted, rejectReason, err := claudeSubLiveAccepts(ctx, s, req, a)
	if err != nil {
		pool.release(s)
		return claudeSubAttachResult{}, true, err
	}
	if accepted {
		claudeSubMetricsFrom(ctx).setProcess(claudeSubProcessReuse)
		return claudeSubAttachResult{session: s}, true, nil
	}
	claudeSubMetricsFrom(ctx).noteReseed(rejectReason)
	// The live process refused the request, so this reseed is not the
	// compaction's doing.
	a.compaction = false
	res, err := claudeSubAttachLiveReject(ctx, pool, req, a, s, forkOnly)
	return res, true, err
}

// claudeSubAttachSettleSession settles an unprimed process that matched this
// attach: a plain spawn starts on it, and a resume target adopts the stored
// record and folds a kept partial.
func claudeSubAttachSettleSession(ctx context.Context, pool *ClaudeSubscriptionPool, req ChatRequest, a claudeSubAttach, s *claudeSubSession, spawn claudeSubStartSpec, forkOnly bool) (claudeSubAttachResult, error) {
	if s.resume != spawn.Resume || (s.sync.fingerprint != "" && s.sync.fingerprint != a.fingerprint) {
		// An unprimed process left by an earlier attempt was started with a
		// different resume target or prompt, so it cannot serve this request.
		// Persist is not compared: a key always maps to one process kind.
		claudeSubMetricsFrom(ctx).noteReseed(claudeSubReseedRetry)
		a.compaction = false
		pool.retireAndRelease(a.key, s)
		if forkOnly {
			return claudeSubAttachResult{}, errClaudeSubRetryNeedsReseed
		}
		return claudeSubAttachSession(ctx, pool, req, a, true, forkOnly)
	}
	s.sync.fingerprint = a.fingerprint
	if spawn.Resume.SessionID == "" {
		// forkOnly cannot reach this branch: it refuses above unless the spawn
		// carries a fork target.
		claudeSubMetricsFrom(ctx).setProcess(claudeSubProcessSpawn)
		return claudeSubAttachResult{
			session:          s,
			reseed:           claudeSubHasHistory(a.msgs),
			compactionReseed: a.compaction && a.restoreReason == claudeSubReseedNoState,
		}, nil
	}
	entries, ok := claudeSubResumeEntries(a.msgs, a.stored)
	if !ok {
		pool.release(s)
		return claudeSubAttachResult{}, errors.New("claude_subscription resume record does not match the stored state")
	}
	// The resumed process holds the stored history; the request appends to it.
	s.sync.entries = entries
	s.sync.started = true
	s.sync.interruptible = -1
	s.primed = true
	metrics := claudeSubMetricsFrom(ctx)
	metrics.setProcess(claudeSubProcessResume)
	if a.retired || a.partial >= 0 {
		metrics.noteRecovery(claudeSubRecoveryResumeAfterMismatch)
	}
	if a.stopped || a.partial >= 0 {
		metrics.noteRecovery(claudeSubRecoveryResumeAfterStop)
	}
	result := claudeSubAttachResult{session: s}
	if a.partial >= 0 {
		tail := a.msgs[a.stored.SyncEntries:]
		keep := append(append([]claudeSubEntry(nil), entries...), claudeSubEntriesFromMessages(tail)...)
		delta := claudeSubResumeDelta(keep, tail, a.partial-a.stored.SyncEntries, claudeSubStoppedReplyNote(a.msgs[a.partial].IncompleteText))
		result.fold = &delta
	}
	return result, nil
}

// claudeSubDeliverNormal plans the request against a locked parent or
// sub-agent process and delivers it. A reseeded process receives the rendered
// transcript instead of a delta, and a resume that restates a stopped turn
// sends the folded delta attach built.
func claudeSubDeliverNormal(ctx context.Context, s *claudeSubSession, req ChatRequest, attached claudeSubAttachResult, emit func(ChatChunk) error) error {
	if attached.reseed {
		delta := claudeSubReseedDelta(claudeSubMessages(req.Messages))
		return claudeSubReseedSendError(claudeSubDeliver(ctx, s, req, delta, emit))
	}
	if attached.fold != nil {
		return claudeSubDeliver(ctx, s, req, *attached.fold, emit)
	}
	delta, err := s.sync.plan(req)
	if err != nil {
		return err
	}
	return claudeSubDeliver(ctx, s, req, delta, emit)
}
