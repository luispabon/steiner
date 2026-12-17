package tui

import (
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"

	"github.com/luispabon/steiner/internal/tui/theme"
)

// accentPickerOverlay is a search-and-select overlay for accent colour presets.
type accentPickerOverlay struct {
	OverlayShell
	query        pickerQuery
	allNames     []string
	candidates   []string
	matchIndexes [][]int
	selection    int
	scrollOffset int
	current      string
	styles       *theme.Styles
}

// newAccentPickerOverlay constructs an uninitialised accent picker.
func newAccentPickerOverlay(styles *theme.Styles) accentPickerOverlay {
	return accentPickerOverlay{styles: styles, query: newPickerQuery()}
}

// Open opens the picker, initialising entries from AccentPresets plus "random".
func (m accentPickerOverlay) Open(current string) accentPickerOverlay {
	m.OverlayShell = m.openShell()
	m.query.Reset()
	m.selection = 0
	m.scrollOffset = 0
	m.current = current

	names := theme.SortedAccentPresetNames()
	names = append(names, "random")

	m.allNames = names
	m.candidates = append([]string(nil), names...)
	m.matchIndexes = nil

	// Position selection on the current preset.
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
func (m accentPickerOverlay) Close() accentPickerOverlay {
	m.OverlayShell = m.closeShell()
	return m
}

// Update handles key events for search, navigation, and dismissal.
func (m accentPickerOverlay) Update(msg tea.Msg) (accentPickerOverlay, tea.Cmd) {
	if !m.IsOpen() {
		return m, nil
	}
	switch updateSearchPicker(&m.query, &m.selection, &m.scrollOffset, &m.candidates, m.allNames, msg, func(query string, entries []string) []string {
		hits := fuzzyRank(entries, query, func(name string) []string {
			return []string{name}
		}, false)
		results := make([]string, 0, len(hits))
		indexes := make([][]int, 0, len(hits))
		for _, hit := range hits {
			results = append(results, hit.entry)
			indexes = append(indexes, hit.positions)
		}
		m.matchIndexes = indexes
		return results
	}) {
	case searchPickerClosed:
		return m.Close(), nil
	case searchPickerHandled, searchPickerIgnored:
		return m, nil
	default:
		return m, nil
	}
}

// SelectedName returns the name of the currently highlighted entry.
func (m accentPickerOverlay) SelectedName() string {
	if m.selection >= 0 && m.selection < len(m.candidates) {
		return m.candidates[m.selection]
	}
	return ""
}

// View renders the overlay as a positioned overlay string.
func (m accentPickerOverlay) View() string {
	if !m.IsOpen() {
		return ""
	}
	return m.render(m.accentPickerInnerWidth())
}

func (m accentPickerOverlay) render(innerW int) string {
	lines := make([]string, 0, maxDisplay+5)

	hint := lipgloss.NewStyle().Foreground(lipgloss.Color(theme.FgMute)).Render("search accents…")
	if name := m.SelectedName(); name != "" {
		hint = m.styles.Accent.Render(name)
	}
	headerLine := renderPickerHeader(m.query.View(innerW, m.styles.Accent.Render("/accent"), hint), innerW)
	lines = append(lines, headerLine, renderPickerDivider(innerW))

	nameStyle := lipgloss.NewStyle().Foreground(lipgloss.Color(theme.Fg))
	currentStyle := m.styles.PaletteItemCurrent

	rows := make([]string, 0, maxDisplay)
	for i := m.scrollOffset; i < min(m.scrollOffset+maxDisplay, len(m.candidates)); i++ {
		name := m.candidates[i]
		var matched []int
		if i < len(m.matchIndexes) {
			matched = m.matchIndexes[i]
		}

		swatch := m.renderSwatch(name)

		baseStyle := nameStyle
		if name == m.current {
			baseStyle = currentStyle
		}

		row := swatch + " " + renderMatchedText(name, matched, baseStyle, m.styles.AccentColor)
		prefix := pickerIdlePrefix
		if i == m.selection {
			prefix = m.styles.Accent.Render(pickerSelectionPrefix)
		}
		rows = append(rows, prefix+row)
	}
	lines = append(lines, renderPickerRows(rows, m.selection, m.scrollOffset, innerW, m.styles)...)

	if len(m.candidates) > m.scrollOffset+maxDisplay {
		lines = append(lines, renderMoreFooter(len(m.candidates)-(m.scrollOffset+maxDisplay)))
	}

	body := lipgloss.JoinVertical(lipgloss.Left, lines...)
	return renderPickerBox(body, innerW, m.styles)
}

// renderSwatch returns a coloured block character for the preset, or a neutral
// indicator for "random".
func (m accentPickerOverlay) renderSwatch(name string) string {
	if name == "random" {
		return lipgloss.NewStyle().Foreground(lipgloss.Color(theme.FgDim)).Render("~")
	}
	if hex, ok := theme.AccentPresets[name]; ok {
		return lipgloss.NewStyle().Foreground(lipgloss.Color(hex)).Render("█")
	}
	return " "
}

func (m accentPickerOverlay) accentPickerInnerWidth() int {
	const maxOverlayInner = 60
	inner := m.InnerWidth()
	if inner > maxOverlayInner {
		inner = maxOverlayInner
	}
	if inner < 36 {
		inner = 36
	}
	return inner
}
