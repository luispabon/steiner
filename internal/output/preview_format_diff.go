package output

import (
	"fmt"
	"strings"

	"github.com/alecthomas/chroma/v2"
	"github.com/alecthomas/chroma/v2/lexers"

	"github.com/luispabon/steiner/internal/toolpreview"
)

// FormatFilePreview formats file contents using the default preview line limit.
func FormatFilePreview(path, contents string) PreviewDocument {
	return formatFilePreviewWithLimit(path, contents, defaultPreviewLineLimit)
}

// FormatFilePreviewWithLanguage formats file contents with an explicit language hint.
func FormatFilePreviewWithLanguage(path, language, contents string) PreviewDocument {
	return formatFilePreviewWithLimitAndLanguage(path, language, contents, defaultPreviewLineLimit)
}

func formatFilePreviewWithLimitAndLanguage(path, language, contents string, lineLimit int) PreviewDocument {
	path = toolpreview.SanitizeDisplayText(path)
	var lexer chroma.Lexer
	if language != "" && language != "plain" {
		if l := lexers.Get(language); l != nil {
			lexer = chroma.Coalesce(l)
		}
	}
	if lexer == nil {
		syntax := DetectPreviewSyntax(path, contents)
		lexer = syntax.Lexer
		language = syntax.Language
	}
	lines, truncated := formatHighlightedText(contents, lexer, PreviewLineKindText, lineLimit)
	if truncated {
		lines = append(lines, truncationLine(lineLimit))
	}
	return PreviewDocument{
		Kind:      PreviewFormatKindFile,
		Path:      path,
		Language:  language,
		Lines:     lines,
		Truncated: truncated,
		LineLimit: lineLimit,
	}
}

// FormatEditDiffPreviewAtLine formats an edit diff using the provided preview
// line limit, with the diff starting at startLine (1-based; values below 1 are
// treated as 1). It returns ok false, without computing a diff, when either
// side exceeds the edit diff bounds: 64 KiB of normalized text, 200 lines, or
// 40000 old-by-new line pairs.
func FormatEditDiffPreviewAtLine(path, before, after string, startLine, lineLimit int) (PreviewDocument, bool) {
	return formatEditDiffPreviewWithLimit(path, before, after, startLine, lineLimit)
}

func formatFilePreviewWithLimit(path, contents string, lineLimit int) PreviewDocument {
	path = toolpreview.SanitizeDisplayText(path)
	syntax := DetectPreviewSyntax(path, contents)
	lines, truncated := formatHighlightedText(contents, syntax.Lexer, PreviewLineKindText, lineLimit)
	if truncated {
		lines = append(lines, truncationLine(lineLimit))
	}
	return PreviewDocument{
		Kind:      PreviewFormatKindFile,
		Path:      path,
		Language:  syntax.Language,
		Lines:     lines,
		Truncated: truncated,
		LineLimit: lineLimit,
	}
}

func formatEditDiffPreviewWithLimit(path, before, after string, startLine, lineLimit int) (PreviewDocument, bool) {
	path = toolpreview.SanitizeDisplayText(path)
	if startLine < 1 {
		startLine = 1
	}
	beforeLines, afterLines, ok := editDiffLines(before, after)
	if !ok {
		return PreviewDocument{}, false
	}

	syntax := DetectPreviewSyntax(path, firstNonEmpty(after, before))
	if syntax.Language == "markdown" {
		trimmedBefore, trimmedAfter := trimSharedMarkdownHeadingPrefix(beforeLines, afterLines)
		startLine += len(beforeLines) - len(trimmedBefore)
		beforeLines, afterLines = trimmedBefore, trimmedAfter
	}

	return buildEditDiffPreview(path, syntax, beforeLines, afterLines, startLine, lineLimit), true
}

func editDiffLines(before, after string) (beforeLines, afterLines []string, ok bool) {
	beforeText := normalizePreviewText(before)
	afterText := normalizePreviewText(after)
	if len(beforeText) > editDiffMaxBytes || len(afterText) > editDiffMaxBytes {
		return nil, nil, false
	}
	beforeLines = splitPreviewLines(beforeText)
	afterLines = splitPreviewLines(afterText)
	if len(beforeLines) > editDiffMaxLines || len(afterLines) > editDiffMaxLines ||
		!editDiffWithinLineBounds(len(beforeLines), len(afterLines)) {
		return nil, nil, false
	}
	return beforeLines, afterLines, true
}

func buildEditDiffPreview(path string, syntax PreviewSyntax, beforeLines, afterLines []string, startLine, lineLimit int) PreviewDocument {
	lines := make([]PreviewLine, 0, 8)
	appendLine := func(line PreviewLine) bool { return appendPreviewLine(&lines, line, lineLimit) }
	truncated := func() PreviewDocument {
		return truncatedDiffPreview(path, syntax.Language, lines, startLine, lineLimit)
	}

	if !appendLine(newHeaderLine("---", path)) {
		return truncated()
	}
	if !appendLine(newHeaderLine("+++", path)) {
		return truncated()
	}

	oldRange := previewRangeSpec(startLine, len(beforeLines))
	newRange := previewRangeSpec(startLine, len(afterLines))
	hunkHeader := PreviewLine{
		Kind:   PreviewLineKindHeader,
		Prefix: "@@",
		Spans: []PreviewSpan{
			{Type: chroma.Text, Text: fmt.Sprintf(" -%s +%s ", oldRange, newRange)},
		},
	}
	if !appendLine(hunkHeader) {
		return truncated()
	}

	for _, op := range diffLineOps(beforeLines, afterLines) {
		line := formatDiffPreviewLine(op, syntax.Lexer)
		if !appendLine(line) {
			return truncated()
		}
	}

	return PreviewDocument{
		Kind:      PreviewFormatKindEditDiff,
		Path:      path,
		Language:  syntax.Language,
		Lines:     lines,
		Truncated: false,
		LineLimit: lineLimit,
		StartLine: startLine,
	}
}

