package tui

import (
	"fmt"
	"strings"
	"time"

	"charm.land/glamour/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/luispabon/steiner/internal/tui/theme"
)

func (b *contentBuffer) renderAssistantMarkdownSegment(segment contentSegment, width int) string {
	rendered := b.renderMarkdown(segment.text, true, width)
	if strings.TrimSpace(rendered) != "" {
		return strings.TrimLeft(strings.TrimRight(rendered, "\n"), "\n") + "\n"
	}
	return b.styles.AssistantProse.Render(segment.text) + "\n"
}

func (b *contentBuffer) renderUserSegment(segment contentSegment, width int) string {
	lines := strings.Split(strings.TrimRight(segment.text, "\n"), "\n")
	contentWidth := width - 1
	if contentWidth < 2 {
		contentWidth = 2
	}
	bar := b.styles.UserBar.Render("┃")
	pad := bar + b.styles.UserBg.Width(contentWidth).Render("")
	var sb strings.Builder
	sb.WriteString(pad + "\n")
	textWidth := contentWidth - 3
	if textWidth < 1 {
		textWidth = 1
	}
	isFirstLine := true
	for _, line := range lines {
		wrapped := lipgloss.NewStyle().Width(textWidth).Render(line)
		wrappedLines := strings.Split(strings.TrimRight(wrapped, "\n"), "\n")
		for wi, vl := range wrappedLines {
			vl = strings.TrimRight(vl, " ")
			if isFirstLine && wi == 0 {
				if cmdPrefix, ok := matchCommandPrefix(segment.text, b.skillNames, false); ok && strings.HasPrefix(vl, cmdPrefix) {
					prefixStyle := lipgloss.NewStyle().
						Bold(true).
						Foreground(b.styles.AccentColor).
						Background(b.styles.UserBg.GetBackground())
					prefixText := "  " + cmdPrefix
					prefix := stripTrailingReset(prefixStyle.Render(prefixText))
					restText := vl[len(cmdPrefix):]
					restWidth := contentWidth - len([]rune(prefixText))
					if restWidth < 1 {
						restWidth = 1
					}
					rest := stripTrailingReset(b.styles.UserBg.Width(restWidth).Render(restText))
					content := prefix + rest + "\x1b[0m"
					sb.WriteString(bar + content + "\n")
					continue
				}
			}
			content := b.styles.UserBg.Width(contentWidth).Render("  " + vl)
			sb.WriteString(bar + content + "\n")
		}
		isFirstLine = false
	}
	sb.WriteString(pad + "\n")
	if timestampLine := b.renderUserTimestampLine(segment.timestamp, width); timestampLine != "" {
		sb.WriteString(timestampLine + "\n")
	}
	sb.WriteString("\n")
	return sb.String()
}

// renderUserMarkdownSegment renders a markdown-like user prompt with glamour
// while keeping the left-bar framing so user messages remain visually distinct
// from assistant output.
func (b *contentBuffer) renderUserMarkdownSegment(segment contentSegment, width int) string {
	if _, ok := matchCommandPrefix(segment.text, b.skillNames, false); ok {
		return b.renderUserSegment(segment, width)
	}
	contentWidth := width - 1
	if contentWidth < 2 {
		contentWidth = 2
	}

	userBgColor := lipgloss.Color(theme.UserSoft)
	barStyle := lipgloss.NewStyle().
		Foreground(b.styles.UserBar.GetForeground()).
		Background(userBgColor)
	bar := barStyle.Render("┃")
	padStyle := lipgloss.NewStyle().
		Width(contentWidth + 1).
		Background(userBgColor)
	pad := padStyle.Render(barStyle.Render("┃"))

	slot := b.glamour.slot(contentWidth - 2)
	rendered, err := renderMarkdownBlock(markdownBlockParams{
		block:       segment.text,
		width:       contentWidth - 2,
		styles:      b.styles,
		styleSheet:  b.glamourStyleSheet,
		styleKey:    b.glamourStyleKey,
		renderer:    &slot.renderer,
		renderWidth: &slot.width,
	})
	if err != nil {
		b.lastRenderErr = fmt.Errorf("render user markdown: %w", err)
		return b.renderUserSegment(segment, width)
	}
	rendered = strings.TrimRight(rendered, "\n")
	rendered = strings.TrimLeft(rendered, "\n")

	var sb strings.Builder
	sb.WriteString(pad + "\n")
	for _, line := range strings.Split(rendered, "\n") {
		if line == "" {
			continue
		}
		wrapped := theme.WithBg(line, theme.UserSoft)
		padded := theme.PadLines(wrapped, contentWidth, theme.UserSoft)
		sb.WriteString(bar + padded + "\n")
	}
	sb.WriteString(pad + "\n")
	if timestampLine := b.renderUserTimestampLine(segment.timestamp, width); timestampLine != "" {
		sb.WriteString(timestampLine + "\n")
	}
	sb.WriteString("\n")
	return sb.String()
}

func (b *contentBuffer) renderUserTimestampText(timestamp time.Time, width int) string {
	label := formatContentTimestamp(timestamp, b.nowTime())
	if label == "" {
		return ""
	}
	styled := b.styles.FgDim.Render(label)
	textWidth := lipgloss.Width(styled)
	if textWidth >= width {
		return styled
	}
	return strings.Repeat(" ", width-textWidth) + styled
}

func (b *contentBuffer) renderUserTimestampLine(timestamp time.Time, width int) string {
	label := b.renderUserTimestampText(timestamp, width)
	if label == "" {
		return ""
	}
	return label
}

