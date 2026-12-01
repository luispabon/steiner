package tui

import (
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	tea "charm.land/bubbletea/v2"

	"github.com/luispabon/steiner/internal/session"
	"github.com/luispabon/steiner/internal/tui/theme"
)

func TestSessionPickerOverlayOpen(t *testing.T) {
	t.Parallel()
	styles := testStyles(theme.AccentPresets["amber"])
	overlay := newSessionPickerOverlay(styles)

	if overlay.IsOpen() {
		t.Fatal("IsOpen = true, want false before open")
	}

	entries := []session.IndexEntry{
		{ID: "abc123def456", Title: "First session", Model: "claude-opus", CreatedAt: time.Now(), UpdatedAt: time.Now()},
		{ID: "xyz789uvw012", Title: "Second session", Model: "claude-sonnet", CreatedAt: time.Now(), UpdatedAt: time.Now()},
	}

	opened := overlay.Open(entries)
	if !opened.IsOpen() {
		t.Fatal("IsOpen = false, want true after open")
	}
	if len(opened.allEntries) != 2 {
		t.Fatalf("len(allEntries) = %d, want 2", len(opened.allEntries))
	}
	if len(opened.candidates) != 2 {
		t.Fatalf("len(candidates) = %d, want 2", len(opened.candidates))
	}
	if opened.selection != 0 {
		t.Fatalf("selection = %d, want 0", opened.selection)
	}
	if opened.query.Value() != "" {
		t.Fatalf("query = %q, want empty", opened.query.Value())
	}
}

func TestSessionPickerOverlayClose(t *testing.T) {
	t.Parallel()
	styles := testStyles(theme.AccentPresets["amber"])
	overlay := newSessionPickerOverlay(styles)

	entries := []session.IndexEntry{
		{ID: "abc123def456", Title: "First session", Model: "claude-opus", CreatedAt: time.Now(), UpdatedAt: time.Now()},
	}

	opened := overlay.Open(entries)
	if !opened.IsOpen() {
		t.Fatal("IsOpen = false after open")
	}

	closed := opened.Close()
	if closed.IsOpen() {
		t.Fatal("IsOpen = true after close, want false")
	}
}

func TestSessionPickerOverlayNavigation(t *testing.T) {
	t.Parallel()
	styles := testStyles(theme.AccentPresets["amber"])
	overlay := newSessionPickerOverlay(styles)

	entries := []session.IndexEntry{
		{ID: "id1", Title: "First", Model: "m1", CreatedAt: time.Now(), UpdatedAt: time.Now()},
		{ID: "id2", Title: "Second", Model: "m2", CreatedAt: time.Now(), UpdatedAt: time.Now()},
		{ID: "id3", Title: "Third", Model: "m3", CreatedAt: time.Now(), UpdatedAt: time.Now()},
	}

	opened := overlay.Open(entries)

	// Test arrow down
	updated, _ := opened.Update(tea.KeyPressMsg{Code: tea.KeyDown})
	if updated.selection != 1 {
		t.Fatalf("selection after KeyDown = %d, want 1", updated.selection)
	}

	// Test arrow up
	updated, _ = updated.Update(tea.KeyPressMsg{Code: tea.KeyUp})
	if updated.selection != 0 {
		t.Fatalf("selection after KeyUp = %d, want 0", updated.selection)
	}

	// Test boundary: can't go below 0
	updated, _ = updated.Update(tea.KeyPressMsg{Code: tea.KeyUp})
	if updated.selection != 0 {
		t.Fatalf("selection at boundary = %d, want 0", updated.selection)
	}

	// Test boundary: can't exceed length-1
	updated = overlay.Open(entries)
	updated.selection = 2
	updated, _ = updated.Update(tea.KeyPressMsg{Code: tea.KeyDown})
	if updated.selection != 2 {
		t.Fatalf("selection at upper boundary = %d, want 2", updated.selection)
	}
}

func TestSessionPickerOverlayEscapeCloses(t *testing.T) {
	t.Parallel()
	styles := testStyles(theme.AccentPresets["amber"])
	overlay := newSessionPickerOverlay(styles)

	entries := []session.IndexEntry{
		{ID: "id1", Title: "First", Model: "m1", CreatedAt: time.Now(), UpdatedAt: time.Now()},
	}

	opened := overlay.Open(entries)
	if !opened.IsOpen() {
		t.Fatal("not open after Open()")
	}

	closed, _ := opened.Update(tea.KeyPressMsg{Code: tea.KeyEsc})
	if closed.IsOpen() {
		t.Fatal("IsOpen = true after Esc, want false")
	}
}

