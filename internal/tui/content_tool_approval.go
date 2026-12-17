package tui

import (
	"encoding/json"
	"fmt"
	"image/color"
	"strings"

	"charm.land/lipgloss/v2"

	"github.com/luispabon/steiner/internal/toolpreview"
	"github.com/luispabon/steiner/internal/tui/theme"
)

func (b *contentBuffer) appendApprovalContent(bodyContent string, tc *toolCallSegment, width int) string {
	switch {
	case tc.approvalPending && !tc.approvalResolved:
		suffix := b.renderToolApprovalBlock(tc, width)
		if bodyContent != "" {
			return bodyContent + "\n" + suffix
		}
		return suffix
	case tc.approvalResolved:
		resolved := b.renderToolApprovalResolvedLine(tc, width)
		// Denied or error: skip body content — resolved line is sufficient.
		if !tc.approvalAccepted || tc.hasError {
			return resolved
		}
		if bodyContent != "" {
			return bodyContent + "\n" + resolved
		}
		return resolved
	default:
		return bodyContent
	}
}

// toolAccentColor returns the full-opacity accent color for the given tool.
func toolAccentColor(tool string) color.Color {
	switch normalizeToolName(tool) {
	case "bash":
		return lipgloss.Color(theme.AccentAmber)
	case "mutate":
		return lipgloss.Color(theme.ToolGrn)
	case "read", "read_file":
		return lipgloss.Color(theme.ToolCyan)
	default:
		return lipgloss.Color(theme.ToolBlue)
	}
}

func (b *contentBuffer) renderToolApprovalBlock(tc *toolCallSegment, width int) string {
	accentC := toolAccentColor(tc.tool)
	accentStyle := lipgloss.NewStyle().Foreground(accentC)

	// Separator — inner content width = Width(width-2) - padding(1+1) = width-4
	sepWidth := width - 4
	if sepWidth < 1 {
		sepWidth = 1
	}
	sepStyle := accentStyle.Faint(true)
	sep := sepStyle.Render(strings.Repeat("─", sepWidth))

	// Pulsing dot — blinks on every 500ms tick
	var dot string
	if b.tickCount%2 == 0 {
		dot = accentStyle.Render("●")
	} else {
		dot = b.styles.FgDim.Render("●")
	}
	label := "APPROVAL REQUIRED"
	if tc.kind == "mcp" && tc.server != "" {
		label = tc.server + " → " + tc.mcpToolName
	}
	if tc.approvalAgentID != "" {
		label += " [agent: " + tc.approvalAgentID + "]"
	}
	if tc.approvalQueueDepth > 0 {
		label += " +" + fmt.Sprint(tc.approvalQueueDepth) + " waiting"
	}
	header := dot + " " + accentStyle.Bold(true).Render(label)

	// Preview: parse JSON key-value pairs and format as bold-key lines with 1-line padding.
	preview := b.renderApprovalPreview(tc.preview, width)

	// Buttons
	btns := b.renderToolApprovalButtons(tc, accentC, width)

	parts := []string{sep, header, preview}
	outsideWidth := max(1, width-2)
	if lines := approvalOutsidePaths(tc.deniedPaths, tc.deniedPathCount, outsideWidth, b.styles.FgMute); len(lines) > 0 {
		block := b.styles.FgMute.Render(truncateRunes("outside paths:", outsideWidth))
		for _, line := range lines {
			block += "\n  " + line
		}
		parts = append(parts, block)
	}
	if tc.noPersist {
		parts = append(parts, b.styles.FgMute.Render(approvalNoPersistWarning))
	}
	parts = append(parts, btns)
	return strings.Join(parts, "\n")
}

// approvalNoPersistWarning explains what a one-time sandbox retry does. Such a
// request offers no session-wide grant, because approving it reruns the whole
// command outside the sandbox.
const approvalNoPersistWarning = "One-time retry: the whole command runs again and side effects may repeat."

