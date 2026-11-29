package tui

import (
	"fmt"
	"strings"

	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"
)

const (
	// releaseNotesHeadingPrefix and releaseNotesHeadingSuffix frame the card's
	// first line, such as "✨ v0.46.0 release notes".
	releaseNotesHeadingPrefix = "✨ "
	releaseNotesHeadingSuffix = " release notes"
	// releaseNotesReadMoreLabel heads the release URL when the card dropped
	// body text, so truncation is explicit rather than an inline ellipsis.
	releaseNotesReadMoreLabel = "Read more:"
	// releaseNotesBoxChrome is the width the card's border (2) and horizontal
	// padding (2) consume.
	releaseNotesBoxChrome = 4
	// releaseNotesMinBoxWidth is the narrowest transcript width that renders
	// the bordered card; below it the compact fallback is used.
	releaseNotesMinBoxWidth = 24
	// releaseNotesCompactMinRows is the fewest capped rows, separator included,
	// that can hold the heading and link inside a border. Below it the card
	// renders border-free.
	releaseNotesCompactMinRows = 5
	// releaseNotesUncappedRows is the default transcript-row budget used until
	// layout publishes the viewport cap, so an uncapped wide, narrow or
	// pathological card cannot wrap into unbounded rows first. Both the box and
	// the compact fallback obey it.
	releaseNotesUncappedRows = 20
)

// renderReleaseNotesSegment draws a display-only release-notes card. The card
// stays within its transcript-row budget, the blank separator row joinSeparator
// adds included. The body is rendered as Markdown and its rows are truncated
// first; the heading and link are kept, and a truncated body is marked with a
// Read more line. A short viewport or narrow transcript gets the compact
// fallback.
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

// releaseNotesCardRows lays out the bordered card's interior rows. The
// heading carries the title, the body is rendered as Markdown and row-counted
// after rendering, and the link is kept. total is the row budget from
// releaseNotesBudget, separator gap excluded. ok is false when the budget
// cannot hold the heading, link and hint, which sends the card to the compact
// fallback.
func (b *contentBuffer) releaseNotesCardRows(d *releaseNotesData, inner, total int) (rows []string, ok bool) {
	budget := total - 2 // interior rows; the top and bottom border take two
	if budget < 1 {
		return nil, false
	}

	bodyRows := b.releaseNotesBodyRows(d.body, inner)
	var hintRows []string
	if d.automatic {
		hintRows = releaseNotesStyledRows(releaseNotesWrap(releaseNotesHintText, inner), -1, inner, b.styles.FgFaint)
	}

	// fixedRows counts everything except body rows: heading, the gap before
	// the body, the gap and rows of the footer, and the hint.
	fixedRows := func(footer, hint []string, withBody bool) int {
		n := 1 + len(hint)
		if withBody {
			n++
		}
		if len(footer) > 0 {
			n += 1 + len(footer)
		}
		return n
	}

	footer := b.releaseNotesFooterRows(d.link, inner, d.bodyTruncated)
	if fixedRows(footer, hintRows, len(bodyRows) > 0) > budget {
		hintRows = nil
	}
	bodyBudget := budget - fixedRows(footer, hintRows, len(bodyRows) > 0)
	if len(bodyRows) > bodyBudget {
		footer = b.releaseNotesFooterRows(d.link, inner, true)
		if fixedRows(footer, hintRows, len(bodyRows) > 0) > budget {
			hintRows = nil
		}
		bodyBudget = budget - fixedRows(footer, hintRows, len(bodyRows) > 0)
	}
	if bodyBudget < 0 || fixedRows(footer, hintRows, false) > budget {
		return nil, false
	}
	bodyRows = bodyRows[:min(len(bodyRows), bodyBudget)]

	rows = make([]string, 0, budget)
	rows = append(rows, b.renderReleaseNotesHeading(d.title, inner))
	if len(bodyRows) > 0 {
		rows = append(rows, "")
		rows = append(rows, bodyRows...)
	}
	if len(footer) > 0 {
		rows = append(rows, "")
		rows = append(rows, footer...)
	}
	rows = append(rows, hintRows...)
	return rows, true
}

// releaseNotesHeadingText builds the card heading from the stored release
// title. A missing title leaves the heading without a version.
func releaseNotesHeadingText(title string) string {
	title = strings.TrimSpace(title)
	if title == "" {
		return releaseNotesHeadingPrefix + strings.TrimSpace(releaseNotesHeadingSuffix)
	}
	return releaseNotesHeadingPrefix + title + releaseNotesHeadingSuffix
}

// renderReleaseNotesHeading renders the card's first line, clamped to width so
// a long release title cannot wrap the heading.
func (b *contentBuffer) renderReleaseNotesHeading(title string, width int) string {
	return b.styles.Accent.Bold(true).Render(releaseNotesClampRow(releaseNotesHeadingText(title), width))
}

