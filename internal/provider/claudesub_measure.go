package provider

import (
	"context"
	"time"
)

// claude_subscription process dispositions reported in
// ClaudeSubCallDiagnostics.Process.
const (
	// claudeSubProcessReuse means a live process accepted the request.
	claudeSubProcessReuse = "reuse"
	// claudeSubProcessResume means a new process resumed a stored CLI session.
	claudeSubProcessResume = "resume"
	// claudeSubProcessSpawn means a new process started without a resume target.
	claudeSubProcessSpawn = "spawn"
)

// claude_subscription reseed reasons reported in
// ClaudeSubCallDiagnostics.ReseedReason. Each value names a branch that makes a
// call reseed: the rendered transcript goes to a process that holds no record
// of the request's history.
const (
	// claudeSubReseedNoState: no stored state to resume.
	claudeSubReseedNoState = "no_state"
	// claudeSubReseedFingerprint: the stored prompt and tools fingerprint
	// differs from the request's.
	claudeSubReseedFingerprint = "fingerprint"
	// claudeSubReseedFinalUUID: the stored final message or its uuid is missing
	// or is not reproduced by the request history.
	claudeSubReseedFinalUUID = "final_uuid"
	// claudeSubReseedPrefix: the request history does not carry the stored
	// prefix.
	claudeSubReseedPrefix = "prefix"
	// claudeSubReseedPlan: the request is not a valid append to the record it
	// would have used (live record, resumed record, or a replaced summary
	// process).
	claudeSubReseedPlan = "plan"
	// claudeSubReseedCheckpoint: the live process checkpoint no longer matches
	// the stored state.
	claudeSubReseedCheckpoint = "checkpoint"
	// claudeSubReseedOwnerFork: the stored state is owned by another transport
	// session, so the live process is retired and the request forks the state.
	claudeSubReseedOwnerFork = "owner_fork"
	// claudeSubReseedExited: the live process had exited and was evicted.
	claudeSubReseedExited = "exited"
	// claudeSubReseedRetry: an earlier attempt on the same key left no usable
	// record, so the call starts over on a fresh process.
	claudeSubReseedRetry = "retry"
	// claudeSubReseedHelper: the call runs on an ephemeral summary helper that
	// always starts from the rendered transcript.
	claudeSubReseedHelper = "helper"
	// claudeSubReseedUnconfirmed: the process behind an earlier turn could not be
	// proven gone within its teardown deadline, so the request reseeds on a new
	// session instead of resuming the stored one.
	claudeSubReseedUnconfirmed = "unconfirmed"
)

// claude_subscription recovery reasons reported in
// ClaudeSubCallDiagnostics.Recovery. Each value names how a call recovered a
// turn that stopped before it finished.
const (
	// claudeSubRecoveryDrainedReuse: the call reused the process its own drain
	// kept, accepting the record one stopped delivery ahead of the stored
	// checkpoint.
	claudeSubRecoveryDrainedReuse = "drained_reuse"
	// claudeSubRecoveryResumeAfterStop: the call resumed the stored CLI session at
	// its final uuid in a fork after a process a stopped turn abandoned was
	// retired, or with the partial that turn kept.
	claudeSubRecoveryResumeAfterStop = "resume_after_stop"
	// claudeSubRecoveryResumeAfterMismatch: the call retired a live process whose
	// record no longer matched the request and resumed the stored session in a
	// fork. No stop abandoned that process.
	claudeSubRecoveryResumeAfterMismatch = "resume_after_mismatch"
	// claudeSubRecoveryRetryPreOutput: the call replaced the process after a
	// failure before any output and delivered the request again.
	claudeSubRecoveryRetryPreOutput = "retry_pre_output"
)

// claudeSubCallMetrics accumulates the measurements claudeSubStream reports on
// the call's terminal chunk. It is per call, not per session, and is reached
// through the call context (withClaudeSubMetrics) because the helpers that learn
// each fact already receive that context. A nil *claudeSubCallMetrics records
// nothing, so direct claudeSubTurn callers need no setup.
type claudeSubCallMetrics struct {
	process           string
	reseedReason      string
	recovery          string
	syncMismatch      *claudeSubSyncMismatch
	summaryDrained    int
	usageGate         time.Duration
	usageGatePolls    int
	usageProbeSpawned bool
	// toolResultsUndelivered and toolCallsRecovered reach the provider
	// diagnostics record, not the call diagnostics on the chunk.
	toolResultsUndelivered int
	toolCallsRecovered     int
}

// claudeSubMetricsKey keys the call's measurement sink in its context.
type claudeSubMetricsKey struct{}

// withClaudeSubMetrics returns ctx carrying m as the call's measurement sink.
func withClaudeSubMetrics(ctx context.Context, m *claudeSubCallMetrics) context.Context {
	return context.WithValue(ctx, claudeSubMetricsKey{}, m)
}

// claudeSubMetricsFrom returns the call's measurement sink, or nil when the
// call does not measure.
func claudeSubMetricsFrom(ctx context.Context) *claudeSubCallMetrics {
	m, _ := ctx.Value(claudeSubMetricsKey{}).(*claudeSubCallMetrics)
	return m
}

