package output

import (
	"fmt"
	"strconv"
	"strings"
)

func previewDocumentForToolPayload(preview ToolPreview) (PreviewDocument, bool) {
	switch preview.Kind {
	case ToolPreviewKindReadFile:
		doc := FormatFilePreview(preview.Path, normalizeReadPreviewContents(preview.Contents, 0))
		doc.StartLine = preview.StartLine
		return doc, true
	case ToolPreviewKindFetchURL:
		return FormatFilePreviewWithLanguage(preview.Path, preview.Language, preview.Contents), true
	case ToolPreviewKindWebSearch:
		return FormatFilePreviewWithLanguage(preview.Path, preview.Language, preview.Contents), true
	default:
		return PreviewDocument{}, false
	}
}

func normalizeReadPreviewContents(contents string, startLine int) string {
	if contents == "" {
		return contents
	}

	lines := strings.Split(contents, "\n")
	if startLine > 0 {
		current := startLine
		for _, line := range lines {
			if strings.TrimSpace(line) == "" {
				continue
			}
			if !hasReadLineNumberPrefixForLine(line, current) {
				return contents
			}
			current++
		}
		return stripReadPreviewContents(lines, startLine)
	}

	hasNumberedPrefix := false
	for _, line := range lines {
		if strings.TrimSpace(line) == "" {
			continue
		}
		if !hasReadLineNumberPrefix(line) {
			return contents
		}
		hasNumberedPrefix = true
	}
	if !hasNumberedPrefix {
		return contents
	}
	return stripReadPreviewContents(lines, 1)
}

func stripReadPreviewContents(lines []string, startLine int) string {
	out := make([]string, len(lines))
	current := startLine
	for i, line := range lines {
		out[i] = stripReadLineNumberPrefixForLine(line, current)
		current++
	}
	return strings.Join(out, "\n")
}

func hasReadLineNumberPrefix(line string) bool {
	i := 0
	for i < len(line) && (line[i] == ' ' || line[i] == '\t') {
		i++
	}
	start := i
	for i < len(line) && line[i] >= '0' && line[i] <= '9' {
		i++
	}
	if i == start {
		return false
	}
	return i < len(line) && (line[i] == ' ' || line[i] == '\t' || strings.HasPrefix(line[i:], "│"))
}

func hasReadLineNumberPrefixForLine(line string, lineNumber int) bool {
	prefix := strconv.Itoa(lineNumber)
	i := 0
	for i < len(line) && (line[i] == ' ' || line[i] == '\t') {
		i++
	}
	if !strings.HasPrefix(line[i:], prefix) {
		return false
	}
	i += len(prefix)
	return i == len(line) || line[i] == ' ' || line[i] == '\t' || strings.HasPrefix(line[i:], "│")
}

func stripReadLineNumberPrefixForLine(line string, lineNumber int) string {
	prefix := strconv.Itoa(lineNumber)
	i := 0
	for i < len(line) && (line[i] == ' ' || line[i] == '\t') {
		i++
	}
	if strings.HasPrefix(line[i:], prefix) {
		i += len(prefix)
	}
	if strings.HasPrefix(line[i:], "│") {
		i += len("│")
	} else if i < len(line) && (line[i] == ' ' || line[i] == '\t') {
		i++
	}
	return line[i:]
}

func (r *PlainRenderer) renderPreviewDocumentLocked(preview ToolPreview, doc PreviewDocument) {
	if doc.Kind == "" {
		return
	}
	if caption := renderPreviewCaption(preview, doc); caption != "" {
		r.writeStringLocked(r.decorate(ChannelStatus, "  "+caption) + "\n")
	}
	for _, line := range doc.Lines {
		if doc.Kind == PreviewFormatKindEditDiff && line.Kind == PreviewLineKindHeader {
			switch strings.TrimSpace(line.Prefix) {
			case "---", "+++":
				continue
			}
		}
		if text := renderPreviewLineText(line); text != "" {
			r.writeStringLocked(r.decorate(renderPreviewChannel(line), "  "+text) + "\n")
		}
	}
}

func previewDocumentLineCount(doc PreviewDocument) int {
	count := 0
	for _, line := range doc.Lines {
		switch line.Kind {
		case PreviewLineKindText, PreviewLineKindContext, PreviewLineKindAdded, PreviewLineKindRemoved:
			count++
		}
	}
	return count
}

func renderPreviewLineText(line PreviewLine) string {
	prefix := strings.TrimSpace(line.Prefix)
	text := previewContentText(line)
	if line.Kind == PreviewLineKindHeader {
		text = strings.TrimSpace(text)
	}
	switch {
	case prefix == "":
		return text
	case text == "":
		return prefix
	default:
		return prefix + " " + text
	}
}

func previewContentText(line PreviewLine) string {
	var b strings.Builder
	for _, span := range line.Spans {
		b.WriteString(span.Text)
	}
	return b.String()
}

func renderPreviewChannel(line PreviewLine) Channel {
	switch line.Kind {
	case PreviewLineKindAdded:
		return ChannelApproval
	case PreviewLineKindRemoved:
		return ChannelError
	case PreviewLineKindHeader, PreviewLineKindTruncated:
		return ChannelStatus
	case PreviewLineKindContext, PreviewLineKindText:
		return ChannelTool
	default:
		return ChannelStatus
	}
}

// CountPreviewChanges counts added and removed lines in a diff preview document.
func CountPreviewChanges(doc PreviewDocument) (adds, removes int) {
	for _, line := range doc.Lines {
		switch line.Kind {
		case PreviewLineKindAdded:
			adds++
		case PreviewLineKindRemoved:
			removes++
		}
	}
	return adds, removes
}

func renderPreviewCaption(preview ToolPreview, doc PreviewDocument) string {
	switch doc.Kind {
	case PreviewFormatKindFile:
		label := "file preview"
		switch preview.Kind {
		case ToolPreviewKindReadFile:
			label = "read file preview"
			if doc.StartLine > 1 {
				lineCount := previewDocumentLineCount(doc)
				return fmt.Sprintf("%s · %s · lines %d–%d", doc.Path, label, doc.StartLine, doc.StartLine+lineCount-1)
			}
		case ToolPreviewKindFetchURL:
			label = "fetched page preview"
		case ToolPreviewKindWebSearch:
			if preview.Returned >= 0 {
				return fmt.Sprintf("search results - %d results", preview.Returned)
			}
			return "search results"
		}
		if doc.Path != "" {
			return fmt.Sprintf("%s · %s · %d lines", doc.Path, label, previewDocumentLineCount(doc))
		}
		return fmt.Sprintf("%s · %d lines", label, previewDocumentLineCount(doc))
	case PreviewFormatKindEditDiff:
		added, removed := CountPreviewChanges(doc)
		label := "edit diff"
		if doc.Path != "" {
			return fmt.Sprintf("%s · %s · +%d/-%d", doc.Path, label, added, removed)
		}
		return fmt.Sprintf("%s · +%d/-%d", label, added, removed)
	default:
		return ""
	}
}
