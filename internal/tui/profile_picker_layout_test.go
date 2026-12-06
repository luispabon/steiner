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

func boolRows(value bool) int {
	if value {
		return 1
	}
	return 0
}

func (layout profilePickerLayout) showDividerRows() int {
	return boolRows(layout.showDivider)
}
