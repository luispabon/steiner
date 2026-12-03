package tui

import (
	"fmt"
	"strings"
)

// renderNoticeSegment renders a notice as one line: a severity glyph, the
// scope's agent ID when the notice came from a sub-agent, the display text in
// the base foreground, and a muted ×N suffix when the notice collapsed more
// than one occurrence. Notices have no border and are not wrapped, so the
// scope prefix needs no width budget.
func (b *contentBuffer) renderNoticeSegment(segment contentSegment) string {
	glyph := b.styles.FgMute.Render("○")
	switch segment.noticeSeverity {
	case noticeError:
		glyph = b.styles.ErrorStyle.Render("✗")
	case noticeWarn:
		glyph = b.styles.WarningStyle.Render("⚠")
	}
	line := glyph + " "
	if scope := strings.TrimSpace(singleLineDisplayText(segment.noticeScope)); scope != "" {
		line += b.styles.FgDim.Render(scope) + " " + b.styles.FgMute.Render("·") + " "
	}
	line += b.baseTextStyle().Render(segment.text)
	if segment.noticeCount > 1 {
		line += " " + b.styles.FgMute.Render(fmt.Sprintf("×%d", segment.noticeCount))
	}
	return line + "\n"
}
