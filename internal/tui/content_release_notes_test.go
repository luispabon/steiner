package tui

import (
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"

	"github.com/luispabon/steiner/internal/tui/theme"
	"github.com/luispabon/steiner/internal/update"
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
	b.AppendReleaseNotes("v1.2.3", "Fixes\nMore fixes", "https://example.com/notes", false, true)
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
	if d.bodyTruncated {
		t.Fatal("whole body must not be marked truncated")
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
	b.AppendReleaseNotes("v1.2.3", "body", "https://example.com/notes", false, false)
	if !b.streaming || b.streamingPhase != "answer" || b.streamBuffer != "partial answer" {
		t.Fatalf("stream state = streaming %v phase %q buffer %q, want untouched",
			b.streaming, b.streamingPhase, b.streamBuffer)
	}
}

func TestAppendReleaseNotesSanitizesText(t *testing.T) {
	t.Parallel()
	b := newTestBuffer(t)
	b.AppendReleaseNotes("v1\x1b[31m.0", "body\x07text", "https://example.com/\x1b]0;x\x07notes", false, true)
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

// TestAppendReleaseNotesUpstreamTruncation pins that fetch truncation metadata
// strips the body marker and shows the card's own Read more line.
func TestAppendReleaseNotesUpstreamTruncation(t *testing.T) {
	t.Parallel()
	b := newTestBuffer(t)
	const url = "https://example.com/releases/v1.2.3"
	b.AppendReleaseNotes("v1.2.3", "Notes.\n"+update.BodyTruncatedSuffix, url, true, false)
	d := b.segments[0].notesData
	if !d.bodyTruncated {
		t.Fatal("upstream truncation must be recorded")
	}
	if strings.Contains(d.body, "release notes truncated") {
		t.Fatalf("body still carries the upstream marker: %q", d.body)
	}
	b.setReleaseNotesMaxLines(30)
	rows := releaseNotesTranscript(t, b, 100)
	flat := strings.ReplaceAll(stripANSI(strings.Join(rows, "\n")), "\n", "")
	if !strings.Contains(flat, "Read more: "+url) {
		t.Fatalf("upstream truncation has no Read more line:\n%s", strings.Join(rows, "\n"))
	}
}

// TestAppendReleaseNotesLiteralSuffixNotTruncated pins that body text is not
// interpreted: without fetch truncation metadata, a body that legitimately
// ends with the marker text is kept and shown as written.
func TestAppendReleaseNotesLiteralSuffixNotTruncated(t *testing.T) {
	t.Parallel()
	b := newTestBuffer(t)
	const url = "https://example.com/releases/v1.2.3"
	const body = "Notes.\n" + update.BodyTruncatedSuffix
	b.AppendReleaseNotes("v1.2.3", body, url, false, false)
	d := b.segments[0].notesData
	if d.bodyTruncated {
		t.Fatal("literal marker text must not report truncation")
	}
	if !strings.HasSuffix(d.body, update.BodyTruncatedSuffix) {
		t.Fatalf("literal marker text was stripped: %q", d.body)
	}
	b.setReleaseNotesMaxLines(30)
	rows := releaseNotesTranscript(t, b, 100)
	flat := strings.ReplaceAll(stripANSI(strings.Join(rows, "\n")), "\n", "")
	if strings.Contains(flat, "Read more:") {
		t.Fatalf("literal marker text must not show a Read more line:\n%s", flat)
	}
	if !strings.Contains(flat, "[release notes truncated]") {
		t.Fatalf("literal marker text missing from the card:\n%s", flat)
	}
}

// TestReleaseNotesHeadingText pins the heading shape, including the missing
// title fallback.
func TestReleaseNotesHeadingText(t *testing.T) {
	t.Parallel()
	tests := []struct {
		title string
		want  string
	}{
		{title: "v0.46.0", want: "✨ v0.46.0 release notes"},
		{title: " Release v1.2.3 ", want: "✨ Release v1.2.3 release notes"},
		{title: "", want: "✨ release notes"},
		{title: "   ", want: "✨ release notes"},
	}
	for _, tt := range tests {
		if got := releaseNotesHeadingText(tt.title); got != tt.want {
			t.Errorf("releaseNotesHeadingText(%q) = %q, want %q", tt.title, got, tt.want)
		}
	}
}

// TestRenderReleaseNotesHeadingCarriesTitle pushes that the heading is the
// first interior row and the title is not repeated on a separate row.
func TestRenderReleaseNotesHeadingCarriesTitle(t *testing.T) {
	t.Parallel()
	b := newTestBuffer(t)
	b.AppendReleaseNotes("v0.46.0", "Short notes.", "https://example.com/notes", false, false)
	b.setReleaseNotesMaxLines(30)
	rows := releaseNotesTranscript(t, b, 100)
	if got := stripANSI(rows[1]); !strings.Contains(got, "✨ v0.46.0 release notes") {
		t.Fatalf("first interior row = %q, want the heading", got)
	}
	flat := stripANSI(strings.Join(rows, "\n"))
	if got := strings.Count(flat, "v0.46.0"); got != 1 {
		t.Fatalf("title appears %d times, want once in the heading:\n%s", got, flat)
	}
	if strings.Contains(flat, "Read more:") || !strings.Contains(flat, "https://example.com/notes") {
		t.Fatalf("whole note must keep the bare link:\n%s", flat)
	}
}

func TestRenderReleaseNotesMissingTitle(t *testing.T) {
	t.Parallel()
	b := newTestBuffer(t)
	b.AppendReleaseNotes("", "Short notes.", "https://example.com/notes", false, false)
	b.setReleaseNotesMaxLines(30)
	rows := releaseNotesTranscript(t, b, 100)
	if got := stripANSI(rows[1]); !strings.Contains(got, "✨ release notes") {
		t.Fatalf("first interior row = %q, want the title-less heading", got)
	}
}

// TestRenderReleaseNotesMarkdown pins that the body is formatted by the themed
// Glamour renderer rather than shown as literal Markdown.
func TestRenderReleaseNotesMarkdown(t *testing.T) {
	t.Parallel()
	b := newTestBuffer(t)
	b.glamourStyleSheet = theme.BuildGlamourStyleSheet("#5599ff")
	body := "## Fixes\n\n**Important** change.\n\n- first\n- second\n\nUse `--resume`."
	b.AppendReleaseNotes("v0.46.0", body, "https://example.com/notes", false, false)
	b.setReleaseNotesMaxLines(30)
	joined := stripANSI(strings.Join(releaseNotesTranscript(t, b, 100), "\n"))
	for _, unwanted := range []string{"**", "`", "- first"} {
		if strings.Contains(joined, unwanted) {
			t.Fatalf("rendered body still shows Markdown syntax %q:\n%s", unwanted, joined)
		}
	}
	for _, want := range []string{"Fixes", "Important", "* first", "* second", "--resume"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("rendered body missing %q:\n%s", want, joined)
		}
	}
}

// TestRenderReleaseNotesReadMoreOnlyWhenTruncated pins the truncation signal:
// explicit text loss shows a bold Read more line with the URL, a whole note
// keeps the bare URL, and a legitimate ellipsis is not read as truncation.
func TestRenderReleaseNotesReadMoreOnlyWhenTruncated(t *testing.T) {
	t.Parallel()
	const url = "https://example.com/releases/v1.2.3"
	tests := []struct {
		name       string
		body       string
		cap        int
		width      int
		wantRead   bool
		wantStored bool
	}{
		{name: "whole note", body: "Short notes.", cap: 30, width: 100},
		{name: "height truncation", body: strings.Repeat("A release note sentence long enough to wrap. ", 120), cap: 12, width: 100, wantRead: true},
		{name: "legitimate ellipsis", body: "We fixed things… mostly.", cap: 30, width: 100},
		{name: "local rune clip", body: strings.Repeat("x", releaseNotesMaxBodyRunes+10), cap: 60, width: 200, wantRead: true, wantStored: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			b := newTestBuffer(t)
			b.AppendReleaseNotes("v1.2.3", tt.body, url, false, false)
			b.setReleaseNotesMaxLines(tt.cap)
			rows := releaseNotesTranscript(t, b, tt.width)
			flat := strings.ReplaceAll(stripANSI(strings.Join(rows, "\n")), "\n", "")
			if !strings.Contains(flat, url) {
				t.Fatalf("link missing:\n%s", flat)
			}
			if got := strings.Contains(flat, "Read more:"); got != tt.wantRead {
				t.Fatalf("Read more present = %v, want %v:\n%s", got, tt.wantRead, flat)
			}
			if tt.wantRead && !strings.Contains(flat, "Read more: "+url) {
				t.Fatalf("Read more is not on the same line as the URL:\n%s", flat)
			}
			if got := b.segments[0].notesData.bodyTruncated; got != tt.wantStored {
				t.Fatalf("stored bodyTruncated = %v, want %v", got, tt.wantStored)
			}
			assertReleaseNotesRowWidths(t, rows, tt.width)
		})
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
	}{
		{name: "roomy box", cap: 40, width: 100, wantRows: 39, boxed: true},
		{name: "tight box truncates body", cap: 10, width: 100, wantRows: 9, boxed: true},
		{name: "compact fallback for short viewport", cap: 4, width: 100, wantRows: 3},
		{name: "box falls back when the cap cannot hold the header", cap: 6, width: 100, wantRows: 3},
		{name: "compact fallback for narrow width", cap: 40, width: 20, wantRows: 6},
		{name: "minimum box width", cap: 40, width: 24, wantRows: 39, boxed: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			b := newTestBuffer(t)
			b.AppendReleaseNotes("v1.2.3", body, url, false, true)
			b.setReleaseNotesMaxLines(tt.cap)
			rows := releaseNotesTranscript(t, b, tt.width)
			if len(rows) != tt.wantRows {
				t.Fatalf("rows = %d, want %d (cap %d):\n%s", len(rows), tt.wantRows, tt.cap, strings.Join(rows, "\n"))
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
			if !strings.Contains(joined, "✨ v1.2.3") {
				t.Fatalf("heading missing:\n%s", joined)
			}
			if !strings.Contains(flat, "/release-notes off") {
				t.Fatalf("automatic hint missing:\n%s", joined)
			}
			if !strings.Contains(strings.NewReplacer(" ", "", "│", "").Replace(flat), url) {
				t.Fatalf("link missing:\n%s", joined)
			}
			if !strings.Contains(flat, "Read more:") {
				t.Fatalf("capped body has no Read more line:\n%s", joined)
			}
			if strings.Contains(joined, "wraps.") {
				t.Fatalf("body tail rendered past the cap:\n%s", joined)
			}
			assertReleaseNotesRowWidths(t, rows, tt.width)
		})
	}
}

