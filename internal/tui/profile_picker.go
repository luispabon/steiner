package tui

import (
	"fmt"
	"strings"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/luispabon/steiner/internal/interactive"
	"github.com/luispabon/steiner/internal/tui/theme"
)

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

// profilePickerFrameMode is the chrome reduction available at a given height.
// The picker drops vertical padding first, then the divider, so the search row
// and one focused row survive on terminals where the framed box still fits.
type profilePickerFrameMode struct {
	padding int
	divider bool
}

var profilePickerFrameModes = []profilePickerFrameMode{
	{padding: 1, divider: true},
	{padding: 0, divider: true},
	{padding: 0, divider: false},
}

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

// profilePickerOverlay is a search-and-select overlay for /profile, listing
// configured profile names with fuzzy filtering and an optional preview of the
// highlighted profile's configured model references.
type profilePickerOverlay struct {
	OverlayShell
	query          pickerQuery
	allNames       []string
	candidates     []string
	matchIndexes   [][]int
	selection      int
	scrollOffset   int
	previewScroll  int
	currentProfile string
	previews       map[string]interactive.ProfilePreview
	styles         *theme.Styles
}

// newProfilePickerOverlay constructs an uninitialised profile picker.
func newProfilePickerOverlay(styles *theme.Styles) profilePickerOverlay {
	return profilePickerOverlay{styles: styles, query: newPickerQuery()}
}

// Open opens the picker, initialising entries from names and positioning the
// selection on current if present. Callers that have profile previews should
// use OpenWithPreviews.
func (m profilePickerOverlay) Open(names []string, current string) profilePickerOverlay {
	return m.OpenWithPreviews(names, current, nil)
}

// OpenWithPreviews opens the picker with the projection used to preview the
// highlighted profile. A nil or missing entry renders the picker without a
// preview.
func (m profilePickerOverlay) OpenWithPreviews(names []string, current string, previews map[string]interactive.ProfilePreview) profilePickerOverlay {
	m.OverlayShell = m.openShell()
	m.query.Reset()
	m.selection = 0
	m.scrollOffset = 0
	m.previewScroll = 0
	m.currentProfile = current
	m.previews = previews
	m.allNames = append([]string(nil), names...)
	m.candidates = append([]string(nil), names...)
	m.matchIndexes = nil

	for i, name := range m.candidates {
		if name == current {
			m.selection = i
			if i >= maxDisplay {
				m.scrollOffset = i - maxDisplay + 1
			}
			break
		}
	}

	return m
}

// Close closes the picker.
func (m profilePickerOverlay) Close() profilePickerOverlay {
	m.OverlayShell = m.closeShell()
	return m
}

// Update handles key events for search, navigation, and dismissal with the
// default eight-row list viewport.
func (m profilePickerOverlay) Update(msg tea.Msg) (profilePickerOverlay, tea.Cmd) {
	return m.UpdateWithPageSize(msg, maxDisplay)
}

// UpdateWithPageSize handles key events for search, navigation, and dismissal
// with a page size matching the rows the current geometry can show. Detail
// scrolling resets whenever the highlighted profile changes, including when a
// filter leaves no match.
func (m profilePickerOverlay) UpdateWithPageSize(msg tea.Msg, pageSize int) (profilePickerOverlay, tea.Cmd) {
	if !m.IsOpen() {
		return m, nil
	}
	before, hadBefore := m.SelectedName()
	switch updateSearchPickerWithPageSize(&m.query, &m.selection, &m.scrollOffset, &m.candidates, m.allNames, pageSize, msg, func(query string, entries []string) []string {
		results, indexes := fuzzyMatchProfileNames(entries, query)
		m.matchIndexes = indexes
		return results
	}) {
	case searchPickerClosed:
		return m.Close(), nil
	case searchPickerHandled, searchPickerIgnored:
	default:
		return m, nil
	}
	after, hasAfter := m.SelectedName()
	if !hasAfter || !hadBefore || after != before {
		m.previewScroll = 0
	}
	return m, nil
}

// SelectedName returns the currently highlighted profile name, if any.
func (m profilePickerOverlay) SelectedName() (string, bool) {
	if m.selection >= 0 && m.selection < len(m.candidates) {
		return m.candidates[m.selection], true
	}
	return "", false
}

