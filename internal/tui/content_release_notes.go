package tui

import (
	"strings"

	"github.com/luispabon/steiner/internal/output"
)

const (
	// releaseNotesHintText tells the reader how to stop automatic release
	// notes. It renders only on automatic cards.
	releaseNotesHintText = "Don't show again: /release-notes off"
	// releaseNotesSeparatorRows is the single blank transcript row
	// joinSeparator inserts around the card. The renderer reserves it so the
	// card's whole footprint stays inside releaseNotesMaxLines.
	releaseNotesSeparatorRows = 1
	// The rune caps bound stored display text so a pathological title, link or
	// body cannot wrap into an unbounded row slice. A clipped body or link keeps
	// a trailing ellipsis so the truncation is visible.
	releaseNotesMaxTitleRunes = 512
	releaseNotesMaxLinkRunes  = 2048
	releaseNotesMaxBodyRunes  = 8192
)

// releaseNotesData is a display-only release-notes card. The stored strings are
// already sanitized and clipped; rendering only wraps and truncates them.
type releaseNotesData struct {
	title     string
	body      string
	link      string
	automatic bool
}

// AppendReleaseNotes appends a display-only release-notes card. The card never
// enters model context, session history or output events, and it does not
// finalize an in-flight stream. automatic adds the "Don't show again" hint.
// The renderer caps the card at half the conversation viewport height.
func (b *contentBuffer) AppendReleaseNotes(title, body, link string, automatic bool) {
	b.segments = append(b.segments, contentSegment{
		kind:        segmentReleaseNotes,
		notesData:   newReleaseNotesData(title, body, link, automatic),
		renderDirty: true,
	})
}

func newReleaseNotesData(title, body, link string, automatic bool) *releaseNotesData {
	return &releaseNotesData{
		title:     releaseNotesClip(strings.TrimSpace(singleLineDisplayText(title)), releaseNotesMaxTitleRunes),
		body:      releaseNotesClipEllipsis(strings.TrimSpace(output.SanitizeDisplayText(body)), releaseNotesMaxBodyRunes),
		link:      releaseNotesClipEllipsis(strings.TrimSpace(singleLineDisplayText(link)), releaseNotesMaxLinkRunes),
		automatic: automatic,
	}
}

// releaseNotesClipEllipsis bounds text and marks a clipped tail with an
// ellipsis, so a body or link signals truncation even when the height cap is
// uncapped and no row limit applies.
func releaseNotesClipEllipsis(text string, maxRunes int) string {
	if len(text) <= maxRunes {
		return text
	}
	runes := []rune(text)
	if len(runes) <= maxRunes {
		return text
	}
	return string(runes[:maxRunes-1]) + "…"
}

// setReleaseNotesMaxLines updates the release-notes height cap, which follows
// half the conversation viewport height. A changed cap re-renders every
// release-notes card and drops the caches that still hold its old render: the
// string cache and the settled prefix. Inactive-width renders are rejected by
// stampCurrent, which compares the cap.
func (b *contentBuffer) setReleaseNotesMaxLines(lines int) {
	lines = max(0, lines)
	if b.releaseNotesMaxLines == lines {
		return
	}
	b.releaseNotesMaxLines = lines
	invalidated := false
	for i := range b.segments {
		if b.segments[i].kind != segmentReleaseNotes {
			continue
		}
		invalidated = true
		b.segments[i].renderDirty = true
		b.invalidatePrefixIfCached(i)
	}
	if !invalidated {
		return
	}
	b.stringCacheWidth = 0
	b.stringCacheBlocks = nil
}

func releaseNotesClip(text string, maxRunes int) string {
	if len(text) <= maxRunes {
		return text
	}
	runes := []rune(text)
	if len(runes) <= maxRunes {
		return text
	}
	return string(runes[:maxRunes])
}
