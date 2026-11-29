package tui

import (
	"strings"

	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"
)

const (
	// releaseNotesLabel heads the card and the compact fallback.
	releaseNotesLabel = "✦ release notes"
	// releaseNotesBoxChrome is the width the card's border (2) and horizontal
	// padding (2) consume.
	releaseNotesBoxChrome = 4
	// releaseNotesMinBoxWidth is the narrowest transcript width that renders
	// the bordered card; below it the compact fallback is used.
	releaseNotesMinBoxWidth = 24
	// releaseNotesCompactMinRows is the fewest capped rows, separator included,
	// that can hold the label, title and link inside a border. Below it the card
	// renders border-free.
	releaseNotesCompactMinRows = 5
	// releaseNotesMaxTitleRows bounds the title rows.
	releaseNotesMaxTitleRows = 2
	// releaseNotesUncappedRows is the default transcript-row budget used until
	// layout publishes the viewport cap, so an uncapped wide, narrow or
	// pathological card cannot wrap into unbounded rows first. Both the box and
	// the compact fallback obey it.
	releaseNotesUncappedRows = 20
)

// renderReleaseNotesSegment draws a display-only release-notes card. The card
// stays within its transcript-row budget, the blank separator row joinSeparator
// adds included. Body text is truncated first; the link is kept whole. A short
// viewport or narrow transcript gets the compact fallback.
func (b *contentBuffer) renderReleaseNotesSegment(segment contentSegment, width int) string {
	d := segment.notesData
	if d == nil || width < 1 {
		return ""
	}
	total, ok := releaseNotesBudget(b.releaseNotesMaxLines)
	if !ok {
		return ""
	}
	if width < releaseNotesMinBoxWidth || total < releaseNotesCompactMinRows {
		return b.renderReleaseNotesCompact(d, width, total)
	}
	rows, ok := b.releaseNotesCardRows(d, max(1, width-releaseNotesBoxChrome), total)
	if !ok {
		return b.renderReleaseNotesCompact(d, width, total)
	}
	if len(rows) == 0 {
		return ""
	}
	return renderStyledBox(strings.Join(rows, "\n"), b.styles.AccentColor, lipgloss.Color(b.styles.Palette.ContentBG), width) + "\n"
}

// releaseNotesBudget returns the transcript rows one card may use, the
// separator gap excluded, and whether a card fits at all. An unpublished cap
// (0) uses releaseNotesUncappedRows.
func releaseNotesBudget(maxLines int) (total int, ok bool) {
	if maxLines <= 0 {
		return releaseNotesUncappedRows - releaseNotesSeparatorRows, true
	}
	total = maxLines - releaseNotesSeparatorRows
	return total, total >= 1
}

// releaseNotesCardRows lays out the bordered card's interior rows, spending the
// budget on the title and link before the body. ok is false when the budget
// cannot hold the label, title and link even without the header, which sends
// the card to the compact fallback. total is the row budget from
// releaseNotesBudget, separator gap excluded.
func (b *contentBuffer) releaseNotesCardRows(d *releaseNotesData, inner, total int) (rows []string, ok bool) {
	titleRows := releaseNotesRowLimit(releaseNotesWrap(d.title, inner), releaseNotesMaxTitleRows, inner)
	linkRows := releaseNotesWrap(d.link, inner)
	var hintRows []string
	if d.automatic {
		hintRows = releaseNotesWrap(releaseNotesHintText, inner)
	}

	budget := total - 2 // interior rows; the top and bottom border take two
	headerRows := 1
	linkBlockRows := len(linkRows) + len(hintRows)
	blankRow := 0
	if linkBlockRows > 0 {
		blankRow = 1
	}
	fixed := headerRows + len(titleRows) + linkBlockRows + blankRow
	if fixed > budget {
		headerRows = 0
		fixed--
	}
	if fixed > budget {
		return nil, false
	}
	bodyRows := releaseNotesRowLimit(releaseNotesWrap(d.body, inner), budget-fixed, inner)

	rows = make([]string, 0, fixed+len(bodyRows))
	if headerRows > 0 {
		rows = append(rows, b.styles.Accent.Bold(true).Render(releaseNotesLabel))
	}
	for _, row := range titleRows {
		rows = append(rows, b.baseTextStyle().Bold(true).Render(row))
	}
	for _, row := range bodyRows {
		rows = append(rows, b.baseTextStyle().Render(row))
	}
	if blankRow > 0 {
		rows = append(rows, "")
	}
	for _, row := range linkRows {
		rows = append(rows, b.styles.Accent.Render(row))
	}
	for _, row := range hintRows {
		rows = append(rows, b.styles.FgFaint.Render(row))
	}
	return rows, true
}

