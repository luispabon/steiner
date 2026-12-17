package provider

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"
)

// claudeSubNormalTurn runs a parent or sub-agent request. A process is reused
// only while its record matches the request (see claudeSubAttachSession), and a
// process a cancelled delivery left behind is replaced before it can deliver
// anything.
//
// A failed attempt is retried at most claudeSubRetryMaxRecoveries times, as
// claudeSubRetryDecision decides: only before any output reached the caller, and
// only when the request carries a stored checkpoint the retry can fork-resume. A
// retry never reseeds a fresh conversation, and its metric, log line and notice
// are recorded only after its attach forked the stored checkpoint. A failure
// after output, and every failure the decision does not qualify, ends the call
// with its error, so the caller keeps the partial it already streamed and the
// next request resumes the stored checkpoint.
func claudeSubNormalTurn(ctx context.Context, pool *ClaudeSubscriptionPool, req ChatRequest, key string, spec claudeSubStartSpec, emit func(ChatChunk) error) error {
	a, err := claudeSubBuildAttachInput(ctx, req, key, spec)
	if err != nil {
		return err
	}
	// warned records that an attempt of this call already reported a recovery
	// warning, so a retry never repeats it. noticeReported records that the
	// warning covered the pool's pending replacement notice, which this call then
	// clears when it succeeds even if the attempt that succeeded reported nothing.
	warned := false
	noticeReported := false
	recoveries := 0
	// recoveryErr is the failure a scheduled retry is recovering from. A retry
	// that cannot fork the stored checkpoint ends the call with it.
	var recoveryErr error
	// pendingAction and pendingDelay are the retry this call is waiting on: the
	// action it takes and the wait it spent. They are reported only once the
	// retry's attach forked the stored checkpoint, so a denied attach never
	// claims a retry happened.
	pendingAction := claudeSubRetryNone
	var pendingDelay time.Duration
	// compaction comes from the agent's accepted-compaction signal and is given
	// only to the first attempt's attach: a retry follows a failure, not the
	// compaction.
	compaction := req.HistoryCompacted
	for {
		attempt := a
		attempt.compaction = compaction
		compaction = false
		attached, err := claudeSubAttachSession(ctx, pool, req, attempt, false, recoveries > 0)
		if err != nil {
			return claudeSubAttachFailure(err, recoveries, recoveryErr)
		}
		s := attached.session
		if pendingAction != claudeSubRetryNone {
			if err := claudeSubReportRetry(ctx, pool, s, emit, recoveryErr, pendingAction, recoveries, pendingDelay); err != nil {
				return err
			}
			pendingAction = claudeSubRetryNone
		}
		if !attached.reseed {
			claudeSubMetricsFrom(ctx).clearReseed()
		}
		// A pending replacement notice is reported before this attempt's first
		// chunk, so an attempt that produces nothing reports nothing. A reseed
		// attempt reports the flattened replay the same way.
		report := &claudeSubReplacementReport{pool: pool, key: key, emit: emit, flattened: attached.reseed && !attached.compactionReseed}
		attemptEmit := &claudeSubAttemptEmit{emit: emit, report: report, warned: warned}
		err = claudeSubDeliverNormal(ctx, s, req, attached, attemptEmit.emitChunk)
		if report.emitted {
			warned = true
			noticeReported = noticeReported || report.replaced
		}
		if err == nil {
			// Clear the notice while this call still owns the lease: after the
			// release another call for the same key could abandon its own turn and
			// record a newer notice this call must not clear.
			if noticeReported {
				pool.clearReplacement(key)
			}
			pool.release(s)
			return nil
		}
		failure := claudeSubNormalFailure{
			pool:       pool,
			key:        key,
			s:          s,
			req:        req,
			restorable: a.restorable,
			emitter:    attemptEmit,
			recoveries: recoveries,
			err:        err,
		}
		action, retryErr := failure.retryAction(ctx)
		pool.release(s)
		if retryErr != nil {
			return retryErr
		}
		recoveryErr = err
		recoveries++
		// Nothing is reported here: the attempt is only a retry once its attach
		// forked the stored checkpoint, which the next loop iteration decides.
		claudeSubMetricsFrom(ctx).resetDelivery()
		pendingAction = action
		pendingDelay = claudeSubRecoveryDelay(recoveries)
		if waitErr := claudeSubAwaitRecovery(ctx, pendingDelay); waitErr != nil {
			return waitErr
		}
	}
}

