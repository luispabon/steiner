package tui

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/luispabon/steiner/internal/evt"
	"github.com/luispabon/steiner/internal/interactive"
	"github.com/luispabon/steiner/internal/notify"
)

func (m *Model) applyEvent(event evt.Event) tea.Cmd {
	if m.applyDeferredHandoff(event) {
		return nil
	}
	m.applyReplayBoundaryEvent(event)
	if payload, ok := event.Payload.(evt.ConversationStateEvent); ok {
		m.applyConversationStateEvent(payload)
		return nil
	}
	m.observeRoster(event)
	m.evaluateSessionWork()
	m.cancelSupersededWorkflowHandoff(event)
	if m.shouldDropInterruptedEvent(event) {
		return nil
	}
	if m.suppressWorkflowHandoffRun {
		if cmd := m.handleSuppressedWorkflowHandoffEvent(event); cmd != nil {
			return cmd
		}
	}

	if params, ok := devLogParamsFor(event); ok {
		m.recordDevLog(params)
	}

	if event.Type == evt.EventTypeContextReport {
		if payload, ok := event.Payload.(evt.ContextReportEvent); ok && m.applyContextReportEvent(payload) {
			return nil
		}
	}

	// Sub-agent events are handled by applySubAgentEvent.
	if event.Scope.AgentID != "" {
		return m.applySubAgentEvent(event)
	}

	if event.Type != evt.EventTypeHistoryLoaded {
		m.syncApprovalHead()
		m.content.AppendEvent(event)
	}
	if cmd, done := m.applyPayloadEvent(event); done {
		return cmd
	}
	return m.finishAppliedEvent(event)
}

// applyDeferredHandoff buffers events received while a workflow handoff
// settlement is in flight. It reports whether the event was deferred, so
// applyEvent returns without applying it.
func (m *Model) applyDeferredHandoff(event evt.Event) bool {
	if !m.shouldDeferWorkflowHandoffEvent(event) {
		return false
	}
	// The interrupted-tail filter runs on arrival, so events received before an
	// interrupt still apply when the settlement outcome flushes them. Conversation
	// state skips the filter because the normal path applies it before the filter.
	_, isState := event.Payload.(evt.ConversationStateEvent)
	if isState || !m.shouldSuppressInterruptedRunEvent(event) {
		m.workflowHandoffDeferredEvents = append(m.workflowHandoffDeferredEvents, event)
	}
	return true
}

// applyConversationStateEvent applies a conversation state snapshot unless it
// is stale. applyEvent returns early after it, without the shared tail.
func (m *Model) applyConversationStateEvent(payload evt.ConversationStateEvent) {
	if !m.staleConversationState(payload) {
		m.applyConversationState(payload)
	}
}

// cancelSupersededWorkflowHandoff cancels a pending handoff settlement when a
// top-level stop reason arrives that is not the workflow handoff stop.
func (m *Model) cancelSupersededWorkflowHandoff(event evt.Event) {
	if event.Scope.AgentID != "" || event.Type != evt.EventTypeStopReason || m.pendingWorkflowHandoffLaunch == nil {
		return
	}
	if payload, ok := event.Payload.(evt.StopReasonEvent); !ok || payload.Reason != "workflow_handoff" {
		m.cancelWorkflowHandoffSettlement()
	}
}

// shouldDropInterruptedEvent reports whether an event must be discarded because
// an interrupt is pending and the event is not exempt from the filter.
func (m *Model) shouldDropInterruptedEvent(event evt.Event) bool {
	return !m.flushingDeferredEvents && m.shouldSuppressInterruptedRunEvent(event)
}

