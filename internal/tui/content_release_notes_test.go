package tui

import (
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
)

// releaseNotesTranscript returns the rendered transcript as rows.
func releaseNotesTranscript(t *testing.T, b *contentBuffer, width int) []string {
	t.Helper()
	joined := strings.Join(b.blocks(width), "\n")
	return strings.Split(joined, "\n")
}

func TestAppendReleaseNotes(t *testing.T) {
	t.Parallel()
	b := newTestBuffer(t)
	b.AppendReleaseNotes("v1.2.3", "Fixes\nMore fixes", "https://example.com/notes", true)
	if len(b.segments) != 1 {
		t.Fatalf("segments = %d, want 1", len(b.segments))
	}
	seg := b.segments[0]
	if seg.kind != segmentReleaseNotes {
		t.Fatalf("segment kind = %v, want segmentReleaseNotes", seg.kind)
	}
	if !seg.renderDirty {
		t.Fatal("new segment must be renderDirty")
	}
	d := seg.notesData
	if d == nil {
		t.Fatal("notesData is nil")
	}
	if d.title != "v1.2.3" || d.body != "Fixes\nMore fixes" || d.link != "https://example.com/notes" || !d.automatic {
		t.Fatalf("notesData = %+v, want title/body/link/automatic preserved", *d)
	}
}

// TestAppendReleaseNotesKeepsStreaming pins that the display-only card does not
// finalize an in-flight model stream.
func TestAppendReleaseNotesKeepsStreaming(t *testing.T) {
	t.Parallel()
	b := newTestBuffer(t)
	b.streaming = true
	b.streamingPhase = "answer"
	b.streamBuffer = "partial answer"
	b.AppendReleaseNotes("v1.2.3", "body", "https://example.com/notes", false)
	if !b.streaming || b.streamingPhase != "answer" || b.streamBuffer != "partial answer" {
		t.Fatalf("stream state = streaming %v phase %q buffer %q, want untouched",
			b.streaming, b.streamingPhase, b.streamBuffer)
	}
}

func TestAppendReleaseNotesSanitizesText(t *testing.T) {
	t.Parallel()
	b := newTestBuffer(t)
	b.AppendReleaseNotes("v1\x1b[31m.0", "body\x07text", "https://example.com/\x1b]0;x\x07notes", true)
	d := b.segments[0].notesData
	if d == nil {
		t.Fatal("notesData is nil")
	}
	for name, got := range map[string]string{"title": d.title, "body": d.body, "link": d.link} {
		if strings.ContainsAny(got, "\x1b\x07") {
			t.Fatalf("%s = %q, want terminal controls stripped", name, got)
		}
	}
	b.setReleaseNotesMaxLines(40)
	if rows := stripANSI(strings.Join(releaseNotesTranscript(t, b, 100), "\n")); strings.Contains(rows, "\x07") {
		t.Fatalf("rendered card still carries terminal controls: %q", rows)
	}
}

func TestRenderReleaseNotesRespectsHeightCap(t *testing.T) {
	t.Parallel()
	body := strings.Repeat("A release note sentence long enough to wrap. ", 200)
	const url = "https://example.com/releases/v1.2.3"
	tests := []struct {
		name     string
		cap      int
		width    int
		wantRows int // rendered rows, separator excluded
		boxed    bool
		trimmed  bool // title is truncated by the narrow compact fallback
	}{
		{name: "roomy box", cap: 40, width: 100, wantRows: 39, boxed: true},
		{name: "tight box truncates body", cap: 10, width: 100, wantRows: 9, boxed: true},
		{name: "compact fallback for short viewport", cap: 4, width: 100, wantRows: 3},
		{name: "compact fallback for narrow width", cap: 40, width: 20, wantRows: 5, trimmed: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			b := newTestBuffer(t)
			b.AppendReleaseNotes("v1.2.3", body, url, true)
			b.setReleaseNotesMaxLines(tt.cap)
			rows := releaseNotesTranscript(t, b, tt.width)
			if len(rows) != tt.wantRows {
				t.Fatalf("rows = %d, want %d (cap %d)", len(rows), tt.wantRows, tt.cap)
			}
			if len(rows) > tt.cap-releaseNotesSeparatorRows {
				t.Fatalf("rows = %d, want <= cap %d", len(rows), tt.cap-releaseNotesSeparatorRows)
			}
			joined := stripANSI(strings.Join(rows, "\n"))
			// Wrapped rows split text; compare without row breaks.
			flat := strings.ReplaceAll(joined, "\n", "")
			if tt.boxed != strings.Contains(joined, "┌") {
				t.Fatalf("boxed = %v, want %v; output:\n%s", strings.Contains(joined, "┌"), tt.boxed, joined)
			}
			if !tt.trimmed && !strings.Contains(flat, "v1.2.3") {
				t.Fatalf("title missing:\n%s", joined)
			}
			if tt.trimmed && !strings.Contains(joined, "✦ release notes v1") {
				t.Fatalf("compact label row missing:\n%s", joined)
			}
			if !strings.Contains(flat, "/release-notes off") {
				t.Fatalf("automatic hint missing:\n%s", joined)
			}
			if !strings.Contains(flat, url) {
				t.Fatalf("link missing:\n%s", joined)
			}
			if tt.cap == 10 {
				if !strings.Contains(joined, "…") {
					t.Fatalf("truncated body has no ellipsis:\n%s", joined)
				}
				if strings.Contains(joined, "wraps.") {
					t.Fatalf("body tail rendered past the cap:\n%s", joined)
				}
			}
		})
	}
}