// View renders the overlay using the shell dimensions as the full terminal
// size and no composer reservation. It exists for direct picker tests and
// callers; the Model renders with ViewWithGeometry.
func (m profilePickerOverlay) View() string {
	if !m.IsOpen() {
		return ""
	}
	return m.ViewWithGeometry(m.width, m.height, 0)
}

// ViewWithGeometry renders the overlay for the current content width, terminal
// height and bottom composer reservation. It returns an empty string when the
// terminal cannot show even the search row and one list row, so the caller can
// omit the overlay instead of drawing it over the composer.
func (m profilePickerOverlay) ViewWithGeometry(contentWidth, terminalHeight, anchorOffset int) string {
	if !m.IsOpen() {
		return ""
	}
	layout := m.layout(contentWidth, terminalHeight, anchorOffset)
	if !layout.valid {
		return ""
	}
	return m.renderWithLayout(layout)
}

// layout allocates the frame and chrome, then splits the body between the
// profile list and the assignment details once the inner width reaches
// profilePickerSplitMinInnerWidth. In split mode both panes share the body
// height: the left pane holds up to eight list rows plus the overflow footer,
// the right pane scrolls its details under the legend and scroll hint. Narrower
// terminals keep the stacked layout, where the list and footer are reserved
// before the details. On a short terminal the frame drops padding and then the
// divider before the picker is hidden.
func (m profilePickerOverlay) layout(contentWidth, terminalHeight, anchorOffset int) profilePickerLayout {
	if contentWidth < profilePickerMinWidth {
		return profilePickerLayout{}
	}
	available := terminalHeight - anchorOffset
	listRequired := 0
	if len(m.candidates) > 0 {
		listRequired = 1
	}
	frame, ok := profilePickerFrame(available, listRequired)
	if !ok {
		return profilePickerLayout{}
	}

	chromeRows := 1 // search row
	if frame.divider {
		chromeRows++
	}
	bodyBudget := available - profilePickerBorderRows - 2*frame.padding
	innerWidth := min(profilePickerMaxInnerWidth, contentWidth-profilePickerWidthOverhead)
	layout := profilePickerLayout{
		valid:           true,
		split:           innerWidth >= profilePickerSplitMinInnerWidth,
		innerWidth:      innerWidth,
		listWidth:       innerWidth,
		detailWidth:     innerWidth,
		verticalPadding: frame.padding,
		showDivider:     frame.divider,
	}
	bodyRows := bodyBudget - chromeRows
	if layout.split {
		layout.listWidth = profilePickerSplitListWidth
		layout.detailWidth = innerWidth - profilePickerSplitListWidth - profilePickerSplitGap
		m.allocateSplitBody(&layout, bodyRows)
		return layout
	}
	m.allocateStackedBody(&layout, bodyRows)
	return layout
}

// allocateStackedBody keeps the approved stacked order: the list takes up to
// eight rows, the overflow footer is reserved before the details, and the
// details take whatever remains.
func (m profilePickerOverlay) allocateStackedBody(layout *profilePickerLayout, bodyRows int) {
	layout.listRows = min(maxDisplay, len(m.candidates), bodyRows)
	windowStart := m.listWindow(layout.listRows)
	remaining := bodyRows - layout.listRows
	layout.showMore = len(m.candidates) > windowStart+layout.listRows && remaining > 0
	if layout.showMore {
		remaining--
	}

	details := m.previewRows(layout.detailWidth)
	if len(details) == 0 || remaining == 0 {
		return
	}
	preview, _ := m.selectedPreview()
	applyProfilePreviewBudget(layout, remaining, details, preview)
}

// allocateSplitBody gives both panes the same row budget. The list keeps its
// row priority and shows the overflow footer only when a body row is left over,
// so the focused profile survives a short terminal.
func (m profilePickerOverlay) allocateSplitBody(layout *profilePickerLayout, bodyRows int) {
	if bodyRows <= 0 {
		return
	}
	layout.listRows = min(maxDisplay, len(m.candidates), bodyRows)
	windowStart := m.listWindow(layout.listRows)
	layout.showMore = len(m.candidates) > windowStart+layout.listRows && bodyRows > layout.listRows

	details := m.previewRows(layout.detailWidth)
	if len(details) == 0 {
		return
	}
	preview, _ := m.selectedPreview()
	applyProfilePreviewBudget(layout, bodyRows, details, preview)
}