// applyContextReportEvent displays or caches a context report. Display mode is
// set by the producer; the TUI honours the hint without re-deciding. It reports
// whether the report was consumed, so applyEvent returns without the shared
// tail.
func (m *Model) applyContextReportEvent(payload evt.ContextReportEvent) bool {
	// Agent-scoped reports belong to the open agent sidebar: cache the
	// report and only swap the pane when its agent is selected. Without
	// the sidebar there is no agent row to attribute them to, so they
	// are dropped instead of replacing a single-pane overlay.
	if payload.Agent != nil {
		if !m.contextOverlay.reportMode() {
			return true
		}
		selected := m.contextOverlay.selectedAgentID() == payload.Agent.ID
		m.contextOverlay = m.contextOverlay.withReport(payload.Agent.ID, payload.Content)
		// The event contract allows ScrollToEnd for agent reports, but no
		// current producer sets it; honour it if one starts to.
		if payload.ScrollToEnd && selected {
			m.contextOverlay = m.contextOverlay.scrollToEnd()
		}
		return true
	}
	if payload.Display == evt.ContextReportDisplayOverlay {
		m.contextOverlay = openContextOverlay(payload.Title, payload.Content, m.width, m.height, m.styles, m.content.glamourStyleSheet)
		if payload.ScrollToEnd {
			m.contextOverlay = m.contextOverlay.scrollToEnd()
		}
		m.syncViewport()
		return true
	}
	return false
}

// applyReplayBoundaryEvent marks the replay window. Entering replay drops dev
// log entries until replay finishes, and finishing replay clears the stop error
// notice latch.
func (m *Model) applyReplayBoundaryEvent(event evt.Event) {
	switch event.Type {
	case evt.EventTypeReplayStarted:
		m.devLog.replaying = true
	case evt.EventTypeReplayFinished:
		m.devLog.replaying = false
		m.stopErrorShown = false
	}
}

// applyPayloadEvent routes the event payload to its family handler. It
// reports done when applyEvent must return cmd without the shared tail.
//
//nolint:gocyclo // payload fan-out stays centralized here
func (m *Model) applyPayloadEvent(event evt.Event) (tea.Cmd, bool) {
	if m.applyActivityPayload(event.Payload) || m.applyDiagnosticPayload(event.Payload) {
		return nil, false
	}
	switch payload := event.Payload.(type) {
	case evt.HistoryLoadedEvent:
		m.applyHistoryLoadedEvent(payload)
		return nil, true
	case evt.RunStartedEvent:
		m.applyRunStartedEvent(payload)
	case evt.RunFinishedEvent:
		m.applyRunFinishedEvent(payload)
	case evt.StopReasonEvent:
		m.applyStopReasonEvent(payload)
	case evt.ModelCallFinishedEvent:
		m.applyModelCallFinishedEvent(payload)
	case evt.APIResponseEvent:
		m.applyAPIResponseEvent(payload)
	case evt.ContextBudgetEvent:
		m.applyContextBudgetEvent(payload)
	case evt.ContextCompactionEvent:
		m.applyCompactionEvent(payload)
	case evt.ContextSessionHealthEvent:
		m.applySessionHealthEvent(payload)
	case evt.SubAgentResultsUnansweredEvent:
		m.applyStrandedResults(payload)
	case evt.ContextDiagnosticsEvent:
		m.applyContextDiagnosticsEvent(payload)
	case evt.ApprovalEvent:
		m.applyApprovalEvent(event, payload)
	case evt.WorkflowHandoffEvent:
		if m.applyWorkflowHandoffEvent(event, payload) {
			return nil, true
		}
	case evt.SteerReceivedEvent:
		m.applySteerReceivedEvent(payload)
	case evt.PhaseTransitionEvent:
		return m.handlePhaseTransition(payload), true
	case evt.PhaseIndicatorEvent:
		m.handlePhaseIndicator(payload)
	case evt.ModeChangedEvent:
		m.applyModeChangedEvent(payload)
	case evt.OrchestrationLevelChangedEvent:
		m.applyOrchestrationLevelChangedEvent(payload)
	case evt.SandboxStatusEvent:
		m.applySandboxStatusEvent(payload)
	case evt.ImageDeliveryFailedEvent:
		m.applyImageDeliveryFailedEvent(payload)
	case evt.ConversationWarningEvent:
		m.applyConversationWarningEvent(payload)
	case evt.MCPStatusEvent:
		m.applyMCPStatusEvent(payload)
	case evt.ConversationResetEvent:
		m.applyConversationReset(payload)
	case evt.OneshotFinishedEvent:
		m.applyOneshotFinishedEvent()
	}
	return nil, false
}

