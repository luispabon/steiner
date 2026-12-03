package interactive

import (
	"fmt"

	"github.com/luispabon/steiner/internal/agent"
	"github.com/luispabon/steiner/internal/delegation"
	"github.com/luispabon/steiner/internal/output"
)

// resolveSubAgentOutputs returns the sub-agent output ledger a loaded session
// should seed its delegation scopes from, plus one session-health note per
// record whose run history had to be dropped.
//
// A ledger at the current version is cloned and validated; records whose run
// history cannot be trusted keep their legacy mirror without Runs or
// CancelledBeforeStart, so one malformed record never hides another. A missing
// or unknown-version ledger has no trustworthy records, so its records are
// dropped and the sequence floor is rebuilt from structured evidence only: the
// agent IDs on delegation admissions across the saved lineage and the
// outstanding sub-agent entries. Rendered envelope text is never parsed. The
// result is nil when that floor is zero.
//
// An unknown version is not reported here. The caller compares saved.Version
// with agent.SubAgentOutputLedgerVersion and warns, because this resolver has no
// event stream to report through.
func resolveSubAgentOutputs(saved *agent.SubAgentOutputLedger, lineage agent.ConversationLineage, ledger []agent.SubAgentLedgerEntry) (*agent.SubAgentOutputLedger, []string) {
	if saved != nil && saved.Version == agent.SubAgentOutputLedgerVersion {
		return sanitizeSubAgentOutputLedger(saved)
	}

	floor := subAgentLineageFloor(lineage)
	for _, entry := range ledger {
		floor = max(floor, parsedAgentSeq(entry.AgentID))
	}
	if floor == 0 {
		return nil, nil
	}
	return &agent.SubAgentOutputLedger{Version: agent.SubAgentOutputLedgerVersion, LastAgentSeq: floor}, nil
}

// sanitizeSubAgentOutputLedger clones a current-version ledger and drops the run
// history of every record this build cannot have written. A record with no
// problem is cloned untouched, so a legacy record without Runs loads as it was
// persisted. Dropping history keeps the record's legacy mirror, which older
// readers relied on, and only the history metadata is discarded.
func sanitizeSubAgentOutputLedger(saved *agent.SubAgentOutputLedger) (*agent.SubAgentOutputLedger, []string) {
	out := agent.CloneSubAgentOutputLedger(saved)
	var notes []string
	for i := range out.Records {
		reason := malformedSubAgentHistory(out.Records[i])
		if reason == "" {
			continue
		}
		out.Records[i].Runs = nil
		out.Records[i].CancelledBeforeStart = 0
		notes = append(notes, fmt.Sprintf(
			"sub-agent outputs: record %q has malformed run history (%s); run history dropped",
			out.Records[i].AgentID, reason))
	}
	return out, notes
}

// subAgentMirrorStatuses are the record statuses the supervisor writes: the
// accepted pending, published and seeded-lost states. SubAgentOutputDiscarded
// appears only in run history, never as a mirror status.
var subAgentMirrorStatuses = map[string]struct{}{
	agent.SubAgentOutputPending:        {},
	agent.SubAgentOutputComplete:       {},
	agent.SubAgentOutputLost:           {},
	string(delegation.StatusPartial):   {},
	string(delegation.StatusFailed):    {},
	string(delegation.StatusCancelled): {},
}

// subAgentRunStatuses are the run history statuses the supervisor writes:
// pending at start, the published completion statuses, lost for a seeded
// pending run, and discarded for a run whose completion can no longer arrive.
var subAgentRunStatuses = map[string]struct{}{
	agent.SubAgentOutputPending:        {},
	agent.SubAgentOutputComplete:       {},
	agent.SubAgentOutputLost:           {},
	agent.SubAgentOutputDiscarded:      {},
	string(delegation.StatusPartial):   {},
	string(delegation.StatusFailed):    {},
	string(delegation.StatusCancelled): {},
}