// profilePickerFrame picks the least reduced chrome that fits the search row
// and, when there are candidates, one focused row.
func profilePickerFrame(available, listRequired int) (profilePickerFrameMode, bool) {
	for _, frame := range profilePickerFrameModes {
		chromeRows := 1
		if frame.divider {
			chromeRows++
		}
		if available-profilePickerBorderRows-2*frame.padding >= chromeRows+listRequired {
			return frame, true
		}
	}
	return profilePickerFrameMode{}, false
}

// applyProfilePreviewBudget splits the rows left after the search, list and
// footer between the preview details, its legend, the blank separator above the
// legend and its scroll hint. Details keep the last row; chrome only takes a row
// when at least one detail row remains. The separator is optional and only uses
// a row no detail row needs, so clipped details keep every visible row.
func applyProfilePreviewBudget(layout *profilePickerLayout, remaining int, details []string, preview interactive.ProfilePreview) {
	capacity := remaining
	layout.showScrollHint = len(details) > capacity && capacity >= 2
	if layout.showScrollHint {
		capacity--
	}
	layout.showLegend = previewHasInherited(preview) &&
		(len(details) < capacity || (len(details) > capacity && capacity >= 3))
	if layout.showLegend {
		capacity--
		layout.showLegendGap = len(details) < capacity
		if layout.showLegendGap {
			capacity--
		}
	}
	layout.detailRows = capacity
}

func (m profilePickerOverlay) renderWithLayout(layout profilePickerLayout) string {
	innerW := layout.innerWidth
	lines := make([]string, 0, layout.listRows+layout.detailRows+7)
	divider := lipgloss.NewStyle().Foreground(lipgloss.Color(theme.BorderSoft)).Render(strings.Repeat("─", innerW))
	if layout.split {
		lines = append(lines, m.renderSearchHeader(innerW))
		if layout.showDivider {
			lines = append(lines, divider)
		}
		lines = append(lines, m.renderSplitBody(layout)...)
	} else {
		lines = append(lines, m.renderPreviewLines(layout)...)
		lines = append(lines, m.renderSearchHeader(innerW))
		if layout.showDivider {
			lines = append(lines, divider)
		}
		lines = append(lines, m.renderListLines(layout)...)
	}

	body := lipgloss.JoinVertical(lipgloss.Left, lines...)
	// WithBg is required: nested lipgloss renders emit ANSI resets that clear
	// cell backgrounds in transparent terminals; the box Background() does not
	// re-apply after resets inside the body.
	return theme.WithBg(m.styles.PaletteOverlay.Width(innerW+4).Padding(layout.verticalPadding, 1).Render(body), theme.BgElev)
}

// renderSplitBody lays the profile list and the assignment details side by side
// at the full body height, joined by a divider column. The list, including its
// overflow footer, is bottom aligned so the profile pane hugs the pane floor
// while the details start at the top. Rows beyond a pane's content are blank.
func (m profilePickerOverlay) renderSplitBody(layout profilePickerLayout) []string {
	left := m.renderListLines(layout)
	right := m.renderPreviewLines(layout)
	rows := max(len(left), len(right))
	if rows == 0 {
		return nil
	}
	divider := lipgloss.NewStyle().Foreground(lipgloss.Color(theme.BorderSoft)).Render("│") + " "
	blankLeft := strings.Repeat(" ", layout.listWidth)
	blankRight := strings.Repeat(" ", layout.detailWidth)
	leftStart := rows - len(left)
	lines := make([]string, 0, rows)
	for i := range rows {
		leftRow := blankLeft
		if i >= leftStart {
			leftRow = padCells(left[i-leftStart], layout.listWidth)
		}
		rightRow := blankRight
		if i < len(right) {
			rightRow = padCells(right[i], layout.detailWidth)
		}
		lines = append(lines, leftRow+divider+rightRow)
	}
	return lines
}

