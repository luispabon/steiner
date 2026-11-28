package interactive

import (
	"strings"
	"time"

	"github.com/luispabon/steiner/internal/advisor"
	"github.com/luispabon/steiner/internal/agent"
	"github.com/luispabon/steiner/internal/output"
	"github.com/luispabon/steiner/internal/tool"
)

func replayStatus(msg agent.Message) string {
	if msg.Retention != nil && msg.Retention.Status != "" {
		return msg.Retention.Status
	}
	state := buildReplayedDelegationState(msg.ToolCallID, nil, msg.Content)
	return state.status
}

// acceptedAdmission returns msg's admission when it records an accepted
// delegation, or nil otherwise.
func acceptedAdmission(msg agent.Message) *tool.DelegationAdmission {
	if msg.DelegationAdmission != nil && msg.DelegationAdmission.Status == tool.DelegationAdmissionAccepted {
		return msg.DelegationAdmission
	}
	return nil
}

func (s *Session) replayOwnedToolResult(msg agent.Message, owner replayOccurrenceKey, call agent.ToolCall, state replayState, entry agent.SubAgentLedgerEntry) {
	if isAdvisorToolCall(call.Name) {
		if labels, pending := replayedPendingInvestigations(msg.Content); pending {
			s.events.Emit(eventWithTimestamp(output.NewAdvisorPendingInvestigationsEvent(labels), msg.Timestamp))
		} else {
			question, files := advisorQuestionAndFilesFromArgs(call.Arguments)
			s.events.Emit(eventWithTimestamp(output.NewAdvisorStartedEvent("", 0, 0, question, files), msg.Timestamp))
			s.events.Emit(eventWithTimestamp(output.NewAdvisorCompleteEvent(output.AdvisorCompleteParams{Note: msg.Content}), msg.Timestamp))
		}
	} else if isDelegateToolCall(call.Name) {
		s.replayDelegateResult(msg, call, owner, state.acks, entry)
	}
	if state.startedToolCalls[owner] {
		s.replayToolFinished(msg)
		delete(state.startedToolCalls, owner)
	}
}

// replayedPendingInvestigations recognizes a persisted advisor refusal and
// parses its pending labels best effort from PendingInvestigationsMessage's
// format. It reports true for every result carrying the stable prefix, so a
// malformed label list still replays the warning.
func replayedPendingInvestigations(content string) ([]string, bool) {
	if !strings.HasPrefix(content, advisor.PendingInvestigationsMessagePrefix) {
		return nil, false
	}
	rest := strings.TrimSpace(strings.TrimPrefix(content, advisor.PendingInvestigationsMessagePrefix))
	if !strings.HasPrefix(rest, "(") {
		return nil, true
	}
	end := strings.Index(rest, ")")
	if end < 0 {
		return nil, true
	}
	return strings.Split(rest[1:end], ","), true
}

