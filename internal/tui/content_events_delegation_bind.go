package tui

import (
	"strings"

	"github.com/luispabon/steiner/internal/delegation"
	"github.com/luispabon/steiner/internal/output"
)

// appendDelegationSegment appends dd's card, joining it to an adjacent unnamed
// run when possible. It returns the index of the segment holding dd.
func (b *contentBuffer) appendDelegationSegment(dd *delegationDisplayState) int {
	if b.appendAdjacentSpecialist(dd) {
		return len(b.segments) - 1
	}
	b.segments = append(b.segments, contentSegment{kind: segmentDelegation, delegData: dd, renderDirty: true})
	return len(b.segments) - 1
}

// takePendingDelegationStart removes the card a lifecycle event created for
// callID before its parent tool call arrived.
func (b *contentBuffer) takePendingDelegationStart(callID string) (delegationLocator, bool) {
	for i, loc := range b.pendingDelegationStarts {
		if loc.dd != nil && loc.dd.parentCallID == callID {
			b.pendingDelegationStarts = append(b.pendingDelegationStarts[:i], b.pendingDelegationStarts[i+1:]...)
			return loc, true
		}
	}
	return delegationLocator{}, false
}

func delegateCallDetails(tool string, args map[string]any) (label, prompt string, brief *delegation.StructuredDelegateBrief) {
	if !isSpecializedDelegateTool(tool) {
		return "", delegation.DelegateArgText(args), nil
	}

	if typeArg, ok := args["type"].(string); ok {
		label = strings.ToLower(strings.TrimSpace(typeArg))
	}
	if parsed, ok := delegation.ParseStructuredDelegateBrief(args); ok {
		brief = &parsed
		return label, parsed.Objective, brief
	}
	return label, delegation.DelegateArgText(args), nil
}

func (b *contentBuffer) bindParentDelegateCall(loc delegationLocator, payload output.ToolCallStartedEvent) {
	if loc.dd == nil {
		return
	}
	dd := loc.dd
	dd.parentCallID = payload.CallID
	dd.parentArgs = delegation.SummarizeToolArgs(payload.Tool, payload.Arguments)
	toolLabel, promptText, brief := delegateCallDetails(payload.Tool, payload.Arguments)
	if brief != nil {
		dd.applyStructuredBrief(*brief)
	} else {
		dd.promptText = promptText
	}
	if dd.taskPreview == "" {
		dd.taskPreview = dd.parentArgs
	}
	if dd.toolLabel == "" {
		dd.toolLabel = toolLabel
	}
	b.markDelegationDirty(loc.seg)
}

func (b *contentBuffer) handleFollowUpToolCallStarted(payload output.ToolCallStartedEvent) {
	childAgentID := extractFollowUpAgentID(payload.Arguments)
	var baselineTurns, baselineToolCalls int
	if childAgentID != "" {
		baselineTurns, baselineToolCalls = b.captureChildBaselineStats(childAgentID)
	}

	loc, queued := b.takeQueuedDelegation(payload.CallID)
	if !queued {
		loc.dd = b.newFollowUpCard(payload.CallID, payload.Arguments, false)
		loc.seg = b.appendDelegationSegment(loc.dd)
	} else {
		summary := delegation.SummarizeFollowUpArgs(payload.Arguments)
		loc.dd.parentArgs = summary
		loc.dd.taskPreview = summary
		if childAgentID != "" {
			loc.dd.toolLabel = b.findChildDelegationInfo(childAgentID)
		}
		loc.dd.applyFollowUpDisplay(delegation.ParseFollowUpDisplay(payload.Arguments), childAgentID)
	}
	dd := loc.dd
	dd.queuedForSlot = false
	dd.parentCallID = payload.CallID
	dd.status = "active"
	dd.startTime = b.nowNanos()
	dd.baselineTurnCount = baselineTurns
	dd.baselineToolCallCount = baselineToolCalls
	dd.compactionCount = 0
	b.markDelegationDirty(loc.seg)
	b.openDelegation(loc)
}

// newFollowUpCard builds a follow_up card whose prompt shows the message and
// optional context_from IDs, never the target agent ID or group. The started
// card takes the child's type label from its original delegation so it keeps the
// sub-agent styling; the queued card leaves the label and target ID for the
// started path.
func (b *contentBuffer) newFollowUpCard(callID string, args map[string]any, queued bool) *delegationDisplayState {
	childAgentID := extractFollowUpAgentID(args)
	summary := delegation.SummarizeFollowUpArgs(args)
	dd := &delegationDisplayState{
		taskPreview:     summary,
		promptCollapsed: true,
		parentCallID:    callID,
		parentArgs:      summary,
		queuedForSlot:   queued,
		status:          "active",
		collapsed:       true,
	}
	if queued {
		// The header keeps its pre-start placeholder; the started path fills in
		// the target ID and child label when the call is dispatched.
		dd.applyFollowUpDisplay(delegation.ParseFollowUpDisplay(args), "")
		return dd
	}
	if childAgentID != "" {
		dd.toolLabel = b.findChildDelegationInfo(childAgentID)
	}
	dd.applyFollowUpDisplay(delegation.ParseFollowUpDisplay(args), childAgentID)
	return dd
}

