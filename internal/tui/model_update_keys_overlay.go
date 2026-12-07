package tui

import (
	"context"
	"strings"

	tea "charm.land/bubbletea/v2"

	"github.com/luispabon/steiner/internal/interactive"
	"github.com/luispabon/steiner/internal/provider"
)

func (m *Model) handleContextOverlayKey(msg tea.KeyPressMsg) tea.Model {
	switch msg.Code {
	case tea.KeyEsc:
		m.contextOverlay = m.contextOverlay.closeContextOverlay()
	case tea.KeyTab:
		delta := 1
		if msg.Mod&tea.ModShift != 0 {
			delta = -1
		}
		return m.cycleContextAgent(delta)
	case tea.KeyUp:
		m.contextOverlay = m.contextOverlay.scrollUp(1)
	case tea.KeyDown:
		m.contextOverlay = m.contextOverlay.scrollDown(1)
	case tea.KeyPgUp:
		m.contextOverlay = m.contextOverlay.scrollUp(m.contextOverlay.visibleHeight())
	case tea.KeyPgDown:
		m.contextOverlay = m.contextOverlay.scrollDown(m.contextOverlay.visibleHeight())
	}
	return m
}

func (m *Model) handleSessionPickerKey(msg tea.KeyPressMsg) tea.Cmd {
	switch msg.Code {
	case tea.KeyEsc:
		m.sessionPicker = m.sessionPicker.Close()
	case tea.KeyEnter:
		if cmd, ok := m.dispatchSelectedSessionAction(func(sid string) interactive.Action {
			return interactive.LoadSession{SessionID: sid}
		}); ok {
			return cmd
		}
	}
	// Handle printable characters (tea.KeyRunes equivalent)
	if msg.Text != "" {
		if msg.String() == "f" {
			if cmd, ok := m.dispatchSelectedSessionAction(func(sid string) interactive.Action {
				return interactive.ForkSavedSession{SessionID: sid}
			}); ok {
				return cmd
			}
		} else {
			var cmd tea.Cmd
			m.sessionPicker, cmd = m.sessionPicker.Update(msg)
			return cmd
		}
	} else {
		var cmd tea.Cmd
		m.sessionPicker, cmd = m.sessionPicker.Update(msg)
		return cmd
	}
	return nil
}

// dispatchSelectedSessionAction closes the session picker, runs the reset
// cleanup, and dispatches the action produced by makeAction for the
// currently selected candidate. selected is false when there is no
// candidate selection, in which case the caller should fall through
// without modifying m.
func (m *Model) dispatchSelectedSessionAction(makeAction func(sessionID string) interactive.Action) (tea.Cmd, bool) {
	// Every early return must leave the model untouched: the receiver is a
	// pointer, so a mutation before a false return would persist in the caller
	// even though the caller treats false as "nothing happened".
	if m.sessionPicker.selection < 0 || len(m.sessionPicker.candidates) == 0 || m.controller == nil {
		return nil, false
	}
	if m.sessionBusy() {
		m.sessionPicker = m.sessionPicker.Close()
		m.refuseWhileBusy("switch sessions")
		return nil, true
	}
	selected := m.sessionPicker.candidates[m.sessionPicker.selection]
	m.sessionPicker = m.sessionPicker.Close()
	m.input.Reset()
	// Delete pending images now, while the store is still bound to the session
	// being left; the load rebinds it asynchronously.
	m.removePendingImages()
	m.relayoutInput()
	if m.sessionResetCleanup != nil {
		m.sessionResetCleanup()
	}
	m.resetSessionClock()
	m.syncSidebar()
	m.syncViewport()
	ctrl := m.controller
	action := makeAction(selected.ID)
	return func() tea.Msg {
		if err := ctrl.Handle(context.Background(), action); err != nil {
			return controllerHandleFailedMsg{err: err}
		}
		alias := ""
		if reader, ok := ctrl.(currentModelAliasProvider); ok {
			alias = reader.CurrentModelAlias()
		}
		return sessionLoadedMsg{alias: alias}
	}, true
}

// currentModelAliasProvider is the narrow controller capability needed to sync
// the TUI to the model a loaded session restored.
type currentModelAliasProvider interface {
	CurrentModelAlias() string
}