// replayDelegateResult emits the delegation events for one persisted delegate
// result, every one stamped with the occurrence from replayOccurrenceFor. The
// sequence mirrors live: Accepted, Queued or Started, then a terminal for
// results that are already final.
func (s *Session) replayDelegateResult(msg agent.Message, call agent.ToolCall, owner replayOccurrenceKey, acks *replayAcks, entry agent.SubAgentLedgerEntry) {
	if msg.DelegationAdmission != nil && msg.DelegationAdmission.Status == tool.DelegationAdmissionRejected {
		return
	}
	task := taskFromArgs(call.Arguments)
	state := buildReplayedDelegationState(msg.ToolCallID, msg.Retention, msg.Content)
	occ := replayOccurrenceFor(call.ID, owner.messageIndex, msg.DelegationAdmission, entry, state.agentID)
	state.agentID = occ.AgentID
	// A ledger entry on a still-running ack means the sub-agent is outstanding
	// in the resumed session, so replay must not fabricate a "no result" failure.
	outstanding := entry.AgentID != "" && isAckStatus(state.status)
	switch admission := acceptedAdmission(msg); {
	case admission != nil:
		s.events.Emit(eventWithTimestamp(output.NewDelegationAcceptedEvent(occ, admission.Group), msg.Timestamp))
	case outstanding:
		s.events.Emit(eventWithTimestamp(output.NewDelegationAcceptedEvent(occ, entry.Group), msg.Timestamp))
	case legacyChildAdmitted(msg, state.status):
		s.events.Emit(eventWithTimestamp(output.NewDelegationAcceptedEvent(occ, legacyCallGroup(call)), msg.Timestamp))
	default:
		// No admission, no ledger entry and no sign a child ran: a setup
		// failure. Like a rejected call it replays tool_call_finished only.
		return
	}
	if outstanding {
		s.emitDelegationProgress(occ, task, state.status, msg.Timestamp)
		acks.add(occ, task, true)
		return
	}
	if state.status == "failed" && state.output == "" && acceptedAdmission(msg) != nil {
		s.emitDelegationFailure(occ, task, state.error, msg.Timestamp)
		return
	}
	s.emitDelegationProgress(occ, task, state.status, msg.Timestamp)
	switch {
	case isAckStatus(state.status):
		acks.add(occ, task, false)
	case state.status == "failed":
		s.emitDelegationFailure(occ, task, state.error, msg.Timestamp)
	default:
		s.emitDelegationComplete(occ, state, msg.Timestamp)
	}
}

// legacyChildAdmitted reports whether a delegate result with no admission and
// no ledger entry shows a real child was admitted. The replayed status decides:
// running, queued, complete, completed and partial are admitted whatever the
// content, since very old sessions saved plain-text results with no retention
// that still replay as complete. A failed, cancelled, lost or timeout status is
// admitted only when the decoded result names an agent ID; without one it is
// indistinguishable from a setup failure. Any other status is not admitted, and
// neither is a tool.JSONEnvelope error result, which replays as complete but
// is a setup failure. Sessions that predate admission had no rejection, so a
// match means the child ran.
func legacyChildAdmitted(msg agent.Message, status string) bool {
	if toolResultError(msg.Content) != nil {
		return false
	}
	switch status {
	case "running", "queued", "complete", "completed", "partial":
		return true
	case "failed", "cancelled", "lost", "timeout":
		decoded, ok := decodeReplayedDelegateResult(msg.Content)
		return ok && decoded.AgentID != ""
	}
	return false
}

// emitDelegationProgress emits the queued or started event.
func (s *Session) emitDelegationProgress(occ output.DelegationOccurrence, task, status string, timestamp time.Time) {
	if status == "queued" {
		s.events.Emit(eventWithTimestamp(output.NewDelegationQueuedEvent(occ, "", task), timestamp))
		return
	}
	s.events.Emit(eventWithTimestamp(output.NewDelegationStartedEvent(occ, task, "", ""), timestamp))
}

func (s *Session) emitDelegationFailure(occ output.DelegationOccurrence, task, err string, timestamp time.Time) {
	s.events.Emit(eventWithTimestamp(output.NewDelegationFailedEvent(output.DelegationFailedParams{DelegationOccurrence: occ, TaskPreview: task, Error: err}), timestamp))
}

func (s *Session) emitDelegationComplete(occ output.DelegationOccurrence, state replayedDelegationState, timestamp time.Time) {
	s.events.Emit(eventWithTimestamp(output.NewDelegationCompleteEvent(output.DelegationCompleteParams{DelegationOccurrence: occ, Status: state.status, TurnCount: state.turnCount, TokenCount: state.tokenCount, ToolCallCount: state.toolCallCount, Output: state.output, InputTokens: state.inputTokens, CacheReadTokens: state.cacheReadTokens, CacheCreateTokens: state.cacheCreateTokens, CacheReportedInputTokens: state.cacheReportedInputTokens}), timestamp))
}
