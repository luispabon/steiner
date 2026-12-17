package tui

import (
	"strings"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/luispabon/steiner/internal/tui/theme"
)

// OverlayShell is a reusable framed overlay chrome shared by concrete overlays
// (e.g. filePickerOverlay, context viewer) that are placed over the base TUI
// model.  It handles open/closed state, dimensions, the title/header line, a
// horizontal divider below the header, the padded body region, footer help-chip
// rendering, and bottom-anchored placement over a base view string.
//
// Concrete overlays embed OverlayShell, add their own state, and delegate frame
// rendering via Render.  Placement in the parent Model.View is handled by
// PlaceBottomAnchored.
type OverlayShell struct {
	// open tracks whether the overlay is currently visible.
	open bool
	// width and height are the terminal dimensions passed in from the parent.
	width  int
	height int
	// title is displayed in the overlay header.
	title string
	// preferredWidth is the ideal width for this overlay, clamped to [1, width-4].
	// 0 means use the default (width-4).
	preferredWidth int
}

// IsOpen reports whether the overlay is currently visible.
func (o OverlayShell) IsOpen() bool {
	return o.open
}

// WithDimensions returns a copy of the overlay shell with updated terminal dimensions.
func (o OverlayShell) WithDimensions(width, height int) OverlayShell {
	o.width = width
	o.height = height
	return o
}

func (o OverlayShell) shellHeight() int {
	return o.height
}

// WithTitle returns a copy of the overlay shell with the given title.
func (o OverlayShell) WithTitle(title string) OverlayShell {
	o.title = title
	return o
}

// WithPreferredWidth returns a copy of the overlay shell with the given preferred width.
func (o OverlayShell) WithPreferredWidth(w int) OverlayShell {
	o.preferredWidth = w
	return o
}

// open returns a copy of the shell in the open state.
func (o OverlayShell) openShell() OverlayShell {
	o.open = true
	return o
}

// closeShell returns a copy of the shell in the closed state.
func (o OverlayShell) closeShell() OverlayShell {
	o.open = false
	return o
}

// Bounds on the scrollable body rows of framed overlays.
const (
	overlayMinBodyLines = 3
	overlayMaxBodyLines = 30
	// overlayScrollBaseChrome counts the rows around a scrollable body other
	// than the footer: one header line, two dividers and the box's vertical
	// padding.
	overlayScrollBaseChrome = 5
)

// scrollableOverlayBox is Styles.PaletteOverlay, whose fixed fields do not vary
// with accent or palette. OverlayShell carries no styles pointer.
var scrollableOverlayBox = theme.BuildStyles(theme.AccentAmber).PaletteOverlay

// bodyVisibleHeight returns the number of body rows that fit the terminal
// height after reserving chromeLines rows for the header, dividers, footer and
// padding. The result is clamped to [overlayMinBodyLines, overlayMaxBodyLines].
func (o OverlayShell) bodyVisibleHeight(chromeLines int) int {
	return min(max(o.height-chromeLines, overlayMinBodyLines), overlayMaxBodyLines)
}

// scrollKeyResult describes the outcome of interpreting a key press against
// the shared scroll/paging/close key bindings used by overlays that render a
// scrollable, line-based body (e.g. mcpOverlay, lspOverlay).
type scrollKeyResult struct {
	// handled reports whether the key press matched a scroll or close binding.
	handled bool
	// close reports whether the overlay should close (Esc/Enter).
	close bool
	// offset is the new scroll offset; meaningful only when handled is true
	// and close is false.
	offset int
}

// handleScrollKey interprets a key press against the shared ↑/↓, j/k,
// PgUp/PgDown, Home/End and Esc/Enter bindings used by scrollable overlays,
// given the current scroll offset, the number of visible body lines and the
// total number of body lines. It holds no per-overlay state, so overlays
// that differ only in list contents and rendering can share it: the caller
// applies the returned offset or close action to its own concrete type.
func (o OverlayShell) handleScrollKey(msg tea.Msg, offset, visibleHeight, totalLines int) scrollKeyResult {
	keyMsg, ok := msg.(tea.KeyPressMsg)
	if !ok {
		return scrollKeyResult{}
	}

	clamp := func(v int) int {
		if v < 0 {
			v = 0
		}
		maxOffset := totalLines - visibleHeight
		if maxOffset < 0 {
			maxOffset = 0
		}
		if v > maxOffset {
			v = maxOffset
		}
		return v
	}

	switch keyMsg.Code {
	case tea.KeyEsc, tea.KeyEnter:
		return scrollKeyResult{handled: true, close: true}
	case tea.KeyUp:
		return scrollKeyResult{handled: true, offset: clamp(offset - 1)}
	case tea.KeyDown:
		return scrollKeyResult{handled: true, offset: clamp(offset + 1)}
	case tea.KeyPgUp:
		return scrollKeyResult{handled: true, offset: clamp(offset - visibleHeight)}
	case tea.KeyPgDown:
		return scrollKeyResult{handled: true, offset: clamp(offset + visibleHeight)}
	case tea.KeyHome:
		return scrollKeyResult{handled: true, offset: clamp(0)}
	case tea.KeyEnd:
		return scrollKeyResult{handled: true, offset: clamp(totalLines)}
	}
	switch keyMsg.Text {
	case "k":
		return scrollKeyResult{handled: true, offset: clamp(offset - 1)}
	case "j":
		return scrollKeyResult{handled: true, offset: clamp(offset + 1)}
	}
	return scrollKeyResult{}
}