// renderReleaseNotesCompact renders the border-free fallback used when the cap
// or the transcript width cannot hold the card. The complete URL outranks the
// label, title and hint: it is wrapped and kept whole whenever the cap leaves
// room for it, and only when it cannot fit at all is it truncated (with an
// ellipsis) to the cap, because the cap is never violated. Every row is clamped
// to width. limit comes from releaseNotesBudget and is always positive.
func (b *contentBuffer) renderReleaseNotesCompact(d *releaseNotesData, width, limit int) string {
	width = max(1, width)
	linkRows := releaseNotesWrap(d.link, width)
	if len(linkRows) > limit {
		return strings.Join(releaseNotesStyledRows(linkRows, limit, width, b.styles.Accent), "\n") + "\n"
	}
	remaining := limit - len(linkRows)
	rows := make([]string, 0, len(linkRows)+3)
	if remaining > 0 {
		rows = append(rows, b.renderReleaseNotesCompactTitle(d.title, width))
		remaining--
	}
	rows = append(rows, releaseNotesStyledRows(linkRows, -1, width, b.styles.Accent)...)
	if d.automatic && remaining > 0 {
		hintRows := releaseNotesRowLimit(releaseNotesWrap(releaseNotesHintText, width), remaining, width)
		rows = append(rows, releaseNotesStyledRows(hintRows, -1, width, b.styles.FgFaint)...)
	}
	if len(rows) == 0 {
		return ""
	}
	return strings.Join(rows, "\n") + "\n"
}

// renderReleaseNotesCompactTitle renders the label and title on one row,
// clamped to width; a line with no room for both keeps the label alone.
func (b *contentBuffer) renderReleaseNotesCompactTitle(title string, width int) string {
	labelStyle := b.styles.Accent.Bold(true)
	titleWidth := width - lipgloss.Width(releaseNotesLabel) - 1
	if title == "" || titleWidth < 1 {
		return labelStyle.Render(releaseNotesClampRow(releaseNotesLabel, width))
	}
	return labelStyle.Render(releaseNotesLabel) + " " + b.baseTextStyle().Bold(true).Render(releaseNotesClampRow(title, titleWidth))
}

// releaseNotesStyledRows clamps each plain row to width, applies style and
// keeps at most limit rows (negative limit keeps every row).
func releaseNotesStyledRows(rows []string, limit, width int, style lipgloss.Style) []string {
	rows = releaseNotesRowLimit(rows, limit, width)
	out := make([]string, 0, len(rows))
	for _, row := range rows {
		out = append(out, style.Render(releaseNotesClampRow(row, width)))
	}
	return out
}

// releaseNotesClampRow truncates plain text to width cells with an ellipsis.
func releaseNotesClampRow(text string, width int) string {
	return truncateRunes(text, max(1, width))
}

// releaseNotesWrap splits display text into rows of at most width cells. Stored
// card text is sanitized already; tabs only need widening for the wrapper.
func releaseNotesWrap(text string, width int) []string {
	text = strings.TrimSpace(strings.ReplaceAll(text, "\t", "  "))
	if text == "" || width < 1 {
		return nil
	}
	return strings.Split(ansi.Wrap(text, width, ""), "\n")
}

// releaseNotesRowLimit keeps at most limit rows, marking the last kept row with
// an ellipsis when rows were dropped. A negative limit keeps every row.
func releaseNotesRowLimit(rows []string, limit, width int) []string {
	if limit < 0 {
		return rows
	}
	if limit == 0 {
		return nil
	}
	if len(rows) <= limit {
		return rows
	}
	kept := rows[:limit:limit]
	kept[limit-1] = releaseNotesEllipsisRow(kept[limit-1], width)
	return kept
}

func releaseNotesEllipsisRow(row string, width int) string {
	row = strings.TrimRight(row, " ")
	if width <= 1 {
		return "…"
	}
	if lipgloss.Width(row) >= width {
		row = strings.TrimRight(ansi.Truncate(row, width-1, ""), " ")
	}
	return row + "…"
}
