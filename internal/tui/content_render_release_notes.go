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
)

// renderReleaseNotesSegment draws a display-only release-notes card. The card
// stays within releaseNotesMaxLines transcript rows, the blank separator row
// joinSeparator adds included. Body text is truncated first; the link is kept
// whole. A short viewport or narrow transcript gets the compact fallback.
func (b *contentBuffer) renderReleaseNotesSegment(segment contentSegment, width int) string {
	d := segment.notesData
	if d == nil || width < 1 {
		return ""
	}
	total := b.releaseNotesMaxLines
	if total > 0 {
		total -= releaseNotesSeparatorRows
		if total < 1 {
			return ""
		}
		if total < releaseNotesCompactMinRows || width < releaseNotesMinBoxWidth {
			return b.renderReleaseNotesCompact(d, width, total)
		}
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

// releaseNotesCardRows lays out the bordered card's interior rows, spending the
// cap on the title and link before the body. ok is false when the cap cannot
// hold the label, title and link even without the header, which sends the card
// to the compact fallback. total is the capped row budget including the
// separator gap, or 0 when uncapped.
func (b *contentBuffer) releaseNotesCardRows(d *releaseNotesData, inner, total int) (rows []string, ok bool) {
	titleRows := releaseNotesRowLimit(releaseNotesWrap(d.title, inner), releaseNotesMaxTitleRows, inner)
	linkRows := releaseNotesWrap(d.link, inner)
	var hintRows []string
	if d.automatic {
		hintRows = releaseNotesWrap(releaseNotesHintText, inner)
	}

	budget := -1 // interior rows; -1 means uncapped
	if total > 0 {
		budget = total - 2 // top and bottom border
	}
	headerRows := 1
	linkBlockRows := len(linkRows) + len(hintRows)
	blankRow := 0
	if linkBlockRows > 0 {
		blankRow = 1
	}
	fixed := headerRows + len(titleRows) + linkBlockRows + blankRow
	if budget >= 0 {
		if fixed > budget {
			headerRows = 0
			fixed--
		}
		if fixed > budget {
			return nil, false
		}
	}
	bodyLimit := -1
	if budget >= 0 {
		bodyLimit = budget - fixed
	}
	bodyRows := releaseNotesRowLimit(releaseNotesWrap(d.body, inner), bodyLimit, inner)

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
// or the transcript width cannot hold the card. Rows are priority ordered:
// label and title, link, then the hint. Text wraps rather than truncates where
// the link and the "don't show again" command must survive; when the cap is
// known the block is cut to limit rows.
func (b *contentBuffer) renderReleaseNotesCompact(d *releaseNotesData, width, limit int) string {
	label := b.styles.Accent.Bold(true).Render(releaseNotesLabel)
	rows := make([]string, 0, 5)
	if d.title != "" {
		titleWidth := max(1, width-lipgloss.Width(releaseNotesLabel)-1)
		rows = append(rows, label+" "+b.baseTextStyle().Bold(true).Render(truncateRunes(d.title, titleWidth)))
	} else {
		rows = append(rows, label)
	}
	for _, row := range releaseNotesWrap(d.link, width) {
		rows = append(rows, b.styles.Accent.Render(row))
	}
	if d.automatic {
		for _, row := range releaseNotesWrap(releaseNotesHintText, width) {
			rows = append(rows, b.styles.FgFaint.Render(row))
		}
	}
	if limit > 0 && len(rows) > limit {
		rows = rows[:limit]
	}
	return strings.Join(rows, "\n") + "\n"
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
