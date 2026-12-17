package tui

import (
	"io/fs"
	"os"
	"path/filepath"
	"sort"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"

	"github.com/luispabon/steiner/internal/tui/theme"
)

type planPickerOverlay struct {
	OverlayShell
	query          pickerQuery
	allNames       []string
	candidates     []string
	matchIndexes   [][]int
	selection      int
	scrollOffset   int
	triggerCommand string
	styles         *theme.Styles
}

func newPlanPickerOverlay(styles *theme.Styles) planPickerOverlay {
	return planPickerOverlay{styles: styles, query: newPickerQuery()}
}

func (m planPickerOverlay) Open(triggerCommand string) planPickerOverlay {
	m.OverlayShell = m.openShell()
	m.query.Reset()
	m.selection = 0
	m.scrollOffset = 0
	m.triggerCommand = triggerCommand

	entries, err := os.ReadDir(".steiner/plans/")
	if err != nil {
		m.allNames = nil
		m.candidates = nil
		m.matchIndexes = nil
		return m
	}

	dirs := make([]fs.FileInfo, 0, len(entries))
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		info, err := entry.Info()
		if err != nil {
			continue
		}
		dirs = append(dirs, info)
	}
	// Newest first, with name as a stable tiebreaker.
	sort.SliceStable(dirs, func(i, j int) bool {
		ti, tj := dirs[i].ModTime(), dirs[j].ModTime()
		if !ti.Equal(tj) {
			return ti.After(tj)
		}
		return dirs[i].Name() < dirs[j].Name()
	})

	m.allNames = make([]string, 0, len(dirs))
	for _, info := range dirs {
		m.allNames = append(m.allNames, ".steiner/plans/"+info.Name())
	}
	m.candidates = append([]string(nil), m.allNames...)
	m.matchIndexes = make([][]int, len(m.candidates))
	return m
}

func (m planPickerOverlay) Close() planPickerOverlay {
	m.OverlayShell = m.closeShell()
	return m
}

func fuzzyMatchPlanNames(names []string, query string) ([]string, [][]int) {
	hits := fuzzyRank(names, query, func(name string) []string {
		return []string{filepath.Base(name)}
	}, false)

	results := make([]string, 0, len(hits))
	indexes := make([][]int, 0, len(hits))
	for _, hit := range hits {
		// Positions are relative to the base name; shift them onto the full path.
		offset := len(hit.entry) - len(filepath.Base(hit.entry))
		for i := range hit.positions {
			hit.positions[i] += offset
		}
		results = append(results, hit.entry)
		indexes = append(indexes, hit.positions)
	}
	return results, indexes
}

func (m planPickerOverlay) Update(msg tea.Msg) (planPickerOverlay, tea.Cmd) {
	if !m.IsOpen() {
		return m, nil
	}
	switch updateSearchPicker(&m.query, &m.selection, &m.scrollOffset, &m.candidates, m.allNames, msg, func(query string, entries []string) []string {
		results, indexes := fuzzyMatchPlanNames(entries, query)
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

func (m planPickerOverlay) View() string {
	if !m.IsOpen() {
		return ""
	}

	innerW := m.planPickerInnerWidth()

	prefix := m.styles.Accent.Render(m.triggerCommand)
	hint := lipgloss.NewStyle().Foreground(lipgloss.Color(theme.FgMute)).Render("search plans…")
	if len(m.candidates) > 0 {
		hint = m.styles.Accent.Render(m.candidates[m.selection])
	}
	headerLine := renderPickerHeader(m.query.View(innerW, prefix, hint), innerW)
	lines := []string{headerLine, renderPickerDivider(innerW)}

	nameStyle := lipgloss.NewStyle().Foreground(lipgloss.Color(theme.Fg))

	rows := make([]string, 0, maxDisplay)
	for i := m.scrollOffset; i < min(m.scrollOffset+maxDisplay, len(m.candidates)); i++ {
		name := m.candidates[i]
		matchedIndexes := []int(nil)
		if i < len(m.matchIndexes) {
			matchedIndexes = m.matchIndexes[i]
		}
		row := renderMatchedText(name, matchedIndexes, nameStyle, m.styles.AccentColor)
		rowPrefix := pickerIdlePrefix
		if i == m.selection {
			rowPrefix = m.styles.Accent.Render(pickerSelectionPrefix)
		}
		rows = append(rows, rowPrefix+row)
	}
	lines = append(lines, renderPickerRowsPlain(rows, m.selection, m.scrollOffset, innerW, m.styles)...)

	if len(m.candidates) > m.scrollOffset+maxDisplay {
		lines = append(lines, renderMoreFooter(len(m.candidates)-(m.scrollOffset+maxDisplay)))
	}

	body := lipgloss.JoinVertical(lipgloss.Left, lines...)
	return renderPickerBox(body, innerW, m.styles)
}

func (m planPickerOverlay) planPickerInnerWidth() int {
	const maxOverlayInner = 90
	inner := m.InnerWidth()
	if inner > maxOverlayInner {
		inner = maxOverlayInner
	}
	if inner < 40 {
		inner = 40
	}
	return inner
}

func (m planPickerOverlay) SelectedName() string {
	if m.selection >= 0 && m.selection < len(m.candidates) {
		return m.candidates[m.selection]
	}
	return ""
}
