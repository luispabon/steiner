package tui

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/luispabon/steiner/internal/agent"
	"github.com/luispabon/steiner/internal/interactive"
	"github.com/luispabon/steiner/internal/oneshot"
	"github.com/luispabon/steiner/internal/provider"
)

// sessionController safely asserts the controller to the concrete *interactive.Session
// type these oneshot actions require, reporting false instead of panicking when it
// isn't (e.g. a test harness or an alternate Controller implementation).
func sessionController(controller interactive.Controller) (*interactive.Session, bool) {
	sess, ok := controller.(*interactive.Session)
	return sess, ok
}

func (m *Model) executeInterruptAction() *Model {
	m.cancelWorkflowHandoffSettlement()
	if m.controller != nil {
		if err := m.controller.Handle(context.Background(), interactive.InterruptActiveRun{}); err != nil {
			m.appendError(err)
		}
	}
	m.interruptPending = true
	m.content.AppendInterrupted()
	m.content.hadChunks = false
	m.approval = approvalState{}
	m.activity = m.activity.clear()
	m.status.mode = ""
	m.input.Reset()
	m.input.Focus()
	m.syncInputChrome()
	m.syncSidebar()
	m.relayoutInput()
	m.syncViewport()
	return m
}

func (m *Model) executeClearAction() (tea.Model, tea.Cmd) {
	next, cleared, err := m.clearConversationStateWithError()
	if cleared && err == nil && m.clearConversationHooks != nil {
		m.clearConversationHooks()
	}
	return next, nil
}

func (m *Model) executeCompactAction(action inputAction) (tea.Model, tea.Cmd) {
	if m.compactBusy() {
		m.refuseWhileBusy("compact")
		return m, nil
	}
	if m.controller != nil {
		if err := m.controller.Handle(context.Background(), interactive.TriggerManualCompaction{Steering: action.compactionSteering}); err != nil {
			m.appendError(err)
		}
	}
	m.input.Reset()
	m.relayoutInput()
	m.syncViewport()
	return m, nil
}

// executeReportAction sends a report request to the controller and resets the
// input. Controller errors are appended to the conversation.
func (m *Model) executeReportAction(action interactive.Action) (tea.Model, tea.Cmd) {
	if m.controller != nil {
		if err := m.controller.Handle(context.Background(), action); err != nil {
			m.appendError(err)
		}
	}
	m.input.Reset()
	m.relayoutInput()
	m.syncViewport()
	return m, nil
}

func (m *Model) executeInspectConfigAction() (tea.Model, tea.Cmd) {
	return m.executeReportAction(interactive.RequestConfigReport{})
}

func (m *Model) executeRecallAction() (tea.Model, tea.Cmd) {
	return m.executeReportAction(interactive.RequestHistoryRecall{})
}

func (m *Model) executeListSkillsAction() (tea.Model, tea.Cmd) {
	names := append([]string(nil), m.skillNames...)
	slices.Sort(names)
	if len(names) == 0 {
		m.content.AppendLine("status: no skills configured")
	} else {
		m.content.AppendLine("status: skills " + strings.Join(names, ", "))
	}
	m.input.Reset()
	m.relayoutInput()
	m.syncViewport()
	return m, nil
}

func (m *Model) executeToggleSkillAction(skill string, enable bool) (tea.Model, tea.Cmd) {
	m = m.updateSkillState(skill, enable)
	m.input.Reset()
	m.syncSidebar()
	m.relayoutInput()
	m.syncViewport()
	return m, nil
}

func (m *Model) executeOpenModelPickerAction() (tea.Model, tea.Cmd) {
	m.modelPicker = m.modelPicker.OpenEntries(m.modelPickerEntries(), m.primaryModel)
	m.modelPicker.width = m.width
	m.modelPicker.height = m.height
	m.input.SetValue("/model ")
	m.input.CursorEnd()
	return m, nil
}

func (m *Model) executeListFilesAction(path string) (tea.Model, tea.Cmd) {
	root := path
	if root == "" {
		root = m.sidebar.workingDir
	}
	m.fileList = m.fileList.Open(root)
	m.fileList.OverlayShell = m.fileList.WithDimensions(m.width, m.height)
	m.input.Reset()
	return m, nil
}

func (m *Model) executeShowMCPAction() (tea.Model, tea.Cmd) {
	m.mcpOverlay = m.mcpOverlay.Open(m.mcpServers, m.mcpEnabled)
	m.mcpOverlay.OverlayShell = m.mcpOverlay.WithDimensions(m.width, m.height)
	m.input.Reset()
	return m, nil
}

