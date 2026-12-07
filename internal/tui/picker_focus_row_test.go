package tui

import (
	"strings"
	"testing"

	"charm.land/lipgloss/v2"
	uv "github.com/charmbracelet/ultraviolet"
	"github.com/charmbracelet/x/ansi"

	"github.com/luispabon/steiner/internal/config"
	"github.com/luispabon/steiner/internal/provider"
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

func TestNonProfilePickersKeepIntegratedFocusBackground(t *testing.T) {
	useTrueColor(t)
	styles := testStyles(theme.AccentPresets["amber"])
	const innerWidth = 40
	cases := []struct {
		name     string
		render   func() string
		idleText string
	}{
		{
			name: "accent",
			render: func() string {
				return newAccentPickerOverlay(styles).Open("amber").render(innerWidth)
			},
			idleText: "gold",
		},
		{
			name: "model",
			render: func() string {
				return newModelPickerOverlay(styles).OpenEntries([]ModelEntry{
					{Ref: "one", Display: "Selected model"},
					{Ref: "two", Display: "Idle model"},
				}, "one").render(innerWidth)
			},
			idleText: "Idle model",
		},
		{
			name: "reasoning",
			render: func() string {
				caps := provider.ReasoningCapabilities{SupportedEfforts: []string{"low", "high"}}
				return newReasoningPickerOverlay(styles).Open("gpt-5", caps, provider.ReasoningOverride{}, "").render(innerWidth)
			},
			idleText: "low",
		},
		{
			name: "orchestration",
			render: func() string {
				picker := (orchestrationPickerOverlay{styles: styles}).Open(config.OrchestrationLevelStandard).moveSelection(1)
				return picker.render(innerWidth)
			},
			idleText: "standard",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			view := tc.render()
			var focusedLine, idleLine string
			for _, line := range strings.Split(view, "\n") {
				plain := stripANSI(line)
				if strings.Contains(plain, "▸") || strings.Contains(plain, "> ") {
					focusedLine = line
				}
				if strings.Contains(plain, tc.idleText) {
					idleLine = line
				}
			}
			if focusedLine == "" || idleLine == "" {
				t.Fatalf("focused line = %q, idle line = %q in %q", focusedLine, idleLine, ansi.Strip(view))
			}

			focusedCells := cellGrid(focusedLine, ansi.StringWidth(focusedLine))
			plainFocused := stripANSI(focusedLine)
			marker := strings.Index(plainFocused, "▸")
			if marker < 0 {
				marker = strings.Index(plainFocused, "> ")
			}
			cursor := ansi.StringWidth(plainFocused[:marker])
			focusHex := theme.ColorHex(styles.PaletteItemActive.GetBackground())
			assertFocusBackground(t, focusedCells, cursor, cursor+innerWidth, focusHex)
			if got := theme.ColorHex(focusedCells[cursor].Style.Fg); got != theme.ColorHex(styles.Accent.GetForeground()) {
				t.Fatalf("cursor foreground = %q, want accent %q", got, theme.ColorHex(styles.Accent.GetForeground()))
			}
			for _, x := range []int{cursor - 1, cursor + innerWidth} {
				if got := theme.ColorHex(focusedCells[x].Style.Bg); got != theme.BgElev {
					t.Fatalf("neighbor cell %d background = %q, want box background %q", x, got, theme.BgElev)
				}
			}
			idleCells := cellGrid(idleLine, ansi.StringWidth(idleLine))
			for x, cell := range idleCells {
				if got := theme.ColorHex(cell.Style.Bg); got != theme.BgElev {
					t.Fatalf("idle cell %d background = %q, want box background %q", x, got, theme.BgElev)
				}
			}
		})
	}
}

func assertFocusBackground(t *testing.T, cells []*uv.Cell, start, end int, wantHex string) {
	t.Helper()
	for i := start; i < end; i++ {
		if got := theme.ColorHex(cells[i].Style.Bg); got != wantHex {
			t.Fatalf("cell %d (%q) background = %q, want %q", i, cells[i].Content, got, wantHex)
		}
	}
}