// claudeSubAttachFailure resolves a failed attach. A retry attempt that would
// need a reseed ends the call with the failure that scheduled the retry, so the
// original error reaches the caller and the reseed marker stays for the next
// user request.
func claudeSubAttachFailure(err error, recoveries int, recoveryErr error) error {
	if recoveries > 0 && errors.Is(err, errClaudeSubRetryNeedsReseed) {
		return recoveryErr
	}
	return err
}

// claudeSubBuildAttachInput builds the attach input for one request: its
// fingerprint, restore target, kept partial, and reseed accounting.
func claudeSubBuildAttachInput(ctx context.Context, req ChatRequest, key string, spec claudeSubStartSpec) (claudeSubAttach, error) {
	fingerprint, err := claudeSubFingerprint(spec.SystemPrompt, spec.Tools)
	if err != nil {
		return claudeSubAttach{}, err
	}
	a := claudeSubAttach{key: key, spec: spec, fingerprint: fingerprint, msgs: claudeSubMessages(req.Messages)}
	a.stored, a.hasState = claudeSubParseState(req.BackendState)
	a.partial = -1
	var restoreReason string
	a.resume, a.restorable, restoreReason, err = claudeSubRestoreFor(a.msgs, a.stored, a.hasState, key, fingerprint)
	if err != nil {
		return claudeSubAttach{}, err
	}
	a.restoreReason = restoreReason
	if a.hasState {
		// A stopped turn leaves its kept partial in the request suffix, after the
		// stored checkpoint the stopped delivery was meant to extend.
		if partial, ok := claudeSubInterruptedTail(a.msgs, a.stored.SyncEntries); ok {
			a.partial = partial
		}
	}
	if !a.restorable {
		claudeSubMetricsFrom(ctx).noteReseed(restoreReason)
	}
	return a, nil
}

// claudeSubReportRetry reports a retry whose attach forked the stored
// checkpoint: the action in the call diagnostics, the log line, and the notice
// that tells the caller a retry is running. An attach that refused fork-only
// recovery fails before this runs, so nothing here claims a retry it did not do.
func claudeSubReportRetry(ctx context.Context, pool *ClaudeSubscriptionPool, s *claudeSubSession, emit func(ChatChunk) error, recoveryErr error, action claudeSubRetryAction, attempt int, delay time.Duration) error {
	metrics := claudeSubMetricsFrom(ctx)
	metrics.noteRecovery(claudeSubActionLabel(action))
	claudeSubLogRecovery(recoveryErr, action, attempt)
	if noticeErr := emit(claudeSubRecoveryNotice(recoveryErr, attempt, delay)); noticeErr != nil {
		// The attempt never wrote to the CLI, so the forked process stays
		// reusable. The lease is released before the error ends the call: a
		// held lease would block every later call on this key.
		pool.release(s)
		return fmt.Errorf("emit claude_subscription recovery notice: %w", noticeErr)
	}
	return nil
}

// claudeSubAttemptEmit adapts one attempt's emit callback: it reports a pending
// replacement warning before the attempt's first chunk that carries output, and
// records whether the attempt produced visible output or spent the CLI's own API
// retry budget.
type claudeSubAttemptEmit struct {
	emit       func(ChatChunk) error
	report     *claudeSubReplacementReport
	warned     bool
	visible    bool
	cliRetried bool
}