// applyHistoryLoadedEvent stores the command history snapshot newest-first. A
// nil or empty snapshot carries no history, so it must not clear prompts the
// user is already browsing.
func (m *Model) applyHistoryLoadedEvent(payload evt.HistoryLoadedEvent) {
	// Copy before reversing: the payload slice belongs to the producer and
	// is also retained by the transcript, so reversing or aliasing it in
	// place would corrupt both.
	if len(payload.Prompts) == 0 {
		return
	}
	prompts := make([]string, len(payload.Prompts))
	copy(prompts, payload.Prompts)
	for i, j := 0, len(prompts)-1; i < j; i, j = i+1, j-1 {
		prompts[i], prompts[j] = prompts[j], prompts[i]
	}
	m.fileHistory = prompts
	m.fileHistoryIdx = -1
}

// applyOneshotFinishedEvent restores the interactive session state after an
// oneshot run finishes.
func (m *Model) applyOneshotFinishedEvent() {
	m.oneshotRunning = false
	if alias := strings.TrimSpace(m.ordinaryModelAlias); alias != "" {
		m.applyModelSelection(alias, m.modelBaseURLs[alias])
	}
	m.oneshotPhase = ""
	m.status.oneshotPhase = ""
	m.sidebar.oneshotPhase = ""
	m.pendingVisionChangeDuringTurn = false
	m.clearPromptCacheEstimate(time.Now())
	m.syncSidebar()
	m.syncInputChrome()
}

// applyActivityPayload updates the activity row for payloads whose only effect
// is activity state. It reports whether the payload was handled.
func (m *Model) applyActivityPayload(payload any) bool {
	switch payload := payload.(type) {
	case evt.ModelCallStartedEvent:
		m.activity = m.activity.waiting("waiting", "")
	case evt.APIRequestEvent:
		m.activity = m.activity.waiting("waiting", "")
	case evt.ToolCallStartedEvent:
		m.activity = m.activity.waiting("running tool", toolCallDetail(payload.Tool, payload.Arguments))
		m.activity.retry = ""
	case evt.ToolCallFinishedEvent:
		m.activity = m.activity.static("tool complete", strings.TrimSpace(payload.Tool))
	case evt.AssistantChunkEvent, evt.ThinkingChunkEvent:
		m.activity.retry = ""
	default:
		return false
	}
	return true
}

// applyDiagnosticPayload handles payloads that only surface a retry label,
// warning or status line. It reports whether the payload was handled.
func (m *Model) applyDiagnosticPayload(payload any) bool {
	switch payload := payload.(type) {
	case evt.ProviderDiagnosticEvent:
		// A reset emitted without diagnostic text must not overwrite the retry
		// label an earlier attempt set.
		if payload.Kind == evt.DiagnosticKindRetry && payload.Message != "" {
			m.activity.retry = retryLabel(payload.Attempt, payload.MaxAttempts)
		}
	case evt.ConfigWarningEvent:
		m.content.AppendNotice(noticeWarn, payload.Message, "")
	case evt.SkillTruncatedEvent:
		m.content.AppendNotice(noticeWarn, payload.Message(), "")
	case evt.SkillStateEvent:
		m.content.AppendLine(fmt.Sprintf("status: skill %s %s", payload.Name, payload.State))
	default:
		return false
	}
	return true
}

// finishAppliedEvent runs the shared post-apply work for events that
// applyPayloadEvent did not end early.
func (m *Model) finishAppliedEvent(event evt.Event) tea.Cmd {
	var cmds []tea.Cmd
	if shouldRefreshGit(event) {
		cmds = append(cmds, gitRefreshCmd(m.git))
	}
	if _, ok := event.Payload.(evt.RunFinishedEvent); ok {
		cmds = append(cmds, m.usageRunFinishedCmd())
	}
	m.syncInputChrome()
	m.syncSidebar()
	if event.Type != evt.EventTypeAssistantChunk && event.Type != evt.EventTypeThinkingChunk {
		m.contentDirty = true
		m.syncDebounceSeq++
		cmds = append(cmds, syncDebounceCmd(m.syncDebounceSeq))
	}
	return tea.Batch(cmds...)
}

