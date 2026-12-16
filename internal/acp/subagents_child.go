package acp

import (
	"strconv"
	"strings"

	sdk "github.com/caelis-labs/acp-go-sdk"

	"github.com/luispabon/steiner/internal/output"
)

// handleScoped routes one child-scoped transcript event. Updates are tagged
// with the child's session id; an unknown child, or a client without the
// subagents capability, drops the event because no session on the wire could
// carry it.
func (t *delegationTracker) handleScoped(event output.Event) []subagentUpdate {
	if !t.subagents {
		return nil
	}
	target, ok := t.childTarget(event.Scope.AgentID)
	if !ok {
		return nil
	}
	if updates, handled := t.approvalStateUpdates(event, target); handled {
		return updates
	}
	updates, ok := translateScopedChildEvent(event)
	if !ok {
		return nil
	}
	return tagSubagentUpdates(target, updates)
}

// childTarget resolves the child session id of a scoped agent id. A child that
// was never announced has no session, so it is not a routing target.
func (t *delegationTracker) childTarget(agentID string) (string, bool) {
	agentID = strings.TrimSpace(agentID)
	if agentID == "" {
		return "", false
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	child := t.children[agentID]
	if child == nil || !child.announced {
		return "", false
	}
	return child.childID, true
}

// approvalStateUpdates tracks a child's pending approvals and reports the child
// state change they cause: the first pending approval puts the child into
// requires_action, and the last decision returns it to running. An approval
// decision for a request no pending set holds changes no state.
func (t *delegationTracker) approvalStateUpdates(event output.Event, childID string) ([]subagentUpdate, bool) {
	switch event.Type {
	case output.EventTypeApprovalRequested, output.EventTypeApprovalAccepted, output.EventTypeApprovalDenied:
	default:
		return nil, false
	}
	approval, ok := event.Payload.(output.ApprovalEvent)
	if !ok {
		return nil, true
	}
	agentID := strings.TrimSpace(event.Scope.AgentID)
	key := approvalRequestKey(approval)
	if key == "" {
		return nil, true
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	pending := t.pending[agentID]
	before := len(pending)
	switch event.Type {
	case output.EventTypeApprovalRequested:
		if pending == nil {
			pending = make(map[string]struct{})
			t.pending[agentID] = pending
		}
		pending[key] = struct{}{}
	case output.EventTypeApprovalAccepted, output.EventTypeApprovalDenied:
		if len(pending) == 0 {
			return nil, true
		}
		delete(pending, key)
		if len(pending) == 0 {
			delete(t.pending, agentID)
		}
	}
	if len(pending) == before {
		return nil, true
	}
	state := requiresActionStateUpdate()
	if len(pending) == 0 {
		state = runningStateUpdate()
	}
	return []subagentUpdate{{
		sessionID: t.parentID,
		update:    subagentSessionUpdate(childID, "", state),
	}}, true
}

// approvalRequestKey identifies one approval request by its request id, falling
// back to the call id and turn of requests that carry no request id.
func approvalRequestKey(approval output.ApprovalEvent) string {
	if id := strings.TrimSpace(approval.RequestID); id != "" {
		return id
	}
	callID := strings.TrimSpace(approval.CallID)
	if callID == "" {
		return ""
	}
	return callID + "#" + strconv.Itoa(approval.Turn)
}

// translateScopedChildEvent converts a child-scoped transcript event into the
// ACP updates it projects onto the child session. Tool call events reuse the
// parent translator so a child's tool call looks the same in its own session.
func translateScopedChildEvent(event output.Event) ([]sdk.SessionUpdate, bool) {
	switch event.Type {
	case output.EventTypeAssistantChunk:
		return translateAssistantChunk(event.Payload), true
	case output.EventTypeThinkingChunk:
		return translateThinkingChunk(event.Payload), true
	case output.EventTypeToolCallStarted, output.EventTypeToolCallFinished:
		update, ok := translateToolEvent(event)
		if !ok {
			return nil, false
		}
		return []sdk.SessionUpdate{update}, true
	default:
		return nil, false
	}
}
