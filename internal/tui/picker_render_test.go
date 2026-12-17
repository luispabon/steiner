package tui

import (
	"testing"

	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/luispabon/steiner/internal/tui/theme"
)

func pickerTestRows() []string {
	return []string{"row-zero", "row-one", "row-two"}
}

func pickerTestIdleRow(row string, width int) string {
	return lipgloss.NewStyle().Width(width).MaxWidth(width).Render(row)
}

func TestRenderPickerRowsFocusMapping(t *testing.T) {
	t.Parallel()
	const innerW = 12
	styles := testStyles(theme.AccentAmber)
	rows := pickerTestRows()
	tests := []struct {
		name         string
		selection    int
		scrollOffset int
		wantFocus    int
	}{
		{name: "focused at window start", selection: 0, scrollOffset: 0, wantFocus: 0},
		{name: "focused middle row inside window", selection: 1, scrollOffset: 0, wantFocus: 1},
		{name: "selection maps through scroll offset", selection: 3, scrollOffset: 1, wantFocus: 2},
		{name: "selection before window leaves every row idle", selection: 0, scrollOffset: 1, wantFocus: -1},
		{name: "selection after window leaves every row idle", selection: 5, scrollOffset: 0, wantFocus: -1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got := renderPickerRows(rows, tt.selection, tt.scrollOffset, innerW, styles)
			if len(got) != len(rows) {
				t.Fatalf("rendered %d rows, want %d", len(got), len(rows))
			}
			for i, row := range rows {
				want := pickerTestIdleRow(row, innerW)
				if i == tt.wantFocus {
					want = renderFocusedPickerRow(styles.PaletteItemActive, row, innerW)
				}
				if got[i] != want {
					t.Errorf("row %d = %q, want %q", i, got[i], want)
				}
				if width := ansi.StringWidth(got[i]); width != innerW {
					t.Errorf("row %d width = %d, want %d", i, width, innerW)
				}
			}
		})
	}
}

// TestRenderPickerRowsPlainFocusMapping covers the plan picker's plain
// focused-row variant: the same absolute selection mapping, without the
// background-repair pass renderFocusedPickerRow applies.
func TestRenderPickerRowsPlainFocusMapping(t *testing.T) {
	t.Parallel()
	const innerW = 12
	styles := testStyles(theme.AccentAmber)
	rows := pickerTestRows()
	tests := []struct {
		name         string
		selection    int
		scrollOffset int
		wantFocus    int
	}{
		{name: "focused at window start", selection: 0, scrollOffset: 0, wantFocus: 0},
		{name: "focused middle row inside window", selection: 1, scrollOffset: 0, wantFocus: 1},
		{name: "selection maps through scroll offset", selection: 3, scrollOffset: 1, wantFocus: 2},
		{name: "selection before window leaves every row idle", selection: 0, scrollOffset: 1, wantFocus: -1},
		{name: "selection after window leaves every row idle", selection: 5, scrollOffset: 0, wantFocus: -1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got := renderPickerRowsPlain(rows, tt.selection, tt.scrollOffset, innerW, styles)
			if len(got) != len(rows) {
				t.Fatalf("rendered %d rows, want %d", len(got), len(rows))
			}
			for i, row := range rows {
				want := pickerTestIdleRow(row, innerW)
				if i == tt.wantFocus {
					want = styles.PaletteItemActive.Width(innerW).MaxWidth(innerW).Render(row)
				}
				if got[i] != want {
					t.Errorf("row %d = %q, want %q", i, got[i], want)
				}
				if width := ansi.StringWidth(got[i]); width != innerW {
					t.Errorf("row %d width = %d, want %d", i, width, innerW)
				}
			}
		})
	}
}

func TestRenderPickerRowHelpersEmptyInput(t *testing.T) {
	t.Parallel()
	styles := testStyles(theme.AccentAmber)
	if got := renderPickerRows(nil, 0, 0, 12, styles); len(got) != 0 {
		t.Errorf("renderPickerRows(nil) = %q, want empty", got)
	}
	if got := renderPickerRowsPlain(nil, 0, 0, 12, styles); len(got) != 0 {
		t.Errorf("renderPickerRowsPlain(nil) = %q, want empty", got)
	}
}

// Guard against future drift between the two helpers and their doc comments:
// the plain variant intentionally differs from the background-repairing one.
func TestRenderPickerRowsPlainOmitsBackgroundRepair(t *testing.T) {
	t.Parallel()
	const innerW = 16
	styles := testStyles(theme.AccentAmber)
	rows := []string{"plan-a", "plan-b"}
	plain := renderPickerRowsPlain(rows, 0, 0, innerW, styles)
	repaired := renderPickerRows(rows, 0, 0, innerW, styles)
	if plain[0] == repaired[0] {
		t.Error("renderPickerRowsPlain applied the focused-row background repair")
	}
	if want := styles.PaletteItemActive.Width(innerW).MaxWidth(innerW).Render(rows[0]); plain[0] != want {
		t.Errorf("plain focused row = %q, want %q", plain[0], want)
	}
	if want := renderFocusedPickerRow(styles.PaletteItemActive, rows[0], innerW); repaired[0] != want {
		t.Errorf("repaired focused row = %q, want %q", repaired[0], want)
	}
}
