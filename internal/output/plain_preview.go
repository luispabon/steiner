package output

import (
	"fmt"
	"strings"

	"github.com/luispabon/steiner/internal/toolpreview"
)

func previewDocumentForToolPayload(preview toolpreview.Preview) (PreviewDocument, bool) {
	switch preview.Kind {
	case toolpreview.KindReadFile:
		doc := FormatFilePreview(preview.Path, toolpreview.NormalizeReadContents(preview.Contents, 0))
		doc.StartLine = preview.StartLine
		return doc, true
	case toolpreview.KindFetchURL:
		return FormatFilePreviewWithLanguage(preview.Path, preview.Language, preview.Contents), true
	case toolpreview.KindWebSearch:
		return FormatFilePreviewWithLanguage(preview.Path, preview.Language, preview.Contents), true
	default:
		return PreviewDocument{}, false
	}
}

func (r *PlainRenderer) renderPreviewDocumentLocked(preview toolpreview.Preview, doc PreviewDocument) {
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

func renderPreviewCaption(preview toolpreview.Preview, doc PreviewDocument) string {
	switch doc.Kind {
	case PreviewFormatKindFile:
		label := "file preview"
		switch preview.Kind {
		case toolpreview.KindReadFile:
			label = "read file preview"
			if doc.StartLine > 1 {
				lineCount := previewDocumentLineCount(doc)
				return fmt.Sprintf("%s · %s · lines %d–%d", doc.Path, label, doc.StartLine, doc.StartLine+lineCount-1)
			}
		case toolpreview.KindFetchURL:
			label = "fetched page preview"
		case toolpreview.KindWebSearch:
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