func (m *Model) handleOneshotResumePickerKey(msg tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	switch msg.Code {
	case tea.KeyEsc:
		m.oneshotResumePicker = m.oneshotResumePicker.Close()
	case tea.KeyEnter:
		if runID := m.oneshotResumePicker.SelectedRunID(); runID != "" {
			m.oneshotResumePicker = m.oneshotResumePicker.Close()
			return m.executeResumeOneshotAction(runID)
		}
	default:
		var cmd tea.Cmd
		m.oneshotResumePicker, cmd = m.oneshotResumePicker.Update(msg)
		return m, cmd
	}
	return m, nil
}

func (m *Model) handlePlanPickerKey(msg tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	switch msg.Code {
	case tea.KeyEsc:
		m.planPicker = m.planPicker.Close()
	case tea.KeyEnter:
		if name := m.planPicker.SelectedName(); name != "" {
			m.planPicker = m.planPicker.Close()
			m.input.SetValue(m.input.Value() + name)
			m.input.CursorEnd()
		}
	default:
		var cmd tea.Cmd
		m.planPicker, cmd = m.planPicker.Update(msg)
		return m, cmd
	}
	return m, nil
}

func (m *Model) handleAccentPickerKey(msg tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	switch msg.Code {
	case tea.KeyEsc:
		m.accentPicker = m.accentPicker.Close()
		m.input.Reset()
	case tea.KeyEnter:
		if name := m.accentPicker.SelectedName(); name != "" {
			m.accentPicker = m.accentPicker.Close()
			m.input.Reset()
			return m.executeSetAccentAction(name)
		}
	default:
		var cmd tea.Cmd
		m.accentPicker, cmd = m.accentPicker.Update(msg)
		return m, cmd
	}
	return m, nil
}

func (m *Model) handleProfilePickerKey(msg tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	contentWidth := m.contentWidth()
	anchorOffset := m.overlayAnchorOffset(contentWidth)
	layout := m.profilePicker.layout(contentWidth, m.height, anchorOffset)
	if !layout.valid {
		// The picker is not drawn. Esc can still dismiss it, but keys must not
		// filter or activate entries the user cannot see.
		if msg.Code == tea.KeyEsc {
			m.profilePicker = m.profilePicker.Close()
			m.settleComposerAfterPicker()
		}
		return m, nil
	}
	if msg.Mod&tea.ModShift != 0 {
		switch msg.Code {
		case tea.KeyUp:
			m.profilePicker = m.profilePicker.scrollDetail(-1, contentWidth, m.height, anchorOffset)
			return m, nil
		case tea.KeyDown:
			m.profilePicker = m.profilePicker.scrollDetail(1, contentWidth, m.height, anchorOffset)
			return m, nil
		}
	}
	switch msg.Code {
	case tea.KeyEsc:
		m.profilePicker = m.profilePicker.Close()
		m.settleComposerAfterPicker()
	case tea.KeyEnter:
		if name, ok := m.profilePicker.SelectedName(); ok {
			m.profilePicker = m.profilePicker.Close()
			m.settleComposerAfterPicker()
			return m.executeSwitchProfileAction(name)
		}
	default:
		var cmd tea.Cmd
		m.profilePicker, cmd = m.profilePicker.UpdateWithPageSize(msg, max(1, layout.listRows))
		return m, cmd
	}
	return m, nil
}

func (m *Model) handleOrchestrationPickerKey(msg tea.KeyPressMsg) tea.Cmd {
	switch msg.Code {
	case tea.KeyUp:
		m.orchestrationPicker = m.orchestrationPicker.moveSelection(-1)
	case tea.KeyDown:
		m.orchestrationPicker = m.orchestrationPicker.moveSelection(1)
	case tea.KeyEsc:
		m.orchestrationPicker = m.orchestrationPicker.Close()
		m.input.Reset()
	case tea.KeyEnter:
		level := m.orchestrationPicker.Selected()
		m.orchestrationPicker = m.orchestrationPicker.Close()
		m.input.Reset()
		return m.requestOrchestrationLevel(level)
	}
	return nil
}

