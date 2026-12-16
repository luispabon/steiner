package tui

import tea "charm.land/bubbletea/v2"

type overlayKeyHandler interface {
	matches(*Model) bool
	handle(*Model, tea.KeyPressMsg) tea.Cmd
}

type overlayKeyHandlerFunc struct {
	match func(*Model) bool
	apply func(*Model, tea.KeyPressMsg) tea.Cmd
}

func (h overlayKeyHandlerFunc) matches(m *Model) bool {
	return h.match(m)
}

func (h overlayKeyHandlerFunc) handle(m *Model, msg tea.KeyPressMsg) tea.Cmd {
	return h.apply(m, msg)
}

var overlayKeyHandlers = []overlayKeyHandler{
	overlayKeyHandlerFunc{
		match: func(m *Model) bool { return m.delegateCancelModal.IsOpen() },
		apply: func(m *Model, msg tea.KeyPressMsg) tea.Cmd {
			return m.handleDelegateCancelModalKey(msg)
		},
	},
	overlayKeyHandlerFunc{
		match: func(m *Model) bool { return m.modelPicker.IsOpen() && m.modelPicker.IsWorkflowHandoff() },
		apply: func(m *Model, msg tea.KeyPressMsg) tea.Cmd {
			_, cmd := m.handleModelPickerKey(msg)
			return cmd
		},
	},
	overlayKeyHandlerFunc{
		match: func(m *Model) bool { return m.workflowHandoff.IsOpen() },
		apply: func(m *Model, msg tea.KeyPressMsg) tea.Cmd {
			_, cmd := m.handleWorkflowHandoffModalKey(msg)
			return cmd
		},
	},
	overlayKeyHandlerFunc{
		match: func(m *Model) bool { return m.worktreeCleanupModal.IsOpen() },
		apply: func(m *Model, msg tea.KeyPressMsg) tea.Cmd {
			_, cmd := m.handleWorktreeCleanupModalKey(msg)
			return cmd
		},
	},
	overlayKeyHandlerFunc{
		match: func(m *Model) bool { return m.exitModal.IsOpen() },
		apply: func(m *Model, msg tea.KeyPressMsg) tea.Cmd {
			_, cmd := m.handleExitModalKey(msg)
			return cmd
		},
	},
	overlayKeyHandlerFunc{
		match: func(m *Model) bool { return m.orchestrationConfirm.IsOpen() },
		apply: func(m *Model, msg tea.KeyPressMsg) tea.Cmd {
			return m.handleOrchestrationConfirmModalKey(msg)
		},
	},
	overlayKeyHandlerFunc{
		match: func(m *Model) bool { return m.modelSwitchConfirm.IsOpen() },
		apply: func(m *Model, msg tea.KeyPressMsg) tea.Cmd {
			m.handleModelSwitchConfirmModalKey(msg)
			return nil
		},
	},
	overlayKeyHandlerFunc{
		match: func(m *Model) bool { return m.slashOverlay.IsOpen() },
		apply: func(m *Model, msg tea.KeyPressMsg) tea.Cmd {
			_, cmd := m.handleSlashOverlayKey(msg)
			return cmd
		},
	},
	overlayKeyHandlerFunc{
		match: func(m *Model) bool { return m.fileList.IsOpen() },
		apply: func(m *Model, msg tea.KeyPressMsg) tea.Cmd {
			var cmd tea.Cmd
			m.fileList, cmd = m.fileList.Update(msg)
			return cmd
		},
	},
	overlayKeyHandlerFunc{
		match: func(m *Model) bool { return m.mcpOverlay.IsOpen() },
		apply: func(m *Model, msg tea.KeyPressMsg) tea.Cmd {
			var cmd tea.Cmd
			m.mcpOverlay, cmd = m.mcpOverlay.Update(msg)
			return cmd
		},
	},
	overlayKeyHandlerFunc{
		match: func(m *Model) bool { return m.lspOverlay.IsOpen() },
		apply: func(m *Model, msg tea.KeyPressMsg) tea.Cmd {
			var cmd tea.Cmd
			m.lspOverlay, cmd = m.lspOverlay.Update(msg)
			return cmd
		},
	},
	overlayKeyHandlerFunc{
		match: func(m *Model) bool { return m.devLogOverlay.IsOpen() },
		apply: func(m *Model, msg tea.KeyPressMsg) tea.Cmd {
			var cmd tea.Cmd
			m.devLogOverlay, cmd = m.devLogOverlay.Update(msg, m.devLog.entries, m.devLogLineCount())
			return cmd
		},
	},
	overlayKeyHandlerFunc{
		match: func(m *Model) bool { return m.usageOverlay.IsOpen() },
		apply: func(m *Model, msg tea.KeyPressMsg) tea.Cmd {
			var cmd tea.Cmd
			m.usageOverlay, cmd = m.usageOverlay.Update(msg)
			if m.usageOverlay.IsOpen() && m.usageOverlay.refreshing() {
				if tickCmd := m.ensureTicking(); tickCmd != nil {
					return tea.Batch(cmd, tickCmd)
				}
			}
			return cmd
		},
	},
	overlayKeyHandlerFunc{
		match: func(m *Model) bool { return m.contextOverlay.IsOpen() },
		apply: func(m *Model, msg tea.KeyPressMsg) tea.Cmd {
			_ = m.handleContextOverlayKey(msg)
			return nil
		},
	},
	overlayKeyHandlerFunc{
		match: func(m *Model) bool { return m.filePicker.IsOpen() },
		apply: func(m *Model, msg tea.KeyPressMsg) tea.Cmd {
			_, cmd := m.handleFilePickerKey(msg)
			return cmd
		},
	},
	overlayKeyHandlerFunc{
		match: func(m *Model) bool { return m.sessionPicker.IsOpen() },
		apply: func(m *Model, msg tea.KeyPressMsg) tea.Cmd {
			return m.handleSessionPickerKey(msg)
		},
	},
	overlayKeyHandlerFunc{
		match: func(m *Model) bool { return m.subAgentPicker.IsOpen() },
		apply: func(m *Model, msg tea.KeyPressMsg) tea.Cmd {
			return m.handleSubAgentPickerKey(msg)
		},
	},
	overlayKeyHandlerFunc{
		match: func(m *Model) bool { return m.oneshotResumePicker.IsOpen() },
		apply: func(m *Model, msg tea.KeyPressMsg) tea.Cmd {
			_, cmd := m.handleOneshotResumePickerKey(msg)
			return cmd
		},
	},
	overlayKeyHandlerFunc{
		match: func(m *Model) bool { return m.planPicker.IsOpen() },
		apply: func(m *Model, msg tea.KeyPressMsg) tea.Cmd {
			_, cmd := m.handlePlanPickerKey(msg)
			return cmd
		},
	},
	overlayKeyHandlerFunc{
		match: func(m *Model) bool { return m.accentPicker.IsOpen() },
		apply: func(m *Model, msg tea.KeyPressMsg) tea.Cmd {
			_, cmd := m.handleAccentPickerKey(msg)
			return cmd
		},
	},
	overlayKeyHandlerFunc{
		match: func(m *Model) bool { return m.modelPicker.IsOpen() },
		apply: func(m *Model, msg tea.KeyPressMsg) tea.Cmd {
			_, cmd := m.handleModelPickerKey(msg)
			return cmd
		},
	},
	overlayKeyHandlerFunc{
		match: func(m *Model) bool { return m.reasoningPicker.IsOpen() },
		apply: func(m *Model, msg tea.KeyPressMsg) tea.Cmd {
			_, cmd := m.handleReasoningPickerKey(msg)
			return cmd
		},
	},
	overlayKeyHandlerFunc{
		match: func(m *Model) bool { return m.profilePicker.IsOpen() },
		apply: func(m *Model, msg tea.KeyPressMsg) tea.Cmd {
			_, cmd := m.handleProfilePickerKey(msg)
			return cmd
		},
	},
	overlayKeyHandlerFunc{
		match: func(m *Model) bool { return m.orchestrationPicker.IsOpen() },
		apply: func(m *Model, msg tea.KeyPressMsg) tea.Cmd {
			return m.handleOrchestrationPickerKey(msg)
		},
	},
}
