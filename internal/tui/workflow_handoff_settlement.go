package tui

import (
	"context"
	"errors"

	tea "charm.land/bubbletea/v2"

	"github.com/luispabon/steiner/internal/agent"
	"github.com/luispabon/steiner/internal/interactive"
	"github.com/luispabon/steiner/internal/output"
)

// workflowHandoffSettler is the local controller capability that runs the
// shared workflow-handoff settlement. *interactive.Session implements it.
type workflowHandoffSettler interface {
	SettleWorkflowHandoff(ctx context.Context, launch interactive.WorkflowHandoffLaunch) error
}

type workflowHandoffSettledMsg struct {
	launch *workflowHandoffLaunch
	err    error
}

func beginWorkflowHandoffSettlement(controller interactive.Controller, launch *workflowHandoffLaunch) tea.Cmd {
	settler, ok := controller.(workflowHandoffSettler)
	if !ok {
		return func() tea.Msg {
			return workflowHandoffSettledMsg{launch: launch, err: &interactive.WorkflowHandoffError{
				Stage: interactive.WorkflowHandoffStageWait,
				Err:   errors.New("workflow handoff settlement unavailable"),
			}}
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	launch.cancel = cancel
	request := launch.WorkflowHandoffLaunch
	return func() tea.Msg {
		return workflowHandoffSettledMsg{launch: launch, err: settler.SettleWorkflowHandoff(ctx, request)}
	}
}

func (m *Model) handleWorkflowHandoffSettled(msg workflowHandoffSettledMsg) (tea.Model, tea.Cmd) {
	launch := m.pendingWorkflowHandoffLaunch
	if launch == nil || launch != msg.launch {
		if m.workflowHandoffSettlementPending() {
			return m, nil
		}
		return m, m.flushWorkflowHandoffDeferredEvents()
	}
	if launch.cancel != nil {
		launch.cancel()
		launch.cancel = nil
	}
	m.pendingWorkflowHandoffLaunch = nil
	m.suppressWorkflowHandoffRun = false

	cleared, switched := workflowHandoffSettlementOutcome(m, launch, msg.err)
	if cleared {
		m.resetWorkflowHandoffUI()
		if switched {
			m.applyModelSelection(launch.ModelAlias, m.modelBaseURLs[launch.ModelAlias])
		}
	}
	var cmds []tea.Cmd
	if launch.deferredCmd != nil {
		cmds = append(cmds, launch.deferredCmd)
	}
	switch {
	case msg.err == nil || workflowHandoffLaunchAccepted(msg.err):
		if msg.err != nil {
			// Show an accepted launch warning after the UI reset so it is not
			// cleared with the old transcript, and keep the launched prompt.
			m.appendError(msg.err)
		}
		// A launch that ran despite a cancel is presented so the UI matches the session.
		if sessionCmd := m.presentWorkflowHandoffLaunch(launch.WorkflowHandoffLaunch); sessionCmd != nil {
			cmds = append(cmds, sessionCmd)
		}
	case launch.cancelled:
		// A cancelled refusal restores no draft over input typed after the interrupt.
		if !errors.Is(msg.err, context.Canceled) {
			m.appendError(msg.err)
		}
	default:
		// Every refusal restores the composer draft; a cleared handoff keeps
		// its reset transcript and turn state.
		m.restoreWorkflowHandoffSubmission(launch, msg.err)
	}
	if deferredCmd := m.flushWorkflowHandoffDeferredEvents(); deferredCmd != nil {
		cmds = append(cmds, deferredCmd)
	}
	if len(cmds) == 0 {
		return m, nil
	}
	return m, tea.Batch(cmds...)
}

func workflowHandoffSettlementOutcome(m *Model, launch *workflowHandoffLaunch, err error) (cleared, switched bool) {
	if err == nil {
		return true, launch.ModelAlias != "" && launch.ModelAlias != m.primaryModel
	}
	var handoffErr *interactive.WorkflowHandoffError
	if errors.As(err, &handoffErr) {
		return handoffErr.Cleared, handoffErr.ModelSwitched
	}
	var warning *interactive.WorkflowHandoffLaunchWarning
	if errors.As(err, &warning) {
		return warning.Cleared, warning.ModelSwitched
	}
	return false, false
}

// workflowHandoffLaunchAccepted reports whether err is an accepted launch with
// warnings rather than a refusal.
func workflowHandoffLaunchAccepted(err error) bool {
	var warning *interactive.WorkflowHandoffLaunchWarning
	return errors.As(err, &warning)
}

// resetWorkflowHandoffUI applies the UI side of a cleared handoff. The shared
// settlement already cleared the session, so only local state is reset here.
func (m *Model) resetWorkflowHandoffUI() {
	m.resetConversationUI()
	if m.recorder != nil {
		m.recorder.ResetSession()
		m.syncSidebar()
	}
}

// presentWorkflowHandoffLaunch shows the prompt the shared settlement already
// submitted. It must not issue another controller submission.
func (m *Model) presentWorkflowHandoffLaunch(launch interactive.WorkflowHandoffLaunch) tea.Cmd {
	text := launch.Submission
	if text == "" {
		m = m.selectSkillExclusive(launch.Next)
		m.syncSidebar()
		text = interactive.SkillInvocation{Name: launch.Next, Args: launch.Target}.Text()
	}
	sessionCmd, _, _ := m.beginPromptTurn()
	m.presentSubmittedPrompt(text, nil)
	return sessionCmd
}

func (m *Model) restoreWorkflowHandoffSubmission(launch *workflowHandoffLaunch, err error) {
	if err != nil {
		m.appendError(err)
	}
	composer := launch.Submission
	if composer == "" {
		composer = interactive.SkillInvocation{Name: launch.Next, Args: launch.Target}.Text()
	}
	m.input.SetValue(composer)
	m.input.Focus()
	m.syncInputChrome()
	m.relayoutInput()
	m.syncViewport()
}

func (m *Model) workflowHandoffSettlementPending() bool {
	launch := m.pendingWorkflowHandoffLaunch
	// A cancelled settlement no longer defers events; cancelling applied them.
	return launch != nil && launch.waiting && !launch.cancelled
}

// shouldDeferWorkflowHandoffEvent queues runtime events that arrive while the
// settlement command is in flight, so a cleared outcome resets the UI before
// the new turn's events are applied. A non-handoff stop still cancels.
func (m *Model) shouldDeferWorkflowHandoffEvent(event output.Event) bool {
	if !m.workflowHandoffSettlementPending() {
		return false
	}
	if event.Scope.AgentID == "" && event.Type == output.EventTypeStopReason {
		payload, ok := event.Payload.(output.StopReasonEvent)
		if !ok || payload.Reason != string(agent.StopReasonWorkflowHandoff) {
			return false
		}
	}
	return true
}

func (m *Model) flushWorkflowHandoffDeferredEvents() tea.Cmd {
	events := m.workflowHandoffDeferredEvents
	m.workflowHandoffDeferredEvents = nil
	var cmds []tea.Cmd
	for _, event := range events {
		if cmd := m.applyEvent(event); cmd != nil {
			cmds = append(cmds, cmd)
		}
	}
	if len(cmds) == 0 {
		return nil
	}
	return tea.Batch(cmds...)
}

// cancelWorkflowHandoffSettlement cancels the handoff in flight. A running
// settlement keeps its launch pending, marked cancelled, until its outcome
// arrives, so a clear it already committed is still reconciled.
func (m *Model) cancelWorkflowHandoffSettlement() {
	launch := m.pendingWorkflowHandoffLaunch
	m.suppressWorkflowHandoffRun = false
	if launch == nil {
		return
	}
	if launch.cancel != nil {
		launch.cancel()
	}
	launch.cancelled = true
	if !launch.waiting {
		// Events are only deferred while a settlement is in flight, so none are queued.
		m.pendingWorkflowHandoffLaunch = nil
	}
	// Deferred events predate the cancellation; apply them now, in order, so the
	// cancelling event cannot overtake them. Their commands ride the settled message.
	if cmd := m.flushWorkflowHandoffDeferredEvents(); cmd != nil {
		launch.deferredCmd = tea.Batch(launch.deferredCmd, cmd)
	}
}
