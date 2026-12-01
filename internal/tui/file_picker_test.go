package tui

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"

	tea "charm.land/bubbletea/v2"

	"github.com/luispabon/steiner/internal/filesearch"
)

func TestFilePickerOverlay_NewClose(t *testing.T) {
	t.Parallel()
	s := testStyles("#ff0000")
	f := newFilePickerOverlay(s)
	if f.IsOpen() {
		t.Fatal("expected picker to start closed")
	}

	f = f.Open(filePickerFixtureDir(t))
	if !f.IsOpen() {
		t.Fatal("expected picker to be open after Open()")
	}
	if f.indexed != 0 || len(f.candidates) != 0 {
		t.Fatal("expected Open to start with no index state and no rows")
	}

	f = f.Close()
	if f.IsOpen() {
		t.Fatal("expected picker to be closed after Close()")
	}
}

func TestFilePickerOverlay_ViewEmpty(t *testing.T) {
	t.Parallel()
	s := testStyles("#ff0000")
	f := newFilePickerOverlay(s)
	view := stripANSI(f.View())
	if view != "" {
		t.Fatal("expected empty view when closed")
	}
}

func TestFilePickerOverlay_ViewNonEmpty(t *testing.T) {
	t.Parallel()
	s := testStyles("#ff0000")
	f := newFilePickerOverlay(s)
	f.width = 80
	f.height = 24
	f = f.Open(filePickerFixtureDir(t))
	if !f.IsOpen() {
		t.Fatal("expected picker to be open")
	}
	view := stripANSI(f.View())
	if view == "" {
		t.Fatal("expected non-empty view when open")
	}
}

func TestFilePickerOverlay_ApplyIndexRecordsStatus(t *testing.T) {
	t.Parallel()
	f := newFilePickerOverlay(testStyles("#ff0000")).Open("root")
	f = f.applyIndex(filesearch.Snapshot{Items: make([]filesearch.Item, 12), Scanning: true, Truncated: true})
	if f.indexed != 12 || !f.scanning || !f.truncated {
		t.Fatalf("index state = %d/%t/%t, want 12/true/true", f.indexed, f.scanning, f.truncated)
	}
}

func TestFilePickerOverlay_ApplyResultsKeepsHighlightedPath(t *testing.T) {
	t.Parallel()
	f := newFilePickerOverlay(testStyles("#ff0000")).Open("root")
	f = f.applyResults("a", []string{"alpha", "beta", "gamma"}, 3)
	f.selection = 2
	f = f.applyResults("a", []string{"alpha", "gamma"}, 2)
	if got := f.highlightedPath(); got != "gamma" {
		t.Fatalf("highlighted = %q, want gamma (kept across a refresh)", got)
	}

	f = f.applyResults("b", []string{"beta"}, 1)
	if f.selection != 0 {
		t.Fatalf("selection = %d, want 0 when the highlighted path is gone", f.selection)
	}
}

func TestFilePickerOverlay_StatusHeaderText(t *testing.T) {
	t.Parallel()
	f := newFilePickerOverlay(testStyles("#ff0000")).Open("root")
	f.width = 80
	f.height = 24
	f = f.applyIndex(filesearch.Snapshot{Items: make([]filesearch.Item, 120), Scanning: true, Truncated: true})
	f = f.applyResults("mo", []string{"internal/tui/model.go"}, 3)

	plain := stripANSI(f.View())
	if !strings.Contains(plain, "3/120") {
		t.Fatalf("view = %q, want matched/indexed status 3/120", plain)
	}
	if !strings.Contains(plain, "indexing…") {
		t.Fatalf("view = %q, want indexing marker while scanning", plain)
	}
	if !strings.Contains(plain, "(truncated)") {
		t.Fatalf("view = %q, want truncated marker", plain)
	}

	f = f.applyIndex(filesearch.Snapshot{Items: make([]filesearch.Item, 120)})
	plain = stripANSI(f.View())
	if strings.Contains(plain, "indexing…") || strings.Contains(plain, "(truncated)") {
		t.Fatalf("view = %q, want no indexing or truncated marker once the index is complete", plain)
	}
}

func TestFilePickerOverlay_HeaderShowsTypedQueryWhilePreviewing(t *testing.T) {
	t.Parallel()
	f := newFilePickerOverlay(testStyles("#ff0000")).Open("root")
	f.width = 80
	f.height = 24
	f.query = "mod"
	f.resultsQuery = "mod"
	f.candidates = []string{"internal/tui/model.go"}

	if plain := stripANSI(f.View()); !strings.Contains(plain, "@ mod") {
		t.Fatalf("view = %q, want the typed query in the header", plain)
	}

	f.previewing = true
	f.typedQuery = "mod"
	plain := stripANSI(f.View())
	if !strings.Contains(plain, "@ mod") {
		t.Fatalf("view = %q, want the typed query while previewing", plain)
	}
	if strings.Contains(plain, "internal/tui/model.go") && !strings.Contains(plain, "> internal/tui/model.go") {
		t.Fatalf("view = %q, want the path only as a row", plain)
	}
}