// TestRenderReleaseNotesUncappedCompactRowBound pins the fixed row bound on the
// uncapped compact fallback: an extreme link at a one-cell width cannot wrap
// into unbounded rows.
func TestRenderReleaseNotesUncappedCompactRowBound(t *testing.T) {
	t.Parallel()
	b := newTestBuffer(t)
	link := "https://example.com/" + strings.Repeat("x", 500)
	b.AppendReleaseNotes("v1.2.3", "body", link, false, true)
	rows := releaseNotesTranscript(t, b, 1)
	if len(rows) > releaseNotesUncappedRows {
		t.Fatalf("rows = %d, want <= %d", len(rows), releaseNotesUncappedRows)
	}
	assertReleaseNotesRowWidths(t, rows, 1)
	if last := stripANSI(rows[len(rows)-1]); !strings.HasSuffix(last, "…") {
		t.Fatalf("last row = %q, want a truncation ellipsis", last)
	}
}

// TestRenderReleaseNotesUncappedBorderedRowBound pins that the bordered card
// obeys the default row budget when no height cap has been published, so a wide
// uncapped render truncates a long body instead of emitting hundreds of rows.
func TestRenderReleaseNotesUncappedBorderedRowBound(t *testing.T) {
	t.Parallel()
	b := newTestBuffer(t)
	b.AppendReleaseNotes("v1.2.3", strings.Repeat("body text that wraps. ", 2000), "https://example.com/v1.2.3", false, true)
	rows := releaseNotesTranscript(t, b, 100)
	if len(rows) > releaseNotesUncappedRows {
		t.Fatalf("rows = %d, want <= %d", len(rows), releaseNotesUncappedRows)
	}
	joined := stripANSI(strings.Join(rows, "\n"))
	if !strings.Contains(joined, "┌") {
		t.Fatalf("wide uncapped card must stay bordered:\n%s", joined)
	}
	if !strings.Contains(joined, "Read more:") {
		t.Fatalf("capped body must be marked truncated:\n%s", joined)
	}
}

