package tui

import (
	"strings"

	"charm.land/lipgloss/v2"

	"github.com/luispabon/steiner/internal/output"
	"github.com/luispabon/steiner/internal/toolpreview"
	"github.com/luispabon/steiner/internal/tui/theme"
)

// previewBodyKind determines how to render the tool body using structured preview data first.
func previewBodyKind(tool string, preview toolpreview.Preview) string {
	switch preview.Kind {
	case toolpreview.KindReadFile, toolpreview.KindWebSearch:
		return "file"
	case toolpreview.KindFetchURL:
		return "fetch_url"
	case toolpreview.KindGlobList:
		return "glob"
	case toolpreview.KindGrep:
		return "grep"
	case toolpreview.KindBash:
		return "bash"
	case toolpreview.KindMutate:
		return "mutate"
	case toolpreview.KindPlain:
		if strings.EqualFold(strings.TrimSpace(tool), "bash") {
			return "bash"
		}
		return "plain"
	default:
		if strings.EqualFold(strings.TrimSpace(tool), "bash") {
			return "bash"
		}
		return "plain"
	}
}

// inferBodyKind determines how to render the tool body when only the raw result is available.
func inferBodyKind(tool, result string) string {
	switch tool {
	case "bash":
		return "bash"
	case "read", "read_file":
		return "file"
	case "mutate":
		return "mutate"
	default:
		if _, _, ok := parseJSONToolResult(result); ok {
			return "json"
		}
		return "plain"
	}
}

func styleByKey(styles map[string]lipgloss.Style, key string, fallback lipgloss.Style) lipgloss.Style {
	if style, ok := styles[key]; ok {
		return style
	}
	return fallback
}

func (b *contentBuffer) toolTagStyle(tool string) lipgloss.Style {
	return styleByKey(b.styles.ToolTagStyles, normalizeToolName(tool), b.styles.ToolTagDefault)
}

func (b *contentBuffer) toolBorderStyle(tool string) lipgloss.Style {
	return styleByKey(b.styles.ToolBorderStyles, normalizeToolName(tool), b.styles.ToolBorderDefault)
}

func toolCallInnerWidth(width int) int {
	return max(1, width-4)
}

func (b *contentBuffer) renderToolCall(tc *toolCallSegment, width int) string {
	innerWidth := toolCallInnerWidth(width)
	content := b.renderToolCallFrame(tc, innerWidth)
	return b.renderToolCallBox(content, tc.tool, width)
}

func (b *contentBuffer) renderToolCallGroup(group *toolCallGroupSegment, width int) string {
	if group == nil || len(group.entries) == 0 {
		return ""
	}

	parts := make([]string, 0, len(group.entries)*2-1)
	innerWidth := toolCallInnerWidth(width)
	for i, tc := range group.entries {
		// The box wraps the joined frame itself, so pre-wrapping here would only
		// repeat the wrap on every render; toolCallGroupEntryFrame serves the
		// hit-test row count that must mirror that wrap.
		parts = append(parts, b.renderToolCallFrame(tc, innerWidth))
		if i < len(group.entries)-1 {
			parts = append(parts, b.renderToolCallDivider(innerWidth))
		}
	}

	toolForBox := group.tool
	if group.mixed {
		toolForBox = ""
	}
	return b.renderToolCallBox(strings.Join(parts, "\n"), toolForBox, width)
}

func (b *contentBuffer) toolCallGroupEntryFrame(tc *toolCallSegment, innerWidth int) string {
	if tc == nil {
		return ""
	}
	frame := b.renderToolCallFrame(tc, innerWidth)
	frame = strings.ReplaceAll(frame, "\t", strings.Repeat(" ", 4))
	frame = strings.ReplaceAll(frame, "\r\n", "\n")
	return lipgloss.Wrap(frame, innerWidth, "")
}

func (b *contentBuffer) renderToolCallFrame(tc *toolCallSegment, width int) string {
	if tc == nil {
		return ""
	}
	tagStyle := b.toolTagStyle(tc.tool)
	tagText := tc.tool
	if _, ok := b.mcpOrigin(tc.tool); ok {
		tagStyle = b.styles.ToolTagMCP
		tagText = b.toolDisplayTag(tc.tool)
	}
	tag := tagStyle.Render(tagText)
	tagWidth := lipgloss.Width(tag)
	disclosure := "▾"
	if tc.collapsed {
		disclosure = "▸"
	}

	// Build header: tag [gap] args [pad] meta, with meta right-aligned to width.
	const gap = 2
	metaParts, metaWidth := b.renderToolCallMeta(tc)
	metaStr := ""
	if len(metaParts) > 0 {
		metaStr = strings.Join(metaParts, " ")
	}

	argsAvail := width - lipgloss.Width(disclosure) - 1 - tagWidth - gap - metaWidth - gap - 1
	if argsAvail < 1 {
		argsAvail = 1
	}

	// Build header as plain text. Real line breaks in the args (e.g. multiline
	// bash commands) must not reach the header, or the single-line header wraps
	// and inflates the collapsed box height. Collapse them to a visible
	// separator before truncating to argsAvail.
	argsText := strings.ReplaceAll(tc.args, "\r\n", "\n")
	argsText = strings.ReplaceAll(argsText, "\n", " ⏎ ")
	argsText = strings.ReplaceAll(argsText, "\r", " ⏎ ")
	if lipgloss.Width(argsText) > argsAvail {
		argsText = truncateRunes(argsText, argsAvail)
	}
	styledArgs := ""
	if argsText != "" {
		styledArgs = b.styles.FgDim.Render(argsText)
	}

	left := disclosure + " " + tag + strings.Repeat(" ", gap) + styledArgs
	header := left
	if metaStr != "" {
		padding := width - lipgloss.Width(left) - metaWidth
		if padding < gap {
			padding = gap
		}
		header = left + strings.Repeat(" ", padding) + metaStr
	}
	if tc.collapsed {
		return header
	}

	bodyContent := b.renderToolBody(tc, width)

	return header + "\n" + bodyContent
}

