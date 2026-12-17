package tui

import (
	"fmt"
	"strings"

	"charm.land/lipgloss/v2"

	"github.com/luispabon/steiner/internal/tui/theme"
)

// helpGroup is one titled block of key bindings in the help overlay.
type helpGroup struct {
	title    string
	bindings []helpBinding
}

func renderHelp(styles *theme.Styles, width int) string {
	// Constrain panel width
	panelWidth := width
	if panelWidth > 100 {
		panelWidth = 100
	}
	if panelWidth < 20 {
		panelWidth = 20
	}
	return renderHelpPanel(helpGroups(), styles, panelWidth)
}

// helpGroups returns the help overlay content in display order.
func helpGroups() []helpGroup {
	return []helpGroup{
		{
			title: "NAVIGATION",
			bindings: []helpBinding{
				{"pgup / pgdn", "scroll"},
				{"mouse wheel", "scroll"},
			},
		},
		{
			title: "INPUT",
			bindings: []helpBinding{
				{"enter", "submit"},
				{"shift+enter", "insert newline"},
				{"up / down", "command history"},
				{"/", "open slash overlay (commands & skills)"},
				{"/skillname", "invoke skill directly"},
				{"ctrl+a / ctrl+e", "line start / end"},
				{"ctrl+k", "delete to end"},
				{"ctrl+w", "delete path segment back"},
				{"alt+backspace", "delete word back"},
				{"ctrl+u", "delete to start"},
			},
		},
		{
			title: "SESSION",
			bindings: func() []helpBinding {
				bb := []helpBinding{
					{"ctrl+b", "toggle sidebar"},
					{"ctrl+t", "inspect context"},
					{"ctrl+o", "usage dashboard"},
					{"ctrl+x", "toggle delegation output"},
					{"alt+. / alt+,", "jump to next / previous running sub-agent"},
					{"alt+/", "expand/collapse jumped-to sub-agent (10s)"},
					{"alt+a", "sub-agent picker"},
					{"alt+m / alt+p", "model / profile picker"},
					{"alt+e", "internal errors"},
					{"alt+r", "random accent"},
					{"ctrl+g", "edit queue"},
				}
				bb = append(bb, projectHelpLines()...)
				bb = append(bb, helpBinding{"ctrl+f1", "toggle help"})
				return bb
			}(),
		},
		{
			title: "APPROVAL",
			bindings: []helpBinding{
				{"y / yes", "approve"},
				{"n / no", "deny"},
			},
		},
	}
}

// renderHelpPanel renders the grouped bindings inside the elevated help panel.
func renderHelpPanel(groups []helpGroup, styles *theme.Styles, panelWidth int) string {
	var sb strings.Builder
	headingStyle := lipgloss.NewStyle().
		Foreground(styles.AccentColor).
		Bold(true)
	keyStyle := lipgloss.NewStyle().
		Foreground(styles.SidebarLabel.GetForeground())

	for i, g := range groups {
		if i > 0 {
			sb.WriteString("\n")
		}
		sb.WriteString(headingStyle.Render(g.title))
		sb.WriteString("\n")
		for _, b := range g.bindings {
			line := fmt.Sprintf("  %-18s %s", keyStyle.Render(b.key), b.desc)
			sb.WriteString(line)
			sb.WriteString("\n")
		}
	}

	panel := lipgloss.NewStyle().
		Background(lipgloss.Color(theme.BgElev)).
		Border(lipgloss.NormalBorder()).
		BorderForeground(styles.Border.GetForeground()).
		Foreground(styles.ContentPane.GetForeground()).
		Width(panelWidth).
		Padding(1, 2).
		Render(sb.String())

	// WithBg is required: glamour/lipgloss resets inside the panel body would
	// clear cell backgrounds in transparent terminals without it.
	return theme.WithBg(panel, theme.BgElev)
}
