package tui

import (
	"slices"
	"strings"

	"charm.land/bubbles/v2/key"
	tea "charm.land/bubbletea/v2"
)

func (m *Model) handleComposerKeyMsg(msg tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	// Any key that isn't Up/Down history navigation (those route through
	// handleNavigationKeyMsg, never here) ends a history browse: the recalled
	// entry becomes the user's own draft, and Up/Down resume plain row-based
	// cursor movement on it.
	m.fileHistoryIdx = -1

	if msg.Code == tea.KeyEnter && (!m.approval.active && !key.Matches(msg, m.input.KeyMap.InsertNewline)) {
		return m.handleEnter()
	}

	if len(m.imageMarkers) > 0 {
		if result, handled := m.tryDeleteMarker(msg); handled {
			return result, nil
		}
	}

	if msg.Text != "" {
		for _, r := range msg.Text {
			if r == '/' && strings.TrimSpace(m.input.Value()) == "" {
				items := m.buildSlashOverlayItems()
				m.slashOverlay = m.slashOverlay.Open(items)
				m.slashOverlay.width = m.width
				m.slashOverlay.height = m.height
				var cmd tea.Cmd
				m.input, cmd = m.input.Update(msg)
				m.syncSlashOverlayWithComposer()
				return m, cmd
			}
			if r != '@' {
				continue
			}
			root := m.sidebar.workingDir
			if root == "" {
				root = "."
			}
			waitCmd := m.openFilePicker(root)
			var cmd tea.Cmd
			m.input, cmd = m.input.Update(msg)
			return m, tea.Batch(cmd, waitCmd, m.syncFilePickerWithComposer())
		}
	}

	cmd := m.updateComposerInput(msg)

	if len(m.imageMarkers) > 0 {
		m = m.applyMarkerPostEdit(msg)
	}

	var reopenCmd tea.Cmd
	m, reopenCmd = m.maybeReopenPickers()
	m.relayoutInput()
	return m, tea.Batch(cmd, reopenCmd)
}

func (m *Model) tryDeleteMarker(msg tea.KeyPressMsg) (*Model, bool) {
	value := m.input.Value()
	runeOff := cursorRuneOffset(value, m.input.Line(), m.cursorCol())

	if msg.Code == tea.KeyBackspace {
		if idx, _, atEnd, _ := markerAtCursor(value, runeOff, m.imageMarkers); atEnd && idx >= 0 {
			removedLen := len([]rune(m.imageMarkers[idx].label))
			value = removeMarkerFromValue(value, m.imageMarkers[idx])
			m.removeMarkerImage(idx)
			m.restoreCursorFromRuneOffset(value, runeOff-removedLen)
			m.relayoutInput()
			return m, true
		}
	}

	if msg.Code == tea.KeyDelete {
		if idx, atStart, _, _ := markerAtCursor(value, runeOff, m.imageMarkers); atStart && idx >= 0 {
			value = removeMarkerFromValue(value, m.imageMarkers[idx])
			m.removeMarkerImage(idx)
			m.restoreCursorFromRuneOffset(value, runeOff)
			m.relayoutInput()
			return m, true
		}
	}

	return m, false
}

// removeMarkerImage forgets the marker's image and drops it from the pending
// list without relabelling the survivors.
func (m *Model) removeMarkerImage(idx int) {
	if idx < 0 || idx >= len(m.imageMarkers) {
		return
	}
	m.removeStoreImage(m.imageMarkers[idx])
	m.imageMarkers = slices.Delete(m.imageMarkers, idx, idx+1)
}

func (m *Model) applyMarkerPostEdit(msg tea.KeyPressMsg) *Model {
	direction := 0
	switch msg.Code {
	case tea.KeyLeft:
		direction = -1
	case tea.KeyRight:
		direction = 1
	}
	switch classifyWordEditKey(msg) {
	case wordEditMoveBack:
		direction = -1
	case wordEditMoveForward:
		direction = 1
	}
	if direction != 0 {
		value := m.input.Value()
		runeOff := cursorRuneOffset(value, m.input.Line(), m.cursorCol())
		newOff := snapCursorPastMarkers(value, runeOff, m.imageMarkers, direction)
		if newOff != runeOff {
			m.restoreCursorFromRuneOffset(value, newOff)
		}
	}

	if isEditKey(msg) {
		value := m.input.Value()
		newValue, newMarkers := reconcileMarkers(value, m.imageMarkers)
		m.removeVanishedMarkers(newMarkers)
		if newValue != value {
			runeOff := cursorRuneOffset(value, m.input.Line(), m.cursorCol())
			m.imageMarkers = newMarkers
			m.input.SetValue(newValue)
			maxOff := len([]rune(newValue))
			if runeOff > maxOff {
				runeOff = maxOff
			}
			m.restoreCursorFromRuneOffset(newValue, runeOff)
		} else {
			m.imageMarkers = newMarkers
		}
	}

	return m
}

func isEditKey(msg tea.KeyPressMsg) bool {
	switch msg.Code {
	case tea.KeyBackspace, tea.KeyDelete:
		return true
	}
	switch classifyWordEditKey(msg) {
	case wordEditDeleteBack, wordEditDeletePathBack, wordEditDeleteForward:
		return true
	}
	if isCtrl(msg, 'k') || isCtrl(msg, 'u') {
		return true
	}
	// Also check for printable characters (tea.KeyRunes equivalent)
	if msg.Text != "" {
		return true
	}
	return false
}

func (m *Model) maybeReopenPickers() (*Model, tea.Cmd) {
	fileCmd := m.reopenFilePicker()

	if !m.slashOverlay.IsOpen() && len(m.slashOverlay.allItems) > 0 {
		if _, start, _, ok := m.activeComposerToken('/'); ok && start == 0 {
			m.slashOverlay.OverlayShell = m.slashOverlay.openShell()
			m.slashOverlay.width = m.width
			m.slashOverlay.height = m.height
			m.syncSlashOverlayWithComposer()
		}
	}
	return m, fileCmd
}

func (m *Model) handleTabKey(msg tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	current := m.input.Value()
	if !strings.HasPrefix(current, "/") {
		var cmd tea.Cmd
		m.input, cmd = m.input.Update(msg)
		return m, cmd
	}
	candidates := m.completionCandidates
	if len(candidates) == 0 {
		candidates = buildCompletionCandidates(current, m.skillNames, m.oneshotRunning)
		if len(candidates) == 0 {
			return m, nil
		}
		m.completionCandidates = candidates
		m.completionIdx = 0
	} else {
		m.completionIdx = (m.completionIdx + 1) % len(candidates)
	}
	m.input.SetValue(candidates[m.completionIdx])
	m.input.CursorEnd()
	return m, nil
}
