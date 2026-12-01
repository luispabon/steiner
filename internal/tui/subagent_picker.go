package tui

import (
	"charm.land/bubbles/v2/key"
	tea "charm.land/bubbletea/v2"

	"github.com/luispabon/steiner/internal/tui/theme"
)

// subAgentPickerOverlay lists every sub-agent card in the conversation and jumps
// to the selected one. Rows come from a callback so the overlay never holds the
// content buffer.
type subAgentPickerOverlay struct {
	OverlayShell
	query        pickerQuery
	rows         []subAgentPickerRow
	selection    int // index into rows; -1 when no card row exists
	scrollOffset int
	totalRunning int
	totalDone    int
	build        func(query string) []subAgentPickerRow
	styles       *theme.Styles
}

func newSubAgentPickerOverlay(styles *theme.Styles) subAgentPickerOverlay {
	return subAgentPickerOverlay{styles: styles, selection: -1, query: newPickerQuery()}
}

func (s subAgentPickerOverlay) withDimensions(width, height int) subAgentPickerOverlay {
	s.OverlayShell = s.WithDimensions(width, height)
	return s
}

// Open shows the picker; build returns the rows for a query ("" = everything).
func (s subAgentPickerOverlay) Open(build func(query string) []subAgentPickerRow) subAgentPickerOverlay {
	s.OverlayShell = s.openShell()
	s.build = build
	s.query.Reset()
	s.scrollOffset = 0
	return s.countTotals().filterRows()
}

// countTotals recomputes the running and finished card counts over every card.
func (s subAgentPickerOverlay) countTotals() subAgentPickerOverlay {
	s.totalRunning, s.totalDone = 0, 0
	for _, r := range s.build("") {
		if !r.selectable() {
			continue
		}
		if r.dd.status == "active" {
			s.totalRunning++
		} else {
			s.totalDone++
		}
	}
	return s
}

// refresh re-reads card state into an open picker, keeping the selected card
// selected when it is still listed. It is a no-op when the picker is closed.
func (s subAgentPickerOverlay) refresh() subAgentPickerOverlay {
	if !s.IsOpen() {
		return s
	}
	key, hadKey := s.SelectedKey()
	s = s.countTotals().rebuild(s.query.Value())
	s.selection = -1
	if hadKey {
		for i, r := range s.rows {
			if r.selectable() && r.key == key {
				s.selection = i
				break
			}
		}
	}
	if s.selection < 0 {
		s.selection = s.nextSelectable(-1, 1)
	}
	return s.keepSelectionVisible()
}

func (s subAgentPickerOverlay) Close() subAgentPickerOverlay {
	s.OverlayShell = s.closeShell()
	s.build = nil
	s.rows = nil
	return s
}

func (s subAgentPickerOverlay) rebuild(query string) subAgentPickerOverlay {
	s.rows = nil
	if s.build != nil {
		s.rows = s.build(query)
	}
	return s
}

// filterRows rebuilds the rows for the current query and moves the selection
// to the first card row.
func (s subAgentPickerOverlay) filterRows() subAgentPickerOverlay {
	s = s.rebuild(s.query.Value())
	s.selection = s.nextSelectable(-1, 1)
	s.scrollOffset = 0
	return s.keepSelectionVisible()
}

// nextSelectable returns the nearest card row index from start in direction dir,
// or the unchanged start when there is none (-1 when start is -1).
func (s subAgentPickerOverlay) nextSelectable(start, dir int) int {
	for i := start + dir; i >= 0 && i < len(s.rows); i += dir {
		if s.rows[i].selectable() {
			return i
		}
	}
	return start
}

// pagedSelection returns the card row maxDisplay selectable rows away from the
// current one in direction dir, clamped to the last card row.
func (s subAgentPickerOverlay) pagedSelection(dir int) int {
	target := s.selection
	for moved := 0; moved < maxDisplay; moved++ {
		next := s.nextSelectable(target, dir)
		if next == target {
			break
		}
		target = next
	}
	return target
}

// SelectedKey returns the occurrence key of the selected card row.
func (s subAgentPickerOverlay) SelectedKey() (occurrenceKey, bool) {
	if s.selection < 0 || s.selection >= len(s.rows) || !s.rows[s.selection].selectable() {
		return occurrenceKey{}, false
	}
	return s.rows[s.selection].key, true
}

// Update handles navigation and query edits. Esc, enter and alt+a are handled by the model.
func (s subAgentPickerOverlay) Update(msg tea.Msg) (subAgentPickerOverlay, tea.Cmd) {
	if !s.IsOpen() {
		return s, nil
	}
	if keyMsg, ok := msg.(tea.KeyPressMsg); ok {
		switch {
		case key.Matches(keyMsg, searchPickerUpKeys):
			s.selection = s.nextSelectable(s.selection, -1)
			return s.keepSelectionVisible(), nil
		case key.Matches(keyMsg, searchPickerDownKeys):
			s.selection = s.nextSelectable(s.selection, 1)
			return s.keepSelectionVisible(), nil
		case keyMsg.Code == tea.KeyPgUp:
			s.selection = s.pagedSelection(-1)
			return s.keepSelectionVisible(), nil
		case keyMsg.Code == tea.KeyPgDown:
			s.selection = s.pagedSelection(1)
			return s.keepSelectionVisible(), nil
		}
	}
	next, changed := s.query.Update(msg)
	s.query = next
	if changed {
		s = s.filterRows()
	}
	return s, nil
}

// visibleRows is how many list lines fit, derived from the terminal height.
func (s subAgentPickerOverlay) visibleRows() int {
	return min(16, max(5, s.height-12))
}

// keepSelectionVisible scrolls so the selected row (and its heading, when it is
// the first row under one) sits inside the window.
func (s subAgentPickerOverlay) keepSelectionVisible() subAgentPickerOverlay {
	n := s.visibleRows()
	if s.selection < 0 {
		s.scrollOffset = 0
		return s
	}
	if s.selection < s.scrollOffset {
		s.scrollOffset = s.selection
	}
	if s.selection >= s.scrollOffset+n {
		s.scrollOffset = s.selection - n + 1
	}
	if s.scrollOffset > 0 && s.selection == s.scrollOffset {
		// Pull context headings above the first selected row into view.
		for s.scrollOffset > 0 && !s.rows[s.scrollOffset-1].selectable() && s.selection-s.scrollOffset+1 < n {
			s.scrollOffset--
		}
	}
	s.scrollOffset = max(0, min(s.scrollOffset, max(0, len(s.rows)-n)))
	return s
}