func (m *Model) handleOrchestrationConfirmModalKey(msg tea.KeyPressMsg) tea.Cmd {
	var result confirmModalResult
	m.orchestrationConfirm, result = m.orchestrationConfirm.handleKey(msg)
	switch result {
	case confirmModalResultChosen:
		m.orchestrationConfirm = m.orchestrationConfirm.close()
		if m.orchestrationConfirm.selectedAction() == confirmModalRight {
			level := m.pendingOrchestrationLevel
			m.pendingOrchestrationLevel = ""
			return m.applyOrchestrationLevel(level)
		}
		m.pendingOrchestrationLevel = ""
	case confirmModalResultDismissed:
		m.pendingOrchestrationLevel = ""
	}
	return nil
}

// openOrchestrationPickerFromSlashCommand opens the orchestration picker from
// the completion path (typing "/orchestration " out in full or selecting it
// from the slash overlay), which has already populated the composer text.
func (m *Model) openOrchestrationPickerFromSlashCommand() *Model {
	m.openOrchestrationPicker()
	return m
}

//nolint:unparam // tea.Model result is unused: handlers mutate the receiver in place and the overlay dispatcher keeps its own *Model.
func (m *Model) handleModelPickerKey(msg tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	switch msg.Code {
	case tea.KeyEsc:
		m.modelPicker = m.modelPicker.Close()
		if !m.modelPicker.IsWorkflowHandoff() {
			m.settleComposerAfterPicker()
		}
	case tea.KeyEnter:
		if entry, ok := m.modelPicker.SelectedEntry(); ok {
			isWorkflowHandoff := m.modelPicker.IsWorkflowHandoff()
			m.modelPicker = m.modelPicker.Close()
			if isWorkflowHandoff {
				m.workflowHandoff.modelAlias = entry.Ref
				return m, nil
			}
			name := entry.Ref
			caps := m.reasoningCapabilitiesForEntry(entry)
			if len(caps.SupportedEfforts) == 0 {
				m = m.resolveReasoningForAliasIfPending(name)
				caps = m.reasoningCapabilitiesForEntry(entry)
			}
			if len(caps.SupportedEfforts) == 0 {
				m.settleComposerAfterPicker()
				return m.executeModelAction(name, nil)
			}
			m.reasoningPicker = m.reasoningPicker.Open(name, caps, m.currentReasoningOverrideFor(name), m.modelReasoningEfforts[name])
			m.reasoningPicker.width = m.width
			m.reasoningPicker.height = m.height
			return m, nil
		}
	default:
		var cmd tea.Cmd
		m.modelPicker, cmd = m.modelPicker.Update(msg)
		return m, cmd
	}
	return m, nil
}

func (m *Model) handleReasoningPickerKey(msg tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	switch msg.Code {
	case tea.KeyEsc:
		modelName := m.reasoningPicker.modelName
		m.reasoningPicker = m.reasoningPicker.Close()
		m.modelPicker = m.modelPicker.OpenEntries(m.modelPickerEntries(), modelName)
		m.modelPicker.width = m.width
		m.modelPicker.height = m.height
	case tea.KeyEnter:
		if opt, ok := m.reasoningPicker.SelectedOption(); ok {
			modelName := m.reasoningPicker.modelName
			m.reasoningPicker = m.reasoningPicker.Close()
			m.settleComposerAfterPicker()
			override := reasoningOverrideFromOption(opt)
			return m.executeModelAction(modelName, &override)
		}
	default:
		var cmd tea.Cmd
		m.reasoningPicker, cmd = m.reasoningPicker.Update(msg)
		return m, cmd
	}
	return m, nil
}

// reasoningOverrideProvider is the narrow controller capability
// currentReasoningOverrideFor needs: reporting the session's active
// reasoning override.
type reasoningOverrideProvider interface {
	CurrentReasoningOverride() provider.ReasoningOverride
}

// currentReasoningOverrideFor returns the session's stored reasoning
// override for modelName when it is the currently active model alias. The
// session only tracks the override for the active alias without an
// arbitrary-alias getter, so other aliases report the zero value (no
// override).
func (m *Model) currentReasoningOverrideFor(modelName string) provider.ReasoningOverride {
	if m.controller == nil || modelName != m.currentModelAlias {
		return provider.ReasoningOverride{}
	}
	sess, ok := m.controller.(reasoningOverrideProvider)
	if !ok {
		return provider.ReasoningOverride{}
	}
	return sess.CurrentReasoningOverride()
}

