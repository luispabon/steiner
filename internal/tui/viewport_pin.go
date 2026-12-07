package tui

import (
	"strings"

	"charm.land/lipgloss/v2"
)

type viewPin struct {
	active       bool
	target       toggleTarget
	off          int
	structureGen uint64
}

func (m *Model) isPinPadLine(contentLine int) bool {
	return m.pin.active && contentLine >= len(m.bgFormat.lines)
}

func (m *Model) isPinPadScreenRow(y int) bool {
	return m.isPinPadLine(m.contentLineAtScreenY(y))
}

func (m *Model) syncPinnedViewport(lines []string, widthChanged bool) bool {
	if !m.pin.active {
		return false
	}
	seg, row, ok := m.locateToggleTarget(m.pin.target)
	line, found := m.content.contentLineForSegmentRow(seg, row)
	n, height := len(lines), m.viewport.Height()
	c := line - m.pin.off
	if widthChanged || m.pin.structureGen != m.content.structureGen {
		m.pin = viewPin{}
		return false
	}
	if !ok || !found || c <= n-height {
		m.pin = viewPin{}
		m.setNormalViewportLines(lines)
		if !m.autoScroll {
			m.viewport.SetYOffset(clampContentTop(c, n, height) + m.contentTopPad)
		}
		return true
	}
	topPad := max(0, -c)
	bottomPad := c + height - n
	vw := m.viewport.Width()
	if m.padLineCacheWidth != vw || m.padLineCacheRendered == "" {
		m.padLineCacheWidth = vw
		m.padLineCacheRendered = lipgloss.NewStyle().
			Background(lipgloss.Color(m.resolvedPalette().ContentBG)).
			Render(strings.Repeat(" ", vw))
	}
	padded := make([]string, topPad, topPad+n+bottomPad)
	for i := range padded {
		padded[i] = m.padLineCacheRendered
	}
	lines = append(padded, lines...)
	for i := 0; i < bottomPad; i++ {
		lines = append(lines, m.padLineCacheRendered)
	}
	m.contentTopPad = topPad
	m.setViewportLines(lines)
	m.viewport.SetYOffset(max(0, c))
	return true
}

func (m *Model) setNormalViewportLines(lines []string) {
	vw := m.viewport.Width()
	pad := max(m.viewport.Height()-len(lines), 0)
	m.contentTopPad = pad
	if pad > 0 {
		if m.padLineCacheWidth != vw || m.padLineCacheRendered == "" {
			m.padLineCacheWidth = vw
			m.padLineCacheRendered = lipgloss.NewStyle().
				Background(lipgloss.Color(m.resolvedPalette().ContentBG)).
				Render(strings.Repeat(" ", vw))
		}
		padded := make([]string, pad, pad+len(lines))
		for i := range padded {
			padded[i] = m.padLineCacheRendered
		}
		lines = append(padded, lines...)
	}
	m.setViewportLines(lines)
	if m.autoScroll {
		m.viewport.GotoBottom()
	}
}

func clampContentTop(c, n, height int) int {
	return min(max(c, min(0, n-height)), max(0, n-height))
}
