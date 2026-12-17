package tui

import (
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"

	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/luispabon/steiner/internal/tui/theme"
)

// scrollableBodyLabels reports which body-NN labels survive in a rendered
// overlay, in order, so windowing assertions do not depend on frame layout.
func scrollableBodyLabels(rendered string, total int) []string {
	plain := ansi.Strip(rendered)
	var present []string
	for i := 0; i < total; i++ {
		label := fmt.Sprintf("body-%02d", i)
		if strings.Contains(plain, label) {
			present = append(present, label)
		}
	}
	return present
}

func bodyLabelRange(start, count int) []string {
	labels := make([]string, count)
	for i := range count {
		labels[i] = fmt.Sprintf("body-%02d", start+i)
	}
	return labels
}

func scrollableTestLines(total int) []string {
	lines := make([]string, total)
	for i := range lines {
		lines[i] = fmt.Sprintf("body-%02d", i)
	}
	return lines
}

func TestRenderScrollableFooterRowsShrinkBodyWindow(t *testing.T) {
	t.Parallel()
	lines := scrollableTestLines(20)
	shell := OverlayShell{width: 60, height: 20}
	tests := []struct {
		name       string
		footer     string
		wantFooter []string
		// wantBody is 20 minus overlayScrollBaseChrome (5) and the footer rows.
		wantBody int
	}{
		{name: "single-line footer", footer: "footer", wantFooter: []string{"footer"}, wantBody: 14},
		{name: "two-line footer", footer: "footer one\nfooter two", wantFooter: []string{"footer one", "footer two"}, wantBody: 13},
		{name: "three-line footer", footer: "one\ntwo\nthree", wantFooter: []string{"one", "two", "three"}, wantBody: 12},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			out := shell.RenderScrollable("HEADER", tt.footer, lines, 0)
			plain := ansi.Strip(out)
			if !strings.Contains(plain, "HEADER") {
				t.Errorf("rendered overlay missing header: %q", plain)
			}
			for _, line := range tt.wantFooter {
				if !strings.Contains(plain, line) {
					t.Errorf("rendered overlay missing footer line %q: %q", line, plain)
				}
			}
			if got := scrollableBodyLabels(out, len(lines)); !slices.Equal(got, bodyLabelRange(0, tt.wantBody)) {
				t.Errorf("visible body labels = %v, want %v", got, bodyLabelRange(0, tt.wantBody))
			}
		})
	}
}

func TestRenderScrollableUsageFooterMatchesChromeLines(t *testing.T) {
	t.Parallel()
	footerRows := strings.Count(usageFooter, "\n") + 1
	if got := overlayScrollBaseChrome + footerRows; got != usageOverlayChromeLines {
		t.Fatalf("usage footer chrome rows = %d, want usageOverlayChromeLines %d", got, usageOverlayChromeLines)
	}

	const height = 24
	shell := OverlayShell{width: 80, height: height}
	lines := scrollableTestLines(30)
	out := shell.RenderScrollable("Subscription usage", usageFooter, lines, 0)
	wantVisible := height - usageOverlayChromeLines
	if got := scrollableBodyLabels(out, len(lines)); !slices.Equal(got, bodyLabelRange(0, wantVisible)) {
		t.Errorf("visible body labels = %v, want %v", got, bodyLabelRange(0, wantVisible))
	}
	plain := ansi.Strip(out)
	for _, line := range strings.Split(usageFooter, "\n") {
		if !strings.Contains(plain, line) {
			t.Errorf("rendered usage overlay missing footer line %q", line)
		}
	}
}