func TestSessionPickerOverlaySearchFiltering(t *testing.T) {
	t.Parallel()
	styles := testStyles(theme.AccentPresets["amber"])
	overlay := newSessionPickerOverlay(styles)

	entries := []session.IndexEntry{
		{ID: "id1", Title: "First meeting notes", Model: "m1", CreatedAt: time.Now(), UpdatedAt: time.Now()},
		{ID: "id2", Title: "Project planning", Model: "m2", CreatedAt: time.Now(), UpdatedAt: time.Now()},
		{ID: "id3", Title: "Code review", Model: "m3", CreatedAt: time.Now(), UpdatedAt: time.Now()},
	}

	opened := overlay.Open(entries)

	// Filter for "project"
	filtered, _ := opened.Update(tea.KeyPressMsg{Text: "project"})
	if len(filtered.candidates) != 1 {
		t.Fatalf("filtered candidates count = %d, want 1", len(filtered.candidates))
	}
	if filtered.candidates[0].Title != "Project planning" {
		t.Fatalf("filtered title = %q, want 'Project planning'", filtered.candidates[0].Title)
	}

	// Filter for "code"
	filtered = overlay.Open(entries)
	filtered, _ = filtered.Update(tea.KeyPressMsg{Text: "code"})
	if len(filtered.candidates) != 1 {
		t.Fatalf("code filter count = %d, want 1", len(filtered.candidates))
	}
	if filtered.candidates[0].Title != "Code review" {
		t.Fatalf("code filter title = %q, want 'Code review'", filtered.candidates[0].Title)
	}
}

func TestSessionPickerOverlaySearchCaseInsensitive(t *testing.T) {
	t.Parallel()
	styles := testStyles(theme.AccentPresets["amber"])
	overlay := newSessionPickerOverlay(styles)

	entries := []session.IndexEntry{
		{ID: "id1", Title: "First Meeting", Model: "m1", CreatedAt: time.Now(), UpdatedAt: time.Now()},
		{ID: "id2", Title: "code review", Model: "m2", CreatedAt: time.Now(), UpdatedAt: time.Now()},
	}

	opened := overlay.Open(entries)

	// Filter for lowercase "first"
	filtered, _ := opened.Update(tea.KeyPressMsg{Text: "first"})
	if len(filtered.candidates) != 1 {
		t.Fatalf("lowercase filter count = %d, want 1", len(filtered.candidates))
	}
	if filtered.candidates[0].Title != "First Meeting" {
		t.Fatalf("filtered title = %q, want 'First Meeting'", filtered.candidates[0].Title)
	}
}

func TestSessionPickerOverlayBackspaceDeletesQuery(t *testing.T) {
	t.Parallel()
	styles := testStyles(theme.AccentPresets["amber"])
	overlay := newSessionPickerOverlay(styles)

	entries := []session.IndexEntry{
		{ID: "id1", Title: "Project planning", Model: "m1", CreatedAt: time.Now(), UpdatedAt: time.Now()},
		{ID: "id2", Title: "Code review", Model: "m2", CreatedAt: time.Now(), UpdatedAt: time.Now()},
	}

	opened := overlay.Open(entries)

	// Type "project"
	filtered, _ := opened.Update(tea.KeyPressMsg{Text: "project"})
	if filtered.query.Value() != "project" {
		t.Fatalf("query = %q, want 'project'", filtered.query.Value())
	}

	// Backspace
	filtered, _ = filtered.Update(tea.KeyPressMsg{Code: tea.KeyBackspace})
	if filtered.query.Value() != "projec" {
		t.Fatalf("query after backspace = %q, want 'projec'", filtered.query.Value())
	}
	if len(filtered.candidates) != 1 {
		t.Fatalf("candidates after backspace = %d, want 1", len(filtered.candidates))
	}

	// Backspace all the way
	for filtered.query.Value() != "" {
		filtered, _ = filtered.Update(tea.KeyPressMsg{Code: tea.KeyBackspace})
	}
	if len(filtered.candidates) != 2 {
		t.Fatalf("candidates after clearing query = %d, want 2", len(filtered.candidates))
	}
}