func (m *Model) executeShowErrorsAction() (tea.Model, tea.Cmd) {
	m.openDevLogOverlay()
	m.input.Reset()
	return m, nil
}

func (m *Model) executeShowUsageAction() (tea.Model, tea.Cmd) {
	m.input.Reset()
	if m.usageOverlay.quota == nil {
		m.content.AppendLine("status: subscription usage is not configured")
		return m, nil
	}
	return m, m.openUsageOverlay()
}

func (m *Model) executeShowLSPAction() (tea.Model, tea.Cmd) {
	m.lspOverlay = m.lspOverlay.Open(m.lspServers, m.lspEnabled)
	m.lspOverlay.OverlayShell = m.lspOverlay.WithDimensions(m.width, m.height)
	m.input.Reset()
	return m, nil
}

func (m *Model) executeToggleThinkingAction() (tea.Model, tea.Cmd) {
	m.input.Reset()
	return m, func() tea.Msg { return toggleThinkingMsg{} }
}

func (m *Model) executeOpenAccentPickerAction() (tea.Model, tea.Cmd) {
	m.accentPicker = m.accentPicker.Open(m.accentPreset)
	m.accentPicker.width = m.width
	m.accentPicker.height = m.height
	m.input.SetValue("/accent ")
	m.input.CursorEnd()
	return m, nil
}

func (m *Model) executeSetAccentAction(preset string) (tea.Model, tea.Cmd) {
	m.input.Reset()
	return m, func() tea.Msg { return setAccentMsg{preset: preset} }
}

// executeModelAction switches the active model, optionally applying a
// session-time reasoning override. reasoning is nil when the switch carries
// no reasoning selection, leaving any previously stored override for
// modelName untouched.
func (m *Model) executeModelAction(modelName string, reasoning *provider.ReasoningOverride) (tea.Model, tea.Cmd) {
	m.requestModelSwitch(modelName, reasoning)
	m.relayoutInput()
	m.syncViewport()
	return m, nil
}

func (m *Model) executeOpenProfilePickerAction() (tea.Model, tea.Cmd) {
	m.profilePicker = m.profilePicker.OpenWithPreviews(m.profileNames, m.sidebar.profile, m.profilePreviews)
	m.profilePicker.width = m.contentWidth()
	m.profilePicker.height = m.height
	m.input.SetValue("/profile ")
	m.input.CursorEnd()
	return m, nil
}

func (m *Model) executeSwitchProfileAction(name string) (tea.Model, tea.Cmd) {
	name = strings.TrimSpace(name)
	if m.controller != nil {
		if err := m.controller.Handle(context.Background(), interactive.SwitchProfile{Name: name}); err != nil {
			m.appendError(err)
		} else {
			if m.switchAppliesAfterTurn() {
				m.pendingVisionChangeDuringTurn = true
			} else if reader, ok := m.controller.(currentModelAliasProvider); ok {
				m.ordinaryModelAlias = reader.CurrentModelAlias()
			}
			m.content.AppendLine(fmt.Sprintf("status: profile switched to %s", name))
			m.sidebar.profile = name
			// A profile switch changes the provider or model, so the previous
			// cache estimate no longer applies.
			m.clearPromptCacheEstimate(time.Now())
		}
	}
	m.relayoutInput()
	m.syncViewport()
	return m, nil
}

// openSessionPicker lists resumable sessions and opens the session picker.
// Reports whether it opened, appending a status line and leaving the picker
// closed if the store isn't configured or listing fails.
func (m *Model) openSessionPicker() bool {
	if m.sessionStore == nil {
		m.content.AppendLine("status: no session store configured")
		return false
	}
	entries, err := m.sessionStore.List()
	if err != nil {
		m.content.AppendLine(fmt.Sprintf("status: failed to list sessions: %v", err))
		return false
	}
	m.sessionPicker = m.sessionPicker.Open(entries)
	return true
}

func (m *Model) executeRequestSessionPickerAction() (tea.Model, tea.Cmd) {
	if m.sessionBusy() {
		m.refuseWhileBusy("switch sessions")
		return m, nil
	}
	if !m.openSessionPicker() {
		m.input.Reset()
		m.relayoutInput()
		m.syncViewport()
		return m, nil
	}
	m.input.Reset()
	m.syncInputChrome()
	return m, nil
}