// applyMCPStatusEvent replaces the TUI's MCP snapshot with the fresh values
// carried by the event, surfaces one warning line per server that newly entered
// a failure state, and recomputes the sidebar's MCP N/N row. The TUI never
// reads the manager or registry: the event is the only data source.
func (m *Model) applyMCPStatusEvent(payload evt.MCPStatusEvent) {
	m.mcpEnabled = payload.Enabled
	m.mcpServers = mcpServersFromStatusEvent(payload.Servers)

	// Preserve existing origins when the payload carries none (states-only
	// pre-arm snapshots never include origins). Only replace when the payload
	// carries non-empty origins (post-arm full snapshots with real tool defs).
	// When origins DO arrive, also refresh m.content.mcpToolOrigins so transcript
	// tool attribution catches up once tool defs are registered.
	newOrigins := mcpToolOriginsFromStatusEvent(payload.Origins)
	if len(newOrigins) > 0 {
		m.mcpToolOrigins = newOrigins
		m.content.mcpToolOrigins = newOrigins
		m.content.renderEpoch++
	}

	lines, warned := mcpTransitionWarnings(m.mcpServers, m.mcpWarned)
	m.mcpWarned = warned
	for _, line := range lines {
		m.content.AppendNotice(noticeWarn, line, "")
		m.recordDevLog(devLogParams{Severity: devLogWarning, Source: "mcp", Message: line})
	}
	m.syncSidebar()
}

func (m *Model) resetTopLevelTerminalState(clearInterrupt bool) {
	// Async children can still be waiting on approval after the top-level run
	// finishes. Preserve every request the coordinator still has registered so
	// each control survives the reset; the head is re-promoted below and the
	// rest prompt as they reach the front of the FIFO.
	head, registered, coordinated := m.approvalSnapshot()
	if !coordinated {
		head = ""
	}
	m.approval = approvalState{}
	m.content.clearApprovalStateExcept(registered)
	m.content.approvalHead = head
	m.content.approvalCoordinated = coordinated
	m.content.recomputeApprovalQueueDepths()
	m.content.ResetAdvisorSegment()
	if m.workflowHandoff.IsOpen() {
		m.workflowHandoff = m.workflowHandoff.close()
	}
	if clearInterrupt {
		m.interruptPending = false
	}
	if head == "" || !m.promoteNextApproval(promoteApprovalOptions{}) {
		m.input.Focus()
	}
	m.syncInputChrome()
	m.relayoutInput()
	m.syncSidebar()
	m.syncViewport()
}

func (m *Model) handleSuppressedWorkflowHandoffEvent(event evt.Event) tea.Cmd {
	if !m.suppressWorkflowHandoffRun {
		return nil
	}
	if event.Type != evt.EventTypeStopReason {
		return nil
	}
	payload, ok := event.Payload.(evt.StopReasonEvent)
	if !ok || payload.Reason != "workflow_handoff" {
		return nil
	}
	if launch := m.pendingWorkflowHandoffLaunch; launch != nil && !launch.waiting {
		launch.waiting = true
		return beginWorkflowHandoffSettlement(m.controller, launch)
	}
	return nil
}

func (m *Model) workflowHandoffModelSelection(destination string) interactive.WorkflowHandoffModelSelection {
	if selector, ok := m.controller.(interactive.WorkflowHandoffModelSelector); ok {
		selection := selector.WorkflowHandoffModelSelection(destination)
		if strings.TrimSpace(selection.ModelAlias) != "" {
			if strings.TrimSpace(selection.SourceLabel) == "" {
				selection.SourceLabel = "current session"
			}
			return selection
		}
	}

	modelAlias := strings.TrimSpace(m.primaryModel)
	if modelAlias == "" {
		return interactive.WorkflowHandoffModelSelection{}
	}
	return interactive.WorkflowHandoffModelSelection{
		ModelAlias:  modelAlias,
		SourceLabel: "current session",
	}
}