func TestSessionPickerOverlaySelectionResetOnFilter(t *testing.T) {
	t.Parallel()
	styles := testStyles(theme.AccentPresets["amber"])
	overlay := newSessionPickerOverlay(styles)

	entries := []session.IndexEntry{
		{ID: "id1", Title: "First", Model: "m1", CreatedAt: time.Now(), UpdatedAt: time.Now()},
		{ID: "id2", Title: "Second", Model: "m2", CreatedAt: time.Now(), UpdatedAt: time.Now()},
		{ID: "id3", Title: "Third", Model: "m3", CreatedAt: time.Now(), UpdatedAt: time.Now()},
	}

	opened := overlay.Open(entries)

	// Move selection to index 2
	updated, _ := opened.Update(tea.KeyPressMsg{Code: tea.KeyDown})
	updated, _ = updated.Update(tea.KeyPressMsg{Code: tea.KeyDown})
	if updated.selection != 2 {
		t.Fatalf("selection = %d, want 2", updated.selection)
	}

	// Type a filter character
	updated, _ = updated.Update(tea.KeyPressMsg{Code: 't', Text: "t"})

	// Selection should reset to 0
	if updated.selection != 0 {
		t.Fatalf("selection after filter = %d, want 0", updated.selection)
	}
}

func TestFormatSessionRowShortID(t *testing.T) {
	t.Parallel()
	styles := testStyles(theme.AccentPresets["amber"])
	overlay := newSessionPickerOverlay(styles)

	entry := session.IndexEntry{
		ID:        "abc",
		Title:     "Test session",
		Model:     "claude-opus",
		CreatedAt: time.Now(),
		UpdatedAt: time.Now(),
	}

	row := overlay.formatSessionRow(entry, nil, 80)
	if row == "" {
		t.Fatal("formatSessionRow returned empty string")
	}
	if !strings.Contains(row, "[abc]") {
		t.Fatalf("formatSessionRow output %q does not contain short ID [abc]", row)
	}
}

func TestFormatSessionRowWithVeryShortID(t *testing.T) {
	t.Parallel()
	styles := testStyles(theme.AccentPresets["amber"])
	overlay := newSessionPickerOverlay(styles)

	// Test with very short IDs that might panic if slice index isn't bounds-checked
	shortIDs := []string{"id1", "id2", "id3", "x", "ab"}
	for _, id := range shortIDs {
		t.Run("id="+id, func(t *testing.T) {
			entry := session.IndexEntry{
				ID:        id,
				Title:     "Test session",
				Model:     "claude-opus",
				CreatedAt: time.Now(),
				UpdatedAt: time.Now(),
			}
			row := overlay.formatSessionRow(entry, nil, 80)
			if row == "" {
				t.Fatalf("formatSessionRow returned empty string for short ID %q", id)
			}
			// The ID should appear at the end in brackets
			if !strings.Contains(row, "["+id+"]") {
				t.Errorf("formatSessionRow output %q does not contain [%s]", row, id)
			}
		})
	}
}

func TestSessionPickerOverlayFuzzyAbbreviation(t *testing.T) {
	t.Parallel()
	styles := testStyles(theme.AccentPresets["amber"])
	entries := []session.IndexEntry{
		{ID: "id1", Title: "Resume flow", Model: "m1", CreatedAt: time.Now(), UpdatedAt: time.Now()},
		{ID: "id2", Title: "Project planning", Model: "m2", CreatedAt: time.Now(), UpdatedAt: time.Now()},
	}

	filtered, _ := newSessionPickerOverlay(styles).Open(entries).Update(tea.KeyPressMsg{Text: "rsm"})
	if len(filtered.candidates) != 1 || filtered.candidates[0].Title != "Resume flow" {
		t.Fatalf("candidates = %+v, want only Resume flow", filtered.candidates)
	}
}

func TestSessionPickerOverlayRanksByScore(t *testing.T) {
	t.Parallel()
	styles := testStyles(theme.AccentPresets["amber"])
	// The title that starts with the query scores higher, so it ranks first although it is listed second.
	entries := []session.IndexEntry{
		{ID: "id1", Title: "Long notes about the resume flow", Model: "m1", CreatedAt: time.Now(), UpdatedAt: time.Now()},
		{ID: "id2", Title: "Resume flow", Model: "m2", CreatedAt: time.Now(), UpdatedAt: time.Now()},
	}

	filtered, _ := newSessionPickerOverlay(styles).Open(entries).Update(tea.KeyPressMsg{Text: "resume"})
	if len(filtered.candidates) != 2 || filtered.candidates[0].ID != "id2" {
		t.Fatalf("candidates = %+v, want Resume flow first", filtered.candidates)
	}
}

