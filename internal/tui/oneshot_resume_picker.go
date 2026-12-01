package tui

import (
	"fmt"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"

	"github.com/luispabon/steiner/internal/oneshot"
	"github.com/luispabon/steiner/internal/tui/theme"
)

type oneshotResumePickerOverlay struct {
	OverlayShell
	query        pickerQuery
	allRuns      []oneshot.ResumableRun
	candidates   []oneshot.ResumableRun
	matchIndexes [][]int
	selection    int
	scrollOffset int
	styles       *theme.Styles
}

func newOneshotResumePickerOverlay(styles *theme.Styles) oneshotResumePickerOverlay {
	return oneshotResumePickerOverlay{styles: styles, query: newPickerQuery()}
}

func (o oneshotResumePickerOverlay) withDimensions(width, height int) oneshotResumePickerOverlay {
	o.OverlayShell = o.WithDimensions(width, height)
	return o
}

func (o oneshotResumePickerOverlay) Open(runs []oneshot.ResumableRun) oneshotResumePickerOverlay {
	o.OverlayShell = o.openShell()
	o.query.Reset()
	o.selection = 0
	o.scrollOffset = 0
	o.allRuns = append([]oneshot.ResumableRun(nil), runs...)
	o.candidates = append([]oneshot.ResumableRun(nil), runs...)
	o.matchIndexes = nil
	return o
}

func (o oneshotResumePickerOverlay) Close() oneshotResumePickerOverlay {
	o.OverlayShell = o.closeShell()
	return o
}

func (o oneshotResumePickerOverlay) Update(msg tea.Msg) (oneshotResumePickerOverlay, tea.Cmd) {
	if !o.IsOpen() {
		return o, nil
	}
	switch updateSearchPicker(&o.query, &o.selection, &o.scrollOffset, &o.candidates, o.allRuns, msg, func(query string, runs []oneshot.ResumableRun) []oneshot.ResumableRun {
		hits := fuzzyRank(runs, query, func(run oneshot.ResumableRun) []string {
			return []string{run.Task, run.RunID, run.Slug}
		}, false)
		results := make([]oneshot.ResumableRun, 0, len(hits))
		indexes := make([][]int, 0, len(hits))
		for _, hit := range hits {
			results = append(results, hit.entry)
			// Only a task hit is highlighted; a run ID or slug hit leaves the task plain.
			var positions []int
			if hit.field == 0 {
				positions = hit.positions
			}
			indexes = append(indexes, positions)
		}
		o.matchIndexes = indexes
		return results
	}) {
	case searchPickerClosed:
		return o.Close(), nil
	case searchPickerHandled, searchPickerIgnored:
		return o, nil
	default:
		return o, nil
	}
}

//nolint:dupl // same selected-row layout as sessionPickerOverlay.View; the candidate types differ
func (o oneshotResumePickerOverlay) View() string {
	if !o.IsOpen() {
		return ""
	}

	innerWidth := o.InnerWidth()

	prefix := o.styles.Accent.Render("▶")
	hint := lipgloss.NewStyle().Foreground(lipgloss.Color(theme.FgMute)).Render("search runs…")
	if len(o.candidates) > 0 {
		hint = o.styles.Accent.Render(o.candidates[o.selection].Task)
	}
	headerLine := lipgloss.NewStyle().Width(innerWidth).Render(o.query.View(innerWidth, prefix, hint))
	divider := o.Divider()

	lines := []string{headerLine, divider}
	const selectionPrefix = "> "
	const idlePrefix = "  "

	for i := o.scrollOffset; i < min(o.scrollOffset+maxDisplay, len(o.candidates)); i++ {
		run := o.candidates[i]
		var matched []int
		if i < len(o.matchIndexes) {
			matched = o.matchIndexes[i]
		}
		row := o.formatRunRow(run, matched, innerWidth-len(selectionPrefix))
		if i == o.selection {
			// PaletteItemActive, not AccentBg: the accent-coloured highlight would be invisible on the accent background.
			lines = append(lines, o.styles.PaletteItemActive.
				Width(innerWidth).
				MaxWidth(innerWidth).
				Render(o.styles.Accent.Render(selectionPrefix)+row))
		} else {
			lines = append(lines, lipgloss.NewStyle().
				Width(innerWidth).
				MaxWidth(innerWidth).
				Render(idlePrefix+row))
		}
	}

	if len(o.candidates) > o.scrollOffset+maxDisplay {
		lines = append(lines, renderMoreFooter(len(o.candidates)-(o.scrollOffset+maxDisplay)))
	}

	footerText := FooterChip("↵") + " select   " + FooterChip("↑↓") + " navigate   " + FooterChip("esc") + " close"
	lines = append(lines, o.Divider(), o.RenderFooter(footerText))

	body := lipgloss.JoinVertical(lipgloss.Left, lines...)
	return o.RenderWithBg(o.styles.PaletteOverlay, body, theme.BgElev)
}

//nolint:dupl // same row-layout algorithm as sessionPickerOverlay.formatSessionRow; types differ
func (o oneshotResumePickerOverlay) formatRunRow(run oneshot.ResumableRun, matched []int, maxWidth int) string {
	datetime := fmt.Sprintf("[ %s ] ", run.UpdatedAt.Local().Format("2006-01-02 15:04:05"))
	phaseStr := fmt.Sprintf(" (%s)", run.ResumePhase)
	idSuffix := fmt.Sprintf(" [%s]", safeSuffix(run.RunID, 8))
	spacer := " "

	prefixWidth := lipgloss.Width(datetime)
	suffixWidth := lipgloss.Width(phaseStr) + lipgloss.Width(spacer) + lipgloss.Width(idSuffix)
	titleMaxWidth := maxWidth - prefixWidth - suffixWidth
	if titleMaxWidth < 10 {
		titleMaxWidth = 10
	}

	task, matched := truncateMatchedText(run.Task, matched, titleMaxWidth)

	return datetime + renderMatchedText(task, matched, lipgloss.NewStyle(), o.styles.AccentColor) + phaseStr + spacer + idSuffix
}

func (o oneshotResumePickerOverlay) SelectedRunID() string {
	if o.selection >= 0 && o.selection < len(o.candidates) {
		return o.candidates[o.selection].RunID
	}
	return ""
}
