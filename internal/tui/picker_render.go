package tui

import (
	"strings"

	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/luispabon/steiner/internal/tui/theme"
)

const (
	// pickerSelectionPrefix marks the focused picker row; pickerIdlePrefix
	// keeps unfocused rows aligned with it.
	pickerSelectionPrefix = "> "
	pickerIdlePrefix      = "  "
)

// renderPickerHeader pins picker header content to innerW columns.
func renderPickerHeader(content string, innerW int) string {
	return lipgloss.NewStyle().Width(innerW).Render(content)
}

// renderPickerDivider renders the muted rule under a picker header.
func renderPickerDivider(innerW int) string {
	return lipgloss.NewStyle().Foreground(lipgloss.Color(theme.BorderSoft)).Render(strings.Repeat("─", innerW))
}

// renderPickerRows renders picker rows, repairing the focused row background
// and width-constraining the rest. rows holds the visible window in order,
// already marked and content-styled; selection and scrollOffset are absolute
// candidate indexes.
func renderPickerRows(rows []string, selection, scrollOffset, innerW int, styles *theme.Styles) []string {
	return renderPickerRowsWithFocus(rows, selection, scrollOffset, innerW, styles, renderFocusedPickerRow)
}

// renderPickerRowsPlain renders picker rows like renderPickerRows but uses the
// plain focused-row render, preserving the plan picker's painted output.
func renderPickerRowsPlain(rows []string, selection, scrollOffset, innerW int, styles *theme.Styles) []string {
	return renderPickerRowsWithFocus(rows, selection, scrollOffset, innerW, styles, func(active lipgloss.Style, content string, width int) string {
		return active.Width(width).MaxWidth(width).Render(content)
	})
}

func renderPickerRowsWithFocus(rows []string, selection, scrollOffset, innerW int, styles *theme.Styles, renderFocus func(lipgloss.Style, string, int) string) []string {
	lines := make([]string, 0, len(rows))
	for i, row := range rows {
		if scrollOffset+i == selection {
			lines = append(lines, renderFocus(styles.PaletteItemActive, row, innerW))
			continue
		}
		lines = append(lines, lipgloss.NewStyle().Width(innerW).MaxWidth(innerW).Render(row))
	}
	return lines
}

// renderPickerBox wraps a joined picker body in the shared overlay box.
func renderPickerBox(body string, innerW int, styles *theme.Styles) string {
	// WithBg is required: nested lipgloss renders emit ANSI resets that clear
	// cell backgrounds in transparent terminals; the box Background() does not
	// re-apply after resets inside the body.
	return theme.WithBg(styles.PaletteOverlay.Width(innerW+4).Padding(1, 1).Render(body), theme.BgElev)
}

// renderFocusedPickerRow renders a width-constrained focused row, restores its
// background after nested SGR resets, and resets each line to prevent spill.
func renderFocusedPickerRow(active lipgloss.Style, content string, width int) string {
	rendered := active.Width(width).MaxWidth(width).Render(content)
	background := active.GetBackground()
	if _, unset := background.(lipgloss.NoColor); unset {
		return rendered
	}
	bg := theme.ColorHex(background)
	if bg == "" {
		return rendered
	}

	lines := strings.Split(rendered, "\n")
	for i, line := range lines {
		lines[i] = theme.WithBg(line, bg) + ansi.ResetStyle
	}
	return strings.Join(lines, "\n")
}
