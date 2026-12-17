package output

import (
	"strings"
	"testing"

	"github.com/alecthomas/chroma/v2"
)

func TestDetectPreviewSyntax(t *testing.T) {
	tests := []struct {
		name      string
		path      string
		contents  string
		wantLang  string
		wantLexer string
	}{
		{
			name: "filename first",
			path: "main.py",
			contents: `package main
func main() {}
`,
			wantLang:  "python",
			wantLexer: "Python",
		},
		{
			name: "content analysis fallback",
			path: "snippet",
			contents: `package main
import "fmt"

func main() {
	fmt.Println("hi")
}
`,
			wantLang:  "go",
			wantLexer: "Go",
		},
		{
			name:      "binary-ish fallback",
			path:      "snippet.bin",
			contents:  "abc\x00def",
			wantLang:  "plain",
			wantLexer: "fallback",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := DetectPreviewSyntax(tt.path, tt.contents)
			if got.Language != tt.wantLang {
				t.Fatalf("DetectPreviewSyntax().Language = %q, want %q", got.Language, tt.wantLang)
			}
			if got.Lexer == nil || got.Lexer.Config() == nil {
				t.Fatalf("DetectPreviewSyntax().Lexer is nil")
			}
			if gotLexer := got.Lexer.Config().Name; gotLexer != tt.wantLexer {
				t.Fatalf("DetectPreviewSyntax().Lexer.Config().Name = %q, want %q", gotLexer, tt.wantLexer)
			}
		})
	}
}

func TestFormatFilePreview(t *testing.T) {
	got := FormatFilePreview("main.go", `package main
func main() {
	fmt.Println("hi")
}
`)

	if got.Kind != PreviewFormatKindFile {
		t.Fatalf("Kind = %q, want %q", got.Kind, PreviewFormatKindFile)
	}
	if got.Language != "go" {
		t.Fatalf("Language = %q, want go", got.Language)
	}
	if got.Truncated {
		t.Fatalf("Truncated = true, want false")
	}
	if len(got.Lines) != 4 {
		t.Fatalf("len(Lines) = %d, want 4", len(got.Lines))
	}
	if got.Lines[0].Kind != PreviewLineKindText {
		t.Fatalf("first line kind = %q, want %q", got.Lines[0].Kind, PreviewLineKindText)
	}
	if got.Lines[0].Prefix != "" {
		t.Fatalf("first line prefix = %q, want empty", got.Lines[0].Prefix)
	}
	if text := previewLineText(got.Lines[0]); text != "package main" {
		t.Fatalf("first line text = %q, want %q", text, "package main")
	}
	if !lineHasHighlightedSpan(got.Lines[1]) {
		t.Fatalf("expected highlighted spans on line 2")
	}
}

func TestFormatEditDiffPreviewAtLine(t *testing.T) {
	got, ok := FormatEditDiffPreviewAtLine("main.go", `package main
fmt.Println("old")
`, `package main
fmt.Println("new")
`, 1, 20)
	if !ok {
		t.Fatal("FormatEditDiffPreviewAtLine() ok = false, want true")
	}

	if got.Kind != PreviewFormatKindEditDiff {
		t.Fatalf("Kind = %q, want %q", got.Kind, PreviewFormatKindEditDiff)
	}
	if got.Language != "go" {
		t.Fatalf("Language = %q, want go", got.Language)
	}
	if got.Truncated {
		t.Fatalf("Truncated = true, want false")
	}
	if len(got.Lines) != 6 {
		t.Fatalf("len(Lines) = %d, want 6", len(got.Lines))
	}
	if got.Lines[0].Prefix != "---" || previewLineText(got.Lines[0]) != "main.go" {
		t.Fatalf("first header line = %#v, want --- main.go", got.Lines[0])
	}
	if got.Lines[1].Prefix != "+++" || previewLineText(got.Lines[1]) != "main.go" {
		t.Fatalf("second header line = %#v, want +++ main.go", got.Lines[1])
	}
	if got.Lines[2].Prefix != "@@" {
		t.Fatalf("hunk header prefix = %q, want @@", got.Lines[2].Prefix)
	}
	if text := previewLineText(got.Lines[2]); text != " -1,2 +1,2 " {
		t.Fatalf("hunk header text = %q, want %q", text, " -1,2 +1,2 ")
	}
	if got.StartLine != 1 {
		t.Fatalf("StartLine = %d, want 1", got.StartLine)
	}
	if got.Lines[3].Prefix != " " || previewLineText(got.Lines[3]) != "package main" {
		t.Fatalf("context line = %#v, want visible context line", got.Lines[3])
	}
	if got.Lines[4].Prefix != "-" || previewLineText(got.Lines[4]) != `fmt.Println("old")` {
		t.Fatalf("removed line = %#v, want removed payload only", got.Lines[4])
	}
	if got.Lines[5].Prefix != "+" || previewLineText(got.Lines[5]) != `fmt.Println("new")` {
		t.Fatalf("added line = %#v, want added payload only", got.Lines[5])
	}
}