// renderListLines renders the candidate rows and the list overflow footer, the
// left pane in split mode.
func (m profilePickerOverlay) renderListLines(layout profilePickerLayout) []string {
	scrollOffset := m.listWindow(layout.listRows)
	lines := m.renderCandidateRows(layout.listWidth, layout.listRows, scrollOffset)
	if !layout.showMore {
		return lines
	}
	remaining := len(m.candidates) - (scrollOffset + layout.listRows)
	if remaining <= 0 {
		return lines
	}
	footer := truncateOverlayText(fmt.Sprintf("… and %d more", remaining), layout.listWidth)
	return append(lines, lipgloss.NewStyle().
		Width(layout.listWidth).
		Foreground(lipgloss.Color(theme.FgMute)).
		Render(footer))
}

func (m profilePickerOverlay) renderPreviewLines(layout profilePickerLayout) []string {
	details := m.previewRows(layout.detailWidth)
	if len(details) == 0 || layout.detailRows == 0 {
		return nil
	}
	scroll := m.clampedPreviewScroll(len(details), layout.detailRows)
	end := min(scroll+layout.detailRows, len(details))
	lines := make([]string, 0, end-scroll+2)
	for _, row := range details[scroll:end] {
		lines = append(lines, padCells(row, layout.detailWidth))
	}
	if layout.showLegend {
		if layout.showLegendGap {
			lines = append(lines, strings.Repeat(" ", layout.detailWidth))
		}
		lines = append(lines, previewLegendLine(layout.detailWidth, m.styles))
	}
	if layout.showScrollHint {
		lines = append(lines, previewChromeLine("shift+up/down scroll details", layout.detailWidth))
	}
	return lines
}

func (m profilePickerOverlay) renderSearchHeader(innerW int) string {
	prefixText, _ := truncateMatchedText("/profile", nil, innerW)
	styledPrefix := m.styles.Accent.Render(prefixText)
	lineWidth := lipgloss.Width(styledPrefix) + 1
	// A typed query needs at least one cell for the text and one for the
	// cursor. Without them pickerQuery.View sets a zero textinput width, which
	// renders the whole query and wraps the header.
	if lineWidth >= innerW || (m.query.Value() != "" && innerW-lineWidth-1 < 1) {
		return fitHeaderLine(styledPrefix, innerW)
	}

	name, hasName := m.SelectedName()
	hintText := "search profiles…"
	if hasName {
		hintText = name
	}
	hint := ""
	if available := innerW - lineWidth; available > 0 {
		if clipped, _ := truncateMatchedText(hintText, nil, available); clipped != "" {
			if hasName {
				hint = m.styles.Accent.Render(clipped)
			} else {
				hint = lipgloss.NewStyle().Foreground(lipgloss.Color(theme.FgMute)).Render(clipped)
			}
		}
	}
	return fitHeaderLine(m.query.View(innerW, styledPrefix, hint), innerW)
}

// fitHeaderLine truncates an ANSI-styled header to width cells and pads it.
// lipgloss Width wraps before MaxWidth truncates, so composing a wide query
// that way leaves newlines in the row; truncate directly instead.
func fitHeaderLine(line string, width int) string {
	return padCells(ansi.Truncate(line, max(0, width), ""), width)
}

func (m profilePickerOverlay) listWindow(listRows int) int {
	offset := m.scrollOffset
	if listRows > 0 {
		scrollSearchPickerIntoViewWithPageSize(&m.selection, &offset, listRows)
	}
	return offset
}

func (m profilePickerOverlay) renderCandidateRows(innerW, listRows, scrollOffset int) []string {
	const selectionPrefix = "> "
	const idlePrefix = "  "

	nameStyle := lipgloss.NewStyle().Foreground(lipgloss.Color(theme.Fg))
	currentStyle := m.styles.PaletteItemCurrent
	nameWidth := innerW - lipgloss.Width(selectionPrefix)
	lines := make([]string, 0, listRows)
	for i := scrollOffset; i < min(scrollOffset+listRows, len(m.candidates)); i++ {
		name := m.candidates[i]
		matchedIndexes := []int(nil)
		if i < len(m.matchIndexes) {
			matchedIndexes = m.matchIndexes[i]
		}
		baseStyle := nameStyle
		if name == m.currentProfile {
			baseStyle = currentStyle
		}
		row := ""
		if nameWidth > 0 {
			display, matched := truncateMatchedText(name, matchedIndexes, nameWidth)
			row = renderMatchedText(display, matched, baseStyle, m.styles.AccentColor)
		}
		if i == m.selection {
			lines = append(lines, m.styles.PaletteItemActive.
				Width(innerW).
				MaxWidth(innerW).
				Render(m.styles.Accent.Render(selectionPrefix)+row))
		} else {
			lines = append(lines, lipgloss.NewStyle().
				Width(innerW).
				MaxWidth(innerW).
				Render(idlePrefix+row))
		}
	}
	return lines
}

