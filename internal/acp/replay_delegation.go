package acp

import (
	"cmp"
	"encoding/json"
	"strings"

	"github.com/luispabon/steiner/internal/agent"
)

// delegationResult is the final state a delivered sub-agent result gives the
// delegation tool call it completes. agentID names the child the call started.
type delegationResult struct {
	callID  string
	agentID string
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
	// The envelope carries the duration only as usage text, so replay omits it.
	return delegationResult{
		callID:  callID,
		agentID: result.AgentID,
		failed:  failedDeliveredStatus(result.Status),
		summary: delegationCompletionSummary(result.Status, 0, deliveredSummaryText(deliveredResultBody(result.Body))),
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

// deliveredSummaryText returns the child's output from a delivered payload, or
// its reason when it has no output, so replay shows the text live summaries show.
// A payload that is not a delegation result envelope is returned unchanged.
func deliveredSummaryText(payload string) string {
	var envelope agent.DelegationResultEnvelope
	if err := json.Unmarshal([]byte(payload), &envelope); err != nil {
		return payload
	}
	if text := cmp.Or(envelope.Output, envelope.Reason); text != "" {
		return text
	}
	return payload
}

// lostDelegationError is the failure of a delegation call whose ledger entry has
// no delivered result: the session was reloaded and the child did not survive.
const lostDelegationError = "Lost when the session was reloaded"

// markLostLedgerEntries settles each ledger entry that no delivered result
// claimed as a failed delegation call. Ledger entries are outstanding at save
// time, so their children are gone once the session reloads.
func markLostLedgerEntries(delivered map[replayCallKey]delegationResult, index replayOccurrenceIndex, ledger []agent.SubAgentLedgerEntry, claimed map[replayCallKey]bool) {
	for _, entry := range ledger {
		key, ok := index.resolve(agent.DeliveredResult{AgentID: entry.AgentID}, entry.ParentCallID, claimed)
		if !ok {
			continue
		}
		claimed[key] = true
		delivered[key] = delegationResult{
			callID:  entry.ParentCallID,
			agentID: entry.AgentID,
			failed:  true,
			summary: delegationFailureSummary(lostDelegationError, 0),
		}
	}
}

// resolveAdmitted returns the earliest unclaimed occurrence admitted for agentID
// before message index before. A child's results arrive in the order its
// occurrences were admitted, so the earliest open occurrence owns the next one.
func (i replayOccurrenceIndex) resolveAdmitted(agentID string, before int, claimed map[replayCallKey]bool) (replayCallKey, bool) {
	for _, owner := range i.byAgent[agentID] {
		if owner.messageIndex < before && !claimed[owner] {
			return owner, true
		}
	}
	return replayCallKey{}, false
}