func TestRenderScrollableClampsOffsetToLineBounds(t *testing.T) {
	t.Parallel()
	lines := scrollableTestLines(20)
	shell := OverlayShell{width: 60, height: 20}

	base := shell.RenderScrollable("HEADER", "footer", lines, 0)
	if got := shell.RenderScrollable("HEADER", "footer", lines, -5); got != base {
		t.Error("negative offset did not render the same window as offset 0")
	}

	mid := shell.RenderScrollable("HEADER", "footer", lines, 5)
	if got := scrollableBodyLabels(mid, len(lines)); !slices.Equal(got, bodyLabelRange(5, 14)) {
		t.Errorf("offset 5 body labels = %v, want %v", got, bodyLabelRange(5, 14))
	}

	// An offset inside the final page renders the short tail: RenderScrollable
	// clamps offset to the line slice bounds and leaves last-page clamping to
	// its callers (mcp/lsp/devlog scroll handlers, usage View).
	tail := shell.RenderScrollable("HEADER", "footer", lines, 19)
	if got := scrollableBodyLabels(tail, len(lines)); !slices.Equal(got, []string{"body-19"}) {
		t.Errorf("offset 19 body labels = %v, want [body-19]", got)
	}

	atEnd := shell.RenderScrollable("HEADER", "footer", lines, len(lines))
	if got := scrollableBodyLabels(atEnd, len(lines)); len(got) != 0 {
		t.Errorf("offset at end body labels = %v, want none", got)
	}
	if got := shell.RenderScrollable("HEADER", "footer", lines, len(lines)+7); got != atEnd {
		t.Error("offset past end did not clamp to the end of the line slice")
	}
	if plain := ansi.Strip(atEnd); !strings.Contains(plain, "HEADER") || !strings.Contains(plain, "footer") {
		t.Errorf("clamped overlay lost header or footer: %q", plain)
	}
}

// TestRenderScrollablePaletteOverlayInvariant pins that the box style
// RenderScrollable bakes in stays identical for every accent and palette, since
// OverlayShell carries no styles pointer of its own.
func TestRenderScrollablePaletteOverlayInvariant(t *testing.T) {
	t.Parallel()
	want := paletteOverlaySnapshot(scrollableOverlayBox)

	names := slices.Sorted(maps.Keys(theme.AccentPresets))
	accents := make([]string, 0, len(names)+1)
	accents = append(accents, theme.AccentAmber)
	for _, name := range names {
		accents = append(accents, theme.AccentPresets[name])
	}
	palettes := []theme.Palette{
		theme.DefaultPalette(),
		{SidebarBG: "#102030", ContentBG: "#405060"},
	}

	for _, accent := range accents {
		for _, palette := range palettes {
			got := theme.BuildStyles(accent, palette).PaletteOverlay
			if gotSnapshot := paletteOverlaySnapshot(got); gotSnapshot != want {
				t.Errorf("BuildStyles(%q, %+v).PaletteOverlay = %s, want %s", accent, palette, gotSnapshot, want)
			}
		}
	}
}

func paletteOverlaySnapshot(s lipgloss.Style) string {
	return fmt.Sprintf("fg=%s bg=%s bold=%t italic=%t underline=%t reverse=%t faint=%t blink=%t strike=%t border=%+v edges=%t%t%t%t bfg=%s,%s,%s,%s pad=%d,%d,%d,%d margin=%d,%d,%d,%d width=%d maxWidth=%d maxHeight=%d inline=%t",
		theme.ColorHex(s.GetForeground()),
		theme.ColorHex(s.GetBackground()),
		s.GetBold(), s.GetItalic(), s.GetUnderline(), s.GetReverse(), s.GetFaint(), s.GetBlink(), s.GetStrikethrough(),
		s.GetBorderStyle(),
		s.GetBorderTop(), s.GetBorderRight(), s.GetBorderBottom(), s.GetBorderLeft(),
		theme.ColorHex(s.GetBorderTopForeground()),
		theme.ColorHex(s.GetBorderRightForeground()),
		theme.ColorHex(s.GetBorderBottomForeground()),
		theme.ColorHex(s.GetBorderLeftForeground()),
		s.GetPaddingTop(), s.GetPaddingRight(), s.GetPaddingBottom(), s.GetPaddingLeft(),
		s.GetMarginTop(), s.GetMarginRight(), s.GetMarginBottom(), s.GetMarginLeft(),
		s.GetWidth(), s.GetMaxWidth(), s.GetMaxHeight(), s.GetInline())
}