// openOneshotResumePicker lists resumable oneshot runs and opens the picker.
// Reports whether it opened, appending a status line and leaving the picker
// closed if the controller isn't wired, listing fails, or there are no runs.
func (m *Model) openOneshotResumePicker() bool {
	if !m.subAgentsEnabled {
		m.content.AppendLine("status: oneshot unavailable: sub-agents are disabled in config")
		return false
	}

	if m.controller == nil {
		m.content.AppendLine("status: controller not available")
		return false
	}

	sess, ok := sessionController(m.controller)
	if !ok {
		m.content.AppendLine("status: oneshot unavailable: controller does not support this action")
		return false
	}
	projectRoot := sess.ProjectRoot()

	runs, err := oneshot.ListRuns(projectRoot)
	if err != nil {
		m.content.AppendLine(fmt.Sprintf("status: failed to list oneshot runs: %v", err))
		return false
	}

	if len(runs) == 0 {
		m.content.AppendLine("status: no resumable oneshot runs found")
		return false
	}

	m.oneshotResumePicker = m.oneshotResumePicker.Open(runs)
	return true
}

func (m *Model) executeOneshotResumePickerAction() (tea.Model, tea.Cmd) {
	if !m.openOneshotResumePicker() {
		m.input.Reset()
		m.relayoutInput()
		m.syncViewport()
		return m, nil
	}
	m.input.Reset()
	m.syncInputChrome()
	return m, nil
}

func (m *Model) executeForkSessionAction() (tea.Model, tea.Cmd) {
	if m.sessionBusy() {
		m.refuseWhileBusy("fork")
		return m, nil
	}
	// Check if there are any segments/messages in the conversation
	if len(m.content.segments) == 0 {
		m.content.AppendLine("status: no conversation to fork")
		m.input.Reset()
		m.relayoutInput()
		m.syncViewport()
		return m, nil
	}

	m.input.Reset()
	// Delete pending images now, while the store is still bound to the session
	// being left; the load rebinds it asynchronously.
	m.removePendingImages()
	m.relayoutInput()
	m.syncViewport()
	if m.sessionResetCleanup != nil {
		m.sessionResetCleanup()
	}
	m.resetSessionClock()
	m.syncSidebar()
	if m.controller != nil {
		ctrl := m.controller
		return m, func() tea.Msg {
			if err := ctrl.Handle(context.Background(), interactive.ForkSession{}); err != nil {
				return controllerHandleFailedMsg{err: err}
			}
			return nil
		}
	}
	return m, nil
}

// refusePendingVisionChange reports and refuses an image-bearing submission
// while a model or vision route change only applies to the next run. It always
// explains the refusal, unlike blockImageSubmission, because the current model
// may still accept the image but the next run will not.
func (m *Model) refusePendingVisionChange(images []agent.ImageBlock) bool {
	if !m.pendingVisionChangeDuringTurn || len(images) == 0 {
		return false
	}
	m.content.AppendLine("  Image not sent: a model change applies to the next run; wait for this turn to finish. Attachments remain in the draft.")
	m.syncViewport()
	return true
}

func (m *Model) executeSubmitAction(submitText string, displayText string) (tea.Model, tea.Cmd) {
	images := imageBlocksForText(submitText, m.imageMarkers)
	if m.refusePendingVisionChange(images) {
		return m, nil
	}
	if m.blockImageSubmission(images, false) {
		return m, nil
	}
	sessionCmd, previousTurnActive, newSession := m.beginPromptTurn()
	if m.controller != nil {
		if err := m.controller.Handle(context.Background(), interactive.SubmitPrompt{
			Text:                    submitText,
			Images:                  images,
			RetiredImageRecoveryIDs: imageRecoveryIDsForText(submitText, m.imageMarkers),
		}); err != nil {
			m.abortPromptTurn(previousTurnActive, newSession)
			m.appendError(err)
			m.input.Reset()
			m.syncInputChrome()
			return m, nil
		}
	}
	m.presentSubmittedPrompt(displayText, images)
	return m, sessionCmd
}

