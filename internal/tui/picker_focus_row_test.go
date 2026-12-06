package tui

import (
	"strings"
	"testing"

	"charm.land/lipgloss/v2"
	uv "github.com/charmbracelet/ultraviolet"
	"github.com/charmbracelet/x/ansi"

	"github.com/luispabon/steiner/internal/tui/theme"
)

func TestRenderFocusedPickerRow(t *testing.T) {
	useTrueColor(t)
	active := lipgloss.NewStyle().Background(lipgloss.Color("#150c07"))
	t.Run("background across nested runs and padding", func(t *testing.T) {
		accent := lipgloss.Color("#d97757")
		swatch := lipgloss.NewStyle().Foreground(lipgloss.Color("#00ff00")).Render("█")
		base := lipgloss.NewStyle().Bold(true).Foreground(accent)
		content := lipgloss.NewStyle().Foreground(lipgloss.Color(theme.Fg)).Render("> ") + swatch + " " + renderMatchedText("amber", []int{0, 1}, base, accent)
		const width = 20
		got := renderFocusedPickerRow(active, content, width)
		cells := cellGrid(got, width)
		assertFocusBackground(t, cells, 0, width, "#150c07")
		assertPickerCellsBold(t, cells, 4, 9, true)
		assertPickerCellsUnderlined(t, cells, 4, 6, true)
		assertPickerCellsUnderlined(t, cells, 6, 9, false)
		assertPickerCellsForeground(t, cells, 4, 9, "#d97757")
		assertPickerCellsForeground(t, cells, 2, 3, "#00ff00")
		if gotWidth, wantWidth := ansi.StringWidth(got), width; gotWidth != wantWidth {
			t.Fatalf("width = %d, want %d", gotWidth, wantWidth)
		}

		boxed := theme.WithBg("|"+got+"  |", theme.BgElev)
		boxCells := cellGrid(boxed, width+4)
		assertFocusBackground(t, boxCells, 1, width+1, "#150c07")
		assertFocusBackground(t, boxCells, width+1, width+3, theme.BgElev)
		if !strings.HasSuffix(got, ansi.ResetStyle) {
			t.Fatalf("row lacks trailing reset: %q", got)
		}
	})

	t.Run("unicode clipping preserves width and text", func(t *testing.T) {
		for _, content := range []string{"世界ABC", "🙂abcdef"} {
			const width = 5
			want := active.Width(width).MaxWidth(width).Render(content)
			got := renderFocusedPickerRow(active, content, width)
			if ansi.StringWidth(got) != ansi.StringWidth(want) || ansi.Strip(got) != ansi.Strip(want) {
				t.Fatalf("rendered %q as %q, want text %q width %d", content, ansi.Strip(got), ansi.Strip(want), ansi.StringWidth(want))
			}
		}
	})

	t.Run("no background preserves output", func(t *testing.T) {
		style := lipgloss.NewStyle().Bold(true)
		want := style.Width(8).MaxWidth(8).Render("plain")
		if got := renderFocusedPickerRow(style, "plain", 8); got != want {
			t.Fatalf("rendered %q, want identical output %q", got, want)
		}
	})
}

func assertFocusBackground(t *testing.T, cells []*uv.Cell, start, end int, wantHex string) {
	t.Helper()
	for i := start; i < end; i++ {
		if got := theme.ColorHex(cells[i].Style.Bg); got != wantHex {
			t.Fatalf("cell %d (%q) background = %q, want %q", i, cells[i].Content, got, wantHex)
		}
	}
}
