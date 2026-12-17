package tui

import (
	"fmt"
	"strconv"
	"strings"

	"charm.land/lipgloss/v2"

	"github.com/luispabon/steiner/internal/output"
	"github.com/luispabon/steiner/internal/tui/theme"
)

func (b *contentBuffer) renderDiffPreviewDocument(doc output.PreviewDocument, width int) []string {
	lines := make([]string, 0, len(doc.Lines))
	start := max(1, doc.StartLine)
	oldLine, newLine := start, start
	gutterWidth := diffGutterWidth(doc)
	rule := lipgloss.NewStyle().Foreground(lipgloss.Color(theme.BorderSoft)).Render(strings.Repeat("─", max(1, width-2)))
	for _, line := range doc.Lines {
		switch line.Kind {
		case output.PreviewLineKindHeader:
			if strings.TrimSpace(line.Prefix) == "@@" {
				lines = append(lines, rule)
			}
		case output.PreviewLineKindContext:
			lines = append(lines, b.renderDiffRow(line, oldLine, " ", theme.Bg, gutterWidth, width))
			oldLine++
			newLine++
		case output.PreviewLineKindRemoved:
			lines = append(lines, b.renderDiffRow(line, oldLine, "-", theme.DiffRemovedBg, gutterWidth, width))
			oldLine++
		case output.PreviewLineKindAdded:
			lines = append(lines, b.renderDiffRow(line, newLine, "+", theme.DiffAddedBg, gutterWidth, width))
			newLine++
		case output.PreviewLineKindTruncated:
			lines = append(lines, b.styles.FgMute.Render(truncateRunes("… output truncated", width)))
		default:
			lines = append(lines, truncateRunes(b.renderPreviewLine(line), width))
		}
	}
	return lines
}

// diffGutterWidth sizes the line-number gutter for the largest line number the
// document renders, with a floor of four digits.
func diffGutterWidth(doc output.PreviewDocument) int {
	start := max(1, doc.StartLine)
	oldRows, newRows := 0, 0
	for _, line := range doc.Lines {
		switch line.Kind {
		case output.PreviewLineKindContext:
			oldRows++
			newRows++
		case output.PreviewLineKindRemoved:
			oldRows++
		case output.PreviewLineKindAdded:
			newRows++
		}
	}
	maxLine := max(start, start+max(oldRows, newRows)-1)
	return max(4, len(strconv.Itoa(maxLine)))
}

func (b *contentBuffer) renderDiffRow(line output.PreviewLine, lineNo int, sign string, bgColor string, gutterWidth int, width int) string {
	lineNoStr := b.styles.FgMute.Render(fmt.Sprintf("%*d", gutterWidth, lineNo))
	var signStr string
	switch sign {
	case "+":
		signStr = b.styles.Added.Render("+")
	case "-":
		signStr = b.styles.Removed.Render("-")
	default:
		signStr = b.styles.FgMute.Render(" ")
	}
	bg := lipgloss.NewStyle().Background(lipgloss.Color(bgColor))

	var sb strings.Builder
	sb.WriteString(bg.Render(lineNoStr + " " + signStr + " "))
	for _, span := range line.Spans {
		rendered := b.renderPreviewSpan(span)
		if rendered == "" {
			continue
		}
		sb.WriteString(bg.Render(rendered))
	}
	return truncateRunes(sb.String(), width)
}

func mutateDiffStyles() (removed, added lipgloss.Style) {
	added = lipgloss.NewStyle().
		Background(lipgloss.Color(theme.DiffAddedBg)).
		Foreground(lipgloss.Color(theme.Added))
	removed = lipgloss.NewStyle().
		Background(lipgloss.Color(theme.DiffRemovedBg)).
		Foreground(lipgloss.Color(theme.Removed))
	return removed, added
}
