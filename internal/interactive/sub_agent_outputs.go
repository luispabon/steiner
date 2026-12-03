package interactive

import (
	"fmt"

	"github.com/luispabon/steiner/internal/agent"
	"github.com/luispabon/steiner/internal/delegation"
	"github.com/luispabon/steiner/internal/output"
)

// resolveSubAgentOutputs returns the sub-agent output ledger a loaded session
// should seed its delegation scopes from.
//
// A ledger at the current version is cloned as-is. A missing or unknown-version
// ledger has no trustworthy records, so its records are dropped and the
// sequence floor is rebuilt from structured evidence only: the agent IDs on
// delegation admissions across the saved lineage and the outstanding sub-agent
// entries. Rendered envelope text is never parsed. The result is nil when that
// floor is zero.
//
// An unknown version is not reported here. The caller compares saved.Version
// with agent.SubAgentOutputLedgerVersion and warns, because this resolver has no
// event stream to report through.
func resolveSubAgentOutputs(saved *agent.SubAgentOutputLedger, lineage agent.ConversationLineage, ledger []agent.SubAgentLedgerEntry) *agent.SubAgentOutputLedger {
	if saved != nil && saved.Version == agent.SubAgentOutputLedgerVersion {
		return agent.CloneSubAgentOutputLedger(saved)
	}

	floor := subAgentLineageFloor(lineage)
	for _, entry := range ledger {
		floor = max(floor, parsedAgentSeq(entry.AgentID))
	}
	if floor == 0 {
		return nil
	}
	return &agent.SubAgentOutputLedger{Version: agent.SubAgentOutputLedgerVersion, LastAgentSeq: floor}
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

// persistedSubAgentOutputs returns the ledger to store, or nil when it holds no
// records, so a session that never recorded an output has no sub_agent_outputs
// key and a floor-only ledger stays in memory.
func persistedSubAgentOutputs(l *agent.SubAgentOutputLedger) *agent.SubAgentOutputLedger {
	if l == nil || len(l.Records) == 0 {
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