// assertReleaseNotesRowWidths fails when any rendered row is wider than the
// transcript width.
func assertReleaseNotesRowWidths(t *testing.T, rows []string, width int) {
	t.Helper()
	for i, row := range rows {
		if got := lipgloss.Width(stripANSI(row)); got > width {
			t.Fatalf("row %d width = %d, want <= %d: %q", i, got, width, stripANSI(row))
		}
	}
}

// TestRenderReleaseNotesCompactPrioritizesLink pins the compact fallback's
// ordering: the whole URL outranks the Read more label and heading, and when
// the cap cannot hold it at all the URL is cut to the cap with an ellipsis.
func TestRenderReleaseNotesCompactPrioritizesLink(t *testing.T) {
	t.Parallel()
	const shortURL = "https://example.com/v1.2.3"
	const longURL = "https://example.com/releases/v1.2.3/downloads?channel=beta"
	tests := []struct {
		name        string
		body        string
		url         string
		cap         int
		width       int
		wantRows    int
		complete    bool // the whole URL fits and is kept
		truncated   bool // the URL was cut to the cap
		wantRead    bool
		wantHint    bool
		wantHeading bool
	}{
		{name: "read more and url, heading dropped", body: "body", url: shortURL, cap: 4, width: 20, wantRows: 3, complete: true, wantRead: true},
		{name: "url and read more fit with heading and hint", body: "body", url: shortURL, cap: 8, width: 20, wantRows: 6, complete: true, wantRead: true, wantHint: true, wantHeading: true},
		{name: "label dropped to keep whole url", body: "body", url: shortURL, cap: 4, width: 12, wantRows: 3, complete: true},
		{name: "url alone exceeds cap, cut with ellipsis", body: "body", url: longURL, cap: 4, width: 10, wantRows: 3, truncated: true},
		{name: "whole note keeps bare url", body: "", url: shortURL, cap: 4, width: 20, wantRows: 3, complete: true, wantHeading: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			b := newTestBuffer(t)
			b.AppendReleaseNotes("v1.2.3", tt.body, tt.url, false, true)
			b.setReleaseNotesMaxLines(tt.cap)
			rows := releaseNotesTranscript(t, b, tt.width)
			if len(rows) != tt.wantRows {
				t.Fatalf("rows = %d, want %d:\n%s", len(rows), tt.wantRows, stripANSI(strings.Join(rows, "\n")))
			}
			if len(rows) > tt.cap-releaseNotesSeparatorRows {
				t.Fatalf("rows = %d, want <= cap %d", len(rows), tt.cap-releaseNotesSeparatorRows)
			}
			assertReleaseNotesRowWidths(t, rows, tt.width)
			joined := stripANSI(strings.Join(rows, "\n"))
			flat := strings.ReplaceAll(joined, "\n", "")
			if tt.complete != strings.Contains(flat, tt.url) {
				t.Fatalf("complete url present = %v, want %v:\n%s", strings.Contains(flat, tt.url), tt.complete, joined)
			}
			if tt.truncated {
				last := stripANSI(rows[len(rows)-1])
				if !strings.HasSuffix(strings.TrimRight(last, " "), "…") {
					t.Fatalf("truncated url row does not end in an ellipsis: %q", last)
				}
			}
			if got := strings.Contains(flat, "Read more:"); got != tt.wantRead {
				t.Fatalf("Read more present = %v, want %v:\n%s", got, tt.wantRead, joined)
			}
			if got := strings.Contains(flat, "/release-notes off"); got != tt.wantHint {
				t.Fatalf("hint present = %v, want %v:\n%s", got, tt.wantHint, joined)
			}
			if got := strings.Contains(joined, "✨"); got != tt.wantHeading {
				t.Fatalf("heading present = %v, want %v:\n%s", got, tt.wantHeading, joined)
			}
		})
	}
}