// releaseNotesBodyRows renders the sanitized body as themed Markdown rows and
// clips each row to width. Row counting therefore happens on the formatted
// output. A Glamour failure falls back to plain wrapped text.
func (b *contentBuffer) releaseNotesBodyRows(body string, width int) []string {
	body = strings.TrimSpace(body)
	if body == "" {
		return nil
	}
	slot := b.glamour.slot(width)
	rendered, err := renderMarkdownBlock(markdownBlockParams{
		block:       body,
		width:       width,
		styles:      b.styles,
		styleSheet:  b.glamourStyleSheet,
		renderer:    &slot.renderer,
		renderWidth: &slot.width,
	})
	if err == nil {
		if rows := releaseNotesMarkdownRows(rendered, width); len(rows) > 0 {
			return rows
		}
	}
	if err != nil {
		b.lastRenderErr = fmt.Errorf("render release notes markdown: %w", err)
	}
	return releaseNotesStyledRows(releaseNotesWrap(body, width), -1, width, b.baseTextStyle())
}

// releaseNotesMarkdownRows turns rendered Markdown into display rows, dropping
// the renderer's document margins and clipping every row to width without
// splitting an escape sequence.
func releaseNotesMarkdownRows(rendered string, width int) []string {
	lines := strings.Split(strings.Trim(rendered, "\n"), "\n")
	for i, line := range lines {
		lines[i] = strings.TrimRight(ansi.Truncate(line, max(1, width), ""), " ")
	}
	for len(lines) > 0 && releaseNotesBlankRow(lines[0]) {
		lines = lines[1:]
	}
	for len(lines) > 0 && releaseNotesBlankRow(lines[len(lines)-1]) {
		lines = lines[:len(lines)-1]
	}
	return lines
}

func releaseNotesBlankRow(row string) bool {
	return strings.TrimSpace(ansi.Strip(row)) == ""
}

// releaseNotesFooterRows renders the card's link block. Body text was dropped
// when truncated is true, so a bold Read more label precedes the URL; a whole
// note keeps the bare URL.
func (b *contentBuffer) releaseNotesFooterRows(link string, width int, truncated bool) []string {
	if link == "" {
		return nil
	}
	if !truncated {
		return releaseNotesStyledRows(releaseNotesWrap(link, width), -1, width, b.styles.Accent)
	}
	label := releaseNotesReadMoreLabel
	linkStyle := b.styles.Accent
	labelStyle := b.baseTextStyle().Bold(true)

	rows := make([]string, 0, 2)
	remaining := label
	for _, row := range releaseNotesWrap(label+" "+link, width) {
		boldLen := releaseNotesLabelPrefixLen(row, &remaining)
		styled := labelStyle.Render(releaseNotesClampRow(row[:boldLen], width))
		if rest := row[boldLen:]; rest != "" {
			styled += linkStyle.Render(releaseNotesClampRow(rest, width))
		}
		rows = append(rows, styled)
	}
	return rows
}

// releaseNotesLabelPrefixLen returns how many leading bytes of row belong to
// the remaining label, advancing the cursor past spaces a wrap dropped.
func releaseNotesLabelPrefixLen(row string, remaining *string) int {
	n := 0
	for n < len(row) && *remaining != "" && row[n] == (*remaining)[0] {
		n++
		*remaining = (*remaining)[1:]
	}
	*remaining = strings.TrimLeft(*remaining, " ")
	return n
}

// renderReleaseNotesCompact renders the border-free fallback used when the cap
// or the transcript width cannot hold the card. The complete URL outranks the
// Read more label, heading and hint: it is wrapped and kept whole whenever the
// cap leaves room for it, and only when it cannot fit at all is it truncated
// (with an ellipsis) to the cap, because the cap is never violated. The Read
// more label appears only when the URL still fits beside it. Every row is
// clamped to width. limit comes from releaseNotesBudget and is always
// positive.
func (b *contentBuffer) renderReleaseNotesCompact(d *releaseNotesData, width, limit int) string {
	width = max(1, width)
	linkRows := b.releaseNotesFooterRows(d.link, width, false)
	// The compact layout drops the body, so a non-empty body is omitted text.
	if d.bodyTruncated || d.body != "" {
		if readMore := b.releaseNotesFooterRows(d.link, width, true); len(readMore) > 0 && len(readMore) <= limit {
			linkRows = readMore
		}
	}
	if len(linkRows) > limit {
		linkRows = releaseNotesRowLimit(linkRows, limit, width)
	}
	remaining := limit - len(linkRows)
	rows := make([]string, 0, len(linkRows)+2)
	if remaining > 0 {
		rows = append(rows, b.renderReleaseNotesHeading(d.title, width))
		remaining--
	}
	rows = append(rows, linkRows...)
	if d.automatic && remaining > 0 {
		hintRows := releaseNotesRowLimit(releaseNotesWrap(releaseNotesHintText, width), remaining, width)
		rows = append(rows, releaseNotesStyledRows(hintRows, -1, width, b.styles.FgFaint)...)
	}
	if len(rows) == 0 {
		return ""
	}
	return strings.Join(rows, "\n") + "\n"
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
