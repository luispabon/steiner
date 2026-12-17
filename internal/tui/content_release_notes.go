package tui

import (
	"strings"

	"github.com/luispabon/steiner/internal/toolpreview"
	"github.com/luispabon/steiner/internal/update"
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
	// body cannot wrap into an unbounded row slice. A clipped body is reported
	// by the card's Read more line rather than an inline ellipsis; a clipped
	// link keeps a trailing ellipsis.
	releaseNotesMaxTitleRunes = 512
	releaseNotesMaxLinkRunes  = 2048
	releaseNotesMaxBodyRunes  = 8192
)

// releaseNotesData is a display-only release-notes card. The stored strings are
// already sanitized and clipped; rendering formats the body as Markdown and
// truncates the rendered rows to the card's budget.
type releaseNotesData struct {
	title     string
	body      string
	link      string
	automatic bool
	// bodyTruncated records that an upstream or local size limit omitted body
	// text. The card then shows a Read more line, which stays distinguishable
	// from a legitimate ellipsis in the notes.
	bodyTruncated bool
}

// AppendReleaseNotes appends a display-only release-notes card. The card never
// enters model context, session history or output events, and it does not
// finalize an in-flight stream. bodyTruncated reports that the fetch cut the
// body at its size bound. automatic adds the "Don't show again" hint. The
// renderer caps the card at half the conversation viewport height.
func (b *contentBuffer) AppendReleaseNotes(title, body, link string, bodyTruncated, automatic bool) {
	b.segments = append(b.segments, contentSegment{
		kind:        segmentReleaseNotes,
		notesData:   newReleaseNotesData(title, body, link, bodyTruncated, automatic),
		renderDirty: true,
	})
}

func newReleaseNotesData(title, body, link string, bodyTruncated, automatic bool) *releaseNotesData {
	body = strings.TrimSpace(toolpreview.SanitizeDisplayText(body))
	if bodyTruncated {
		// The fetch appends the marker when it cuts the body, so strip it and
		// let the card show its own Read more line.
		body = strings.TrimSpace(strings.TrimSuffix(body, update.BodyTruncatedSuffix))
	}
	clippedBody, clipped := releaseNotesClipText(body, releaseNotesMaxBodyRunes)
	return &releaseNotesData{
		title:         releaseNotesClip(strings.TrimSpace(singleLineDisplayText(title)), releaseNotesMaxTitleRunes),
		body:          clippedBody,
		link:          releaseNotesClipEllipsis(strings.TrimSpace(singleLineDisplayText(link)), releaseNotesMaxLinkRunes),
		automatic:     automatic,
		bodyTruncated: bodyTruncated || clipped,
	}
}

// releaseNotesClipEllipsis bounds text and marks a clipped tail with an
// ellipsis, so a clipped link cannot silently change to another target.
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
	clipped, _ := releaseNotesClipText(text, maxRunes)
	return clipped
}

// releaseNotesClipText bounds text and reports whether it cut anything, so the
// caller can show an explicit truncation signal.
func releaseNotesClipText(text string, maxRunes int) (string, bool) {
	if len(text) <= maxRunes {
		return text, false
	}
	runes := []rune(text)
	if len(runes) <= maxRunes {
		return text, false
	}
	return string(runes[:maxRunes]), true
}
