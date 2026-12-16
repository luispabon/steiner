package tui

import (
	"fmt"
	"strings"

	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/luispabon/steiner/internal/interactive"
	"github.com/luispabon/steiner/internal/tui/theme"
)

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
			lines = append(lines, renderFocusedPickerRow(m.styles.PaletteItemActive, ansi.Truncate(m.styles.Accent.Render(selectionPrefix)+row, innerW, ""), innerW))
		} else {
			lines = append(lines, lipgloss.NewStyle().
				Width(innerW).
				MaxWidth(innerW).
				Render(ansi.Truncate(idlePrefix+row, innerW, "")))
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