func (m *Model) shouldSuppressInterruptedRunEvent(event evt.Event) bool {
	if !m.interruptPending || m.keepsFlowingWhileInterrupted(event) {
		return false
	}
	switch event.Type {
	case evt.EventTypeRunStarted, evt.EventTypeRunFinished, evt.EventTypeStopReason, evt.EventTypeHistoryLoaded, evt.EventTypeContextReport, evt.EventTypeToolCallFinished, evt.EventTypeAdvisorComplete, evt.EventTypeAdvisorPendingInvestigations:
		return false
	default:
		return true
	}
}

// phaseTransitionFailedMsg reports that RotateSessionWithGroup failed while
// handling a phase transition. Update appends the status line to the live
// model, since the tea.Cmd closure that discovers the failure only has a
// copy of Model captured at Cmd-creation time.
type phaseTransitionFailedMsg struct{ err error }

func (m *Model) handlePhaseTransition(payload evt.PhaseTransitionEvent) tea.Cmd {
	switch strings.TrimSpace(payload.Status) {
	case "starting":
		// Update model display when oneshot phase transitions to a different model.
		// PhaseTransitionEvent carries the per-phase model alias resolved by
		// phaseModelAlias; the sidebar and statusbar must reflect it.
		// Use applyModelSelection to ensure consistent model, provider, and alias updates.
		if modelName := strings.TrimSpace(payload.Model); modelName != "" {
			providerBaseURL := ""
			if baseURL, ok := m.modelBaseURLs[modelName]; ok {
				providerBaseURL = baseURL
			}
			m.applyModelSelection(modelName, providerBaseURL)
		}
		// Insert phase divider with phase name
		phaseName := strings.TrimSpace(payload.To)
		if phaseName != "" {
			m.content.AppendPhaseDivider(phaseName)
		}
		// Rotate session with run group to stamp session and reset model context
		controller := m.controller
		runID := payload.RunID
		return func() tea.Msg {
			if controller == nil {
				return nil
			}
			if err := controller.Handle(context.Background(), interactive.RotateSessionWithGroup{
				Group: strings.TrimSpace(runID),
			}); err != nil {
				return controllerHandleFailedMsg{err: err}
			}
			return nil
		}
	case "completed", "failed":
		m.activity = m.activity.static("phase "+strings.TrimSpace(payload.Status), strings.TrimSpace(payload.To))
	}
	return nil
}

func (m *Model) handlePhaseIndicator(payload evt.PhaseIndicatorEvent) {
	phaseName := strings.TrimSpace(payload.Phase)
	state := strings.TrimSpace(payload.State)
	message := strings.TrimSpace(payload.Message)
	if state == "starting" || state == "started" || state == "running" {
		m.stopErrorShown = false
	}

	// Update status mode to show phase and state
	modeText := phaseName
	if state != "" && state != "running" {
		modeText = fmt.Sprintf("%s (%s)", phaseName, state)
	}
	m.status.mode = modeText
	m.oneshotPhase = phaseName
	m.status.oneshotPhase = phaseName
	m.sidebar.oneshotPhase = phaseName

	// Update activity
	if message != "" {
		m.activity = m.activity.waiting(state, message)
	} else {
		m.activity = m.activity.waiting(state, phaseName)
	}
}

func (m *Model) notifyBlocking(reason string) {
	if m.notifier == nil {
		return
	}
	n := notify.Notification{
		Project: filepath.Base(m.sidebar.workingDir),
		Branch:  m.sidebar.branch,
		Reason:  reason,
	}
	go func() {
		_ = m.notifier.Notify(context.Background(), n) //nolint:errcheck // notification failures must not block the TUI
	}()
}
