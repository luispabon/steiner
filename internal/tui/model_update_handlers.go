package tui

import (
	"fmt"
	"math/rand"

	tea "charm.land/bubbletea/v2"

	"github.com/luispabon/steiner/internal/tui/prefs"
	"github.com/luispabon/steiner/internal/tui/theme"
)

func (m *Model) handleSetAccentMsg(msg setAccentMsg) (tea.Model, tea.Cmd) {
	accentHex := resolveAccentPreset(msg.preset, rand.Intn)
	if accentHex == "" {
		accentHex = theme.AccentPresets["amber"]
	}
	m.accentPreset = msg.preset
	s := theme.BuildStyles(accentHex, m.resolvedPalette())
	m.styles = &s
	m.content.styles = m.styles
	m.content.setGlamourStyleSheet(accentHex, m.resolvedPalette())
	m.sidebar.styles = m.styles
	m.status.styles = m.styles
	m.activity = m.activity.withStyles(m.styles)
	m.applyInputStyles()
	m.slashOverlay.styles = m.styles
	m.fileList.styles = m.styles
	m.mcpOverlay.styles = m.styles
	m.lspOverlay.styles = m.styles
	m.devLogOverlay.styles = m.styles
	m.usageOverlay.styles = m.styles
	m.filePicker.styles = m.styles
	m.sessionPicker.styles = m.styles
	m.subAgentPicker.styles = m.styles
	m.modelPicker.styles = m.styles
	m.reasoningPicker.styles = m.styles
	m.planPicker.styles = m.styles
	m.accentPicker.styles = m.styles
	m.profilePicker.styles = m.styles
	m.orchestrationPicker.styles = m.styles
	m.oneshotResumePicker.styles = m.styles
	if err := prefs.SetAccent(m.accentPreset); err != nil {
		m.content.AppendNotice(noticeWarn, fmt.Sprintf("prefs save failed: %v", err), "")
	}
	for i := range m.content.segments {
		m.content.segments[i].renderDirty = true
	}
	m.content.gen++
	m.syncViewport()
	return m, nil
}

func (m *Model) handleTickMsg(_ tickMsg) (tea.Model, tea.Cmd) {
	m.content.tickCount++
	m.sidebar.tickCount = m.content.tickCount
	if m.usageOverlay.IsOpen() && m.usageOverlay.refreshing() {
		m.usageOverlay.spinnerFrame++
	}
	m.syncRoster()
	m.refreshSubAgentPicker()
	if m.pollLSPStatesFunc != nil {
		m.lspServers = m.pollLSPStatesFunc()
		m.syncSidebar()
	}
	m.activity = m.activity.advance()
	m.status.promptUsed = m.sidebar.promptUsed
	m.status.contextBudget = m.sidebar.contextBudget
	m.syncInputChrome()
	if m.git != nil {
		if err := m.git.takeError(); err != nil {
			m.appendError(err)
			m.syncViewport()
		}
	}
	// Clear any render error captured during the last cycle.
	if m.content.lastRenderErr != nil {
		m.content.lastRenderErr = nil
	}
	m.advanceTickSpinners()
	if m.tickNeedsViewportRefresh() {
		m.syncViewport()
		m.contentDirty = false
	}
	if m.needsTicking() {
		m.ticking = true
		return m, tickCmd()
	}
	m.ticking = false
	return m, nil
}

// advanceTickSpinners advances the content spinners whose work is in flight.
func (m *Model) advanceTickSpinners() {
	if m.content.HasActiveDelegations() {
		m.content.AdvanceDelegationSpinners()
	}
	if m.content.HasActiveToolCalls() {
		m.content.AdvanceToolCallSpinners()
	}
	if m.content.HasActiveCompactions() {
		m.content.AdvanceCompactionSpinners()
	}
}

// tickNeedsViewportRefresh reports whether a tick changed visible state that
// the viewport has not redrawn yet.
func (m *Model) tickNeedsViewportRefresh() bool {
	return m.contentDirty ||
		m.content.streaming ||
		m.compaction.Active() ||
		m.content.HasActiveDelegations() ||
		m.content.HasActiveToolCalls() ||
		m.content.HasActiveCompactions() ||
		m.sidebar.mcpConnecting ||
		m.sidebar.lspStarting
}

func (m *Model) handleWindowSizeMsg(msg tea.WindowSizeMsg) (tea.Model, tea.Cmd) {
	m.width = msg.Width
	m.height = msg.Height
	m.fileList.OverlayShell = m.fileList.WithDimensions(msg.Width, msg.Height)
	m.mcpOverlay.OverlayShell = m.mcpOverlay.WithDimensions(msg.Width, msg.Height)
	m.lspOverlay.OverlayShell = m.lspOverlay.WithDimensions(msg.Width, msg.Height)
	m.devLogOverlay.OverlayShell = m.devLogOverlay.WithDimensions(msg.Width, msg.Height)
	m.usageOverlay.OverlayShell = m.usageOverlay.WithDimensions(msg.Width, msg.Height)

	if m.contextOverlay.IsOpen() {
		// An overflowing report that was showing its end stays at the end after the resize.
		wasAtEnd := m.contextOverlay.atEnd()
		m.contextOverlay.OverlayShell = m.contextOverlay.WithDimensions(msg.Width, msg.Height)
		if m.contextOverlay.preferredWidthFor != nil {
			m.contextOverlay.OverlayShell = m.contextOverlay.WithPreferredWidth(m.contextOverlay.preferredWidthFor(msg.Width))
		}
		m.contextOverlay = m.contextOverlay.reflow()
		if m.contextOverlay.reportMode() {
			// A shorter terminal removes sidebar rows; keep the selected agent
			// in view and clamp the window to the new capacity.
			m.contextOverlay = m.contextOverlay.ensureAgentVisible().scrollAgents(0)
		}
		if wasAtEnd {
			m.contextOverlay = m.contextOverlay.scrollToEnd()
		}
	}
	for _, s := range m.confirmModals() {
		s.OverlayShell = s.WithDimensions(msg.Width, msg.Height)
	}
	m.workflowHandoff.OverlayShell = m.workflowHandoff.WithDimensions(msg.Width, msg.Height)

	// Use content area width for bottom-anchored overlays so they don't
	// overflow into the sidebar area.
	contentW := msg.Width
	if m.sidebar.Visible(msg.Width) {
		contentW = msg.Width - sidebarWidth - 1
	}
	m.filePicker.OverlayShell = m.filePicker.WithDimensions(contentW, msg.Height)
	m.slashOverlay.OverlayShell = m.slashOverlay.WithDimensions(contentW, msg.Height)
	m.orchestrationPicker.OverlayShell = m.orchestrationPicker.WithDimensions(contentW, msg.Height)
	m.sessionPicker = m.sessionPicker.withDimensions(contentW, msg.Height)
	m.subAgentPicker = m.subAgentPicker.withDimensions(contentW, msg.Height)
	m.oneshotResumePicker = m.oneshotResumePicker.withDimensions(contentW, msg.Height)
	return m, m.layoutContent(true)
}