func TestFormatEditDiffPreviewAtLineStart(t *testing.T) {
	tests := []struct {
		name       string
		startLine  int
		wantStart  int
		wantHeader string
	}{
		{name: "explicit start", startLine: 42, wantStart: 42, wantHeader: " -42,1 +42,1 "},
		{name: "zero start clamps to one", startLine: 0, wantStart: 1, wantHeader: " -1,1 +1,1 "},
		{name: "negative start clamps to one", startLine: -5, wantStart: 1, wantHeader: " -1,1 +1,1 "},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, ok := FormatEditDiffPreviewAtLine("main.go", "Old\n", "New\n", tt.startLine, 20)
			if !ok {
				t.Fatal("FormatEditDiffPreviewAtLine() ok = false, want true")
			}
			if got.StartLine != tt.wantStart {
				t.Fatalf("StartLine = %d, want %d", got.StartLine, tt.wantStart)
			}
			if text := previewLineText(got.Lines[2]); text != tt.wantHeader {
				t.Fatalf("hunk header text = %q, want %q", text, tt.wantHeader)
			}
		})
	}
}

func TestFormatEditDiffPreviewAtLineTruncatesWithStartLine(t *testing.T) {
	got, ok := FormatEditDiffPreviewAtLine("main.go", "Old\n", "New\n", 42, 2)
	if !ok {
		t.Fatal("FormatEditDiffPreviewAtLine() ok = false, want true")
	}
	if !got.Truncated {
		t.Fatal("Truncated = false, want true")
	}
	if got.StartLine != 42 {
		t.Fatalf("StartLine = %d, want 42", got.StartLine)
	}
}

func TestFormatEditDiffPreviewAtLineRejectsOversizeInputs(t *testing.T) {
	fitsLines := strings.Repeat("line\n", 3)
	oversizeBytes := strings.Repeat("x", editDiffMaxBytes+1)
	oversizeLines := strings.Repeat("line\n", editDiffMaxLines+1)
	tests := []struct {
		name   string
		before string
		after  string
	}{
		{name: "before over bytes", before: oversizeBytes, after: fitsLines},
		{name: "after over bytes", before: fitsLines, after: oversizeBytes},
		{name: "before over lines", before: oversizeLines, after: fitsLines},
		{name: "after over lines", before: fitsLines, after: oversizeLines},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			doc, ok := FormatEditDiffPreviewAtLine("main.go", tt.before, tt.after, 1, 20)
			if ok {
				t.Fatal("FormatEditDiffPreviewAtLine() ok = true, want false")
			}
			if doc.Kind != "" || len(doc.Lines) != 0 || doc.StartLine != 0 {
				t.Fatalf("doc = %#v, want zero PreviewDocument", doc)
			}
		})
	}
}

func TestEditDiffWithinLineBounds(t *testing.T) {
	tests := []struct {
		name     string
		oldLines int
		newLines int
		want     bool
	}{
		{name: "at cap", oldLines: editDiffMaxLines, newLines: editDiffMaxLines, want: true},
		{name: "empty side", oldLines: 0, newLines: editDiffMaxLines, want: true},
		{name: "over product", oldLines: editDiffMaxLines + 1, newLines: editDiffMaxLines, want: false},
		{name: "over product reversed", oldLines: editDiffMaxLines, newLines: editDiffMaxLines + 1, want: false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := editDiffWithinLineBounds(tt.oldLines, tt.newLines); got != tt.want {
				t.Fatalf("editDiffWithinLineBounds(%d, %d) = %v, want %v", tt.oldLines, tt.newLines, got, tt.want)
			}
		})
	}
}