func TestSessionPickerOverlayHighlightsMatchedTitle(t *testing.T) {
	t.Parallel()
	styles := testStyles(theme.AccentPresets["amber"])
	entries := []session.IndexEntry{{ID: "id1", Title: "Resume flow", Model: "m1", CreatedAt: time.Now(), UpdatedAt: time.Now()}}

	filtered, _ := newSessionPickerOverlay(styles).Open(entries).Update(tea.KeyPressMsg{Text: "rsm"})
	view := filtered.View()
	highlight := theme.HighlightStyle(theme.ColorHex(styles.AccentColor))
	for _, want := range []string{"R", "s", "m"} {
		if !strings.Contains(view, highlight.Render(want)) {
			t.Fatalf("view has no highlighted %q for query rsm", want)
		}
	}
}

func TestFormatSessionRowDoesNotHighlightEllipsis(t *testing.T) {
	t.Parallel()
	styles := testStyles(theme.AccentPresets["amber"])
	overlay := newSessionPickerOverlay(styles)
	entry := session.IndexEntry{ID: "id1", Title: strings.Repeat("a", 31), Model: "m1", CreatedAt: time.Now(), UpdatedAt: time.Now()}

	// At width 60 the title keeps 23 bytes, so byte 23 is where the ellipsis starts.
	row := overlay.formatSessionRow(entry, []int{23}, 60)
	if !strings.Contains(stripANSI(row), "…") {
		t.Fatalf("row %q is not truncated, want an ellipsis", stripANSI(row))
	}
	ellipsis := theme.HighlightStyle(theme.ColorHex(styles.AccentColor)).Render("…")
	if strings.Contains(row, ellipsis) {
		t.Fatalf("row highlights the ellipsis: %q", row)
	}
}

func TestFormatSessionRowTruncatesMultibyteTitle(t *testing.T) {
	t.Parallel()
	styles := testStyles(theme.AccentPresets["amber"])
	overlay := newSessionPickerOverlay(styles)
	entry := session.IndexEntry{ID: "id1", Title: strings.Repeat("界", 20), Model: "m1", CreatedAt: time.Now(), UpdatedAt: time.Now()}

	// At width 60 the title gets 24 cells, so 11 CJK runes (33 bytes) and the ellipsis are kept. Offset 33 starts a clipped rune.
	row := overlay.formatSessionRow(entry, []int{0, 33}, 60)
	if !utf8.ValidString(row) {
		t.Fatalf("row is not valid UTF-8: %q", row)
	}
	if want := strings.Repeat("界", 11) + "…"; !strings.Contains(stripANSI(row), want) {
		t.Fatalf("row %q does not contain %q", stripANSI(row), want)
	}
	ellipsis := theme.HighlightStyle(theme.ColorHex(styles.AccentColor)).Render("…")
	if strings.Contains(row, ellipsis) {
		t.Fatalf("row highlights the ellipsis: %q", row)
	}
}

func TestSessionPickerOverlayViewPrefixesSelectedRow(t *testing.T) {
	t.Parallel()
	styles := testStyles(theme.AccentPresets["amber"])
	entries := []session.IndexEntry{
		{ID: "id1", Title: "First", Model: "m1", CreatedAt: time.Now(), UpdatedAt: time.Now()},
		{ID: "id2", Title: "Second", Model: "m2", CreatedAt: time.Now(), UpdatedAt: time.Now()},
	}
	view := newSessionPickerOverlay(styles).Open(entries).View()

	if line := pickerLineContaining(t, view, "(m1)"); !strings.Contains(line, "> [ ") {
		t.Fatalf("selected row %q has no \"> \" prefix", line)
	}
	if line := pickerLineContaining(t, view, "(m2)"); strings.Contains(line, "> [ ") || !strings.Contains(line, "  [ ") {
		t.Fatalf("idle row %q does not have the \"  \" prefix", line)
	}
}

func TestRelativeTime(t *testing.T) {
	t.Parallel()
	now := time.Now()
	tests := []struct {
		name     string
		age      time.Duration
		expected string
	}{
		{"now", 0, "now"},
		{"30 seconds ago", 30 * time.Second, "now"},
		{"5 minutes ago", 5 * time.Minute, "5m ago"},
		{"1 hour ago", time.Hour, "1h ago"},
		{"23 hours ago", 23 * time.Hour, "23h ago"},
		{"1 day ago", 24 * time.Hour, "1d ago"},
		{"29 days ago", 29 * 24 * time.Hour, "29d ago"},
		{"45 days ago", 45 * 24 * time.Hour, "old"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			result := relativeTime(now.Add(-tt.age))
			if result != tt.expected {
				t.Fatalf("relativeTime(%s) = %q, want %q", tt.name, result, tt.expected)
			}
		})
	}
}
