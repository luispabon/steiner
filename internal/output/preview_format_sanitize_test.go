package output

import "testing"

// requireNoControls fails the test when s contains a C0, DEL, or C1 control
// other than tab and newline.
func requireNoControls(t *testing.T, label, s string) {
	t.Helper()
	for _, r := range s {
		if r == '\n' || r == '\t' {
			continue
		}
		if r < 0x20 || r == 0x7f || (r >= 0x80 && r <= 0x9f) {
			t.Errorf("%s = %q, contains control %U", label, s, r)
			return
		}
	}
}

func TestFormatPreviewsSanitizePathAndText(t *testing.T) {
	t.Parallel()

	const path = "f\x1b]0;t\x07.go"
	editDiff, ok := FormatEditDiffPreviewAtLine(path, "a\x1b[31m\n", "b\r\n", 1, defaultPreviewLineLimit)
	if !ok {
		t.Fatal("FormatEditDiffPreviewAtLine() ok = false, want true")
	}
	docs := map[string]PreviewDocument{
		"file":      FormatFilePreview(path, "a\x1b[31mb\x1b[0m\r\nc\n"),
		"edit diff": editDiff,
	}
	for name, doc := range docs {
		if doc.Path != "f.go" {
			t.Errorf("%s Path = %q, want %q", name, doc.Path, "f.go")
		}
		if len(doc.Lines) == 0 {
			t.Errorf("%s Lines is empty", name)
		}
		for _, line := range doc.Lines {
			requireNoControls(t, name+" prefix", line.Prefix)
			for _, span := range line.Spans {
				requireNoControls(t, name+" span", span.Text)
			}
		}
	}
}
