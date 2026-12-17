package provider

import (
	"context"
	"errors"
	"fmt"
)

func claudeSubSessionKey(req ChatRequest) string {
	key := req.TransportSession
	if key == "" {
		key = req.ParentTransportSession
	}
	if key == "" {
		key = "default"
	}
	if req.AdvisorCacheProfile {
		key = claudeSubAdvisorSessionKey(key)
	}
	return key
}

func claudeSubEffortFor(req ChatRequest) string {
	if req.Reasoning == nil {
		return ""
	}
	return req.Reasoning.Effort
}

// claudeSubPersists reports whether req is a parent normal call. Only parent
// calls persist their CLI session and return durable backend state (D4).
// Advisor and sub-agent processes stay ephemeral.
func claudeSubPersists(req ChatRequest) bool {
	return !req.AdvisorCacheProfile && !req.CompactionSummary && req.ParentTransportSession == ""
}

func claudeSubTurn(ctx context.Context, pool *ClaudeSubscriptionPool, req ChatRequest, emit func(ChatChunk) error) error {
	key := claudeSubSessionKey(req)
	spec := claudeSubStartSpec{Model: req.Model, Effort: claudeSubEffortFor(req), Persist: claudeSubPersists(req)}
	if req.AdvisorCacheProfile {
		return claudeSubAdvisorTurn(ctx, pool, req, key, spec, emit)
	}
	spec.SystemPrompt = claudeSubSystemPrompt(req.Messages)
	spec.Tools = req.Tools
	if req.CompactionSummary {
		return claudeSubSummaryTurn(ctx, pool, req, key, spec, emit)
	}
	return claudeSubNormalTurn(ctx, pool, req, key, spec, emit)
}

// claudeSubWarningChunk returns a provider diagnostic the user sees: a warning
// that does not end the turn and carries no assistant content.
func claudeSubWarningChunk(message string) ChatChunk {
	return ChatChunk{Diagnostic: message, Severity: "warning"}
}

// claudeSubReplacedProcessWarning is the warning a call reports when a cancelled
// or limited turn left a process steiner cannot reuse. It claims only what is
// certain: the discarded process served a turn that did not finish. Whether this
// request resumed a saved session, rebuilt the transcript, reused another
// process or started fresh is not reported, so a retried attempt or a reused
// process can never make the wording wrong.
const claudeSubReplacedProcessWarning = "claude_subscription discarded the CLI process behind an earlier turn that did not finish"

// claudeSubAdvisorReplacementWarning is the advisor form of the same warning.
const claudeSubAdvisorReplacementWarning = "claude_subscription discarded the advisor CLI process behind an earlier turn that did not finish"

// claudeSubFlattenedReseedWarning is the warning a call reports when a reseed
// replays the prior conversation to the CLI as one flattened user message, for
// any reseed branch. Summary requests and advisor snapshots render a transcript
// by design and report no warning.
const claudeSubFlattenedReseedWarning = "claude_subscription replayed the prior conversation as one flattened user message"

// claudeSubReplacedAndFlattenedWarning is the single warning a call reports when
// it discarded the process behind an earlier unfinished turn and also replayed
// the conversation flattened. It keeps the replacement wording intact so the
// two events stay identifiable in one message.
const claudeSubReplacedAndFlattenedWarning = claudeSubReplacedProcessWarning + " and replayed the prior conversation as one flattened user message"

// claudeSubReplacementWarning reports that a call discarded the process an
// earlier turn left behind. Advisor keys get the advisor wording.
func claudeSubReplacementWarning(key string) ChatChunk {
	if claudeSubSessionIsAdvisor(key) {
		return claudeSubWarningChunk(claudeSubAdvisorReplacementWarning)
	}
	return claudeSubWarningChunk(claudeSubReplacedProcessWarning)
}

