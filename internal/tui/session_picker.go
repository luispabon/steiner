package tui

import (
	"fmt"
	"time"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"

	"github.com/luispabon/steiner/internal/session"
	"github.com/luispabon/steiner/internal/tui/theme"
)

type sessionPickerOverlay struct {
	OverlayShell
	query        pickerQuery
	allEntries   []session.IndexEntry
	candidates   []session.IndexEntry
	matchIndexes [][]int
	selection    int
	scrollOffset int
	styles       *theme.Styles
}

func newSessionPickerOverlay(styles *theme.Styles) sessionPickerOverlay {
	return sessionPickerOverlay{styles: styles, query: newPickerQuery()}
}

func (s sessionPickerOverlay) withDimensions(width, height int) sessionPickerOverlay {
	s.OverlayShell = s.WithDimensions(width, height)
	return s
}

func (s sessionPickerOverlay) Open(entries []session.IndexEntry) sessionPickerOverlay {
	s.OverlayShell = s.openShell()
	s.query.Reset()
	s.selection = 0
	s.scrollOffset = 0
	s.allEntries = append([]session.IndexEntry(nil), entries...)
	s.candidates = append([]session.IndexEntry(nil), entries...)
	s.matchIndexes = nil
	return s
}

func (s sessionPickerOverlay) Close() sessionPickerOverlay {
	s.OverlayShell = s.closeShell()
	return s
}

func (s sessionPickerOverlay) Update(msg tea.Msg) (sessionPickerOverlay, tea.Cmd) {
	if !s.IsOpen() {
		return s, nil
	}
	switch updateSearchPicker(&s.query, &s.selection, &s.scrollOffset, &s.candidates, s.allEntries, msg, func(query string, entries []session.IndexEntry) []session.IndexEntry {
		hits := fuzzyRank(entries, query, func(entry session.IndexEntry) []string {
			return []string{entry.Title}
		}, false)
		results := make([]session.IndexEntry, 0, len(hits))
		indexes := make([][]int, 0, len(hits))
		for _, hit := range hits {
			results = append(results, hit.entry)
			indexes = append(indexes, hit.positions)
		}
		s.matchIndexes = indexes
		return results
	}) {
	case searchPickerClosed:
		return s.Close(), nil
	case searchPickerHandled, searchPickerIgnored:
		return s, nil
	default:
		return s, nil
	}
}

//nolint:dupl // same selected-row layout as oneshotResumePickerOverlay.View; the candidate types differ
func (s sessionPickerOverlay) View() string {
	if !s.IsOpen() {
		return ""
	}

	innerWidth := s.InnerWidth()

	prefix := s.styles.Accent.Render("▶")
	hint := lipgloss.NewStyle().Foreground(lipgloss.Color(theme.FgMute)).Render("search sessions…")
	if len(s.candidates) > 0 {
		hint = s.styles.Accent.Render(s.candidates[s.selection].Title)
	}
	headerLine := lipgloss.NewStyle().Width(innerWidth).Render(s.query.View(innerWidth, prefix, hint))
	divider := s.Divider()

	lines := []string{headerLine, divider}
	const selectionPrefix = "> "
	const idlePrefix = "  "

	for i := s.scrollOffset; i < min(s.scrollOffset+maxDisplay, len(s.candidates)); i++ {
		entry := s.candidates[i]
		var matched []int
		if i < len(s.matchIndexes) {
			matched = s.matchIndexes[i]
		}
		row := s.formatSessionRow(entry, matched, innerWidth-len(selectionPrefix))
		if i == s.selection {
			// PaletteItemActive, not AccentBg: the accent-coloured highlight would be invisible on the accent background.
			lines = append(lines, s.styles.PaletteItemActive.
				Width(innerWidth).
				MaxWidth(innerWidth).
				Render(s.styles.Accent.Render(selectionPrefix)+row))
		} else {
			lines = append(lines, lipgloss.NewStyle().
				Width(innerWidth).
				MaxWidth(innerWidth).
				Render(idlePrefix+row))
		}
	}

	if len(s.candidates) > s.scrollOffset+maxDisplay {
		lines = append(lines, renderMoreFooter(len(s.candidates)-(s.scrollOffset+maxDisplay)))
	}

	footerText := FooterChip("↵") + " select   " + FooterChip("f") + " fork   " + FooterChip("↑↓") + " navigate   " + FooterChip("esc") + " close"
	lines = append(lines, s.Divider(), s.RenderFooter(footerText))

	body := lipgloss.JoinVertical(lipgloss.Left, lines...)
	return s.RenderWithBg(s.styles.PaletteOverlay, body, theme.BgElev)
}

//nolint:dupl // same row-layout algorithm as oneshotResumePickerOverlay.formatRunRow; types differ
func (s sessionPickerOverlay) formatSessionRow(entry session.IndexEntry, matched []int, maxWidth int) string {
	datetime := fmt.Sprintf("[ %s ] ", entry.UpdatedAt.Local().Format("2006-01-02 15:04:05"))
	modelStr := fmt.Sprintf(" (%s)", entry.Model)
	idSuffix := fmt.Sprintf(" [%s]", safeSuffix(entry.ID, 8))
	spacer := " "

	prefixWidth := lipgloss.Width(datetime)
	suffixWidth := lipgloss.Width(modelStr) + lipgloss.Width(spacer) + lipgloss.Width(idSuffix)
	titleMaxWidth := maxWidth - prefixWidth - suffixWidth
	if titleMaxWidth < 10 {
		titleMaxWidth = 10
	}

	title, matched := truncateMatchedText(entry.Title, matched, titleMaxWidth)

	return datetime + renderMatchedText(title, matched, lipgloss.NewStyle(), s.styles.AccentColor) + modelStr + spacer + idSuffix
}

func relativeTime(t time.Time) string {
	elapsed := time.Since(t)
	if elapsed < time.Minute {
		return "now"
	}
	if elapsed < time.Hour {
		return fmt.Sprintf("%dm ago", int(elapsed.Minutes()))
	}
	if elapsed < 24*time.Hour {
		return fmt.Sprintf("%dh ago", int(elapsed.Hours()))
	}
	if elapsed < 30*24*time.Hour {
		return fmt.Sprintf("%dd ago", int(elapsed.Hours()/24))
	}
	return "old"
}
