package tui

import "github.com/luispabon/steiner/internal/interactive"

const (
	// profilePickerMaxInnerWidth bounds the overlay on wide terminals. The
	// wide-preview threshold is a 92-cell inner width (18-cell list + 2-cell gap
	// + 72-cell detail), where the preview renderer switches to its two-column
	// layout; split mode starts at the 72-cell split threshold. This cap leaves
	// the detail pane up to 96 cells for long references.
	profilePickerMaxInnerWidth = 116
	// The framed box costs six columns: a two-column border, two columns of
	// horizontal padding, and the two spare columns the inner Width adds around
	// the body. Vertical padding is budgeted per frame below.
	profilePickerWidthOverhead = 6
	// Borders always cost two rows; vertical padding is added on top.
	profilePickerBorderRows = 2
	profilePickerMinWidth   = profilePickerWidthOverhead + 1
	// profilePickerSplitMinInnerWidth is the narrowest inner width that keeps a
	// fixed profile list beside a readable assignment pane.
	profilePickerSplitMinInnerWidth = 72
	// profilePickerSplitListWidth keeps profile names in a narrow list so the
	// detail pane gets the cells needed for its own two-column layout.
	profilePickerSplitListWidth = 18
	// profilePickerSplitGap is the pane divider plus the space after it.
	profilePickerSplitGap = 2
)

// profilePickerLayout is the height and width budget for one render or key
// press. It is derived from the live terminal geometry so a resize, a taller
// composer or a sidebar never leaves the picker overlapping other rows.
type profilePickerLayout struct {
	valid           bool
	split           bool
	innerWidth      int
	listWidth       int
	detailWidth     int
	listRows        int
	detailRows      int
	verticalPadding int
	showDivider     bool
	showMore        bool
	showLegend      bool
	showLegendGap   bool
	showScrollHint  bool
}

// layout allocates the frame and body from one row budget so every rendered
// row stays above the composer as the terminal grows.
func (m profilePickerOverlay) layout(contentWidth, terminalHeight, anchorOffset int) profilePickerLayout {
	if contentWidth < profilePickerMinWidth {
		return profilePickerLayout{}
	}
	budget := terminalHeight - anchorOffset - profilePickerBorderRows - 1
	if budget < 0 || (len(m.candidates) > 0 && budget < 1) {
		return profilePickerLayout{}
	}

	innerWidth := min(profilePickerMaxInnerWidth, contentWidth-profilePickerWidthOverhead)
	layout := profilePickerLayout{
		valid:       true,
		split:       innerWidth >= profilePickerSplitMinInnerWidth,
		innerWidth:  innerWidth,
		listWidth:   innerWidth,
		detailWidth: innerWidth,
	}
	if layout.split {
		layout.listWidth = profilePickerSplitListWidth
		layout.detailWidth = innerWidth - profilePickerSplitListWidth - profilePickerSplitGap
	}
	m.allocateBody(&layout, budget)
	return layout
}

// profilePickerBodyBudget carries the row accounting one picker body
// allocation shares between its minimum, chrome and growth stages.
type profilePickerBodyBudget struct {
	candidates int
	listFloor  int
	details    []string
	preview    interactive.ProfilePreview
	minPreview int
	footerRows int
	listNeed   int
	coreNeed   int
	extra      int
	bodyRows   int
	growth     int
}

// allocateBody reserves the core list and preview before adding frame chrome or
// extra rows. The same row count bounds both panes in split mode.
func (m profilePickerOverlay) allocateBody(layout *profilePickerLayout, budget int) {
	b := m.measureBodyBudget(*layout)
	allocateBodyChrome(layout, &b, budget)

	listRows := min(b.listFloor, b.candidates, b.bodyRows)
	// A missing preview (names-only picker) must not cap the list rows.
	if layout.split && budget < b.coreNeed && b.minPreview > 0 {
		listRows = min(listRows, b.minPreview)
	}
	if layout.split {
		m.allocateSplitBody(layout, b, listRows)
		return
	}
	m.allocateStackedBody(layout, b, listRows, budget)
}

