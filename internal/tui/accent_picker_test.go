package tui

import (
	"slices"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"

	"github.com/luispabon/steiner/internal/tui/theme"
)

func TestAccentPickerOpen(t *testing.T) {
	t.Parallel()
	styles := testStyles(theme.AccentPresets["amber"])
	p := newAccentPickerOverlay(styles)
	p = p.Open("amber")

	if !p.IsOpen() {
		t.Fatal("expected picker to be open")
	}
	// 20 concrete presets + "random"
	if len(p.allNames) != 21 {
		t.Fatalf("expected 21 entries, got %d", len(p.allNames))
	}
	if len(p.candidates) != 21 {
		t.Fatalf("expected 21 candidates, got %d", len(p.candidates))
	}
}

func TestAccentPickerFilter(t *testing.T) {
	t.Parallel()
	styles := testStyles(theme.AccentPresets["amber"])
	p := newAccentPickerOverlay(styles).Open("")

	// Simulate typing "bl"
	msg := tea.KeyPressMsg{Code: 'b', Text: "b"}
	p, _ = p.Update(msg)
	msg = tea.KeyPressMsg{Code: 'l', Text: "l"}
	p, _ = p.Update(msg)

	if len(p.candidates) != 1 {
		t.Fatalf("expected 1 candidate after filtering 'bl', got %d: %v", len(p.candidates), p.candidates)
	}
	if p.candidates[0] != "blue" {
		t.Fatalf("expected candidate 'blue', got %q", p.candidates[0])
	}
}

func TestAccentPickerSelect(t *testing.T) {
	t.Parallel()
	styles := testStyles(theme.AccentPresets["amber"])
	p := newAccentPickerOverlay(styles).Open("")

	// Navigate to "violet"
	idx := slices.Index(p.candidates, "violet")
	if idx < 0 {
		t.Fatal("violet not found in candidates")
	}
	for i := 0; i < idx; i++ {
		msg := tea.KeyPressMsg{Code: tea.KeyDown}
		p, _ = p.Update(msg)
	}

	if p.SelectedName() != "violet" {
		t.Fatalf("expected SelectedName to be 'violet', got %q", p.SelectedName())
	}
}

func TestAccentPickerRandomEntry(t *testing.T) {
	t.Parallel()
	styles := testStyles(theme.AccentPresets["amber"])
	p := newAccentPickerOverlay(styles).Open("")

	found := false
	for _, name := range p.allNames {
		if name == "random" {
			found = true
			break
		}
	}
	if !found {
		t.Fatal("expected 'random' to be in allNames")
	}
	// random must be the last entry
	if p.allNames[len(p.allNames)-1] != "random" {
		t.Fatalf("expected 'random' to be last, got %q", p.allNames[len(p.allNames)-1])
	}
}

func TestAccentPickerFuzzyMatchFindsRandom(t *testing.T) {
	t.Parallel()
	styles := testStyles(theme.AccentPresets["amber"])
	p, _ := newAccentPickerOverlay(styles).Open("").Update(tea.PasteMsg{Content: "rnd"})
	if len(p.candidates) != 1 || p.candidates[0] != "random" {
		t.Fatalf("candidates = %v, want [random]", p.candidates)
	}
}

func TestAccentPickerHighlightsMatchedName(t *testing.T) {
	t.Parallel()
	styles := testStyles(theme.AccentPresets["amber"])
	p, _ := newAccentPickerOverlay(styles).Open("").Update(tea.PasteMsg{Content: "bl"})
	highlight := theme.HighlightStyle(theme.ColorHex(styles.AccentColor))
	// The view re-encodes styled runs per cell, so each matched rune is checked alone.
	view := p.View()
	for _, want := range []string{"b", "l"} {
		if !strings.Contains(view, highlight.Render(want)) {
			t.Fatalf("view has no highlighted %q for query bl", want)
		}
	}
}

func TestAccentPickerClose(t *testing.T) {
	t.Parallel()
	styles := testStyles(theme.AccentPresets["amber"])
	p := newAccentPickerOverlay(styles).Open("amber")
	p = p.Close()

	if p.IsOpen() {
		t.Fatal("expected picker to be closed after Close()")
	}
}

// TestAccentPickerCurrentValueStyle checks the applied preset renders as bold
// accent text independent of the focused row and of query matches.
func TestAccentPickerCurrentValueStyle(t *testing.T) {
	useTrueColor(t)
	amber := strings.ToLower(theme.AccentPresets["amber"])
	styles := testStyles(amber)

	focused := newAccentPickerOverlay(styles).Open("amber")
	line := pickerLineWith(t, focused.render(60), "█ amber")
	cells, start, end := pickerCellsForRun(t, line, "amber")
	assertPickerCellsBold(t, cells, start, end, true)
	assertPickerCellsUnderlined(t, cells, start, end, false)
	assertPickerCellsForeground(t, cells, start, end, amber)

	// The cursor prefix keeps the focus background and stays unbolded.
	if got := cells[2].Content; got != ">" {
		t.Fatalf("cell 2 = %q, want the selection prefix", got)
	}
	assertPickerCellsBold(t, cells, 2, 4, false)
	if got, want := theme.ColorHex(cells[2].Style.Bg), theme.ColorHex(styles.PaletteItemActive.GetBackground()); got != want {
		t.Fatalf("focused prefix background = %q, want focus background %q", got, want)
	}

	// A non-current row keeps the plain foreground.
	cells, start, end = pickerCellsForRun(t, pickerLineWith(t, focused.render(60), "█ gold"), "gold")
	assertPickerCellsBold(t, cells, start, end, false)
	assertPickerCellsForeground(t, cells, start, end, theme.Fg)

	// The applied preset stays bold accent once the cursor leaves its row.
	unfocused, _ := focused.Update(tea.KeyPressMsg{Code: tea.KeyDown})
	if got := unfocused.SelectedName(); got == "amber" {
		t.Fatal("cursor did not move off the current preset")
	}
	line = pickerLineWith(t, unfocused.render(60), "█ amber")
	if strings.Contains(stripANSI(line), "> ") {
		t.Fatalf("current row still holds the cursor: %q", stripANSI(line))
	}
	cells, start, end = pickerCellsForRun(t, line, "amber")
	assertPickerCellsBold(t, cells, start, end, true)
	assertPickerCellsForeground(t, cells, start, end, amber)

	// Matched glyphs underline on top of the bold current style, unmatched
	// glyphs stay bold without an underline.
	matched, _ := newAccentPickerOverlay(styles).Open("amber").Update(tea.PasteMsg{Content: "am"})
	line = pickerLineWith(t, matched.render(60), "█ amber")
	cells, start, end = pickerCellsForRun(t, line, "amber")
	assertPickerCellsBold(t, cells, start, end, true)
	assertPickerCellsUnderlined(t, cells, start, start+2, true)
	assertPickerCellsUnderlined(t, cells, start+2, end, false)

	// The applied preset follows accent changes.
	blue := strings.ToLower(theme.AccentPresets["blue"])
	blueLine := pickerLineWith(t, newAccentPickerOverlay(testStyles(blue)).Open("blue").render(60), "█ blue")
	cells, start, end = pickerCellsForRun(t, blueLine, "blue")
	assertPickerCellsForeground(t, cells, start, end, blue)
}