func (b *contentBuffer) handleParentDelegateToolCallStarted(payload output.ToolCallStartedEvent) {
	if loc, found := b.takeQueuedDelegation(payload.CallID); found {
		loc.dd.queuedForSlot = false
		loc.dd.status = "active"
		loc.dd.collapsed = true
		loc.dd.startTime = b.nowNanos()
		b.bindParentDelegateCall(loc, payload)
		b.openDelegation(loc)
		return
	}
	if loc, found := b.takePendingDelegationStart(payload.CallID); found {
		b.bindParentDelegateCall(loc, payload)
		return
	}

	summary := delegation.SummarizeToolArgs(payload.Tool, payload.Arguments)
	toolLabel, promptText, brief := delegateCallDetails(payload.Tool, payload.Arguments)
	dd := &delegationDisplayState{
		toolLabel:       toolLabel,
		taskPreview:     summary,
		promptText:      promptText,
		promptCollapsed: true,
		parentCallID:    payload.CallID,
		parentArgs:      summary,
		status:          "active",
		collapsed:       true,
	}
	if brief != nil {
		dd.applyStructuredBrief(*brief)
	}
	idx := b.appendDelegationSegment(dd)
	b.openDelegation(delegationLocator{seg: idx, dd: dd})
}

func (b *contentBuffer) handleDelegationCacheWaiting(event output.Event) {
	payload, ok := event.Payload.(output.DelegationCacheWaitingEvent)
	if !ok {
		return
	}
	loc, found := b.lookupOccurrence(keyOf(payload.DelegationOccurrence))
	if !found || loc.dd == nil || loc.dd.status != "active" {
		// A late cache-waiting event for an occurrence that already finished
		// or was cancelled must not reactivate its card.
		return
	}
	loc.dd.agentID = payload.AgentID
	loc.dd.cacheWaiting = true
	loc.dd.cacheWaitDeadline = payload.DeadlineUnixNano
	b.activeDelegations[payload.AgentID] = loc
	b.markDelegationDirty(loc.seg)
}

// handleDelegationCacheReleased clears a follower's cache-warm-up state once it
// stops waiting, whether the leader, the timeout, or cancellation ended the
// wait. The event adds no transcript line: the card state is the whole effect.
func (b *contentBuffer) handleDelegationCacheReleased(event output.Event) {
	payload, ok := event.Payload.(output.DelegationCacheReleasedEvent)
	if !ok {
		return
	}
	loc, found := b.lookupOccurrence(keyOf(payload.DelegationOccurrence))
	if !found || loc.dd == nil {
		return
	}
	loc.dd.cacheWaiting = false
	b.markDelegationDirty(loc.seg)
}

// appendToolCallQueuedEvent records a delegation call announced as waiting for a
// parallelism slot. The box is created here so it is visible before the call is
// dispatched, then activated by the matching ToolCallStartedEvent.
func (b *contentBuffer) appendToolCallQueuedEvent(event output.Event) {
	b.finishStreaming()
	payload, ok := event.Payload.(output.ToolCallQueuedEvent)
	if !ok || !isDelegateOrSpecialized(payload.Tool) || payload.CallID == "" {
		// Without a call ID the box could not be bound or cleaned up later, so
		// leave it to the normal ToolCallStarted path instead of risking stale
		// queued state.
		return
	}
	if b.queuedDelegations == nil {
		b.queuedDelegations = make(map[string]delegationLocator)
	}
	var dd *delegationDisplayState
	if strings.EqualFold(payload.Tool, "follow_up") {
		dd = b.newFollowUpCard(payload.CallID, payload.Arguments, true)
	} else {
		summary := delegation.SummarizeToolArgs(payload.Tool, payload.Arguments)
		toolLabel, promptText, brief := delegateCallDetails(payload.Tool, payload.Arguments)
		dd = &delegationDisplayState{
			toolLabel:       toolLabel,
			taskPreview:     summary,
			promptText:      promptText,
			promptCollapsed: true,
			parentCallID:    payload.CallID,
			parentArgs:      summary,
			queuedForSlot:   true,
			status:          "active",
			collapsed:       true,
		}
		if brief != nil {
			dd.applyStructuredBrief(*brief)
		}
	}
	loc := delegationLocator{seg: b.appendDelegationSegment(dd), dd: dd}
	b.queuedDelegations[payload.CallID] = loc
	b.openDelegation(loc)
}