// measureBodyBudget measures the fixed sections every body reserves: the list
// floor, its footer row and the preview minimum.
func (m profilePickerOverlay) measureBodyBudget(layout profilePickerLayout) profilePickerBodyBudget {
	b := profilePickerBodyBudget{candidates: len(m.candidates)}
	b.listFloor = min(3, maxDisplay, b.candidates)
	b.details = m.previewRows(layout.detailWidth)
	b.preview, _ = m.selectedPreview()
	if len(b.details) > 0 {
		b.minPreview = min(2, len(b.details))
		if previewHasInherited(b.preview) {
			b.minPreview++
		}
		if len(b.details) > 2 {
			b.minPreview++
		}
	}
	if b.candidates > b.listFloor {
		b.footerRows = 1
	}
	b.listNeed = b.listFloor + b.footerRows
	b.coreNeed = b.listNeed + b.minPreview
	if layout.split {
		b.coreNeed = max(b.listNeed, b.minPreview)
	}
	return b
}

// allocateBodyChrome spends the budget above the core need on the divider and
// vertical padding, then records the body rows and growth left over.
func allocateBodyChrome(layout *profilePickerLayout, b *profilePickerBodyBudget, budget int) {
	b.extra = max(0, budget-b.coreNeed)
	chrome := min(1, b.extra)
	layout.showDivider = chrome > 0
	if b.extra >= 3 {
		layout.verticalPadding = 1
		chrome = 3
	}
	b.bodyRows = budget - chrome
	if b.extra == 2 {
		// Keep one row idle so vertical padding at the next height costs one content row, not two.
		b.bodyRows--
	}
	if b.extra >= 3 {
		b.growth = b.extra - 3
	}
}

// allocateSplitBody sizes the shared list and preview window in split mode.
func (m profilePickerOverlay) allocateSplitBody(layout *profilePickerLayout, b profilePickerBodyBudget, listRows int) {
	if b.growth > 0 {
		listRows = min(maxDisplay, b.candidates, listRows+b.growth)
	}
	layout.listRows = listRows
	windowStart := m.listWindow(listRows)
	layout.showMore = b.candidates > windowStart+listRows && b.bodyRows > listRows
	if b.bodyRows >= b.minPreview {
		m.applyPreview(layout, b.bodyRows, b.details, b.preview)
	}
}

// allocateStackedBody sizes the list above the preview when the panes stack.
func (m profilePickerOverlay) allocateStackedBody(layout *profilePickerLayout, b profilePickerBodyBudget, listRows, budget int) {
	remaining := max(0, b.bodyRows-listRows-b.footerRows)
	if budget >= b.coreNeed && b.growth > 0 {
		listExtra := min(maxDisplay-listRows, b.candidates-listRows, b.growth, max(0, remaining-b.minPreview-b.footerRows))
		listRows += listExtra
		remaining -= listExtra
	}
	layout.listRows = listRows
	windowStart := m.listWindow(listRows)
	layout.showMore = b.candidates > windowStart+listRows && b.bodyRows-listRows > 0
	if layout.showMore {
		remaining = max(0, remaining-1)
	}
	if remaining >= b.minPreview {
		m.applyPreview(layout, remaining, b.details, b.preview)
	}
}

func (m profilePickerOverlay) applyPreview(layout *profilePickerLayout, rows int, details []string, preview interactive.ProfilePreview) {
	if len(details) == 0 || rows <= 0 {
		return
	}
	applyProfilePreviewBudget(layout, rows, details, preview)
}

// applyProfilePreviewBudget reserves a visible detail row before an inherited
// legend, and reserves a scroll hint whenever clipped details have room for it.
func applyProfilePreviewBudget(layout *profilePickerLayout, rows int, details []string, preview interactive.ProfilePreview) {
	if rows <= 0 || len(details) == 0 {
		return
	}
	inherited := previewHasInherited(preview)
	capacity := rows
	if inherited && capacity > 1 {
		layout.showLegend = true
		capacity--
	}
	if len(details) > capacity {
		if capacity > 1 {
			layout.showScrollHint = true
			capacity--
		}
	} else if layout.showLegend && rows > len(details)+1 {
		layout.showLegendGap = true
		capacity--
	}
	layout.detailRows = min(len(details), capacity)
}