// diagnostics returns the measurement as call diagnostics, or nil when the
// call measured nothing.
func (m *claudeSubCallMetrics) diagnostics() *CallDiagnostics {
	if m == nil {
		return nil
	}
	if *m == (claudeSubCallMetrics{}) {
		return nil
	}
	return &CallDiagnostics{ClaudeSub: &ClaudeSubCallDiagnostics{
		Process:             m.process,
		ReseedReason:        m.reseedReason,
		Recovery:            m.recovery,
		SyncMismatchIndex:   m.mismatchIndex(),
		SyncMismatchRole:    m.mismatchRole(),
		SyncMismatchCheck:   m.mismatchCheck(),
		SummaryDrainedCalls: m.summaryDrained,
		UsageGateMillis:     m.usageGate.Milliseconds(),
		UsageGatePolls:      m.usageGatePolls,
		UsageProbeSpawned:   m.usageProbeSpawned,
	}}
}

// mismatchIndex returns the recorded sync mismatch position, or nil when the
// call recorded none. A pointer keeps a divergence at position zero distinct
// from no mismatch.
func (m *claudeSubCallMetrics) mismatchIndex() *int {
	if m.syncMismatch == nil {
		return nil
	}
	index := m.syncMismatch.clampedIndex()
	return &index
}

func (m *claudeSubCallMetrics) mismatchRole() string {
	if m.syncMismatch == nil {
		return ""
	}
	return string(m.syncMismatch.Role)
}

func (m *claudeSubCallMetrics) mismatchCheck() string {
	if m.syncMismatch == nil {
		return ""
	}
	return m.syncMismatch.Check
}

// noteUndelivered records how many tool results this call reported as missing
// from the model's context.
func (m *claudeSubCallMetrics) noteUndelivered(n int) {
	if m != nil {
		m.toolResultsUndelivered += n
	}
}

// noteRecovered records how many MCP tool-call recoveries this call saw.
func (m *claudeSubCallMetrics) noteRecovered(n int) {
	if m != nil {
		m.toolCallsRecovered += n
	}
}

// noteProcess records how s was obtained for this call when the call recorded no
// explicit disposition. It covers calls that deliver without the attach state
// machine (advisor, summary): a primed process served an earlier turn, so it is
// a reuse; an unprimed process that started from a resume target is a resume;
// anything else is a spawn.
func (m *claudeSubCallMetrics) noteProcess(s *claudeSubSession) {
	if m == nil || m.process != "" {
		return
	}
	switch {
	case s.primed:
		m.process = claudeSubProcessReuse
	case s.resume.SessionID != "":
		m.process = claudeSubProcessResume
	default:
		m.process = claudeSubProcessSpawn
	}
}

// setProcess records an explicit disposition the session state cannot show.
func (m *claudeSubCallMetrics) setProcess(process string) {
	if m == nil {
		return
	}
	m.process = process
}

// noteReseed records the branch that makes the call reseed. A reseed with any
// other branch drops a recorded sync mismatch: the mismatch describes a live
// plan comparison that no longer explains why this call reseeds.
func (m *claudeSubCallMetrics) noteReseed(reason string) {
	if m == nil || reason == "" {
		return
	}
	m.reseedReason = reason
	if reason != claudeSubReseedPlan {
		m.syncMismatch = nil
	}
}

// clearReseed drops a recorded reseed branch once the call settled without
// reseeding, and the sync mismatch that would explain it.
func (m *claudeSubCallMetrics) clearReseed() {
	if m == nil {
		return
	}
	m.reseedReason = ""
	m.syncMismatch = nil
}

// noteSyncMismatch records the first request position a live process's record
// could not take. Only bounded values are kept: one of the fixed check labels,
// with the position clamped. A record-state label (interrupted, drained,
// tainted, not_started) names no position, so it is kept only at index -1 with
// an empty role; a drop leaves the fields absent.
func (m *claudeSubCallMetrics) noteSyncMismatch(mismatch claudeSubSyncMismatch) {
	if m == nil || !claudeSubSyncMismatchValid(mismatch) {
		return
	}
	m.syncMismatch = &claudeSubSyncMismatch{Index: mismatch.clampedIndex(), Role: mismatch.Role, Check: mismatch.Check}
}

// resetDelivery drops what an earlier delivery attempt of this call recorded
// about how it was served (its process disposition, its reseed branch and the
// sync mismatch behind it), so a later attempt that actually serves the call is
// what gets reported. The usage gate's time and poll count accumulate across
// every attempt and stay, and so does usageProbeSpawned: a failed attempt
// really did wait on the gate and may really have spawned a probe process for
// this call.
func (m *claudeSubCallMetrics) resetDelivery() {
	if m == nil {
		return
	}
	m.process = ""
	m.reseedReason = ""
	m.recovery = ""
	m.syncMismatch = nil
}

// noteRecovery records how the call recovered a turn that stopped before it
// finished. It is independent of noteReseed: a recovered call does not reseed.
func (m *claudeSubCallMetrics) noteRecovery(reason string) {
	if m == nil || reason == "" {
		return
	}
	m.recovery = reason
}

// noteSummaryDrained records the stale pending tool calls the summary path
// drained before planning an in-place summary. Only actual drains count, so a
// terminal-stale retirement or a failed drain records nothing. It accumulates
// like the usage gate fields, because every attempt in the call may have
// drained first.
func (m *claudeSubCallMetrics) noteSummaryDrained(calls int) {
	if m == nil || calls <= 0 {
		return
	}
	m.summaryDrained += calls
}

// noteUsageGate records the time and poll count of one delivery attempt's
// extra-usage gate. Both accumulate, because every attempt in the call waited.
func (m *claudeSubCallMetrics) noteUsageGate(elapsed time.Duration, polls int) {
	if m == nil {
		return
	}
	m.usageGate += elapsed
	m.usageGatePolls += polls
}

// noteUsageProbe records that a fresh probe process was started for this call.
func (m *claudeSubCallMetrics) noteUsageProbe() {
	if m == nil {
		return
	}
	m.usageProbeSpawned = true
}