func TestRenderReleaseNotesHintOnlyWhenAutomatic(t *testing.T) {
	t.Parallel()
	for _, automatic := range []bool{true, false} {
		b := newTestBuffer(t)
		b.AppendReleaseNotes("v1.2.3", "body", "https://example.com/notes", automatic)
		b.setReleaseNotesMaxLines(30)
		joined := stripANSI(strings.Join(releaseNotesTranscript(t, b, 100), "\n"))
		if got := strings.Contains(joined, "Don't show again: /release-notes off"); got != automatic {
			t.Fatalf("automatic=%v hint present=%v, want %v:\n%s", automatic, got, automatic, joined)
		}
	}
}

func TestRenderReleaseNotesEmptyBodyKeepsLink(t *testing.T) {
	t.Parallel()
	b := newTestBuffer(t)
	b.AppendReleaseNotes("v1.2.3", "", "https://example.com/notes", false)
	b.setReleaseNotesMaxLines(30)
	joined := stripANSI(strings.Join(releaseNotesTranscript(t, b, 100), "\n"))
	if !strings.Contains(joined, "https://example.com/notes") {
		t.Fatalf("link missing with empty body:\n%s", joined)
	}
}

// TestReleaseNotesHeightCapRefresh pins that changing the cap after a render
// drops the cached render, its inactive-width alternates, and the string cache,
// so a height-only resize reflows the card.
func TestReleaseNotesHeightCapRefresh(t *testing.T) {
	t.Parallel()
	b := newTestBuffer(t)
	b.AppendReleaseNotes("v1.0.0", strings.Repeat("body text that wraps. ", 60), "https://example.com/releases/v1.0.0", true)
	b.setReleaseNotesMaxLines(40)
	tall := releaseNotesTranscript(t, b, 80)
	if len(tall) > 39 {
		t.Fatalf("tall rows = %d, want <= 39", len(tall))
	}
	seg := &b.segments[0]
	if _, fresh := b.renderAtWidth(seg, 60); !fresh {
		t.Fatal("first render at the alternate width must be fresh")
	}
	if !b.hasAltRender(seg, 80) {
		t.Fatal("expected the 80-column render cached as an alternate")
	}

	b.setReleaseNotesMaxLines(12)
	if b.hasAltRender(seg, 80) {
		t.Fatal("alternate rendered under the old cap must not be reused")
	}
	short := releaseNotesTranscript(t, b, 80)
	if len(short) > 11 {
		t.Fatalf("short rows = %d, want <= 11", len(short))
	}
	if len(short) >= len(tall) {
		t.Fatalf("short rows = %d, tall rows = %d; cap change did not shrink the card", len(short), len(tall))
	}
}

func TestSetReleaseNotesMaxLinesNoopWithoutCards(t *testing.T) {
	t.Parallel()
	b := newTestBuffer(t)
	b.AppendLine("plain")
	b.blocks(80)
	b.setReleaseNotesMaxLines(20)
	if b.stringCacheBlocks == nil {
		t.Fatal("cap change without release-notes cards must keep the string cache")
	}
}

// releaseNotesRenderedRows reports the cached row count of the release-notes
// card in a synced model.
func releaseNotesRenderedRows(t *testing.T, m *Model) int {
	t.Helper()
	for i := range m.content.segments {
		seg := &m.content.segments[i]
		if seg.kind != segmentReleaseNotes {
			continue
		}
		if seg.cachedRender == "" {
			t.Fatal("release-notes segment has no cached render")
		}
		return strings.Count(strings.TrimRight(seg.cachedRender, "\n"), "\n") + 1
	}
	t.Fatal("no release-notes segment")
	return 0
}

// TestLayoutCapsReleaseNotesAtHalfViewport pins the layout wiring: the cap is
// half the conversation viewport, and both a window resize and a composer
// reflow re-render the card within the new cap.
func TestLayoutCapsReleaseNotesAtHalfViewport(t *testing.T) {
	t.Parallel()
	m := newModel(Config{}, nil)
	m = updateModel(t, m, tea.WindowSizeMsg{Width: 120, Height: 60})
	m.content.AppendReleaseNotes("v1.0.0", strings.Repeat("body text that wraps. ", 200), "https://example.com/releases/v1.0.0", true)
	m.layout()

	if got, want := m.content.releaseNotesMaxLines, m.viewport.Height()/2; got != want {
		t.Fatalf("cap = %d, want %d", got, want)
	}
	tallRows := releaseNotesRenderedRows(t, m)
	if want := m.content.releaseNotesMaxLines - releaseNotesSeparatorRows; tallRows > want {
		t.Fatalf("tall card rows = %d, want <= %d", tallRows, want)
	}

	m = updateModel(t, m, tea.WindowSizeMsg{Width: 120, Height: 24})
	if got, want := m.content.releaseNotesMaxLines, m.viewport.Height()/2; got != want {
		t.Fatalf("resized cap = %d, want %d", got, want)
	}
	shortRows := releaseNotesRenderedRows(t, m)
	if want := m.content.releaseNotesMaxLines - releaseNotesSeparatorRows; shortRows > want {
		t.Fatalf("resized card rows = %d, want <= %d", shortRows, want)
	}
	if shortRows >= tallRows {
		t.Fatalf("resized card rows = %d, tall rows = %d; card did not reflow", shortRows, tallRows)
	}

	m.input.SetValue(strings.Repeat("x\n", 6) + "x")
	m.relayoutInput()
	if got, want := m.content.releaseNotesMaxLines, m.viewport.Height()/2; got != want {
		t.Fatalf("input reflow cap = %d, want %d", got, want)
	}
	if rows, want := releaseNotesRenderedRows(t, m), m.content.releaseNotesMaxLines-releaseNotesSeparatorRows; rows > want {
		t.Fatalf("input reflow card rows = %d, want <= %d", rows, want)
	}
}