func (b *contentBuffer) renderToolCallBox(content, tool string, width int) string {
	borderStyle := b.toolBorderStyle(tool)
	if tool != "" {
		if _, ok := b.mcpOrigin(tool); ok {
			borderStyle = b.styles.ToolBorderMCP
		}
	}
	boxStyle := lipgloss.NewStyle().
		Background(lipgloss.Color(b.styles.Palette.ContentBG)).
		Padding(0, 1).
		Border(lipgloss.NormalBorder()).
		BorderForeground(borderStyle.GetForeground())

	boxWidth := width
	if boxWidth < 1 {
		boxWidth = 1
	}

	return boxStyle.Width(boxWidth).Render(content) + "\n"
}

func (b *contentBuffer) renderToolCallDivider(width int) string {
	if width < 1 {
		width = 1
	}
	return lipgloss.NewStyle().
		Foreground(lipgloss.Color(theme.BorderSoft)).
		Render(strings.Repeat("─", width))
}

// renderToolCallMeta returns the right-aligned meta parts and their total width.
// The elapsed time leads and the status glyph (spinner while active, ✓/✗ once
// finished) trails, so it lands in a fixed column at the right edge.
func (b *contentBuffer) renderToolCallMeta(tc *toolCallSegment) ([]string, int) {
	parts := make([]string, 0, 2)
	width := 0
	if tc.active {
		elapsed := formatElapsed(tc.startTime, b.nowNanos())
		parts = append(parts, b.styles.FgDim.Render(elapsed))
		width += lipgloss.Width(elapsed) + 1
	} else if tc.elapsed != "" {
		parts = append(parts, b.styles.FgDim.Render(tc.elapsed))
		width += lipgloss.Width(tc.elapsed) + 1
	}
	if tc.meta != "" {
		var styled string
		if tc.hasError {
			styled = b.styles.Removed.Render(tc.meta)
		} else {
			styled = b.styles.Added.Render(tc.meta)
		}
		parts = append(parts, styled)
		width += lipgloss.Width(styled)
	}
	if tc.active {
		frame := spinnerFrames[tc.spinnerFrame%len(spinnerFrames)]
		parts = append(parts, b.styles.FgMute.Render(frame))
		width += lipgloss.Width(frame)
	}
	return parts, width
}

func (b *contentBuffer) renderToolBody(tc *toolCallSegment, width int) string {
	const maxRows = 20

	rowWidth := width // caller accounts for outer box border+padding
	if rowWidth < 10 {
		rowWidth = 10
	}

	var lines []string
	switch tc.bodyKind {
	case "bash":
		lines = b.buildBashLines(tc)
	case "glob":
		lines = b.buildGlobLines(tc)
	case "grep":
		lines = b.buildGrepLines(tc)
	case "file":
		lines = b.buildFilePreviewLines(tc, rowWidth-2)
	case "fetch_url":
		lines = b.buildFetchURLLines(tc, rowWidth-2)
	case "json":
		lines = b.buildJSONLines(tc)
	case "mutate":
		lines = b.buildMutateLines(tc, rowWidth-2)
	default:
		lines = b.buildPlainLines(tc)
	}

	truncated := false
	if len(lines) > maxRows {
		lines = lines[:maxRows]
		truncated = true
	}

	bodyContent := strings.Join(lines, "\n")
	if truncated {
		bodyContent += "\n" + b.styles.FgMute.Render("↓ more")
	}

	return b.appendApprovalContent(bodyContent, tc, rowWidth)
}

func cloneToolArguments(arguments map[string]any) map[string]any {
	if arguments == nil {
		return nil
	}
	cloned := make(map[string]any, len(arguments))
	for key, value := range arguments {
		cloned[key] = value
	}
	return cloned
}

func previewContentLineCount(doc output.PreviewDocument) int {
	count := len(doc.Lines)
	if count == 0 {
		return 0
	}
	last := doc.Lines[count-1]
	if last.Kind == output.PreviewLineKindTruncated {
		count--
	}
	return count
}
