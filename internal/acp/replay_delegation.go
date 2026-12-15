package acp

import (
	"strings"

	"github.com/luispabon/steiner/internal/agent"
)

// delegationResult is the final state a delivered sub-agent result gives the
// delegation tool call it completes.
type delegationResult struct {
	callID  string
	failed  bool
	summary string
}

// delegationReplayState maps a delivered sub-agent result onto the delegation
// tool call it completes. Replay resolves every delivered result before it
// emits tool calls, so a call carries its final status and summary at the call's
// position in the conversation.
type delegationReplayState interface {
	resolveDeliveredResult(result agent.DeliveredResult) (delegationResult, bool)
}

// ledgerDelegationReplay resolves delivered results through the session's
// sub-agent ledgers. A tool result's admission and an outstanding ledger entry
// both name the parent call, and the output ledger bridges a delivered agent to
// that batch when the outstanding entry is already gone.
type ledgerDelegationReplay struct {
	callByAgent  map[string]string
	callByBatch  map[string]string
	batchByAgent map[string]string
}

func newLedgerDelegationReplay(messages []agent.Message, ledger []agent.SubAgentLedgerEntry, outputs *agent.SubAgentOutputLedger) *ledgerDelegationReplay {
	state := &ledgerDelegationReplay{
		callByAgent:  make(map[string]string),
		callByBatch:  make(map[string]string),
		batchByAgent: make(map[string]string),
	}
	for _, msg := range messages {
		if msg.Role != agent.MessageRoleTool || msg.ToolCallID == "" || msg.DelegationAdmission == nil {
			continue
		}
		admission := msg.DelegationAdmission
		if admission.AgentID != "" {
			state.callByAgent[admission.AgentID] = msg.ToolCallID
		}
		if admission.BatchID != "" {
			state.callByBatch[admission.BatchID] = msg.ToolCallID
		}
	}
	for _, entry := range ledger {
		if entry.ParentCallID == "" {
			continue
		}
		if entry.AgentID != "" {
			state.callByAgent[entry.AgentID] = entry.ParentCallID
		}
		if entry.BatchID != "" {
			state.callByBatch[entry.BatchID] = entry.ParentCallID
		}
	}
	if outputs != nil {
		for _, record := range outputs.Records {
			if record.AgentID != "" && record.BatchID != "" {
				state.batchByAgent[record.AgentID] = record.BatchID
			}
		}
	}
	return state
}

func (s *ledgerDelegationReplay) resolveDeliveredResult(result agent.DeliveredResult) (delegationResult, bool) {
	callID := s.callByAgent[result.AgentID]
	if callID == "" {
		callID = s.callByBatch[s.batchByAgent[result.AgentID]]
	}
	if callID == "" {
		return delegationResult{}, false
	}
	return delegationResult{
		callID:  callID,
		failed:  failedDeliveredStatus(result.Status),
		summary: deliveredResultBody(result.Body),
	}, true
}

func failedDeliveredStatus(status string) bool {
	switch strings.ToLower(strings.TrimSpace(status)) {
	case "failed", "lost", "cancelled", "timeout":
		return true
	default:
		return false
	}
}

// deliveredResultBody returns the delegation completion body from a delivered
// envelope payload, dropping the framing lines the model faced. A payload
// without the framing is returned trimmed.
func deliveredResultBody(body string) string {
	trimmed := strings.TrimSpace(body)
	if _, after, ok := strings.Cut(trimmed, "\nusage: "); ok {
		if _, payload, ok := strings.Cut(after, "\n\n"); ok {
			return strings.TrimSpace(payload)
		}
	}
	return trimmed
}
