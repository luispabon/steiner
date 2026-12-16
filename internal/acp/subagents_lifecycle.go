package acp

import (
	"encoding/json"
	"strings"

	sdk "github.com/caelis-labs/acp-go-sdk"

	"github.com/luispabon/steiner/internal/agent"
	"github.com/luispabon/steiner/internal/output"
	"github.com/luispabon/steiner/internal/tool"
)

// handleAccepted records the delegation occurrence and the agent id it names,
// so its lifecycle events can find the parent tool call. Acceptance emits no
// update: the parent tool_call start already reflects the call.
func (t *delegationTracker) handleAccepted(payload any) []subagentUpdate {
	accepted, ok := payload.(output.DelegationAcceptedEvent)
	if !ok {
		return nil
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	t.recordLocked(accepted.DelegationOccurrence)
	return nil
}

// handleQueued announces a child that is accepted but waiting for a running
// slot, so the client can present it before any child traffic arrives.
func (t *delegationTracker) handleQueued(payload any) []subagentUpdate {
	queued, ok := payload.(output.DelegationQueuedEvent)
	if !ok {
		return nil
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	record := t.recordLocked(queued.DelegationOccurrence)
	if !t.subagents || record == nil {
		return nil
	}
	child := t.childLocked(record.agentID)
	if child == nil || child.announced {
		return nil
	}
	child.announced = true
	return []subagentUpdate{{
		sessionID: t.parentID,
		update:    subagentSessionUpdate(child.childID, queued.TaskPreview, nil),
	}}
}

// handleStarted announces the child as running and references its session from
// the parent delegation tool call. The session content is attached once per
// occurrence, so a follow_up's new parent call gets its own reference.
func (t *delegationTracker) handleStarted(payload any) []subagentUpdate {
	started, ok := payload.(output.DelegationStartedEvent)
	if !ok {
		return nil
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	record := t.recordLocked(started.DelegationOccurrence)
	if !t.subagents || record == nil || record.settled {
		return nil
	}
	child := t.childLocked(record.agentID)
	if child == nil {
		return nil
	}
	child.announced = true
	updates := []subagentUpdate{{
		sessionID: t.parentID,
		update:    subagentSessionUpdate(child.childID, started.TaskPreview, runningStateUpdate()),
	}}
	if !record.attached {
		record.attached = true
		updates = append(updates, subagentUpdate{
			sessionID: t.parentID,
			update: sdk.UpdateToolCall(sdk.ToolCallId(record.key.callID),
				sdk.WithUpdateContent(childSessionContent(child.childID))),
		})
	}
	return updates
}

// handleComplete settles the parent delegation call from a completed child.
// A cancelled child fails the call: it stopped before finishing its task.
func (t *delegationTracker) handleComplete(payload any) []subagentUpdate {
	complete, ok := payload.(output.DelegationCompleteEvent)
	if !ok {
		return nil
	}
	summary := delegationCompletionSummary(complete.Status, complete.DurationMs, complete.Output)
	return t.settle(complete.DelegationOccurrence, failedDeliveredStatus(complete.Status), summary)
}

// handleFailed settles the parent delegation call from a failed child.
func (t *delegationTracker) handleFailed(payload any) []subagentUpdate {
	failed, ok := payload.(output.DelegationFailedEvent)
	if !ok {
		return nil
	}
	summary := delegationFailureSummary(failed.Error, failed.DurationMs)
	return t.settle(failed.DelegationOccurrence, true, summary)
}

// handleDelivered settles any occurrence a delivered result closes that its own
// terminal event did not, keyed by the batch and parent call id the delivery
// carries and falling back to the newest occurrence for its agent.
func (t *delegationTracker) handleDelivered(payload any) []subagentUpdate {
	delivered, ok := payload.(output.SubAgentsDeliveredEvent)
	if !ok {
		return nil
	}
	var updates []subagentUpdate
	for _, item := range delivered.Items {
		t.mu.Lock()
		record := t.deliveredRecordLocked(item)
		if record == nil || record.settled {
			t.mu.Unlock()
			continue
		}
		summary := delegationCompletionSummary(item.Status, item.DurationMs, "")
		updates = append(updates, t.settleLocked(record, failedDeliveredStatus(item.Status), summary)...)
		t.mu.Unlock()
	}
	return updates
}

// deliveredRecordLocked finds the occurrence a delivered result closes: the one
// its batch and parent call id name, else the newest unsettled occurrence with
// that parent call id, else the newest settled one with it, else the newest
// occurrence for its agent.
func (t *delegationTracker) deliveredRecordLocked(item output.DeliveredSubAgent) *trackedDelegation {
	if item.BatchID != "" && item.ParentCallID != "" {
		if record := t.occurrences[subagentKey(item.BatchID, item.ParentCallID)]; record != nil {
			return record
		}
	}
	if item.ParentCallID != "" {
		var settled *trackedDelegation
		for i := len(t.order) - 1; i >= 0; i-- {
			record := t.order[i]
			if record.key.callID != item.ParentCallID {
				continue
			}
			if !record.settled {
				return record
			}
			if settled == nil {
				settled = record
			}
		}
		if settled != nil {
			return settled
		}
	}
	records := t.byAgent[strings.TrimSpace(item.AgentID)]
	if len(records) == 0 {
		return nil
	}
	return records[len(records)-1]
}

// handleToolFinished suppresses the ordinary completed update of an accepted
// async delegation job, keeping the parent call in_progress until its delegation
// event settles it. Every other finish, including a rejection and an immediate
// failure, is left to the ordinary translator. When the delegation already
// settled before its acknowledgement arrived, the deferred completion is
// emitted here instead.
func (t *delegationTracker) handleToolFinished(payload any) []subagentUpdate {
	finished, ok := payload.(output.ToolCallFinishedEvent)
	if !ok {
		return nil
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	// The wiring reads the mark right after this Handle, so a previous finish's
	// mark is dropped here before any early return.
	clear(t.suppressed)
	admission := finished.DelegationAdmission
	if admission == nil || admission.Status != tool.DelegationAdmissionAccepted {
		return nil
	}
	callID := strings.TrimSpace(finished.CallID)
	if callID == "" {
		return nil
	}
	record := t.recordLocked(output.DelegationOccurrence{
		CallID:  callID,
		BatchID: admission.BatchID,
		AgentID: admission.AgentID,
	})
	if record == nil {
		return nil
	}
	// Only the acknowledgement of a spawned child keeps the call open. A
	// blocking delegation returns the child's real projected result, and that
	// tool result stays the authoritative display.
	if !delegationAckResult(finished.Result) {
		return nil
	}
	record.finishSuppressed = true
	t.suppressed[callID] = struct{}{}
	if record.settled {
		return t.emitParentCompletionLocked(record)
	}
	return nil
}

// settle applies a terminal outcome to one occurrence.
func (t *delegationTracker) settle(occ output.DelegationOccurrence, failed bool, summary string) []subagentUpdate {
	t.mu.Lock()
	defer t.mu.Unlock()
	record := t.recordLocked(occ)
	if record == nil {
		return nil
	}
	return t.settleLocked(record, failed, summary)
}

// settleOutstanding fails every unsettled occurrence because the session is
// closing, so no parent tool call stays in_progress. Each parent call gets a
// failed completion with the close summary, and each announced child returns to
// failed idle. Settled occurrences are skipped. Occurrences settle in first-seen
// order. The sink sends the updates; all of them target the parent session.
func (t *delegationTracker) settleOutstanding() []subagentUpdate {
	if t == nil {
		return nil
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	var updates []subagentUpdate
	for _, record := range t.order {
		if record.settled {
			continue
		}
		updates = append(updates, t.finishLocked(record, true, sessionClosedDelegationSummary)...)
		// A blocking occurrence has no suppressed finish to emit, so emit its completion here.
		updates = append(updates, t.emitParentCompletionLocked(record)...)
	}
	return updates
}

// sessionClosedDelegationSummary is the parent-facing summary of a delegation
// the session closed before its child finished.
const sessionClosedDelegationSummary = "Session closed before the sub-agent finished"

// settleLocked records the terminal outcome of an occurrence. A failure after
// the user cancelled the child reports the cancelled summary; a completed child
// keeps its own summary.
func (t *delegationTracker) settleLocked(record *trackedDelegation, failed bool, summary string) []subagentUpdate {
	if failed && record.userCancelled {
		summary = cancelledDelegationSummary
	}
	return t.finishLocked(record, failed, summary)
}

// finishLocked applies a terminal outcome, returns an announced child to idle
// and completes a parent tool call whose ordinary finish was suppressed. An
// occurrence settles once; repeated terminal events change nothing.
func (t *delegationTracker) finishLocked(record *trackedDelegation, failed bool, summary string) []subagentUpdate {
	if record.settled {
		return nil
	}
	record.settled = true
	record.failed = failed
	record.summary = summary
	delete(t.suppressed, record.key.callID)
	updates := t.childIdleLocked(record.agentID, failed)
	if record.finishSuppressed {
		updates = append(updates, t.emitParentCompletionLocked(record)...)
	}
	return updates
}

// emitParentCompletionLocked writes the parent delegation tool call's final
// status and bounded summary once per occurrence.
func (t *delegationTracker) emitParentCompletionLocked(record *trackedDelegation) []subagentUpdate {
	if !record.settled || record.completionEmitted {
		return nil
	}
	record.completionEmitted = true
	status := sdk.ToolCallStatusCompleted
	if record.failed {
		status = sdk.ToolCallStatusFailed
	}
	opts := []sdk.ToolCallUpdateOpt{sdk.WithUpdateStatus(status)}
	if bounded := boundToolResultText(record.summary); bounded != "" {
		opts = append(opts, sdk.WithUpdateContent([]sdk.ToolCallContent{sdk.ToolContent(sdk.TextBlock(bounded))}))
	}
	return []subagentUpdate{{
		sessionID: t.parentID,
		update:    sdk.UpdateToolCall(sdk.ToolCallId(record.key.callID), opts...),
	}}
}

// childIdleLocked returns an announced child to idle, dropping any pending
// approval state the finished child will never answer. The idle child is
// reported through onChildIdle so the permission bridge cancels its open requests.
func (t *delegationTracker) childIdleLocked(agentID string, failed bool) []subagentUpdate {
	agentID = strings.TrimSpace(agentID)
	delete(t.pending, agentID)
	if !t.subagents {
		return nil
	}
	child := t.children[agentID]
	if child == nil || !child.announced {
		return nil
	}
	updates := []subagentUpdate{{
		sessionID: t.parentID,
		update:    subagentSessionUpdate(child.childID, "", idleStateUpdate(failed)),
	}}
	if t.onChildIdle != nil {
		t.onChildIdle(child.childID)
	}
	return updates
}

// recordLocked returns the occurrence record, creating it on first sight and
// binding the agent id it names. A follow_up reuses its agent's child session
// through byAgent instead of creating a second one.
func (t *delegationTracker) recordLocked(occ output.DelegationOccurrence) *trackedDelegation {
	callID := strings.TrimSpace(occ.CallID)
	if callID == "" {
		return nil
	}
	key := subagentKey(occ.BatchID, callID)
	record := t.occurrences[key]
	if record == nil {
		record = &trackedDelegation{key: key}
		t.occurrences[key] = record
		t.order = append(t.order, record)
	}
	if agentID := strings.TrimSpace(occ.AgentID); agentID != "" && record.agentID != agentID {
		record.agentID = agentID
		t.byAgent[agentID] = append(t.byAgent[agentID], record)
	}
	return record
}

// delegationAckResult reports whether a delegation tool result is the async
// acknowledgement of a spawned child rather than a child's final result. Only an
// accepted job whose result is such an acknowledgement keeps its parent tool
// call in flight.
func delegationAckResult(result string) bool {
	trimmed := strings.TrimSpace(result)
	if trimmed == "" {
		return false
	}
	var envelope agent.DelegationResultEnvelope
	if json.Unmarshal([]byte(trimmed), &envelope) != nil {
		return false
	}
	switch strings.ToLower(strings.TrimSpace(envelope.Status)) {
	case "running", "queued":
		return true
	default:
		return false
	}
}
