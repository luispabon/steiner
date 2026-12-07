package tui

import (
	"strings"

	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/luispabon/steiner/internal/tui/theme"
)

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