// emitChunk reports the pending replacement warning before the first chunk of
// output, passes an api_retry notice through without closing the pre-output
// window, and records visible output for the retry decision.
func (e *claudeSubAttemptEmit) emitChunk(chunk ChatChunk) error {
	if claudeSubAPIRetryNotice(chunk) {
		// A retry notice carries no output: it neither closes the pre-output
		// recovery window nor lets the pending replacement warning stand in
		// for output this attempt never produced.
		e.cliRetried = true
		return e.emit(chunk)
	}
	if !e.warned {
		if err := e.report.before(); err != nil {
			return err
		}
	}
	if claudeSubVisibleChunk(chunk) {
		e.visible = true
	}
	return e.emit(chunk)
}

// claudeSubNormalFailure describes one failed delivery attempt's retry decision
// and process retirement.
type claudeSubNormalFailure struct {
	pool       *ClaudeSubscriptionPool
	key        string
	s          *claudeSubSession
	req        ChatRequest
	restorable bool
	emitter    *claudeSubAttemptEmit
	recoveries int
	err        error
}

// retryAction retires the failed process when the failure qualifies for a
// retry and returns the action the next attach performs. Any other failure
// returns the error that ends the call. The caller releases the lease after this
// returns.
func (f claudeSubNormalFailure) retryAction(ctx context.Context) (claudeSubRetryAction, error) {
	if errors.Is(f.err, errClaudeSubDecodeStream) {
		// The process may hold stale events from the failed turn, so it is
		// retired even after output and is never recovered inline. A teardown
		// that cannot confirm the exit records that the next attach must reseed.
		if !f.pool.retireConfirmed(f.key, f.s) {
			f.pool.noteReseedKey(f.key)
		}
		return claudeSubRetryNone, f.err
	}
	action := claudeSubRetryDecision(f.err, claudeSubRetryFacts{
		CallKind:   claudeSubCallKind(f.req),
		ContextErr: ctx.Err(),
		Visible:    f.emitter.visible,
		CLIRetried: f.emitter.cliRetried,
		Pending:    len(f.s.pending) > 0 || (f.s.host != nil && f.s.host.hasOpenCalls()),
		Restorable: f.restorable,
		Recoveries: f.recoveries,
	})
	if action == claudeSubRetryNone {
		return claudeSubRetryNone, f.err
	}
	// The failed process is replaced before any retry, so a retry never
	// reseeds: a resume must never append to the transcript file the failed
	// process may still hold open. A teardown that cannot confirm the exit
	// therefore ends the call with the original failure and keeps the reseed
	// marker, so the next user request reseeds instead of resuming a process
	// that may still be alive.
	if !f.pool.retireConfirmed(f.key, f.s) {
		f.pool.noteReseedKey(f.key)
		return claudeSubRetryNone, f.err
	}
	return action, nil
}

// claudeSubVisibleChunk reports whether chunk carries assistant output the caller
// sees. A usage chunk, a diagnostic, and the terminal chunk carry none, so only
// text and thinking close the pre-output recovery window. Thinking counts even
// though the caller's kept partial is text only: a retry must not lose it.
func claudeSubVisibleChunk(chunk ChatChunk) bool {
	if chunk.Done {
		return false
	}
	return chunk.Delta.Content != "" || chunk.Thinking != ""
}

// claudeSubLogRecovery records one recovery decision: the attempt, what the CLI
// reported, and what the call does next. It logs the safe error form, which names
// the failure without quoting CLI output.
func claudeSubLogRecovery(err error, action claudeSubRetryAction, attempt int) {
	subtype, terminalReason := "", ""
	if failure, ok := claudeSubFailedTurnResult(err); ok {
		subtype, terminalReason = failure.subtype, failure.terminalReason
	}
	slog.Warn("claude_subscription turn recovery",
		"attempt", attempt,
		"subtype", subtype,
		"terminal_reason", terminalReason,
		"action", action.String(),
		"error", claudeSubDiagnosticError(err))
}