// claudeSubReplacementReport reports a pending replacement notice for one
// delivery attempt. It emits the warning before that attempt's first streamed
// chunk, so an attempt that produces nothing reports nothing, and it does not
// clear the notice itself: the notice is cleared only by confirm after the call
// succeeded, because a warning buffered by a non-streaming fold is discarded
// when that call fails and must then stay pending for the next request.
type claudeSubReplacementReport struct {
	pool *ClaudeSubscriptionPool
	key  string
	emit func(ChatChunk) error
	// flattened marks an attempt that delivers the whole history as one rendered
	// reseed transcript. Unlike the replacement notice it is not stored on the
	// pool: it describes this request and nothing else, so the call that delivered
	// the flattened transcript reports it and no later call repeats it.
	flattened bool
	// checked is set once the notice was looked up for this attempt.
	checked bool
	// emitted is set once the warning reached the caller for this attempt.
	emitted bool
	// replaced is set when the emitted warning covered a pending replacement
	// notice, so only a notice this attempt reported can be cleared.
	replaced bool
}

// before emits the recovery warnings that apply to this attempt and returns its
// emit error. It is called before each chunk of the attempt and reports at most
// once. A pending replacement and a flattened reseed are reported as one
// combined warning, never as two.
func (r *claudeSubReplacementReport) before() error {
	if r.checked {
		return nil
	}
	r.checked = true
	replaced := r.pool.replacementPending(r.key)
	if !replaced && !r.flattened {
		return nil
	}
	if err := r.emit(r.warning(replaced)); err != nil {
		return fmt.Errorf("emit claude_subscription replacement warning: %w", err)
	}
	r.emitted = true
	r.replaced = replaced
	return nil
}

// warning returns the one warning an attempt reports for what happened to it.
func (r *claudeSubReplacementReport) warning(replaced bool) ChatChunk {
	switch {
	case replaced && r.flattened:
		return claudeSubWarningChunk(claudeSubReplacedAndFlattenedWarning)
	case r.flattened:
		return claudeSubWarningChunk(claudeSubFlattenedReseedWarning)
	default:
		return claudeSubReplacementWarning(r.key)
	}
}

// confirm clears the replacement notice this attempt reported, after the call
// succeeded. A failed call leaves the notice pending, so the replacement warning
// is either delivered on success or reported by the next request, never lost. An
// attempt that reported only the flattened replay clears nothing: that notice is
// not stored, and this call never owned a replacement notice to drop.
func (r *claudeSubReplacementReport) confirm() {
	if r == nil || !r.emitted || !r.replaced {
		return
	}
	r.pool.clearReplacement(r.key)
}

// claudeSubReportedEmit wraps emit so the attempt reports a pending replacement
// before its first chunk that carries output. An api_retry notice carries none, so
// it passes through without reporting the warning.
func claudeSubReportedEmit(report *claudeSubReplacementReport) func(ChatChunk) error {
	return func(chunk ChatChunk) error {
		if claudeSubAPIRetryNotice(chunk) {
			return report.emit(chunk)
		}
		if err := report.before(); err != nil {
			return err
		}
		return report.emit(chunk)
	}
}

// claudeSubAdvisorTurn runs an advisor request on the advisor process of its
// parent. When the parent snapshot no longer matches what the advisor holds, the
// advisor process is retired and the snapshot is rendered again on a fresh one
// (D19). A process a cancelled delivery left behind is replaced first, and the
// replacement delivery reports it.
func claudeSubAdvisorTurn(ctx context.Context, pool *ClaudeSubscriptionPool, req ChatRequest, key string, spec claudeSubStartSpec, emit func(ChatChunk) error) error {
	s, err := pool.acquire(ctx, key, spec)
	if err != nil {
		return err
	}
	if s.retireIfUnsafe() {
		// The cancelled delivery may still be producing events on this process,
		// so it is replaced and the replacement renders the snapshot again.
		if s, err = pool.acquire(ctx, key, spec); err != nil {
			return err
		}
	}
	delta, err := claudeSubAdvisorPlan(ctx, s, req)
	if errors.Is(err, errClaudeSubHistoryChanged) {
		// The advisor's held snapshot no longer carries the request history, so
		// the replacement process reseeds from it.
		claudeSubMetricsFrom(ctx).noteReseed(claudeSubReseedPrefix)
		pool.retireAndRelease(key, s)
		if s, err = pool.acquire(ctx, key, spec); err != nil {
			return err
		}
		delta, err = claudeSubAdvisorPlan(ctx, s, req)
	}
	if err != nil {
		pool.release(s)
		return err
	}
	defer pool.release(s)
	report := &claudeSubReplacementReport{pool: pool, key: key, emit: emit}
	err = claudeSubDeliver(ctx, s, req, delta, claudeSubReportedEmit(report))
	if errors.Is(err, errClaudeSubDecodeStream) {
		pool.retire(key, s)
	}
	if err == nil {
		report.confirm()
	}
	return err
}