func TestFilePickerOverlay_ViewRendersScrolledWindow(t *testing.T) {
	t.Parallel()
	s := testStyles("#ff0000")
	f := newFilePickerOverlay(s)
	f.OverlayShell = f.openShell()
	f.width = 80
	f.height = 24
	// Use distinctive candidates that won't appear in UI chrome text.
	candidates := make([]string, 20)
	for i := range 20 {
		candidates[i] = fmt.Sprintf("zzz_file_%02d", i)
	}
	f = f.applyResults("", candidates, len(candidates))
	f.selection = 10
	f.scrollOffset = 3

	view := stripANSI(f.View())
	if !strings.Contains(view, "zzz_file_03") {
		t.Fatal("expected item at scrollOffset to be visible")
	}
	if strings.Contains(view, "zzz_file_00") {
		t.Fatal("expected item before scrollOffset to NOT be visible")
	}
	if !strings.Contains(view, "more") {
		t.Fatal("expected 'more' indicator since there are items beyond visible window")
	}
}

func TestFilePickerOverlay_ViewHidesMoreIndicatorAtEnd(t *testing.T) {
	t.Parallel()
	s := testStyles("#ff0000")
	f := newFilePickerOverlay(s)
	f.OverlayShell = f.openShell()
	f.width = 80
	f.height = 24
	candidates := make([]string, 10)
	for i := range 10 {
		candidates[i] = fmt.Sprintf("zzz_file_%02d", i)
	}
	f = f.applyResults("", candidates, len(candidates))
	f.selection = 9
	f.scrollOffset = 2

	view := f.View()
	if strings.Contains(view, "more") {
		t.Fatal("expected no 'more' indicator when at end of list")
	}
}

func TestRenderMoreFooterText(t *testing.T) {
	t.Parallel()
	got := stripANSI(renderMoreFooter(3))
	const want = "… and 3 more"
	if got != want {
		t.Fatalf("renderMoreFooter(3) = %q, want %q", got, want)
	}
}

func TestFilePickerOverlay_ViewShowsMoreFooter(t *testing.T) {
	t.Parallel()
	s := testStyles("#ff0000")
	f := newFilePickerOverlay(s)
	f.OverlayShell = f.openShell()
	f.width = 80
	f.height = 24
	// 11 candidates with maxDisplay 8 leave 3 hidden below the window.
	candidates := make([]string, 11)
	for i := range 11 {
		candidates[i] = fmt.Sprintf("zzz_file_%02d", i)
	}
	f = f.applyResults("", candidates, len(candidates))

	view := stripANSI(f.View())
	if !strings.Contains(view, "… and 3 more") {
		t.Fatalf("expected picker footer %q in view:\n%s", "… and 3 more", view)
	}
}

func TestFilePickerOverlay_EmptyQueryShowsPlaceholder(t *testing.T) {
	t.Parallel()
	f := newFilePickerOverlay(testStyles("#ff0000"))
	f.OverlayShell = f.openShell()
	f.width = 80
	f.height = 24
	f.candidates = []string{"alpha.txt", "beta.go"}

	view := f.View()
	if !strings.Contains(stripANSI(view), "search files") {
		t.Fatal("expected placeholder text when the query is empty")
	}
}

func TestFilePickerOverlay_ViewMarksSelectedRowWithPrefix(t *testing.T) {
	t.Parallel()
	s := testStyles("#ff0000")
	f := newFilePickerOverlay(s)
	f.OverlayShell = f.openShell()
	f.width = 80
	f.height = 24
	f = f.applyResults("", []string{"alpha.txt", "beta.go", "gamma.md"}, 3)
	f.selection = 1

	plain := stripANSI(f.View())
	var selectedLine, unselectedLine string
	for _, line := range strings.Split(plain, "\n") {
		if strings.Contains(line, "beta.go") {
			selectedLine = line
		}
		if strings.Contains(line, "alpha.txt") {
			unselectedLine = line
		}
	}

	if !strings.Contains(selectedLine, "> beta.go") {
		t.Fatalf("selected line = %q, want visible selection marker", selectedLine)
	}
	if strings.Contains(unselectedLine, "> alpha.txt") {
		t.Fatalf("unselected line = %q, want no selection marker", unselectedLine)
	}
	if !strings.Contains(unselectedLine, "  alpha.txt") {
		t.Fatalf("unselected line = %q, want aligned empty prefix", unselectedLine)
	}
}