// reasoningOverrideFromOption converts a picker selection into the override
// value sent to the controller.
func reasoningOverrideFromOption(opt reasoningEffortOption) provider.ReasoningOverride {
	if opt.IsProviderDefault {
		return provider.ReasoningOverride{Kind: provider.ReasoningOverrideProviderDefault}
	}
	return provider.ReasoningOverride{Kind: provider.ReasoningOverrideEffort, Effort: opt.Value}
}

func (m *Model) handleSlashOverlayKey(msg tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	if msg.Code == tea.KeySpace {
		msg = tea.KeyPressMsg{Text: " "}
	}
	switch msg.Code {
	case tea.KeyEsc:
		m.replaceComposerToken('/', "")
		m.slashOverlay = m.slashOverlay.Close()
	case tea.KeyEnter, tea.KeyTab:
		if selected := m.slashOverlay.SelectedItem(); selected != nil {
			m = m.completeSlashOverlayCommand(selected.command)
		}
	case tea.KeyUp, tea.KeyDown:
		var cmd tea.Cmd
		m.slashOverlay, cmd = m.slashOverlay.Update(msg)
		return m, cmd
	default:
		cmd := m.updateComposerInput(msg)
		if next, ok := m.openPickerForCompletedSlashCommand(m.input.Value()); ok {
			return next, cmd
		}
		m.syncSlashOverlayWithComposer()
		return m, cmd
	}
	return m, nil
}

func (m *Model) completeSlashOverlayCommand(command string) *Model {
	m.replaceComposerToken('/', command+" ")
	m.slashOverlay = m.slashOverlay.Close()
	m.openPickerForSlashCommand(command)
	return m
}

func (m *Model) openPickerForCompletedSlashCommand(value string) (*Model, bool) {
	if !strings.HasSuffix(value, " ") {
		return m, false
	}
	command := strings.TrimRight(value, " ")
	if !m.openPickerForSlashCommand(command) {
		return m, false
	}
	m.slashOverlay = m.slashOverlay.Close()
	return m, true
}

// openPickerForSlashCommand opens the picker associated with a just-completed
// slash command (selected from the overlay, or typed out in full followed by
// a trailing space), if the command has one. Reports whether a picker was
// opened, so callers can decide whether to close the slash overlay.
//
// The association is derived automatically rather than hardcoded per command:
// OverlayOnly commands (/implement, /review) always open the plan picker;
// everything else is checked via pickerFieldFromAction against the
// inputAction its bare Build("") produces, using the naming convention
// documented on inputAction. This means a new slash command that sets a
// "*Picker" flag on bare invocation gets this behavior automatically as long
// as its opener is registered in pickerCompletionOpeners.
func (m *Model) openPickerForSlashCommand(command string) bool {
	sc := lookupCommand(command)
	if sc == nil {
		return false
	}
	if sc.OverlayOnly {
		m.planPicker = m.planPicker.Open(command)
		m.planPicker.width = m.width
		m.planPicker.height = m.height
		return true
	}
	field, ok := pickerFieldFromAction(sc.Build(""))
	if !ok {
		return false
	}
	opener, ok := pickerCompletionOpeners[field]
	if !ok {
		return false
	}
	opener(m)
	return true
}

// pickerCompletionOpeners maps an inputAction "*Picker" field name (see
// pickerFieldFromAction) to the completion-path function that opens the
// corresponding picker without resetting the composer, which
// completeSlashOverlayCommand/openPickerForCompletedSlashCommand already
// populated with the command text. Register a new picker-opening command's
// opener here.
var pickerCompletionOpeners = map[string]func(*Model) *Model{
	"openModelPicker":            (*Model).openModelPickerFromSlashCommand,
	"openAccentPicker":           (*Model).openAccentPickerFromSlashCommand,
	"openProfilePicker":          (*Model).openProfilePickerFromSlashCommand,
	"openOrchestrationPicker":    (*Model).openOrchestrationPickerFromSlashCommand,
	"requestSessionPicker":       (*Model).openSessionPickerFromSlashCommand,
	"requestSubAgentPicker":      (*Model).openSubAgentPickerFromSlashCommand,
	"requestOneshotResumePicker": (*Model).openOneshotResumePickerFromSlashCommand,
}