// overlayWidth computes the width of the framed box from the terminal width.
func (o OverlayShell) overlayWidth() int {
	w := max(1, o.width-4)
	if o.preferredWidth > 0 && o.preferredWidth < w {
		w = o.preferredWidth
	}
	return w
}

// InnerWidth returns the usable content width inside the box padding.
func (o OverlayShell) InnerWidth() int {
	return max(0, o.overlayWidth()-4)
}

// Divider returns a horizontal rule string sized to the inner width.
func (o OverlayShell) Divider() string {
	return lipgloss.NewStyle().Foreground(lipgloss.Color(theme.BorderSoft)).Render(strings.Repeat("─", o.InnerWidth()))
}

// FooterChip renders a single key-hint label using the shared chip style.
func FooterChip(label string) string {
	return lipgloss.NewStyle().
		Background(lipgloss.Color(theme.BgElev2)).
		Foreground(lipgloss.Color(theme.FgFaint)).
		Padding(0, 1).
		Render(label)
}

// RenderFooter renders a footer bar from a pre-assembled footer text string,
// sized to the inner width.
func (o OverlayShell) RenderFooter(footerText string) string {
	return lipgloss.NewStyle().Foreground(lipgloss.Color(theme.FgMute)).Width(o.InnerWidth()).Render(footerText)
}

// Render wraps body lines (already joined) in the shared overlay frame — a
// bordered box with padding — and returns the complete framed overlay string.
// The caller is responsible for assembling body lines (header, divider, list,
// footer divider, footer) before calling Render.
func (o OverlayShell) Render(box lipgloss.Style, body string) string {
	return box.Width(o.overlayWidth()).Padding(1, 1).Render(body)
}

// RenderWithBg renders the overlay body with the given box style and wraps the
// result in WithBg(bg). The bg pass is required because nested lipgloss renders
// emit ANSI resets that clear cell backgrounds in transparent terminals; the box
// style's Background() only fills padding/border cells and does not re-apply
// after resets inside the body.
func (o OverlayShell) RenderWithBg(box lipgloss.Style, body string, bg string) string {
	return theme.WithBg(o.Render(box, body), bg)
}

// RenderScrollable composes a scrollable overlay frame: header, divider, the
// visible window of lines starting at offset, divider and footer. footer is raw
// footer text rendered with RenderFooter; its explicit newlines count as extra
// chrome rows so a multi-line footer shrinks the body window. offset is clamped
// to [0, len(lines)]; callers clamp it to the last full page before rendering.
func (o OverlayShell) RenderScrollable(header, footer string, lines []string, offset int) string {
	footerRows := strings.Count(footer, "\n") + 1
	visible := o.bodyVisibleHeight(overlayScrollBaseChrome + footerRows)
	start := min(max(offset, 0), len(lines))
	end := min(len(lines), start+visible)
	body := lipgloss.JoinVertical(lipgloss.Left, lines[start:end]...)
	full := lipgloss.JoinVertical(lipgloss.Left,
		header,
		o.Divider(),
		body,
		o.Divider(),
		o.RenderFooter(footer),
	)
	return o.RenderWithBg(scrollableOverlayBox, full, theme.BgElev)
}

// PlaceBottomAnchoredAt composites the overlay string over the base view
// string using the file picker's bottom-anchored placement strategy: the
// overlay sits just above the input area, shifted right by xOffset columns to
// stay left-aligned with the content area when a sidebar occupies the left
// margin (pass 0 when there is no offset). inputHeight is the number of rows
// occupied by the input box and status bar at the bottom of the base view.
func (o OverlayShell) PlaceBottomAnchoredAt(base, overlay string, inputHeight, xOffset int) string {
	baseLines := strings.Split(base, "\n")
	olLines := strings.Split(overlay, "\n")

	height := o.height
	if height < 1 {
		height = len(baseLines)
	}
	startY := height - len(olLines) - inputHeight
	if startY < 0 {
		startY = 0
	}

	for i := 0; i < len(olLines) && startY+i < len(baseLines); i++ {
		idx := startY + i
		olWidth := lipgloss.Width(olLines[i])
		if xOffset <= 0 {
			baseRight := ansi.TruncateLeft(baseLines[idx], olWidth, "")
			baseLines[idx] = olLines[i] + baseRight
		} else {
			left := padOverlayLine(ansi.Cut(baseLines[idx], 0, xOffset), xOffset)
			baseRight := ansi.TruncateLeft(baseLines[idx], xOffset+olWidth, "")
			baseLines[idx] = left + olLines[i] + baseRight
		}
	}
	return strings.Join(baseLines, "\n")
}

// composeCenteredOverlay composites overlay over base at the center of the
// given terminal bounds without clearing content outside the overlay bounds.
func composeCenteredOverlay(base, overlay string, width, height int) string {
	var c overlayComposeCache
	return c.compose(base, overlay, width, height, false)
}

func composeOverlayLine(base, overlay string, totalWidth, startX, overlayWidth int) string {
	visibleStart := max(0, startX)
	overlayOffset := max(0, -startX)
	visibleWidth := min(overlayWidth-overlayOffset, totalWidth-visibleStart)
	if visibleWidth <= 0 {
		return base
	}

	left := padOverlayLine(ansi.Cut(base, 0, visibleStart), visibleStart)
	mid := padOverlayLine(ansi.Cut(overlay, overlayOffset, overlayOffset+visibleWidth), visibleWidth)
	rightWidth := totalWidth - visibleStart - visibleWidth
	right := padOverlayLine(ansi.Cut(base, visibleStart+visibleWidth, totalWidth), rightWidth)

	return left + mid + right
}

// safeSuffix returns the last n characters of s, or all of s if it is shorter than n.
func safeSuffix(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[len(s)-n:]
}