func TestFilePickerOverlay_ViewHighlightsMatchedCharacters(t *testing.T) {
	t.Parallel()
	s := testStyles("#ff0000")
	f := newFilePickerOverlay(s)
	f.OverlayShell = f.openShell()
	f.width = 80
	f.height = 24
	f = f.applyResults("ifpg", []string{"internal/tui/file_picker.go"}, 1)

	view := f.View()
	if !strings.Contains(stripANSI(view), "internal/tui/file_picker.go") {
		t.Fatalf("view = %q, want candidate text", stripANSI(view))
	}
	if strings.Contains(view, "internal/tui/file_picker.go") {
		t.Fatalf("raw view = %q, want inline escape sequences inside matched candidate", view)
	}
}

func TestFilePickerOverlay_ViewOmitsFooterHelpRow(t *testing.T) {
	t.Parallel()
	s := testStyles("#ff0000")
	f := newFilePickerOverlay(s)
	f.OverlayShell = f.openShell()
	f.width = 80
	f.height = 24
	f = f.applyResults("", []string{"alpha.txt", "beta.go"}, 2)

	plain := stripANSI(f.View())
	for _, unwanted := range []string{"select", "navigate", "close"} {
		if strings.Contains(plain, unwanted) {
			t.Fatalf("view = %q, want no footer help text %q", plain, unwanted)
		}
	}
}

// filePickerFixtureDir returns a temp directory with a known, deterministic
// set of files so file-picker tests don't depend on the live repo cwd.
func filePickerFixtureDir(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	mustWriteFile(t, root, "main.go", "package main\n")
	mustWriteFile(t, root, "README.md", "# fixture\n")
	mustWriteFile(t, root, "notes.txt", "notes\n")
	return root
}

func containsString(haystack []string, needle string) bool {
	for _, s := range haystack {
		if s == needle {
			return true
		}
	}
	return false
}

func mustWriteFile(t *testing.T, root, rel, content string) {
	t.Helper()
	full := filepath.Join(root, rel)
	if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", filepath.Dir(full), err)
	}
	if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
		t.Fatalf("write %s: %v", full, err)
	}
}

func mustMkdir(t *testing.T, root, rel string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Join(root, rel), 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", rel, err)
	}
}

// TestUpdateSearchPickerBackspaceRemovesFullRune proves Backspace removes a
// complete rune, not just its final byte. F524: deleting the last character
// of a query ending in a multi-byte rune (e.g. "café") used to strip one
// byte, leaving an invalid UTF-8 suffix in the query string.
func TestUpdateSearchPickerBackspaceRemovesFullRune(t *testing.T) {
	t.Parallel()
	query := newPickerQuery()
	query.SetValue("café")
	selection := 0
	scrollOffset := 0
	candidates := []string{}
	allEntries := []string{"cafe", "café", "other"}
	filter := func(q string, entries []string) []string {
		var out []string
		for _, e := range entries {
			if strings.Contains(e, q) {
				out = append(out, e)
			}
		}
		return out
	}

	msg := tea.KeyPressMsg{Code: tea.KeyBackspace}
	result := updateSearchPicker(&query, &selection, &scrollOffset, &candidates, allEntries, msg, filter)

	if result != searchPickerHandled {
		t.Fatalf("result = %v, want searchPickerHandled", result)
	}
	if query.Value() != "caf" {
		t.Fatalf("query = %q, want %q (one full rune removed, not one byte)", query.Value(), "caf")
	}
	if !utf8.ValidString(query.Value()) {
		t.Fatalf("query = %q is not valid UTF-8 after backspace", query.Value())
	}
}

// TestUpdateSearchPickerSpaceKeyAppendsLiteralSpace proves typing the space
// key appends an actual space character to the query, not the literal text
// "space". Bubble Tea's KeyPressMsg.String() renders the space key as the
// word "space", while KeyPressMsg.Text carries the real character - this
// helper must use Text, not String(), for printable input.
func TestUpdateSearchPickerSpaceKeyAppendsLiteralSpace(t *testing.T) {
	t.Parallel()
	query := newPickerQuery()
	query.SetValue("foo")
	selection := 0
	scrollOffset := 0
	candidates := []string{}
	allEntries := []string{"foo bar"}
	filter := func(_ string, entries []string) []string { return entries }

	msg := tea.KeyPressMsg{Code: tea.KeySpace, Text: " "}
	result := updateSearchPicker(&query, &selection, &scrollOffset, &candidates, allEntries, msg, filter)

	if result != searchPickerHandled {
		t.Fatalf("result = %v, want searchPickerHandled", result)
	}
	if query.Value() != "foo " {
		t.Fatalf("query = %q, want %q (a literal space, not the word \"space\")", query.Value(), "foo ")
	}
}
