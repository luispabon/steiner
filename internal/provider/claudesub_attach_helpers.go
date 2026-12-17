package provider

import "context"

// claudeSubAttachUnsafeSession replaces s when a cancelled delivery left it
// unsafe to reuse. It reports whether s was unsafe, so the caller returns the
// settled attach instead of planning on the process.
func claudeSubAttachUnsafeSession(ctx context.Context, pool *ClaudeSubscriptionPool, req ChatRequest, a claudeSubAttach, s *claudeSubSession, forceReseed, forkOnly bool) (claudeSubAttachResult, bool, error) {
	if !s.unsafeForReuse() {
		return claudeSubAttachResult{}, false, nil
	}
	// A cancelled delivery may still be producing events on this process, so
	// nothing is planned on it. Its stored checkpoint stays resumable, but only
	// when teardown confirms the process is gone: a deadline that expires first
	// reseeds with a new session instead.
	a.compaction = false
	resume := a.restorable && !forceReseed
	confirmed := pool.retireConfirmed(a.key, s)
	pool.release(s)
	if !resume {
		res, err := claudeSubAttachSession(ctx, pool, req, a, forceReseed, forkOnly)
		return res, true, err
	}
	if !confirmed {
		claudeSubMetricsFrom(ctx).noteReseed(claudeSubReseedUnconfirmed)
		pool.noteReseedKey(a.key)
		if forkOnly {
			return claudeSubAttachResult{}, true, errClaudeSubRetryNeedsReseed
		}
		res, err := claudeSubAttachSession(ctx, pool, req, a, true, forkOnly)
		return res, true, err
	}
	next := a
	next.retired = true
	next.stopped = true
	res, err := claudeSubAttachSession(ctx, pool, req, next, forceReseed, forkOnly)
	return res, true, err
}

// claudeSubAttachStalePending drains stale pending tool calls on a primed live
// process, and settles the attach when the drain fails. It reports whether the
// attach was settled.
func claudeSubAttachStalePending(ctx context.Context, pool *ClaudeSubscriptionPool, req ChatRequest, a claudeSubAttach, s *claudeSubSession, forkOnly bool) (claudeSubAttachResult, bool, error) {
	_, err := claudeSubFinishPending(ctx, s, req)
	if err == nil {
		return claudeSubAttachResult{}, false, nil
	}
	if !s.unsafeForReuse() {
		pool.release(s)
		return claudeSubAttachResult{}, true, err
	}
	// A stale-pending interrupt that could not be drained leaves the CLI
	// possibly still producing that turn's events, so the process is retired
	// here and the request re-attaches on a fresh one. The retry always reseeds:
	// the stored checkpoint may end on an assistant message whose tool calls the
	// request abandoned, and a new user line straight after a dangling tool_use
	// is not a transcript steiner has proven. The replacement notice reports it
	// to the user.
	pool.retireAndRelease(a.key, s)
	if forkOnly {
		return claudeSubAttachResult{}, true, errClaudeSubRetryNeedsReseed
	}
	a.compaction = false
	res, err := claudeSubAttachSession(ctx, pool, req, a, true, forkOnly)
	return res, true, err
}

// claudeSubAttachLiveReject replaces a live process that refused req and
// re-attaches the request according to the stored state it can restore.
func claudeSubAttachLiveReject(ctx context.Context, pool *ClaudeSubscriptionPool, req ChatRequest, a claudeSubAttach, s *claudeSubSession, forkOnly bool) (claudeSubAttachResult, error) {
	if a.hasState && a.stored.TransportSession != a.key {
		// The stored state belongs to another transport session, so its restore
		// forks instead of reseeding. The fork never writes the live process's
		// file, but its teardown is still confirmed first: an unconfirmed
		// process records that the next attach must reseed.
		if !pool.retireConfirmed(a.key, s) {
			claudeSubMetricsFrom(ctx).noteReseed(claudeSubReseedUnconfirmed)
			pool.noteReseedKey(a.key)
		}
		pool.release(s)
		return claudeSubAttachSession(ctx, pool, req, a, false, forkOnly)
	}
	if a.restorable {
		// The request can restore the stored checkpoint, so the process is
		// retired and the request resumes at the stored uuid in a fork, which
		// hides the turn that stopped. The live process was discarded
		// unexpectedly, so the recovery reports the replacement.
		pool.noteReplacement(a.key)
		if !pool.retireConfirmed(a.key, s) {
			claudeSubMetricsFrom(ctx).noteReseed(claudeSubReseedUnconfirmed)
			pool.noteReseedKey(a.key)
			pool.release(s)
			if forkOnly {
				return claudeSubAttachResult{}, errClaudeSubRetryNeedsReseed
			}
			return claudeSubAttachSession(ctx, pool, req, a, true, forkOnly)
		}
		pool.release(s)
		next := a
		next.retired = true
		return claudeSubAttachSession(ctx, pool, req, next, false, forkOnly)
	}
	pool.retireAndRelease(a.key, s)
	if forkOnly {
		return claudeSubAttachResult{}, errClaudeSubRetryNeedsReseed
	}
	return claudeSubAttachSession(ctx, pool, req, a, true, forkOnly)
}

// claudeSubLiveAccepts reports whether a live process can take req as an
// append, and the branch that refused it. When a state is given, the process
// record must equal its checkpoint, or be exactly the drained record of one
// stopped delivery ahead of it, and the state must be owned by this key. The
// request must also be a valid append to the record (D8, D22). A history the
// record cannot take is a reseed trigger, not an error, so it reports false with
// a nil error.
func claudeSubLiveAccepts(ctx context.Context, s *claudeSubSession, req ChatRequest, a claudeSubAttach) (bool, string, error) {
	drained := false
	if a.hasState {
		if a.stored.TransportSession != a.key {
			return false, claudeSubReseedOwnerFork, nil
		}
		live, ok, err := s.sync.checkpoint(a.key)
		if err != nil {
			return false, "", err
		}
		if !ok || !claudeSubStateMatches(live, a.stored) {
			// A stored checkpoint one stopped delivery behind is exactly the record
			// a proven drain leaves. plan below still enforces that delivery's
			// entries against the request and accepts one relaxed partial. A request
			// without a stored state (a sub-agent) never reaches this check: it has
			// no checkpoint to be behind, so its drained record is matched by plan
			// alone, which is the sub-agent reuse this provider already gave it.
			if !s.sync.drainedMatches(a.stored, a.key) {
				return false, claudeSubReseedCheckpoint, nil
			}
			drained = true
		}
	}
	var mismatch claudeSubSyncMismatch
	delta, err := s.sync.planMismatch(req, &mismatch)
	if err != nil {
		// Only the live comparison knows where the request diverged; restore
		// checks describe no request position of their own. A resume that clears
		// the reseed branch drops the mismatch with it.
		claudeSubMetricsFrom(ctx).noteSyncMismatch(mismatch)
		return false, claudeSubReseedPlan, nil
	}
	if len(delta.User) == 0 && len(delta.ToolResults) == 0 {
		// The request adds nothing to the record the process already holds, so the
		// delivery would write nothing and wait on an idle CLI for events that
		// never come. It is refused here instead.
		return false, "", errClaudeSubEmptyDelivery
	}
	if drained {
		claudeSubMetricsFrom(ctx).noteRecovery(claudeSubRecoveryDrainedReuse)
	}
	return true, "", nil
}
