package theme

import "charm.land/lipgloss/v2"

const (
	checkGlyph = "✔"
	crossGlyph = "✗"
)

// CheckMark returns a green check glyph styled with Added.
func CheckMark() string {
	return lipgloss.NewStyle().Foreground(lipgloss.Color(Added)).Render(checkGlyph)
}

// CrossMark returns a red cross glyph styled with Removed.
func CrossMark() string {
	return lipgloss.NewStyle().Foreground(lipgloss.Color(Removed)).Render(crossGlyph)
}