// clearQueuedDelegation drops any queued-delegation entry for a call ID so a
// finished event cannot leave stale queued state behind.
func (b *contentBuffer) clearQueuedDelegation(callID string) {
	if b.queuedDelegations == nil || callID == "" {
		return
	}
	delete(b.queuedDelegations, callID)
}

// takeQueuedDelegation pops the queued delegation box for a call ID so the
// matching start event activates it instead of creating a duplicate.
func (b *contentBuffer) takeQueuedDelegation(callID string) (delegationLocator, bool) {
	if callID == "" || b.queuedDelegations == nil {
		return delegationLocator{}, false
	}
	loc, found := b.queuedDelegations[callID]
	if !found {
		return delegationLocator{}, false
	}
	delete(b.queuedDelegations, callID)
	if loc.dd == nil {
		return delegationLocator{}, false
	}
	return loc, true
}

func (b *contentBuffer) handleDelegationStarted(event output.Event) {
	payload, ok := event.Payload.(output.DelegationStartedEvent)
	if !ok {
		b.appendStyled(formatDelegationEvent(event), segmentPlain)
		return
	}
	b.bindDelegation(payload.DelegationOccurrence, payload.AgentType, payload.TaskPreview, payload.ModelAlias, false)
}

// handleDelegationQueued binds a queued sub-agent to a delegation segment
// through the same path as a started one; DelegationStarted later activates it.
func (b *contentBuffer) handleDelegationQueued(event output.Event) {
	payload, ok := event.Payload.(output.DelegationQueuedEvent)
	if !ok {
		b.appendStyled(formatDelegationEvent(event), segmentPlain)
		return
	}
	b.bindDelegation(payload.DelegationOccurrence, payload.AgentType, payload.TaskPreview, "", true)
}

// agentRunsOtherCall reports whether the agent's active card belongs to a
// different parent call than occ.
func (b *contentBuffer) agentRunsOtherCall(occ output.DelegationOccurrence) bool {
	loc, active := b.activeDelegations[occ.AgentID]
	return active && loc.dd != nil && loc.dd.status == "active" && loc.dd.parentCallID != "" && loc.dd.parentCallID != occ.CallID
}

// occurrenceCancelled reports whether the occurrence already resolved to a card
// finalised by cancellation.
func (b *contentBuffer) occurrenceCancelled(key occurrenceKey) bool {
	loc, found := b.delegations[key]
	return found && loc.dd != nil && loc.dd.finalizedByCancellation
}

// bindDelegation binds a queued or started sub-agent to its occurrence's card,
// creating the card when the parent tool call has not arrived yet. Every
// emitter stamps a full occurrence, so an event without a call ID is dropped.
// An occurrence finalised by cancellation is never rebound.
func (b *contentBuffer) bindDelegation(occ output.DelegationOccurrence, agentType, taskPreview, modelAlias string, queued bool) {
	if occ.CallID == "" {
		return
	}
	if b.occurrenceCancelled(keyOf(occ)) {
		return
	}
	agentID := occ.AgentID
	target, found := b.lookupOccurrence(keyOf(occ))
	if !found && !queued && b.agentRunsOtherCall(occ) {
		return
	}
	preview := taskPreview
	modelAlias = strings.TrimSpace(modelAlias)
	if runes := []rune(preview); len(runes) > 80 {
		preview = string(runes[:77]) + "..."
	}
	now := b.nowNanos()
	b.noteDelegationEvent(agentID)
	bind := func(loc delegationLocator) {
		dd := loc.dd
		dd.agentID = agentID
		if agentType != "" {
			dd.agentType = agentType
		}
		if preview != "" {
			dd.taskPreview = preview
		}
		if modelAlias != "" {
			dd.modelName, dd.reasoning = b.resolveAliasBadge(modelAlias)
		}
		dd.cacheWaiting = false
		dd.queuedForSlot = queued
		if !queued {
			dd.startTime = now
		}
		dd.status = "active"
		dd.collapsed = true
		b.activeDelegations[agentID] = loc
		b.markDelegationDirty(loc.seg)
	}
	if found {
		b.closeOpenDelegation(target.dd.parentCallID, target.dd)
		bind(target)
		return
	}
	dd := &delegationDisplayState{
		agentID:         agentID,
		agentType:       agentType,
		parentCallID:    occ.CallID,
		taskPreview:     preview,
		promptText:      preview,
		promptCollapsed: true,
		queuedForSlot:   queued,
		status:          "active",
		collapsed:       true,
	}
	if !queued {
		dd.startTime = now
	}
	if modelAlias != "" {
		dd.modelName, dd.reasoning = b.resolveAliasBadge(modelAlias)
	}
	idx := b.appendDelegationSegment(dd)
	loc := delegationLocator{seg: idx, dd: dd}
	b.activeDelegations[agentID] = loc
	b.registerOccurrence(keyOf(occ), loc)
	b.pendingDelegationStarts = append(b.pendingDelegationStarts, loc)
}