// beginPromptTurn starts the session clock and root turn for a prompt that is
// about to be submitted.
func (m *Model) beginPromptTurn() (sessionCmd tea.Cmd, previousTurnActive, newSession bool) {
	m.stopErrorShown = false
	newSession = m.sessionStartedAt == nil
	if newSession {
		m.startSessionClock(time.Now())
		m.syncSidebar()
		sessionCmd = sessionTickCmd(m.sessionTickGen)
	}
	// The submit itself starts a root turn, so the runtime begins at the prompt
	// instead of waiting for the driver's generating state.
	previousTurnActive = m.rootTurnActive
	m.rootTurnActive = true
	m.evaluateSessionWork()
	return sessionCmd, previousTurnActive, newSession
}

// abortPromptTurn rolls the clock and turn back after a refused submit.
func (m *Model) abortPromptTurn(previousTurnActive, newSession bool) {
	m.rootTurnActive = previousTurnActive
	m.evaluateSessionWork()
	if newSession {
		m.resetSessionClock()
		m.syncSidebar()
	}
}

// presentSubmittedPrompt shows a submitted prompt and clears the draft.
func (m *Model) presentSubmittedPrompt(displayText string, images []agent.ImageBlock) {
	m.imageMarkers = nil
	m.clearStrandedResults()
	m.content.AppendUser(displayText)
	m.pruneRosterOnPrompt()
	if len(images) > 0 {
		m.content.AppendImagesAttached(images, m.sidebar.workingDir, m.sidebar.homeDir)
	}
	m.input.Reset()
	m.relayoutInput()
	m.syncViewport()
}

// skillInvoker is the optional controller capability that enables a skill
// exclusively, switches execution mode, and submits the invocation through
// the session. *interactive.Session implements it.
type skillInvoker interface {
	InvokeSkill(ctx context.Context, in interactive.SkillInvocation) error
}

func (m *Model) executeInvokeSkillAction(skillName, args string) (tea.Model, tea.Cmd) {
	inv := interactive.SkillInvocation{Name: skillName, Args: args}
	displayText := inv.Text()
	images := imageBlocksForText(displayText, m.imageMarkers)
	if m.refusePendingVisionChange(images) {
		return m, nil
	}
	if m.blockImageSubmission(images, false) {
		return m, nil
	}
	if invoker, ok := m.controller.(skillInvoker); ok {
		inv.Images = images
		inv.RetiredImageRecoveryIDs = imageRecoveryIDsForText(displayText, m.imageMarkers)
		m = m.selectSkillExclusive(skillName)
		m.syncSidebar()
		sessionCmd, previousTurnActive, newSession := m.beginPromptTurn()
		if err := invoker.InvokeSkill(context.Background(), inv); err != nil {
			var queued *interactive.SkillInvocationQueuedError
			if !errors.As(err, &queued) {
				// A refused invocation rolls back the begun turn and keeps the
				// exact draft and images so it is not shown as an accepted line.
				m.abortPromptTurn(previousTurnActive, newSession)
				m.appendError(err)
				m.syncViewport()
				return m, nil
			}
			// The prompt was accepted with preparatory warnings: report them and
			// still present the submitted invocation.
			m.appendError(err)
		}
		m.presentSubmittedPrompt(displayText, images)
		return m, sessionCmd
	}

	m = m.updateSkillState(skillName, true)
	if m.controller != nil {
		if mode, switchMode := interactive.SkillExecutionMode(skillName); switchMode {
			if err := m.controller.Handle(context.Background(), interactive.SwitchMode{Mode: mode}); err != nil {
				m.appendError(err)
			}
		}
	}
	m.syncSidebar()

	// Submit the literal "/skillname [args]" text so the model sees an
	// unambiguous invocation, matching each skill's "invoked by name" trigger
	// instead of relying solely on the passive "Active Skills" framing.
	return m.executeSubmitAction(displayText, displayText)
}

// selectSkillExclusive applies the exclusive skill selection and its status
// lines to the TUI state without dispatching SetSkillEnabled: the skillInvoker
// capability enables the skill through the session.
func (m *Model) selectSkillExclusive(skill string) *Model {
	if m.enabledSkills == nil {
		m.enabledSkills = make(map[string]bool, len(m.skillNames))
	}
	for _, name := range m.skillNames {
		if name == skill || !m.enabledSkills[name] {
			continue
		}
		m.enabledSkills[name] = false
		m.content.AppendLine(fmt.Sprintf("status: skill %s disabled", name))
	}
	if !m.enabledSkills[skill] {
		m.enabledSkills[skill] = true
		m.content.AppendLine(fmt.Sprintf("status: skill %s enabled", skill))
	}
	return m
}