// TestRenderReleaseNotesNarrowUncapped pins the compact fallback for a narrow
// transcript with no height cap: every row is clamped, and the whole URL, Read
// more label and hint survive across wrapped rows.
func TestRenderReleaseNotesNarrowUncapped(t *testing.T) {
	t.Parallel()
	b := newTestBuffer(t)
	const url = "https://example.com/releases/v1.2.3"
	b.AppendReleaseNotes("v1.2.3", strings.Repeat("body ", 50), url, false, true)
	rows := releaseNotesTranscript(t, b, 12)
	if strings.Contains(stripANSI(strings.Join(rows, "\n")), "┌") {
		t.Fatalf("narrow uncapped card must use the compact fallback:\n%s", strings.Join(rows, "\n"))
	}
	assertReleaseNotesRowWidths(t, rows, 12)
	joined := stripANSI(strings.Join(rows, "\n"))
	flat := strings.ReplaceAll(joined, "\n", "")
	if !strings.Contains(flat, url) {
		t.Fatalf("complete url missing:\n%s", joined)
	}
	if !strings.Contains(flat, "Read more:") {
		t.Fatalf("omitted body must be marked with Read more:\n%s", joined)
	}
	if !strings.Contains(flat, "/release-notes off") {
		t.Fatalf("hint missing:\n%s", joined)
	}
	if strings.Contains(flat, "body") {
		t.Fatalf("compact fallback must drop the body:\n%s", joined)
	}
}