func appendPreviewLine(lines *[]PreviewLine, line PreviewLine, lineLimit int) bool {
	if lineLimit >= 0 && len(*lines) >= lineLimit {
		return false
	}
	*lines = append(*lines, line)
	return true
}

func truncatedDiffPreview(path, language string, lines []PreviewLine, startLine, lineLimit int) PreviewDocument {
	lines = append(lines, truncationLine(lineLimit))
	return PreviewDocument{Kind: PreviewFormatKindEditDiff, Path: path, Language: language, Lines: lines, Truncated: true, LineLimit: lineLimit, StartLine: startLine}
}

func formatDiffPreviewLine(op diffOp, lexer chroma.Lexer) PreviewLine {
	switch op.kind {
	case diffOpEqual:
		return highlightedLine(PreviewLineKindContext, " ", lexer, op.before)
	case diffOpDelete:
		return highlightedLine(PreviewLineKindRemoved, "-", lexer, op.before)
	case diffOpInsert:
		return highlightedLine(PreviewLineKindAdded, "+", lexer, op.after)
	default:
		return PreviewLine{}
	}
}

func trimSharedMarkdownHeadingPrefix(before, after []string) ([]string, []string) {
	if len(before) == 0 || len(after) == 0 {
		return before, after
	}
	if before[0] != after[0] {
		return before, after
	}
	if !strings.HasPrefix(strings.TrimSpace(before[0]), "#") {
		return before, after
	}
	return before[1:], after[1:]
}

const (
	// editDiffMaxBytes bounds each side of an edit diff after normalization.
	editDiffMaxBytes = 64 * 1024
	// editDiffMaxLines bounds each side of an edit diff by line count.
	editDiffMaxLines = 200
	// editDiffMaxLCSProduct bounds old lines times new lines, the size of the
	// LCS table. The per-side line caps imply it (200*200); it stays as a guard
	// in case one cap changes without the other.
	editDiffMaxLCSProduct = 40000
)

// editDiffWithinLineBounds reports whether an LCS table for oldLines and
// newLines stays within editDiffMaxLCSProduct.
func editDiffWithinLineBounds(oldLines, newLines int) bool {
	return oldLines*newLines <= editDiffMaxLCSProduct
}

type diffOpKind int

const (
	diffOpEqual diffOpKind = iota
	diffOpDelete
	diffOpInsert
)

type diffOp struct {
	kind   diffOpKind
	before string
	after  string
}

type diffCell struct {
	length int
}

func diffLineOps(before, after []string) []diffOp {
	table := buildDiffTable(before, after)
	return walkDiffOps(before, after, table)
}

func buildDiffTable(before, after []string) [][]diffCell {
	table := make([][]diffCell, len(before)+1)
	for i := range table {
		table[i] = make([]diffCell, len(after)+1)
	}

	for i := len(before) - 1; i >= 0; i-- {
		for j := len(after) - 1; j >= 0; j-- {
			switch {
			case before[i] == after[j]:
				table[i][j] = diffCell{length: table[i+1][j+1].length + 1}
			case table[i+1][j].length >= table[i][j+1].length:
				table[i][j] = diffCell{length: table[i+1][j].length}
			default:
				table[i][j] = diffCell{length: table[i][j+1].length}
			}
		}
	}
	return table
}

func walkDiffOps(before, after []string, table [][]diffCell) []diffOp {
	ops := make([]diffOp, 0, len(before)+len(after))
	for i, j := 0, 0; i < len(before) || j < len(after); {
		if i < len(before) && j < len(after) && before[i] == after[j] {
			ops = append(ops, diffOp{kind: diffOpEqual, before: before[i], after: after[j]})
			i++
			j++
			continue
		}
		if i < len(before) && (j == len(after) || table[i+1][j].length >= table[i][j+1].length) {
			ops = append(ops, diffOp{kind: diffOpDelete, before: before[i]})
			i++
			continue
		}
		if j < len(after) {
			ops = append(ops, diffOp{kind: diffOpInsert, after: after[j]})
			j++
		}
	}
	return ops
}

func splitPreviewLines(text string) []string {
	normalized := normalizePreviewText(text)
	if normalized == "" {
		return nil
	}
	return strings.Split(strings.TrimSuffix(normalized, "\n"), "\n")
}

func normalizePreviewText(text string) string {
	if text == "" {
		return ""
	}
	return toolpreview.SanitizeDisplayText(strings.ReplaceAll(text, "\r\n", "\n"))
}

func isBinaryLike(text string) bool {
	return strings.IndexByte(text, 0) >= 0
}

func firstNonEmpty(values ...string) string {
	for _, value := range values {
		if strings.TrimSpace(value) != "" {
			return value
		}
	}
	return ""
}

func previewRangeSpec(start, lines int) string {
	if start < 1 {
		start = 1
	}
	if lines < 1 {
		lines = 1
	}
	return fmt.Sprintf("%d,%d", start, lines)
}

func previewCapacity(lineLimit int) int {
	if lineLimit < 0 {
		return 0
	}
	return min(lineLimit, defaultPreviewLineLimit)
}