func formatContentTimestamp(timestamp, now time.Time) string {
	if timestamp.IsZero() {
		return ""
	}
	if now.IsZero() {
		now = timestamp
	}
	loc := now.Location()
	ts := timestamp.In(loc)
	current := now.In(loc)
	if ts.Year() == current.Year() && ts.Month() == current.Month() && ts.Day() == current.Day() {
		return ts.Format("15:04:05")
	}
	return ts.Format("Jan 02 15:04:05")
}

func (b *contentBuffer) renderThinkingBlockSegment(segment contentSegment, width int) string {
	if segment.thinkData == nil {
		return ""
	}
	td := segment.thinkData
	style := b.thinkingTextStyle()
	if width < 4 {
		marker := "▾"
		if td.collapsed {
			marker = "▸"
		}
		return style.Render(marker) + "\n"
	}
	body := stripThinkingMarkers(td.body)
	contentWidth := max(1, width-2)

	if td.collapsed {
		bodyLines := strings.Split(strings.TrimRight(body, "\n"), "\n")
		first := bodyLines[0]
		wrapped := ansi.Hardwrap(ansi.Wordwrap(first, contentWidth, ""), contentWidth, true)
		wrappedLines := strings.Split(wrapped, "\n")
		line := wrappedLines[0]
		ellipsis := len(wrappedLines) > 1 || len(bodyLines) > 1
		if ellipsis {
			rewrapWidth := max(1, contentWidth-1)
			rewrap := ansi.Hardwrap(ansi.Wordwrap(first, rewrapWidth, ""), rewrapWidth, true)
			line = strings.Split(rewrap, "\n")[0]
		}

		content := "▸"
		if line != "" || ellipsis {
			content += " " + line
		}
		if ellipsis {
			content += "…"
		}
		return style.Render(content) + "\n"
	}

	// Expanded state — wrap body lines.
	var sb strings.Builder
	firstWrappedLine := true
	for _, line := range strings.Split(strings.TrimRight(body, "\n"), "\n") {
		wrapped := ansi.Hardwrap(ansi.Wordwrap(line, contentWidth, ""), contentWidth, true)
		for _, wl := range strings.Split(wrapped, "\n") {
			switch {
			case firstWrappedLine:
				content := "▾"
				if wl != "" {
					content += " " + wl
				}
				sb.WriteString(style.Render(content) + "\n")
				firstWrappedLine = false
			case wl != "":
				sb.WriteString(style.Render("  "+wl) + "\n")
			default:
				sb.WriteString("\n")
			}
		}
	}
	return sb.String()
}

func (b *contentBuffer) thinkingTextStyle() lipgloss.Style {
	return b.styles.FgDim.Italic(true)
}

func (b *contentBuffer) renderMarkdown(block string, isAssistant bool, width int) string {
	label := "user"
	if isAssistant {
		label = "assistant"
	}
	slot := b.glamour.slot(width)
	rendered, err := renderMarkdownBlock(markdownBlockParams{
		block:       block,
		width:       width,
		styles:      b.styles,
		styleSheet:  b.glamourStyleSheet,
		styleKey:    b.glamourStyleKey,
		renderer:    &slot.renderer,
		renderWidth: &slot.width,
	})
	if err != nil {
		b.lastRenderErr = fmt.Errorf("render markdown: %w", err)
		return b.styles.UserBg.Render(label + "> " + block)
	}
	return rendered
}

// markdownBlockParams bundles the arguments for renderMarkdownBlock.
type markdownBlockParams struct {
	block       string
	width       int
	styles      *theme.Styles
	styleSheet  glamour.TermRendererOption
	styleKey    string
	renderer    **glamour.TermRenderer
	renderWidth *int
}

// markdownMemo, when set, serves keyed renders from a cache. Tests install it in
// TestMain; production leaves it nil so every block renders.
var markdownMemo func(k markdownMemoKey, render func() (string, error)) (string, error)

// markdownMemoKey is the output identity of a keyed render. Output depends only
// on the glamour wrap width, the style sheet named by style, and the block.
type markdownMemoKey struct {
	width int
	style string
	block string
}

// renderMarkdownBlock goes through markdownMemo when p has a styleKey. An empty
// styleKey means the style sheet cannot be keyed, so the block always renders.
func renderMarkdownBlock(p markdownBlockParams) (string, error) {
	if markdownMemo != nil && p.styleKey != "" {
		key := markdownMemoKey{width: max(1, p.width-markdownRenderPadding), style: p.styleKey, block: p.block}
		return markdownMemo(key, func() (string, error) { return renderGlamourBlock(p) })
	}
	return renderGlamourBlock(p)
}

func renderGlamourBlock(p markdownBlockParams) (string, error) {
	targetWidth := max(1, p.width-markdownRenderPadding)
	if p.renderer != nil && *p.renderer != nil && p.renderWidth != nil && *p.renderWidth == targetWidth {
		rendered, err := (*p.renderer).Render(p.block)
		if err != nil {
			return p.styles.AssistantProse.Render("assistant> " + p.block), err
		}
		return rendered, nil
	}
	opts := []glamour.TermRendererOption{
		glamour.WithWordWrap(targetWidth),
		glamour.WithPreservedNewLines(),
	}
	if p.styleSheet != nil {
		opts = append([]glamour.TermRendererOption{p.styleSheet}, opts...)
	} else {
		opts = append([]glamour.TermRendererOption{glamour.WithStandardStyle("dark")}, opts...)
	}
	termRenderer, err := glamour.NewTermRenderer(opts...)
	if err != nil {
		return p.styles.AssistantProse.Render("assistant> " + p.block), err
	}
	if p.renderer != nil {
		*p.renderer = termRenderer
	}
	if p.renderWidth != nil {
		*p.renderWidth = targetWidth
	}
	rendered, err := termRenderer.Render(p.block)
	if err != nil {
		return p.styles.AssistantProse.Render("assistant> " + p.block), err
	}
	return rendered, nil
}
