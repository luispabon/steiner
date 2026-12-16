package tui

import (
	tea "charm.land/bubbletea/v2"

	"github.com/luispabon/steiner/internal/interactive"
	"github.com/luispabon/steiner/internal/tui/theme"
)

// profilePickerOverlay is a search-and-select overlay for /profile, listing
// configured profile names with fuzzy filtering and an optional preview of the
// highlighted profile's configured model references.
type profilePickerOverlay struct {
	OverlayShell
	query          pickerQuery
	allNames       []string
	candidates     []string
	matchIndexes   [][]int
	selection      int
	scrollOffset   int
	previewScroll  int
	currentProfile string
	previews       map[string]interactive.ProfilePreview
	styles         *theme.Styles
}

// newProfilePickerOverlay constructs an uninitialised profile picker.
func newProfilePickerOverlay(styles *theme.Styles) profilePickerOverlay {
	return profilePickerOverlay{styles: styles, query: newPickerQuery()}
}

// Open opens the picker, initialising entries from names and positioning the
// selection on current if present. Callers that have profile previews should
// use OpenWithPreviews.
func (m profilePickerOverlay) Open(names []string, current string) profilePickerOverlay {
	return m.OpenWithPreviews(names, current, nil)
}

// OpenWithPreviews opens the picker with the projection used to preview the
// highlighted profile. A nil or missing entry renders the picker without a
// preview.
func (m profilePickerOverlay) OpenWithPreviews(names []string, current string, previews map[string]interactive.ProfilePreview) profilePickerOverlay {
	m.OverlayShell = m.openShell()
	m.query.Reset()
	m.selection = 0
	m.scrollOffset = 0
	m.previewScroll = 0
	m.currentProfile = current
	m.previews = previews
	m.allNames = append([]string(nil), names...)
	m.candidates = append([]string(nil), names...)
	m.matchIndexes = nil

	for i, name := range m.candidates {
		if name == current {
			m.selection = i
			if i >= maxDisplay {
				m.scrollOffset = i - maxDisplay + 1
			}
			break
		}
	}

	return m
}

// Close closes the picker.
func (m profilePickerOverlay) Close() profilePickerOverlay {
	m.OverlayShell = m.closeShell()
	return m
}

// Update handles key events for search, navigation, and dismissal with the
// default eight-row list viewport.
func (m profilePickerOverlay) Update(msg tea.Msg) (profilePickerOverlay, tea.Cmd) {
	return m.UpdateWithPageSize(msg, maxDisplay)
}

// UpdateWithPageSize handles key events for search, navigation, and dismissal
// with a page size matching the rows the current geometry can show. Detail
// scrolling resets whenever the highlighted profile changes, including when a
// filter leaves no match.
func (m profilePickerOverlay) UpdateWithPageSize(msg tea.Msg, pageSize int) (profilePickerOverlay, tea.Cmd) {
	if !m.IsOpen() {
		return m, nil
	}
	before, hadBefore := m.SelectedName()
	switch updateSearchPickerWithPageSize(&m.query, &m.selection, &m.scrollOffset, &m.candidates, m.allNames, pageSize, msg, func(query string, entries []string) []string {
		results, indexes := fuzzyMatchProfileNames(entries, query)
		m.matchIndexes = indexes
		return results
	}) {
	case searchPickerClosed:
		return m.Close(), nil
	case searchPickerHandled, searchPickerIgnored:
	default:
		return m, nil
	}
	after, hasAfter := m.SelectedName()
	if !hasAfter || !hadBefore || after != before {
		m.previewScroll = 0
	}
	return m, nil
}

// SelectedName returns the currently highlighted profile name, if any.
func (m profilePickerOverlay) SelectedName() (string, bool) {
	if m.selection >= 0 && m.selection < len(m.candidates) {
		return m.candidates[m.selection], true
	}
	return "", false
}

// View renders the overlay using the shell dimensions as the full terminal
// size and no composer reservation. It exists for direct picker tests and
// callers; the Model renders with ViewWithGeometry.
func (m profilePickerOverlay) View() string {
	if !m.IsOpen() {
		return ""
	}
	return m.ViewWithGeometry(m.width, m.height, 0)
}

// ViewWithGeometry renders the overlay for the current content width, terminal
// height and bottom composer reservation. It returns an empty string when the
// terminal cannot show even the search row and one list row, so the caller can
// omit the overlay instead of drawing it over the composer.
func (m profilePickerOverlay) ViewWithGeometry(contentWidth, terminalHeight, anchorOffset int) string {
	if !m.IsOpen() {
		return ""
	}
	layout := m.layout(contentWidth, terminalHeight, anchorOffset)
	if !layout.valid {
		return ""
	}
	return m.renderWithLayout(layout)
}
