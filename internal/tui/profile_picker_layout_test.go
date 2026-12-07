package tui

import (
	"strings"
	"testing"

	"github.com/charmbracelet/x/ansi"

	"github.com/luispabon/steiner/internal/tui/theme"
)

func TestProfilePickerLayoutBudgetMonotonic(t *testing.T) {
	styles := testStyles(theme.AccentAmber)
	names := pickerFooterNames(12)
	p := newProfilePickerOverlay(styles).OpenWithPreviews(names, names[0], pickerPreviewMap(names[0]))

	for _, width := range []int{7, 40, 80, 120} {
		var previous profilePickerLayout
		for height := 4; height <= 48; height++ {
			const anchor = 0
			layout := p.layout(width, height, anchor)
			view := p.ViewWithGeometry(width, height, anchor)
			if layout.valid != (view != "") {
				t.Fatalf("width %d height %d: valid=%v view empty=%v", width, height, layout.valid, view == "")
			}
			if !layout.valid {
				continue
			}
			lines := strings.Split(view, "\n")
			if len(lines) > height-anchor {
				t.Fatalf("width %d height %d: rendered %d rows, budget %d", width, height, len(lines), height-anchor)
			}
			for row, line := range lines {
				if cells := ansi.StringWidth(line); cells > width {
					t.Fatalf("width %d height %d row %d: rendered %d cells", width, height, row, cells)
				}
			}
			if previous.valid && (layout.listRows < previous.listRows || layout.detailRows < previous.detailRows) {
				t.Fatalf("width %d height %d: allocation regressed list %d to %d, details %d to %d", width, height, previous.listRows, layout.listRows, previous.detailRows, layout.detailRows)
			}
			body := layout.listRows + boolRows(layout.showMore)
			preview := layout.detailRows + boolRows(layout.showLegend) + boolRows(layout.showLegendGap) + boolRows(layout.showScrollHint)
			if layout.split {
				body = max(body, preview)
			} else {
				body += preview
			}
			want := profilePickerBorderRows + 1 + layout.showDividerRows() + 2*layout.verticalPadding + body
			if len(lines) != want {
				t.Fatalf("width %d height %d: rendered %d rows, layout accounts for %d", width, height, len(lines), want)
			}
			previous = layout
		}
	}

	for _, tc := range []struct{ width, height, anchor int }{{7, 4, 0}, {40, 15, 9}, {40, 16, 9}} {
		view := p.ViewWithGeometry(tc.width, tc.height, tc.anchor)
		if len(strings.Split(view, "\n")) > tc.height-tc.anchor {
			t.Fatalf("width %d height %d anchor %d exceeded geometry bound", tc.width, tc.height, tc.anchor)
		}
	}
}

// A names-only picker has no preview entry, so split mode must not let the
// missing preview take the list rows that keep the focused candidate visible.
func TestProfilePickerLayoutNamesOnlyKeepsFocusedRow(t *testing.T) {
	t.Parallel()
	styles := testStyles(theme.AccentAmber)
	names := pickerFooterNames(12)
	focused := names[4]
	p := newProfilePickerOverlay(styles).Open(names, focused)

	for _, tc := range []struct {
		name          string
		width, height int
		anchor        int
		wantList      int
	}{
		{name: "reported narrow short", width: 78, height: 4, anchor: 0, wantList: 1},
		{name: "narrow short two rows", width: 78, height: 5, anchor: 0, wantList: 2},
		{name: "anchored composer", width: 80, height: 8, anchor: 4, wantList: 1},
		{name: "wide short", width: 120, height: 6, anchor: 0, wantList: 3},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			layout := p.layout(tc.width, tc.height, tc.anchor)
			if !layout.valid || !layout.split {
				t.Fatalf("valid=%v split=%v, want a valid split layout (layout %+v)", layout.valid, layout.split, layout)
			}
			if layout.listRows != tc.wantList {
				t.Fatalf("listRows = %d, want %d (layout %+v)", layout.listRows, tc.wantList, layout)
			}

			view := p.ViewWithGeometry(tc.width, tc.height, tc.anchor)
			lines := strings.Split(view, "\n")
			if len(lines) > tc.height-tc.anchor {
				t.Fatalf("rendered %d rows, budget %d", len(lines), tc.height-tc.anchor)
			}
			for row, line := range lines {
				if cells := ansi.StringWidth(line); cells > tc.width {
					t.Fatalf("row %d rendered %d cells, want at most %d", row, cells, tc.width)
				}
			}
			if plain := ansi.Strip(view); !strings.Contains(plain, "> "+focused) {
				t.Fatalf("focused row %q is not visible:\n%s", focused, plain)
			}
		})
	}
}

func boolRows(value bool) int {
	if value {
		return 1
	}
	return 0
}

func (layout profilePickerLayout) showDividerRows() int {
	return boolRows(layout.showDivider)
}