func TestFormatEditDiffPreviewTrimsSharedMarkdownHeadingPrefix(t *testing.T) {
	got, ok := FormatEditDiffPreviewAtLine("POEM.md", "# The Quiet Code\n\nOld body\n", "# The Quiet Code\n\nNew body\n", 1, 20)
	if !ok {
		t.Fatal("FormatEditDiffPreviewAtLine() ok = false, want true")
	}

	if got.Kind != PreviewFormatKindEditDiff {
		t.Fatalf("Kind = %q, want %q", got.Kind, PreviewFormatKindEditDiff)
	}
	if got.Language != "markdown" {
		t.Fatalf("Language = %q, want markdown", got.Language)
	}
	if len(got.Lines) != 6 {
		t.Fatalf("len(Lines) = %d, want 6", len(got.Lines))
	}
	if got.StartLine != 2 {
		t.Fatalf("StartLine = %d, want 2 after shared heading trim", got.StartLine)
	}
	if text := previewLineText(got.Lines[2]); text != " -2,2 +2,2 " {
		t.Fatalf("hunk header text = %q, want %q", text, " -2,2 +2,2 ")
	}
	if got.Lines[3].Prefix != " " || previewLineText(got.Lines[3]) != "" {
		t.Fatalf("context line = %#v, want blank context after trimmed heading", got.Lines[3])
	}
	if got.Lines[4].Prefix != "-" || previewLineText(got.Lines[4]) != "Old body" {
		t.Fatalf("removed line = %#v, want Old body", got.Lines[4])
	}
	if got.Lines[5].Prefix != "+" || previewLineText(got.Lines[5]) != "New body" {
		t.Fatalf("added line = %#v, want New body", got.Lines[5])
	}
}

func TestFormatEditDiffPreviewMarkdownTrimAdvancesExplicitStart(t *testing.T) {
	got, ok := FormatEditDiffPreviewAtLine("POEM.md", "# The Quiet Code\n\nOld body\n", "# The Quiet Code\n\nNew body\n", 42, 20)
	if !ok {
		t.Fatal("FormatEditDiffPreviewAtLine() ok = false, want true")
	}
	if got.StartLine != 43 {
		t.Fatalf("StartLine = %d, want 43 after shared heading trim", got.StartLine)
	}
	if text := previewLineText(got.Lines[2]); text != " -43,2 +43,2 " {
		t.Fatalf("hunk header text = %q, want %q", text, " -43,2 +43,2 ")
	}
	if got.Lines[4].Prefix != "-" || previewLineText(got.Lines[4]) != "Old body" {
		t.Fatalf("removed line = %#v, want Old body", got.Lines[4])
	}
	if got.Lines[5].Prefix != "+" || previewLineText(got.Lines[5]) != "New body" {
		t.Fatalf("added line = %#v, want New body", got.Lines[5])
	}
}

func TestFormatFilePreviewTruncates(t *testing.T) {
	got := FormatFilePreview("notes.txt", strings.Repeat("line\n", defaultPreviewLineLimit+2))

	if !got.Truncated {
		t.Fatalf("Truncated = false, want true")
	}
	if len(got.Lines) != defaultPreviewLineLimit+1 {
		t.Fatalf("len(Lines) = %d, want %d", len(got.Lines), defaultPreviewLineLimit+1)
	}
	last := got.Lines[defaultPreviewLineLimit]
	if last.Kind != PreviewLineKindTruncated {
		t.Fatalf("truncation line kind = %q, want %q", last.Kind, PreviewLineKindTruncated)
	}
	if last.Prefix != "…" {
		t.Fatalf("truncation line prefix = %q, want ellipsis", last.Prefix)
	}
}

func previewLineText(line PreviewLine) string {
	var b strings.Builder
	for _, span := range line.Spans {
		b.WriteString(span.Text)
	}
	return b.String()
}

func lineHasHighlightedSpan(line PreviewLine) bool {
	for _, span := range line.Spans {
		if span.Type != chroma.Text {
			return true
		}
	}
	return false
}