// malformedSubAgentHistory returns why a record's persisted history cannot be
// trusted, or an empty string when it can. Run sequences must be nonzero and
// strictly increasing (gaps are legitimate: a shared child session numbers runs
// across its live branches), run and mirror statuses must be ones this build
// writes, output belongs only to a complete run or mirror, and the
// cancelled-before-start counter cannot be negative. Mirror-to-run status
// equality is not checked: designed lifecycle states deliberately diverge, such
// as a pending mirror over a discarded latest run or a never-started cancellation
// publishing a terminal mirror over the previous run's completion.
func malformedSubAgentHistory(record agent.SubAgentOutput) string {
	if _, ok := subAgentMirrorStatuses[record.Status]; !ok {
		return fmt.Sprintf("unknown status %q", record.Status)
	}
	if record.Output != "" && record.Status != agent.SubAgentOutputComplete {
		return fmt.Sprintf("output with status %q", record.Status)
	}
	if record.CancelledBeforeStart < 0 {
		return fmt.Sprintf("negative cancelled-before-start count %d", record.CancelledBeforeStart)
	}
	var previous uint64
	for i, run := range record.Runs {
		switch {
		case run.Seq == 0:
			return fmt.Sprintf("run %d has sequence 0", i)
		case previous != 0 && run.Seq <= previous:
			return fmt.Sprintf("run %d sequence %d does not follow %d", i, run.Seq, previous)
		}
		if _, ok := subAgentRunStatuses[run.Status]; !ok {
			return fmt.Sprintf("run %d has unknown status %q", i, run.Status)
		}
		if run.Output != "" && run.Status != agent.SubAgentOutputComplete {
			return fmt.Sprintf("run %d has output with status %q", i, run.Status)
		}
		previous = run.Seq
	}
	return ""
}

// subAgentLineageFloor returns the highest child sequence recorded on a
// delegation admission anywhere in the lineage, including summary prefixes.
func subAgentLineageFloor(lineage agent.ConversationLineage) uint64 {
	var floor uint64
	for _, generation := range lineage.Generations {
		floor = max(floor, admissionAgentFloor(generation.SummaryPrefix))
		floor = max(floor, admissionAgentFloor(generation.Messages))
	}
	return floor
}

func admissionAgentFloor(messages []agent.Message) uint64 {
	var floor uint64
	for _, message := range messages {
		if message.DelegationAdmission == nil {
			continue
		}
		floor = max(floor, parsedAgentSeq(message.DelegationAdmission.AgentID))
	}
	return floor
}

// parsedAgentSeq returns the sequence for a child agent ID, or zero when the ID
// carries none.
func parsedAgentSeq(id string) uint64 {
	seq, ok := delegation.ParseAgentSeq(id)
	if !ok {
		return 0
	}
	return seq
}

// outputLedgerSnapshot mirrors a driver snapshot's output ledger in memory. An
// explicit empty ledger is kept so its sequence floor carries to the next
// driver; a zero ledger becomes nil.
func outputLedgerSnapshot(l agent.SubAgentOutputLedger) *agent.SubAgentOutputLedger {
	if l.Version == 0 && l.LastAgentSeq == 0 && len(l.Records) == 0 {
		return nil
	}
	clone := l.Clone()
	return &clone
}

// warnDroppedSubAgentOutputs reports a saved ledger written by a version this
// binary cannot read. The load continues with the records dropped and the ID
// floor rebuilt from structured evidence.
func (s *Session) warnDroppedSubAgentOutputs(saved *agent.SubAgentOutputLedger) {
	if saved == nil || saved.Version == agent.SubAgentOutputLedgerVersion {
		return
	}
	s.events.Emit(output.NewContextDiagnosticsEvent(output.ContextDiagnosticsEvent{
		Kind:     "session_health",
		Severity: "warning",
		Notes: []string{fmt.Sprintf(
			"sub-agent outputs: unsupported ledger version %d; records dropped and the agent ID floor rebuilt",
			saved.Version)},
	}))
}

// warnMalformedSubAgentOutputs reports the saved records whose run history was
// dropped on load, one note per record. The load continues with the records'
// legacy mirrors.
func (s *Session) warnMalformedSubAgentOutputs(notes []string) {
	if len(notes) == 0 {
		return
	}
	s.events.Emit(output.NewContextDiagnosticsEvent(output.ContextDiagnosticsEvent{
		Kind:     "session_health",
		Severity: "warning",
		Notes:    notes,
	}))
}