// scrollDetail moves the preview by one row without touching the query or the
// highlighted profile, clamped to the rows the current geometry can show.
func (m profilePickerOverlay) scrollDetail(delta, contentWidth, terminalHeight, anchorOffset int) profilePickerOverlay {
	layout := m.layout(contentWidth, terminalHeight, anchorOffset)
	if !layout.valid || layout.detailRows < 1 {
		return m
	}
	rows := m.previewRows(layout.detailWidth)
	maxScroll := max(0, len(rows)-layout.detailRows)
	// A resize can leave the stored offset beyond the new maximum. Clamp it
	// before applying the delta so the first key moves from the visible end.
	m.previewScroll = min(max(m.previewScroll, 0), maxScroll)
	m.previewScroll = min(max(m.previewScroll+delta, 0), maxScroll)
	return m
}

func (m profilePickerOverlay) clampedPreviewScroll(rowCount, capacity int) int {
	if capacity <= 0 {
		return 0
	}
	return min(max(m.previewScroll, 0), max(0, rowCount-capacity))
}

func (m profilePickerOverlay) previewRows(width int) []string {
	preview, name, ok := m.selectedPreviewWithName()
	if !ok {
		return nil
	}
	return renderProfilePreview(preview, name, width, m.styles)
}

func (m profilePickerOverlay) selectedPreview() (interactive.ProfilePreview, bool) {
	preview, _, ok := m.selectedPreviewWithName()
	return preview, ok
}

func (m profilePickerOverlay) selectedPreviewWithName() (interactive.ProfilePreview, string, bool) {
	name, ok := m.SelectedName()
	if !ok || name == "" || m.previews == nil {
		return interactive.ProfilePreview{}, "", false
	}
	preview, ok := m.previews[name]
	if !ok {
		return interactive.ProfilePreview{}, "", false
	}
	return preview, name, true
}

func previewHasInherited(preview interactive.ProfilePreview) bool {
	if preview.Advisor.Inherited || preview.CompactionFallback.Inherited {
		return true
	}
	for _, roles := range [][]interactive.ProfileRoleAssignment{preview.SubAgents, preview.OneShot, preview.WorkflowHandoff} {
		for _, role := range roles {
			if role.Assignment.Inherited {
				return true
			}
		}
	}
	return false
}

func previewChromeLine(text string, width int) string {
	return lipgloss.NewStyle().
		Width(width).
		Foreground(lipgloss.Color(theme.FgMute)).
		Render(truncateOverlayText(text, width))
}

// previewLegendLine renders the inherited-marker legend in the same FgDim the
// inherited marker uses, with the whole clipped line in italic.
func previewLegendLine(width int, styles *theme.Styles) string {
	legend := profilePreviewMarker + " inherited from the profile default"
	text := truncateOverlayText(legend, width)
	if width < 1 {
		return previewChromeLine(legend, width)
	}
	if !strings.HasPrefix(text, profilePreviewMarker) {
		// A single-cell legend keeps the marker instead of a bare ellipsis.
		text = profilePreviewMarker
	}
	return lipgloss.NewStyle().Width(width).Render(styles.FgDim.Italic(true).Render(text))
}

func fuzzyMatchProfileNames(names []string, query string) ([]string, [][]int) {
	hits := fuzzyRank(names, query, func(name string) []string {
		return []string{name}
	}, false)

	results := make([]string, 0, len(hits))
	indexes := make([][]int, 0, len(hits))
	for _, hit := range hits {
		results = append(results, hit.entry)
		indexes = append(indexes, hit.positions)
	}
	return results, indexes
}
