package tui

import (
	"fmt"
	"strings"

	"charm.land/lipgloss/v2"

	"github.com/luispabon/steiner/internal/output"
	"github.com/luispabon/steiner/internal/toolpreview"
	"github.com/luispabon/steiner/internal/tui/theme"
)

func (b *contentBuffer) buildMutateLines(tc *toolCallSegment, width int) []string {
	if len(tc.toolPreview.MutateOperations) == 0 {
		return b.buildPlainLines(tc)
	}

	var lines []string

	// Result summary
	if tc.toolPreview.HunksApplied > 0 || tc.toolPreview.HunksFailed > 0 {
		summary := fmt.Sprintf("%d operations", len(tc.toolPreview.MutateOperations))
		summary += fmt.Sprintf(" · %d applied", tc.toolPreview.HunksApplied)
		if tc.toolPreview.HunksFailed > 0 {
			summary += fmt.Sprintf(" · %d failed", tc.toolPreview.HunksFailed)
		}
		lines = append(lines, b.styles.FgDim.Render(summary))
	}

	rule := b.styles.FgMute.Render(strings.Repeat("─", max(1, width-2)))

	for _, op := range tc.toolPreview.MutateOperations {
		lines = append(lines, "") // blank separator
		lines = append(lines, b.renderMutateOperation(op, rule, width)...)
	}

	return lines
}

func (b *contentBuffer) renderMutateOperation(op toolpreview.MutateOperation, rule string, width int) []string {
	switch op.Type {
	case "create", "write":
		return b.renderMutateWriteOp(op, rule)
	case "replace":
		return b.renderMutateReplaceOp(op, rule, width)
	case "delete_file":
		return b.renderMutateDeleteOp(op)
	case "move":
		return b.renderMutateMoveOp(op)
	}
	return nil
}

func (b *contentBuffer) renderMutateWriteOp(op toolpreview.MutateOperation, rule string) []string {
	badge := b.styles.Added.Render("A")
	if op.Type == "write" {
		badge = b.styles.Warn.Render("M")
	}
	header := badge + " " + b.styles.FgDim.Render(op.Path)
	lines := []string{header, rule}

	doc := output.FormatFilePreview(op.Path, op.Content)
	lines = append(lines, b.renderFilePreviewDocument(doc)...)
	lines = append(lines, rule)
	return lines
}

func (b *contentBuffer) renderMutateReplaceOp(op toolpreview.MutateOperation, rule string, width int) []string {
	badge := b.styles.Warn.Render("M")
	header := badge + " " + b.styles.FgDim.Render(op.Path)
	if op.StartLine > 0 {
		doc, ok := output.FormatEditDiffPreviewAtLine(op.Path, op.OldString, op.NewString, op.StartLine, 20)
		if ok {
			lines := []string{b.fitMutateReplaceHeader(header, op.MatchCount, width), rule}
			lines = append(lines, b.renderDiffPreviewDocument(doc, width)...)
			lines = append(lines, rule)
			return lines
		}
	}
	return b.renderMutatePairedReplace(op, header, rule)
}

// fitMutateReplaceHeader clips the numbered-path header to width while keeping
// a multi-match caption visible when the row has room for it.
func (b *contentBuffer) fitMutateReplaceHeader(header string, matchCount, width int) string {
	if matchCount <= 1 {
		return truncateRunes(header, width)
	}
	caption := b.styles.FgMute.Render(fmt.Sprintf(" × %d", matchCount))
	captionWidth := lipgloss.Width(caption)
	if width > captionWidth {
		header = truncateRunes(header, width-captionWidth)
	}
	return truncateRunes(header+caption, width)
}

func (b *contentBuffer) renderMutatePairedReplace(op toolpreview.MutateOperation, header, rule string) []string {
	removedBg, addedBg := mutateDiffStyles()
	lines := []string{header, rule}

	oldLines := strings.Split(op.OldString, "\n")
	newLines := strings.Split(op.NewString, "\n")
	maxLen := max(len(oldLines), len(newLines))
	for i := 0; i < maxLen; i++ {
		if i < len(oldLines) {
			lines = append(lines, removedBg.Render("- "+oldLines[i]))
		}
		if i < len(newLines) {
			lines = append(lines, addedBg.Render("+ "+newLines[i]))
		}
	}
	lines = append(lines, rule)
	return lines
}

func (b *contentBuffer) renderMutateDeleteOp(op toolpreview.MutateOperation) []string {
	badge := b.styles.Removed.Render("D")
	return []string{badge + " " + b.styles.FgDim.Render(op.Path)}
}

func (b *contentBuffer) renderMutateMoveOp(op toolpreview.MutateOperation) []string {
	badge := lipgloss.NewStyle().Foreground(lipgloss.Color(theme.ToolBlue)).Render("R")
	header := badge + " " + b.styles.FgDim.Render(op.From) + " " + b.styles.FgFaint.Render("→") + " " + b.styles.FgDim.Render(op.To)
	return []string{header}
}
