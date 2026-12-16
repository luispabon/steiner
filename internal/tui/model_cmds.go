package tui

import tea "charm.land/bubbletea/v2"

func waitForModelEntries(ch <-chan []ModelEntry) tea.Cmd {
	return func() tea.Msg {
		entries, ok := <-ch
		return modelEntriesUpdatedMsg{entries: entries, ok: ok}
	}
}

func waitForExternalMsg(ch <-chan tea.Msg) tea.Cmd {
	return func() tea.Msg {
		if ch == nil {
			return bridgeClosedMsg{}
		}
		msg, ok := <-ch
		if !ok {
			return bridgeClosedMsg{}
		}
		return msg
	}
}

func (m *Model) syncInputChrome() {
	m.input.Prompt = ""
	switch {
	case m.oneshotRunning:
		m.input.Placeholder = "steering — esc to interrupt (or /exit, /thinking, /accent)"
	case m.approval.active:
		m.input.Placeholder = "approval pending above — use arrows, tab, enter, or esc"
	case m.activity.busy() && !m.ordinaryConversationWaiting():
		pending := 0
		if m.steers != nil {
			pending = m.steers.Len()
		}
		if pending > 0 {
			m.input.Placeholder = queuedSteerPlaceholder(pending)
		} else {
			m.input.Placeholder = "working… esc to interrupt, or type to steer"
		}
	default:
		m.input.Placeholder = "ask steiner — / for commands, @ for files"
	}
	m.status.approvalActive = m.approval.active
	m.status.streaming = m.activity.busy() && !m.ordinaryConversationWaiting() && !m.approval.active
}

// needsTicking reports whether the ticker needs to keep firing.
func (m *Model) needsTicking() bool {
	return m.activity.spinning ||
		m.content.streaming ||
		m.compaction.Active() ||
		m.content.HasActiveDelegations() ||
		m.content.HasActiveToolCalls() ||
		m.content.HasActiveCompactions() ||
		m.sidebar.mcpConnecting ||
		m.sidebar.lspStarting ||
		(m.usageOverlay.IsOpen() && m.usageOverlay.refreshing()) ||
		m.roster.hasRunning() ||
		m.contentDirty
}

// ensureTicking restarts the ticker if it is not already running.
// Returns a tickCmd if the ticker was restarted, nil otherwise.
func (m *Model) ensureTicking() tea.Cmd {
	if m.ticking {
		return nil
	}
	m.ticking = true
	return tickCmd()
}

// ensureComposerBlinking restarts the composer blink ticker if the composer
// has focus and the ticker is not already running.
// Returns a composerBlinkCmd if the ticker was restarted, nil otherwise.
func (m *Model) ensureComposerBlinking() tea.Cmd {
	if m.composerBlinking || !m.input.Focused() {
		return nil
	}
	m.composerBlinking = true
	m.composerBlinkOn = true
	return composerBlinkCmd()
}