// renderApprovalPreview formats the approval preview string.
// If the preview is JSON, each key is rendered bold followed by its value.
// Otherwise, the raw text is shown muted with 1-line padding above and below.
func (b *contentBuffer) renderApprovalPreview(raw string, width int) string {
	raw = strings.TrimSpace(toolpreview.SanitizeDisplayText(raw))
	if raw == "" {
		return b.styles.FgMute.Render("no preview available")
	}

	var kvMap map[string]any
	if err := json.Unmarshal([]byte(raw), &kvMap); err == nil && len(kvMap) > 0 {
		// JSON: render each key-value pair on its own line, key bold.
		keys := sortedKeys(kvMap)
		boldStyle := lipgloss.NewStyle().Bold(true)
		muteStyle := b.styles.FgMute
		var lines []string
		lines = append(lines, "") // top padding
		for _, k := range keys {
			v := kvMap[k]
			key := k
			keyRunes := []rune(key)
			if len(keyRunes) > 0 {
				key = strings.ToUpper(string(keyRunes[0])) + string(keyRunes[1:])
			}
			label := boldStyle.Render(key + ":")
			valueWidth := max(1, width-lipgloss.Width(key)-2)
			val := muteStyle.Render(truncateRunes(fmt.Sprintf("%v", v), valueWidth))
			lines = append(lines, label+" "+val)
		}
		lines = append(lines, "") // bottom padding
		return strings.Join(lines, "\n")
	}

	// Plain text — pad top and bottom with empty lines.
	return "\n" + b.styles.FgMute.Render(truncateRunes(raw, width)) + "\n"
}

func (b *contentBuffer) renderToolApprovalButtons(tc *toolCallSegment, accentC color.Color, width int) string {
	type btnSpec struct {
		label string
		key   string
		idx   int
	}
	specs := []btnSpec{
		{"Allow once", "y", 0},
		{"Allowed for session", "a", 1},
		{"Deny", "n", 2},
	}
	if tc.noPersist {
		// A one-time retry cannot be granted for the session, so the action
		// is neither offered nor reachable.
		specs = []btnSpec{
			{"Allow once", "y", 0},
			{"Deny", "n", 2},
		}
	}

	// Selected button uses tool accent color; all others are a neutral gray.
	grayBg := lipgloss.Color(theme.BgInput)
	grayFg := lipgloss.Color(theme.FgMute)
	accentFg := lipgloss.Color(theme.Black)

	items := make([]string, 0, len(specs))
	for _, spec := range specs {
		selected := tc.approvalSelectedAction == spec.idx

		var bg, fg color.Color
		if selected {
			bg = accentC
			fg = accentFg
		} else {
			bg = grayBg
			fg = grayFg
		}

		// Key chip: "[ y ]" — rendered separately to avoid nested ANSI corruption.
		chipStyle := lipgloss.NewStyle().Background(bg).Foreground(fg).Bold(selected)
		labelStyle := lipgloss.NewStyle().Background(bg).Foreground(fg).Bold(selected).Padding(0, 1)

		chipRendered := chipStyle.Render("[ " + spec.key + " ]")
		labelRendered := labelStyle.Render(spec.label)
		items = append(items, chipRendered+labelRendered)
	}

	line := strings.Join(items, "  ")
	if width > 0 && lipgloss.Width(line) > width {
		return lipgloss.JoinVertical(lipgloss.Left, items...)
	}
	return line
}

func (b *contentBuffer) renderToolApprovalResolvedLine(tc *toolCallSegment, width int) string {
	// width-4: accounts for box Width(width-2) + Padding(0,1) inner content area.
	// PaddingLeft(1) consumes 1 of those chars, so Width shrinks by 1 more.
	lineWidth := max(1, width-4)
	var style lipgloss.Style
	var text string
	if tc.approvalAccepted {
		style = lipgloss.NewStyle().
			Background(lipgloss.Color(theme.DiffAddedBg)).
			Foreground(lipgloss.Color(theme.Added)).
			PaddingLeft(1).
			Width(lineWidth)
		text = "✓ approved"
	} else {
		style = lipgloss.NewStyle().
			Background(lipgloss.Color(theme.DiffRemovedBg)).
			Foreground(lipgloss.Color(theme.Removed)).
			PaddingLeft(1).
			Width(lineWidth)
		text = "✗ denied"
	}
	return "\n" + style.Render(text)
}