// TestRenderReleaseNotesCompactHeadingClamped pins that the compact heading
// stays on one row and is clamped to the transcript width.
func TestRenderReleaseNotesCompactHeadingClamped(t *testing.T) {
	t.Parallel()
	b := newTestBuffer(t)
	b.AppendReleaseNotes("v1.2.3", "body", "https://example.com/v1.2.3", false, true)
	b.setReleaseNotesMaxLines(20)
	rows := releaseNotesTranscript(t, b, 16)
	assertReleaseNotesRowWidths(t, rows, 16)
	if got := stripANSI(rows[0]); !strings.HasPrefix(got, "✨ v1.2.3") || !strings.HasSuffix(got, "…") {
		t.Fatalf("first row = %q, want a clamped heading", got)
	}
}

// TestReleaseNotesClippingMarksTruncation pins that stored body text clipped at
// its rune cap is reported as truncated and the card shows a Read more line
// instead of an inline ellipsis, while the stored body stays free of one.
func TestReleaseNotesClippingMarksTruncation(t *testing.T) {
	t.Parallel()
	b := newTestBuffer(t)
	longBody := strings.Repeat("b", releaseNotesMaxBodyRunes+100)
	longLink := "https://example.com/" + strings.Repeat("x", releaseNotesMaxLinkRunes)
	b.AppendReleaseNotes("v1.2.3", longBody, longLink, false, false)
	d := b.segments[0].notesData
	if d == nil {
		t.Fatal("notesData is nil")
	}
	if got := len([]rune(d.body)); got != releaseNotesMaxBodyRunes {
		t.Fatalf("body runes = %d, want %d", got, releaseNotesMaxBodyRunes)
	}
	if strings.HasSuffix(d.body, "…") {
		t.Fatalf("stored body must not gain an inline ellipsis: %q", d.body[len(d.body)-8:])
	}
	if !d.bodyTruncated {
		t.Fatal("clipped body must be marked truncated")
	}
	if got := len([]rune(d.link)); got != releaseNotesMaxLinkRunes {
		t.Fatalf("link runes = %d, want %d", got, releaseNotesMaxLinkRunes)
	}
	if !strings.HasSuffix(d.link, "…") {
		t.Fatalf("clipped link must keep a visible ellipsis: %q", d.link[len(d.link)-8:])
	}
	b.setReleaseNotesMaxLines(60)
	if joined := stripANSI(strings.Join(releaseNotesTranscript(t, b, 200), "\n")); !strings.Contains(joined, "Read more:") {
		t.Fatalf("clipped body has no Read more line:\n%s", joined)
	}
}

func TestRenderReleaseNotesHintOnlyWhenAutomatic(t *testing.T) {
	t.Parallel()
	for _, automatic := range []bool{true, false} {
		b := newTestBuffer(t)
		b.AppendReleaseNotes("v1.2.3", "body", "https://example.com/notes", false, automatic)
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
	b.AppendReleaseNotes("v1.2.3", "", "https://example.com/notes", false, false)
	b.setReleaseNotesMaxLines(30)
	joined := stripANSI(strings.Join(releaseNotesTranscript(t, b, 100), "\n"))
	if !strings.Contains(joined, "https://example.com/notes") {
		t.Fatalf("link missing with empty body:\n%s", joined)
	}
	if strings.Contains(joined, "Read more:") {
		t.Fatalf("empty body must not show a Read more line:\n%s", joined)
	}
}

// TestReleaseNotesHeightCapRefresh pins that changing the cap after a render
// drops the cached render, its inactive-width alternates, and the string cache,
// so a height-only resize reflows the card.
func TestReleaseNotesHeightCapRefresh(t *testing.T) {
	t.Parallel()
	b := newTestBuffer(t)
	b.AppendReleaseNotes("v1.0.0", strings.Repeat("body text that wraps. ", 60), "https://example.com/releases/v1.0.0", false, true)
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
	m.content.AppendReleaseNotes("v1.0.0", strings.Repeat("body text that wraps. ", 200), "https://example.com/releases/v1.0.0", false, true)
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