// claudeSubAdvisorPlan settles pending calls and plans the advisor delta.
func claudeSubAdvisorPlan(ctx context.Context, s *claudeSubSession, req ChatRequest) (claudeSubDelta, error) {
	if _, err := claudeSubFinishPending(ctx, s, req); err != nil {
		return claudeSubDelta{}, err
	}
	return s.sync.planAdvisor(req)
}

// claudeSubUsageGateError marks a usage-gate refusal produced after the poll
// budget, and possibly the fresh-process confirmation, was spent. The generic
// pre-output retry must not repeat that wait.
type claudeSubUsageGateError struct{ err error }

func (e *claudeSubUsageGateError) Error() string { return e.err.Error() }

func (e *claudeSubUsageGateError) Unwrap() error { return e.err }

// claudeSubSummarySuffix keys the ephemeral helper processes that answer a
// compaction summary. A helper never uses the parent's key, so the parent's
// process and its persisted state are never touched by it.
const claudeSubSummarySuffix = "|summary"

// claudeSubInPlaceSummary sends a summary request on the locked live process s
// as one marked instruction appended to its record. Stale pending tool calls are
// drained first; the count reaches the call diagnostics, and a plan refusal
// records why it could not place the summary.
func claudeSubInPlaceSummary(ctx context.Context, s *claudeSubSession, req ChatRequest, emit func(ChatChunk) error) error {
	drained, err := claudeSubFinishPending(ctx, s, req)
	if err != nil {
		return err
	}
	claudeSubMetricsFrom(ctx).noteSummaryDrained(drained)
	var mismatch claudeSubSyncMismatch
	delta, err := s.sync.planSummary(claudeSubMessages(req.Messages), req.CompactionSourceMessages, &mismatch)
	if err != nil {
		// The refusal is what makes the caller reseed; a sub-agent plan reseed
		// keeps this mismatch in its diagnostics.
		claudeSubMetricsFrom(ctx).noteSyncMismatch(mismatch)
		return err
	}
	return claudeSubDeliverTainted(ctx, s, req, delta, emit)
}

// claudeSubDeliverTainted taints s before delivering delta. The taint lands
// before the first write, so a failure at any later point leaves the record
// unusable for reuse.
func claudeSubDeliverTainted(ctx context.Context, s *claudeSubSession, req ChatRequest, delta claudeSubDelta, emit func(ChatChunk) error) error {
	s.sync.taint()
	return claudeSubDeliver(ctx, s, req, delta, emit)
}

// claudeSubClearOnDone wraps emit so the final chunk tells the issuing
// generation to drop its backend state.
func claudeSubClearOnDone(emit func(ChatChunk) error) func(ChatChunk) error {
	return func(chunk ChatChunk) error {
		if chunk.Done {
			chunk.ClearBackendState = true
		}
		return emit(chunk)
	}
}

// claudeSubReseedSendError names the payload an oversized stdin line belonged
// to. Only the CLI's limit refusal, recognised by type, gains the context, so
// every other error from the delivery passes through unchanged and errors.As
// still reaches the limit error.
func claudeSubReseedSendError(err error) error {
	var tooLarge *claudeSubLineTooLargeError
	if errors.As(err, &tooLarge) {
		return fmt.Errorf("send flattened reseed transcript: %w", err)
	}
	return err
}

var _ Provider = (*ClaudeSubscriptionProvider)(nil)
var _ StatefulTranscript = (*ClaudeSubscriptionProvider)(nil)
var _ StatefulCompactor = (*ClaudeSubscriptionProvider)(nil)
