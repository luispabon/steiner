package tui

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	uv "github.com/charmbracelet/ultraviolet"
	"github.com/charmbracelet/x/ansi"

	"github.com/luispabon/steiner/internal/interactive"
	"github.com/luispabon/steiner/internal/tui/theme"
)

func TestProfilePickerOpen(t *testing.T) {
	t.Parallel()
	styles := testStyles(theme.AccentPresets["amber"])
	names := []string{"default", "fast", "careful"}
	p := newProfilePickerOverlay(styles)
	p = p.Open(names, "fast")

	if !p.IsOpen() {
		t.Fatal("expected picker to be open")
	}
	if len(p.allNames) != len(names) {
		t.Fatalf("expected %d entries, got %d", len(names), len(p.allNames))
	}
	if len(p.candidates) != len(names) {
		t.Fatalf("expected %d candidates, got %d", len(names), len(p.candidates))
	}
	selected, ok := p.SelectedName()
	if !ok || selected != "fast" {
		t.Fatalf("SelectedName() = %q, %v, want fast, true", selected, ok)
	}
}

func TestProfilePickerFilter(t *testing.T) {
	t.Parallel()
	styles := testStyles(theme.AccentPresets["amber"])
	names := []string{"default", "fast", "careful"}
	p := newProfilePickerOverlay(styles).Open(names, "")

	// Simulate typing "ast", a subsequence only present in "fast"
	for _, r := range "ast" {
		msg := tea.KeyPressMsg{Code: r, Text: string(r)}
		p, _ = p.Update(msg)
	}

	if len(p.candidates) != 1 {
		t.Fatalf("expected 1 candidate after filtering 'ast', got %d: %v", len(p.candidates), p.candidates)
	}
	if p.candidates[0] != "fast" {
		t.Fatalf("expected candidate 'fast', got %q", p.candidates[0])
	}
}

func TestProfilePickerSelect(t *testing.T) {
	t.Parallel()
	styles := testStyles(theme.AccentPresets["amber"])
	names := []string{"default", "fast", "careful"}
	p := newProfilePickerOverlay(styles).Open(names, "")

	idx := slices.Index(p.candidates, "careful")
	if idx < 0 {
		t.Fatal("careful not found in candidates")
	}
	for i := 0; i < idx; i++ {
		msg := tea.KeyPressMsg{Code: tea.KeyDown}
		p, _ = p.Update(msg)
	}

	selected, ok := p.SelectedName()
	if !ok || selected != "careful" {
		t.Fatalf("SelectedName() = %q, %v, want careful, true", selected, ok)
	}
}

func TestProfilePickerClose(t *testing.T) {
	t.Parallel()
	styles := testStyles(theme.AccentPresets["amber"])
	names := []string{"default", "fast", "careful"}
	p := newProfilePickerOverlay(styles).Open(names, "default")
	p = p.Close()

	if p.IsOpen() {
		t.Fatal("expected picker to be closed after Close()")
	}
}

func TestProfilePickerOpenNoCurrentMatch(t *testing.T) {
	t.Parallel()
	styles := testStyles(theme.AccentPresets["amber"])
	names := []string{"default", "fast", "careful"}

	p := newProfilePickerOverlay(styles).Open(names, "nonexistent")
	if !p.IsOpen() {
		t.Fatal("expected picker to be open")
	}
	if p.selection != 0 {
		t.Fatalf("selection = %d, want 0 when current has no match", p.selection)
	}

	p2 := newProfilePickerOverlay(styles).Open(names, "")
	if p2.selection != 0 {
		t.Fatalf("selection = %d, want 0 when current is empty", p2.selection)
	}
}

func pickerPreviewMap(names ...string) map[string]interactive.ProfilePreview {
	previews := make(map[string]interactive.ProfilePreview, len(names))
	fixture := profilePreviewFixture()
	for _, name := range names {
		previews[name] = fixture
	}
	return previews
}

func TestProfilePickerLayoutResponsive(t *testing.T) {
	t.Parallel()
	styles := testStyles(theme.AccentAmber)
	names := pickerFooterNames(12)
	p := newProfilePickerOverlay(styles).OpenWithPreviews(names, names[0], pickerPreviewMap(names[0]))

	for _, tc := range []struct {
		name        string
		contentW    int
		height      int
		anchor      int
		wantValid   bool
		wantSplit   bool
		wantInner   int
		wantListW   int
		wantDetailW int
		wantList    int
		wantPadding int
		wantDivider bool
	}{
		{name: "wide caps inner", contentW: 200, height: 60, anchor: 4, wantValid: true, wantSplit: true, wantInner: 116, wantListW: 18, wantDetailW: 96, wantList: 8, wantPadding: 1, wantDivider: true},
		{name: "cap at bound", contentW: 122, height: 60, anchor: 4, wantValid: true, wantSplit: true, wantInner: 116, wantListW: 18, wantDetailW: 96, wantList: 8, wantPadding: 1, wantDivider: true},
		{name: "narrow no floor", contentW: 40, height: 60, anchor: 4, wantValid: true, wantInner: 34, wantListW: 34, wantDetailW: 34, wantList: 8, wantPadding: 1, wantDivider: true},
		{name: "very narrow", contentW: 16, height: 60, anchor: 4, wantValid: true, wantInner: 10, wantListW: 10, wantDetailW: 10, wantList: 8, wantPadding: 1, wantDivider: true},
		{name: "too narrow", contentW: 6, height: 60, anchor: 4, wantValid: false},
		{name: "minimum rows", contentW: 80, height: 11, anchor: 4, wantValid: true, wantSplit: true, wantInner: 74, wantListW: 18, wantDetailW: 54, wantList: 3, wantDivider: false},
		{name: "two list rows", contentW: 80, height: 12, anchor: 4, wantValid: true, wantSplit: true, wantInner: 74, wantListW: 18, wantDetailW: 54, wantList: 3, wantDivider: true},
		{name: "compact padding", contentW: 80, height: 10, anchor: 4, wantValid: true, wantSplit: true, wantInner: 74, wantListW: 18, wantDetailW: 54, wantList: 3},
		{name: "compact no divider", contentW: 80, height: 8, anchor: 4, wantValid: true, wantSplit: true, wantInner: 74, wantListW: 18, wantDetailW: 54, wantList: 1, wantPadding: 0, wantDivider: false},
		{name: "split below threshold", contentW: 77, height: 60, anchor: 4, wantValid: true, wantInner: 71, wantListW: 71, wantDetailW: 71, wantList: 8, wantPadding: 1, wantDivider: true},
		{name: "split at threshold", contentW: 78, height: 60, anchor: 4, wantValid: true, wantSplit: true, wantInner: 72, wantListW: 18, wantDetailW: 52, wantList: 8, wantPadding: 1, wantDivider: true},
		{name: "detail below wide threshold", contentW: 97, height: 60, anchor: 4, wantValid: true, wantSplit: true, wantInner: 91, wantListW: 18, wantDetailW: 71, wantList: 8, wantPadding: 1, wantDivider: true},
		{name: "detail at wide threshold", contentW: 98, height: 60, anchor: 4, wantValid: true, wantSplit: true, wantInner: 92, wantListW: 18, wantDetailW: 72, wantList: 8, wantPadding: 1, wantDivider: true},
		{name: "detail above wide threshold", contentW: 99, height: 60, anchor: 4, wantValid: true, wantSplit: true, wantInner: 93, wantListW: 18, wantDetailW: 73, wantList: 8, wantPadding: 1, wantDivider: true},
		{name: "too short rows", contentW: 80, height: 7, anchor: 4, wantValid: false},
		{name: "anchor consumes height", contentW: 80, height: 60, anchor: 60, wantValid: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			layout := p.layout(tc.contentW, tc.height, tc.anchor)
			if layout.valid != tc.wantValid {
				t.Fatalf("valid = %v, want %v (layout %+v)", layout.valid, tc.wantValid, layout)
			}
			if !tc.wantValid {
				if view := p.ViewWithGeometry(tc.contentW, tc.height, tc.anchor); view != "" {
					t.Fatalf("invalid geometry rendered %q, want empty", view)
				}
				return
			}
			if layout.split != tc.wantSplit {
				t.Errorf("split = %v, want %v", layout.split, tc.wantSplit)
			}
			if layout.innerWidth != tc.wantInner {
				t.Errorf("innerWidth = %d, want %d", layout.innerWidth, tc.wantInner)
			}
			if layout.listWidth != tc.wantListW {
				t.Errorf("listWidth = %d, want %d", layout.listWidth, tc.wantListW)
			}
			if layout.detailWidth != tc.wantDetailW {
				t.Errorf("detailWidth = %d, want %d", layout.detailWidth, tc.wantDetailW)
			}
			if layout.listRows != tc.wantList {
				t.Errorf("listRows = %d, want %d", layout.listRows, tc.wantList)
			}
			if layout.verticalPadding != tc.wantPadding {
				t.Errorf("verticalPadding = %d, want %d", layout.verticalPadding, tc.wantPadding)
			}
			if layout.showDivider != tc.wantDivider {
				t.Errorf("showDivider = %v, want %v", layout.showDivider, tc.wantDivider)
			}
		})
	}
}

func TestProfilePickerViewFitsContentGeometry(t *testing.T) {
	t.Parallel()
	styles := testStyles(theme.AccentAmber)
	longName := strings.Repeat("名", 60)
	previews := pickerPreviewMap(longName)
	names := []string{"default", longName}
	p := newProfilePickerOverlay(styles).OpenWithPreviews(names, longName, previews)

	for _, tc := range []struct {
		name     string
		contentW int
		height   int
		anchor   int
	}{
		{name: "wide", contentW: 120, height: 50, anchor: 4},
		{name: "narrow", contentW: 40, height: 24, anchor: 5},
		{name: "very narrow", contentW: 16, height: 30, anchor: 5},
		{name: "short", contentW: 80, height: 13, anchor: 4},
		{name: "multiline composer", contentW: 80, height: 40, anchor: 9},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			view := p.ViewWithGeometry(tc.contentW, tc.height, tc.anchor)
			if view == "" {
				t.Fatal("view is empty for a valid geometry")
			}
			lines := strings.Split(view, "\n")
			if got, maxRows := len(lines), tc.height-tc.anchor; got > maxRows {
				t.Errorf("overlay rows = %d, want at most %d so it stays above the composer", got, maxRows)
			}
			for i, line := range lines {
				if got := ansi.StringWidth(line); got > tc.contentW {
					t.Errorf("row %d width = %d, want at most content width %d: %q", i, got, tc.contentW, ansi.Strip(line))
				}
			}
			if !strings.Contains(stripANSI(view), "…") {
				t.Errorf("long unicode name was not clipped with an ellipsis:\n%s", stripANSI(view))
			}
		})
	}
}

func TestProfilePickerDetailScrollClampsAndResetsOnSelection(t *testing.T) {
	t.Parallel()
	styles := testStyles(theme.AccentAmber)
	names := []string{"default", "fast"}
	p := newProfilePickerOverlay(styles).OpenWithPreviews(names, "default", pickerPreviewMap(names...))

	const contentW, height, anchor = 60, 24, 4
	layout := p.layout(contentW, height, anchor)
	rows := p.previewRows(layout.detailWidth)
	if len(rows) <= layout.detailRows {
		t.Fatalf("fixture rows = %d, detail rows = %d, want an overflowing preview", len(rows), layout.detailRows)
	}
	for range 100 {
		p = p.scrollDetail(1, contentW, height, anchor)
	}
	wantMax := len(rows) - layout.detailRows
	if p.previewScroll != wantMax {
		t.Fatalf("previewScroll = %d, want clamp at %d", p.previewScroll, wantMax)
	}

	p, _ = p.UpdateWithPageSize(keyDown, layout.listRows)
	if p.previewScroll != 0 {
		t.Fatalf("previewScroll = %d after selection change, want 0", p.previewScroll)
	}
}

func TestProfilePickerNoMatchClearsPreview(t *testing.T) {
	t.Parallel()
	styles := testStyles(theme.AccentAmber)
	p := newProfilePickerOverlay(styles).OpenWithPreviews([]string{"default", "fast"}, "default", pickerPreviewMap("default", "fast"))
	for _, r := range "zzz" {
		p, _ = p.Update(tea.KeyPressMsg{Code: r, Text: string(r)})
	}
	if len(p.candidates) != 0 {
		t.Fatalf("candidates = %v, want none", p.candidates)
	}
	if _, ok := p.selectedPreview(); ok {
		t.Fatal("selectedPreview returned stale data with no match")
	}
	view := stripANSI(p.ViewWithGeometry(80, 30, 4))
	if strings.Contains(view, "Sub-agents") {
		t.Fatalf("view kept a stale preview:\n%s", view)
	}
}

func TestProfilePickerPagingUsesVisibleListRows(t *testing.T) {
	t.Parallel()
	styles := testStyles(theme.AccentAmber)
	names := pickerFooterNames(12)
	p := newProfilePickerOverlay(styles).Open(names, "")
	layout := p.layout(40, 13, 4)
	if layout.listRows != 3 {
		t.Fatalf("listRows = %d, want 3", layout.listRows)
	}
	p, _ = p.UpdateWithPageSize(tea.KeyPressMsg{Code: tea.KeyPgDown}, layout.listRows)
	if p.selection != 3 || p.scrollOffset != 1 {
		t.Fatalf("selection/offset = %d/%d, want 3/1", p.selection, p.scrollOffset)
	}
	view := stripANSI(p.ViewWithGeometry(40, 13, 4))
	if !strings.Contains(view, "> item-03") {
		t.Fatalf("focused row is not visible:\n%s", view)
	}
}

func TestProfilePickerPlacementAboveComposerAndSidebar(t *testing.T) {
	t.Parallel()
	styles := testStyles(theme.AccentAmber)
	p := newProfilePickerOverlay(styles).OpenWithPreviews([]string{"default"}, "default", pickerPreviewMap("default"))
	const contentWidth = 80
	const xOffset = 20
	const totalWidth = contentWidth + xOffset
	const height = 40

	base := make([]string, height)
	for i := range base {
		base[i] = padCells(fmt.Sprintf("row-%02d", i), totalWidth)
	}

	for _, anchor := range []int{3, 5, 7} {
		p.OverlayShell = p.WithDimensions(contentWidth, height)
		view := p.ViewWithGeometry(contentWidth, height, anchor)
		if view == "" {
			t.Fatalf("anchor %d: empty view for a valid geometry", anchor)
		}
		lines := strings.Split(view, "\n")
		start := height - len(lines) - anchor
		if start < 0 {
			t.Fatalf("anchor %d: overlay starts at %d, want >= 0", anchor, start)
		}
		result := strings.Split(p.PlaceBottomAnchoredAt(strings.Join(base, "\n"), view, anchor, xOffset), "\n")
		for i := range height {
			gotPrefix := ansi.Strip(ansi.Cut(result[i], 0, xOffset))
			wantPrefix := ansi.Strip(ansi.Cut(base[i], 0, xOffset))
			if gotPrefix != wantPrefix {
				t.Errorf("anchor %d row %d: overlay crossed the side margin\n got %q\nwant prefix %q", anchor, i, gotPrefix, wantPrefix)
			}
			if i >= height-anchor && result[i] != base[i] {
				t.Errorf("anchor %d row %d: composer row changed", anchor, i)
			}
		}
	}
}

func TestProfilePickerSearchHeaderFitsNarrowWidths(t *testing.T) {
	t.Parallel()
	styles := testStyles(theme.AccentAmber)
	longName := strings.Repeat("名", 60)
	names := []string{"default", longName}
	populated := newProfilePickerOverlay(styles).OpenWithPreviews(names, longName, pickerPreviewMap(names...))
	bare := newProfilePickerOverlay(styles).Open(nil, "")

	queries := []struct {
		name  string
		value string
	}{
		{name: "empty", value: ""},
		{name: "one ascii", value: "x"},
		{name: "thirty ascii", value: strings.Repeat("abcdef", 5)},
		{name: "cjk", value: strings.Repeat("日本語", 5)},
		{name: "emoji", value: strings.Repeat("🚀", 10)},
	}
	for _, source := range []struct {
		name   string
		picker profilePickerOverlay
	}{
		{name: "no selection", picker: bare},
		{name: "selected name", picker: populated},
	} {
		for _, query := range queries {
			p := source.picker
			p.query.SetValue(query.value)
			for innerW := 1; innerW <= 40; innerW++ {
				line := p.renderSearchHeader(innerW)
				if strings.Contains(line, "\n") {
					t.Errorf("%s query %s inner width %d: header wrapped: %q", source.name, query.name, innerW, ansi.Strip(line))
				}
				if got := ansi.StringWidth(line); got != innerW {
					t.Errorf("%s query %s inner width %d: header is %d cells: %q", source.name, query.name, innerW, got, ansi.Strip(line))
				}
			}
		}
	}
}

func TestProfilePickerSearchHeaderShowsQueryTailAndCursor(t *testing.T) {
	t.Parallel()
	styles := testStyles(theme.AccentAmber)
	p := newProfilePickerOverlay(styles).Open([]string{"default"}, "")
	query := "abcdefghijklmnopqrstuvwxyz"
	p.query.SetValue(query)

	const innerW = 24
	line := p.renderSearchHeader(innerW)
	if strings.Contains(line, "\n") {
		t.Fatalf("normal width header wrapped: %q", ansi.Strip(line))
	}
	if got := ansi.StringWidth(line); got != innerW {
		t.Fatalf("normal width header is %d cells, want %d: %q", got, innerW, ansi.Strip(line))
	}
	if plain := strings.TrimRight(ansi.Strip(line), " "); !strings.HasSuffix(plain, "qrstuvwxyz") {
		t.Errorf("scrolled query tail missing: %q", plain)
	}
	if !strings.Contains(line, "\x1b[7;") {
		t.Errorf("query cursor is not rendered: %q", line)
	}
}

func TestProfilePickerNarrowGeometryNeverOverflows(t *testing.T) {
	t.Parallel()
	styles := testStyles(theme.AccentAmber)
	longName := strings.Repeat("名", 20)
	populated := newProfilePickerOverlay(styles).OpenWithPreviews(
		[]string{"default", longName}, longName, pickerPreviewMap("default", longName),
	)
	empty := newProfilePickerOverlay(styles).Open(nil, "")

	for _, tc := range []struct {
		name      string
		picker    profilePickerOverlay
		minHeight int
	}{
		{name: "profiles", picker: populated, minHeight: 4},
		{name: "no profiles", picker: empty, minHeight: 3},
	} {
		for contentW := 7; contentW <= 15; contentW++ {
			for _, height := range []int{2, 3, 4, 5, 6, 7, 8, 10, 14, 20} {
				view := tc.picker.ViewWithGeometry(contentW, height, 0)
				if view == "" {
					if height >= tc.minHeight {
						t.Errorf("%s width %d height %d: overlay omitted though the box permits it", tc.name, contentW, height)
					}
					continue
				}
				lines := strings.Split(view, "\n")
				if len(lines) > height {
					t.Errorf("%s width %d height %d: %d rows, want at most %d", tc.name, contentW, height, len(lines), height)
				}
				for i, line := range lines {
					if got := ansi.StringWidth(line); got > contentW {
						t.Errorf("%s width %d height %d row %d: %d cells, want at most %d: %q", tc.name, contentW, height, i, got, contentW, ansi.Strip(line))
					}
				}
			}
		}
	}
}

func TestProfilePickerTypedQueryNarrowGeometryFits(t *testing.T) {
	t.Parallel()
	styles := testStyles(theme.AccentAmber)
	longName := strings.Repeat("名", 20)
	p := newProfilePickerOverlay(styles).OpenWithPreviews(
		[]string{"default", longName}, longName, pickerPreviewMap("default", longName),
	)
	p.query.SetValue(strings.Repeat("abcdef", 5))

	for contentW := 1; contentW <= 40; contentW++ {
		for height := 1; height <= 24; height++ {
			for _, anchor := range []int{0, 2, 4, 9} {
				available := height - anchor
				view := p.ViewWithGeometry(contentW, height, anchor)
				if view == "" {
					continue
				}
				lines := strings.Split(view, "\n")
				if len(lines) > available {
					t.Fatalf("width %d height %d anchor %d: %d rows for %d available", contentW, height, anchor, len(lines), available)
				}
				for i, line := range lines {
					if got := ansi.StringWidth(line); got > contentW {
						t.Fatalf("width %d height %d anchor %d row %d: %d cells, want at most %d", contentW, height, anchor, i, got, contentW)
					}
				}
			}
		}
	}
}

func TestProfilePickerClampsStoredDetailScrollAfterResize(t *testing.T) {
	t.Parallel()
	styles := testStyles(theme.AccentAmber)
	p := newProfilePickerOverlay(styles).OpenWithPreviews([]string{"default"}, "default", pickerPreviewMap("default"))

	const contentW = 60
	for range 40 {
		p = p.scrollDetail(1, contentW, 16, 0)
	}
	rows := p.previewRows(p.layout(contentW, 16, 0).innerWidth)
	grown := p.layout(contentW, 24, 0)
	newMax := max(0, len(rows)-grown.detailRows)
	if p.previewScroll <= newMax {
		t.Fatalf("setup: stored offset %d does not exceed grown max %d", p.previewScroll, newMax)
	}

	p = p.scrollDetail(-1, contentW, 24, 0)
	if want := max(0, newMax-1); p.previewScroll != want {
		t.Fatalf("previewScroll = %d after resize and shift+up, want %d", p.previewScroll, want)
	}
}

func TestProfilePickerReservesFooterBeforeDetails(t *testing.T) {
	t.Parallel()
	styles := testStyles(theme.AccentAmber)
	names := pickerFooterNames(12)
	p := newProfilePickerOverlay(styles).OpenWithPreviews(names, names[0], pickerPreviewMap(names[0]))

	// 64 inner cells keeps the stacked layout, where the footer is reserved
	// before any detail rows.
	footerOnly := stripANSI(p.ViewWithGeometry(70, 15, 0))
	if !strings.Contains(footerOnly, "… and 8 more") {
		t.Fatalf("footer was not reserved before details:\n%s", footerOnly)
	}
	if !strings.Contains(footerOnly, "Core") {
		t.Fatalf("preview did not grow after the core budget:\n%s", footerOnly)
	}

	withDetails := stripANSI(p.ViewWithGeometry(70, 21, 0))
	if !strings.Contains(withDetails, "… and 4 more") || !strings.Contains(withDetails, "Core") {
		t.Fatalf("expected both the footer and remaining details:\n%s", withDetails)
	}
}

func TestProfilePickerRenderedRowsFitBudget(t *testing.T) {
	t.Parallel()
	styles := testStyles(theme.AccentAmber)
	longName := strings.Repeat("名", 20)
	populated := newProfilePickerOverlay(styles).OpenWithPreviews(
		[]string{"default", longName}, longName, pickerPreviewMap("default", longName),
	)
	empty := newProfilePickerOverlay(styles).Open(nil, "")

	for _, tc := range []struct {
		name   string
		picker profilePickerOverlay
	}{
		{name: "profiles", picker: populated},
		{name: "no profiles", picker: empty},
	} {
		for _, contentW := range []int{7, 8, 10, 14, 15, 16, 40, 80, 120} {
			for _, height := range []int{1, 2, 3, 4, 5, 6, 7, 8, 10, 14, 20, 30} {
				for _, anchor := range []int{0, 3, 5} {
					available := height - anchor
					view := tc.picker.ViewWithGeometry(contentW, height, anchor)
					layout := tc.picker.layout(contentW, height, anchor)
					if layout.valid != (view != "") {
						t.Fatalf("%s width %d height %d anchor %d: valid = %v but view empty = %v", tc.name, contentW, height, anchor, layout.valid, view == "")
					}
					if view == "" {
						continue
					}
					lines := strings.Split(view, "\n")
					if len(lines) > available {
						t.Fatalf("%s width %d height %d anchor %d: %d rows for %d available", tc.name, contentW, height, anchor, len(lines), available)
					}
					for i, line := range lines {
						if got := ansi.StringWidth(line); got > contentW {
							t.Fatalf("%s width %d height %d anchor %d row %d: %d cells, want at most %d", tc.name, contentW, height, anchor, i, got, contentW)
						}
					}
				}
			}
		}
	}
}

// pickerCellsForRun locates want in one styled picker line and returns the
// screen cells covering it, so style assertions check the rendered output
// rather than the style a renderer was configured with.
func pickerCellsForRun(t *testing.T, line, want string) (cells []*uv.Cell, start, end int) {
	t.Helper()
	plain := ansi.Strip(line)
	byteStart := strings.Index(plain, want)
	if byteStart < 0 {
		t.Fatalf("line %q does not contain %q", plain, want)
	}
	start = ansi.StringWidth(plain[:byteStart])
	end = start + ansi.StringWidth(want)
	cells = cellGrid(line, ansi.StringWidth(line))
	if end > len(cells) {
		t.Fatalf("run %q ends at cell %d past rendered width %d", want, end, len(cells))
	}
	return cells, start, end
}

// pickerLineWith returns the first styled view line whose plain text contains
// want.
func pickerLineWith(t *testing.T, view, want string) string {
	t.Helper()
	for _, line := range strings.Split(view, "\n") {
		if strings.Contains(ansi.Strip(line), want) {
			return line
		}
	}
	t.Fatalf("view has no line containing %q:\n%s", want, ansi.Strip(view))
	return ""
}

func assertPickerCellsBold(t *testing.T, cells []*uv.Cell, start, end int, want bool) {
	t.Helper()
	for i := start; i < end; i++ {
		if cells[i] == nil {
			t.Fatalf("cell %d is empty, want a styled glyph", i)
		}
		if got := cells[i].Style.Attrs&uv.AttrBold != 0; got != want {
			t.Fatalf("cell %d (%q) bold = %v, want %v", i, cells[i].Content, got, want)
		}
	}
}

func assertPickerCellsUnderlined(t *testing.T, cells []*uv.Cell, start, end int, want bool) {
	t.Helper()
	for i := start; i < end; i++ {
		if got := cells[i].Style.Underline != uv.UnderlineNone; got != want {
			t.Fatalf("cell %d (%q) underlined = %v, want %v", i, cells[i].Content, got, want)
		}
	}
}

func assertPickerCellsItalic(t *testing.T, cells []*uv.Cell, start, end int, want bool) {
	t.Helper()
	for i := start; i < end; i++ {
		if cells[i] == nil {
			t.Fatalf("cell %d is empty, want a styled glyph", i)
		}
		if got := cells[i].Style.Attrs&uv.AttrItalic != 0; got != want {
			t.Fatalf("cell %d (%q) italic = %v, want %v", i, cells[i].Content, got, want)
		}
	}
}

func assertPickerCellsForeground(t *testing.T, cells []*uv.Cell, start, end int, wantHex string) {
	t.Helper()
	for i := start; i < end; i++ {
		if got := theme.ColorHex(cells[i].Style.Fg); got != wantHex {
			t.Fatalf("cell %d (%q) foreground = %q, want %q", i, cells[i].Content, got, wantHex)
		}
	}
}

// pickerSplitTextStart is the first inner cell of a rendered picker line: one
// border column plus one horizontal padding column.
const pickerSplitTextStart = 2

// pickerSplitBodyLines returns the rendered lines between the search header and
// the box border, which hold the panes in split mode.
func pickerSplitBodyLines(t *testing.T, view string, layout profilePickerLayout) []string {
	t.Helper()
	lines := strings.Split(view, "\n")
	start := 2 + layout.verticalPadding // border, padding row, search header
	if layout.showDivider {
		start++
	}
	end := len(lines) - 1 - layout.verticalPadding
	if start >= end {
		t.Fatalf("no pane rows in view with %d lines (start %d, end %d):\n%s", len(lines), start, end, stripANSI(view))
	}
	return lines[start:end]
}

// pickerSplitPaneText cuts a rendered split line into its left and right pane
// text using the layout's column budget.
func pickerSplitPaneText(line string, layout profilePickerLayout) (left, right string) {
	divider := pickerSplitTextStart + layout.listWidth
	rightStart := divider + profilePickerSplitGap
	return ansi.Cut(line, pickerSplitTextStart, divider), ansi.Cut(line, rightStart, rightStart+layout.detailWidth)
}

// TestProfilePickerSplitPaneLayout checks the search header spans the box above
// two panes, the divider column holds on every body row, and the panes carry the
// list on the left and the assignments on the right.
func TestProfilePickerSplitPaneLayout(t *testing.T) {
	t.Parallel()
	styles := testStyles(theme.AccentAmber)
	names := []string{"default", "fast"}
	p := newProfilePickerOverlay(styles).OpenWithPreviews(names, "default", pickerPreviewMap(names...))

	const contentW, height = 120, 40
	layout := p.layout(contentW, height, 0)
	if !layout.split {
		t.Fatalf("layout at inner width %d is not split: %+v", layout.innerWidth, layout)
	}
	view := p.ViewWithGeometry(contentW, height, 0)
	lines := strings.Split(view, "\n")

	header := lines[1+layout.verticalPadding]
	if !strings.Contains(stripANSI(header), "/profile") {
		t.Fatalf("search header row = %q, want /profile", stripANSI(header))
	}
	body := pickerSplitBodyLines(t, view, layout)
	dividerCol := pickerSplitTextStart + layout.listWidth
	if got := stripANSI(ansi.Cut(header, dividerCol, dividerCol+1)); got == "│" {
		t.Errorf("search header row is split at column %d: %q", dividerCol, stripANSI(header))
	}
	for i, line := range body {
		if got := stripANSI(ansi.Cut(line, dividerCol, dividerCol+1)); got != "│" {
			t.Fatalf("body row %d divider cell = %q, want │: %q", i, got, stripANSI(line))
		}
	}
	left, _ := pickerSplitPaneText(body[len(body)-layout.listRows], layout)
	if got := strings.TrimRight(stripANSI(left), " "); !strings.HasPrefix(got, "> default") {
		t.Errorf("first bottom-aligned pane row left = %q, want the focused default entry", got)
	}
	_, right := pickerSplitPaneText(body[0], layout)
	if got := strings.TrimSpace(stripANSI(right)); !strings.HasPrefix(got, "Core") {
		t.Errorf("first pane row right = %q, want the Core group heading", got)
	}
	_, right = pickerSplitPaneText(body[1], layout)
	if !strings.Contains(stripANSI(right), "Profile default") {
		t.Errorf("second pane row right = %q, want the first Core role", stripANSI(right))
	}
	for i, line := range lines {
		if got, maxWidth := ansi.StringWidth(line), contentW; got > maxWidth {
			t.Errorf("row %d width = %d, want at most %d", i, got, maxWidth)
		}
	}
	if got, minWidth := ansi.StringWidth(lines[0]), pickerSplitTextStart+layout.listWidth+profilePickerSplitGap+layout.detailWidth; got < minWidth {
		t.Errorf("box width = %d, want at least the %d cells of both panes", got, minWidth)
	}
}

// TestProfilePickerSplitBottomAlignsProfiles keeps the profile list and its
// overflow footer on the pane floor while the details start at the top.
func TestProfilePickerSplitBottomAlignsProfiles(t *testing.T) {
	t.Parallel()
	styles := testStyles(theme.AccentAmber)
	names := pickerFooterNames(12)
	p := newProfilePickerOverlay(styles).OpenWithPreviews(names, names[0], pickerPreviewMap(names[0]))

	const contentW, height = 120, 30
	layout := p.layout(contentW, height, 0)
	if !layout.split || !layout.showMore {
		t.Fatalf("layout = %+v, want a split with a list footer", layout)
	}
	body := pickerSplitBodyLines(t, p.ViewWithGeometry(contentW, height, 0), layout)
	leftContentRows := layout.listRows + 1 // list rows plus the overflow footer
	if leftContentRows >= len(body) {
		t.Fatalf("body rows = %d, want blank rows above the %d left content rows", len(body), leftContentRows)
	}
	for i := 0; i < len(body)-leftContentRows; i++ {
		left, _ := pickerSplitPaneText(body[i], layout)
		if got := strings.TrimSpace(stripANSI(left)); got != "" {
			t.Fatalf("left pane row %d = %q, want blank above the bottom-aligned list", i, got)
		}
	}
	focused, _ := pickerSplitPaneText(body[len(body)-leftContentRows], layout)
	if got := strings.TrimRight(stripANSI(focused), " "); !strings.HasPrefix(got, "> item-00") {
		t.Fatalf("focused row = %q, want the bottom-aligned first profile", got)
	}
	footer, _ := pickerSplitPaneText(body[len(body)-1], layout)
	if got := strings.TrimSpace(stripANSI(footer)); !strings.Contains(got, "… and 4 more") {
		t.Fatalf("last left pane row = %q, want the overflow footer", got)
	}
}

// TestProfilePickerSplitDetailColumnsFollowPaneWidth checks the integrated
// detail pane switches to two side-by-side columns exactly at the preview
// renderer's wide threshold.
func TestProfilePickerSplitDetailColumnsFollowPaneWidth(t *testing.T) {
	t.Parallel()
	styles := testStyles(theme.AccentAmber)
	p := newProfilePickerOverlay(styles).OpenWithPreviews([]string{"default"}, "default", pickerPreviewMap("default"))

	for _, tc := range []struct {
		name        string
		contentW    int
		detailWidth int
		wantColumns bool
	}{
		{name: "below threshold", contentW: 97, detailWidth: 71, wantColumns: false},
		{name: "at threshold", contentW: 98, detailWidth: 72, wantColumns: true},
		{name: "above threshold", contentW: 99, detailWidth: 73, wantColumns: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			layout := p.layout(tc.contentW, 30, 0)
			if !layout.split || layout.detailWidth != tc.detailWidth {
				t.Fatalf("layout = %+v, want a split with a %d-cell detail pane", layout, tc.detailWidth)
			}
			body := pickerSplitBodyLines(t, p.ViewWithGeometry(tc.contentW, 30, 0), layout)
			sameRow := ""
			for _, line := range body {
				_, right := pickerSplitPaneText(line, layout)
				plain := stripANSI(right)
				if strings.Contains(plain, "Core") && strings.Contains(plain, "Sub-agents") {
					sameRow = plain
					break
				}
			}
			if (sameRow != "") != tc.wantColumns {
				t.Fatalf("Core and Sub-agents on one row = %v, want %v (detail width %d)", sameRow != "", tc.wantColumns, layout.detailWidth)
			}
			if tc.wantColumns {
				coreCol := strings.Index(sameRow, "Core")
				subCol := strings.Index(sameRow, "Sub-agents")
				wantSubCol := (layout.detailWidth-profilePreviewPaneGap)/2 + profilePreviewPaneGap
				if subCol <= coreCol {
					t.Fatalf("Sub-agents column = %d, want to the right of Core at %d: %q", subCol, coreCol, sameRow)
				}
				if got := ansi.StringWidth(sameRow[:subCol]); got != wantSubCol {
					t.Fatalf("Sub-agents heading column = %d, want %d: %q", got, wantSubCol, sameRow)
				}
			}
		})
	}
}

// TestProfilePickerSplitShortHeight keeps the search row, the divider and one
// row of each pane when the body is a single row tall.
func TestProfilePickerSplitShortHeight(t *testing.T) {
	t.Parallel()
	styles := testStyles(theme.AccentAmber)
	names := pickerFooterNames(12)
	p := newProfilePickerOverlay(styles).OpenWithPreviews(names, names[0], pickerPreviewMap(names[0]))

	const contentW, height, anchor = 80, 11, 4
	layout := p.layout(contentW, height, anchor)
	if !layout.split || layout.listRows != 3 || layout.detailRows != 3 {
		t.Fatalf("layout = %+v, want three core rows in each pane", layout)
	}
	view := p.ViewWithGeometry(contentW, height, anchor)
	if got, want := len(strings.Split(view, "\n")), height-anchor; got != want {
		t.Fatalf("overlay rows = %d, want %d to stay above the composer", got, want)
	}
	body := pickerSplitBodyLines(t, view, layout)
	if len(body) != max(layout.listRows, layout.detailRows)+boolRows(layout.showMore) {
		t.Fatalf("body rows = %d, want allocated rows for panes and footer", len(body))
	}
	left, right := pickerSplitPaneText(body[0], layout)
	if got := stripANSI(left); !strings.Contains(got, "> item-00") {
		t.Errorf("left pane = %q, want the focused profile", got)
	}
	if got := strings.TrimSpace(stripANSI(right)); got != "Core" {
		t.Errorf("right pane = %q, want the preview group heading", got)
	}
}

// TestProfilePickerSplitCompactFrame renders the split layout at the 72-cell
// threshold with vertical padding dropped and then the divider dropped.
func TestProfilePickerSplitCompactFrame(t *testing.T) {
	t.Parallel()
	styles := testStyles(theme.AccentAmber)
	names := pickerFooterNames(12)
	p := newProfilePickerOverlay(styles).OpenWithPreviews(names, names[0], pickerPreviewMap(names[0]))

	const contentW, anchor = 78, 4
	for _, tc := range []struct {
		name        string
		height      int
		wantPadding int
		wantDivider bool
	}{
		{name: "compact padding", height: 10, wantPadding: 0, wantDivider: false},
		{name: "no divider", height: 8, wantPadding: 0, wantDivider: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			layout := p.layout(contentW, tc.height, anchor)
			if !layout.split {
				t.Fatalf("inner width %d is not split: %+v", layout.innerWidth, layout)
			}
			if layout.verticalPadding != tc.wantPadding || layout.showDivider != tc.wantDivider {
				t.Fatalf("padding/divider = %d/%v, want %d/%v", layout.verticalPadding, layout.showDivider, tc.wantPadding, tc.wantDivider)
			}
			view := p.ViewWithGeometry(contentW, tc.height, anchor)
			if view == "" {
				t.Fatal("split view is empty for a geometry that fits")
			}
			if got, want := len(strings.Split(view, "\n")), tc.height-anchor; got != want {
				t.Fatalf("overlay rows = %d, want %d", got, want)
			}
			body := pickerSplitBodyLines(t, view, layout)
			if len(body) == 0 {
				t.Fatalf("no pane rows rendered:\n%s", stripANSI(view))
			}
			dividerCol := pickerSplitTextStart + layout.listWidth
			for i, line := range body {
				if got := stripANSI(ansi.Cut(line, dividerCol, dividerCol+1)); got != "│" {
					t.Fatalf("body row %d divider cell = %q, want │", i, got)
				}
				if got := ansi.StringWidth(line); got > contentW {
					t.Fatalf("body row %d width = %d, want at most %d", i, got, contentW)
				}
			}
			left, right := pickerSplitPaneText(body[0], layout)
			if got := stripANSI(left); !strings.Contains(got, "> item-00") {
				t.Errorf("left pane = %q, want the focused profile", got)
			}
			if tc.height >= 10 {
				if got := strings.TrimSpace(stripANSI(right)); got != "Core" {
					t.Errorf("right pane = %q, want the preview group heading", got)
				}
			} else if got := strings.TrimSpace(stripANSI(right)); got != "" {
				t.Errorf("right pane = %q, want hidden preview below its minimum", got)
			}
		})
	}
}

// TestProfilePickerSplitDetailScroll moves only the right pane and leaves the
// profile list in place.
func TestProfilePickerSplitDetailScroll(t *testing.T) {
	t.Parallel()
	styles := testStyles(theme.AccentAmber)
	names := []string{"default", "fast"}
	p := newProfilePickerOverlay(styles).OpenWithPreviews(names, "default", pickerPreviewMap(names...))

	const contentW, height = 120, 18
	layout := p.layout(contentW, height, 0)
	if !layout.split || layout.detailRows >= len(p.previewRows(layout.detailWidth)) {
		t.Fatalf("layout = %+v, want a split with overflowing details", layout)
	}
	before := pickerSplitBodyLines(t, p.ViewWithGeometry(contentW, height, 0), layout)
	p = p.scrollDetail(1, contentW, height, 0)
	if p.previewScroll != 1 {
		t.Fatalf("previewScroll = %d, want 1", p.previewScroll)
	}
	after := pickerSplitBodyLines(t, p.ViewWithGeometry(contentW, height, 0), layout)

	_, firstRight := pickerSplitPaneText(before[0], layout)
	_, secondRight := pickerSplitPaneText(after[0], layout)
	details := p.previewRows(layout.detailWidth)
	if got, want := stripANSI(firstRight), stripANSI(padCells(details[0], layout.detailWidth)); got != want {
		t.Fatalf("right pane before scroll = %q, want the first detail row %q", got, want)
	}
	if got, want := stripANSI(secondRight), stripANSI(padCells(details[1], layout.detailWidth)); got != want {
		t.Fatalf("right pane after scroll = %q, want the exact second detail row %q", got, want)
	}
	for i := range after {
		leftBefore, _ := pickerSplitPaneText(before[i], layout)
		leftAfter, _ := pickerSplitPaneText(after[i], layout)
		if stripANSI(leftAfter) != stripANSI(leftBefore) {
			t.Fatalf("list row %d changed while scrolling details:\n before %q\n  after %q", i, stripANSI(leftBefore), stripANSI(leftAfter))
		}
	}
	if name, ok := p.SelectedName(); !ok || name != "default" {
		t.Fatalf("selection = %q, want unchanged default", name)
	}
}

// TestProfilePickerSplitFilterUpdatesPanes checks filtering narrows the left
// list and refreshes the right pane in split mode.
func TestProfilePickerSplitFilterUpdatesPanes(t *testing.T) {
	t.Parallel()
	styles := testStyles(theme.AccentAmber)
	names := []string{"default", "beta"}
	p := newProfilePickerOverlay(styles).OpenWithPreviews(names, "default", pickerPreviewMap(names...))

	const contentW, height = 100, 30
	if layout := p.layout(contentW, height, 0); !layout.split {
		t.Fatalf("setup: layout is not split: %+v", layout)
	}
	for _, r := range "bet" {
		p, _ = p.UpdateWithPageSize(tea.KeyPressMsg{Code: r, Text: string(r)}, 8)
	}
	if len(p.candidates) != 1 || p.candidates[0] != "beta" {
		t.Fatalf("candidates = %v, want only beta", p.candidates)
	}
	layout := p.layout(contentW, height, 0)
	view := p.ViewWithGeometry(contentW, height, 0)
	body := pickerSplitBodyLines(t, view, layout)
	leftRows := layout.listRows
	if layout.showMore {
		leftRows++
	}
	if leftRows == 0 || leftRows > len(body) {
		t.Fatalf("left rows = %d, body rows = %d", leftRows, len(body))
	}
	for i := 0; i < len(body)-leftRows; i++ {
		left, _ := pickerSplitPaneText(body[i], layout)
		if got := strings.TrimSpace(stripANSI(left)); got != "" {
			t.Fatalf("left pane row %d = %q, want blank above the bottom-aligned filter result", i, got)
		}
	}
	focused, _ := pickerSplitPaneText(body[len(body)-leftRows], layout)
	if got := strings.TrimRight(stripANSI(focused), " "); !strings.HasPrefix(got, "> beta") {
		t.Fatalf("focused row = %q, want the bottom-aligned filtered entry", got)
	}
	for i, line := range body {
		left, _ := pickerSplitPaneText(line, layout)
		if strings.Contains(stripANSI(left), "default") {
			t.Fatalf("left pane row %d kept the filtered-out profile: %q", i, stripANSI(left))
		}
	}
	if _, right := pickerSplitPaneText(body[0], layout); !strings.Contains(stripANSI(right), "Core") {
		t.Fatalf("right pane lost the assignment groups:\n%s", stripANSI(view))
	}
}

// TestProfilePickerSplitUnicodeFitsPanes checks clipped unicode stays inside
// each pane and keeps the divider column aligned.
func TestProfilePickerSplitUnicodeFitsPanes(t *testing.T) {
	t.Parallel()
	styles := testStyles(theme.AccentAmber)
	longName := strings.Repeat("名", 60)
	preview := interactive.ProfilePreview{
		DefaultModel: interactive.ProfileAssignment{Reference: strings.Repeat("モデル", 30)},
		SubAgents: []interactive.ProfileRoleAssignment{
			{Key: "code", Assignment: interactive.ProfileAssignment{Reference: strings.Repeat("サブ", 30)}},
		},
	}
	names := []string{"default", longName}
	p := newProfilePickerOverlay(styles).OpenWithPreviews(names, "default", map[string]interactive.ProfilePreview{
		"default": preview,
		longName:  preview,
	})

	const contentW, height = 120, 30
	layout := p.layout(contentW, height, 0)
	view := p.ViewWithGeometry(contentW, height, 0)
	body := pickerSplitBodyLines(t, view, layout)
	dividerCol := pickerSplitTextStart + layout.listWidth
	for i, line := range body {
		if got, maxWidth := ansi.StringWidth(line), contentW; got > maxWidth {
			t.Errorf("body row %d width = %d, want at most %d", i, got, maxWidth)
		}
		if got := stripANSI(ansi.Cut(line, dividerCol, dividerCol+1)); got != "│" {
			t.Fatalf("body row %d divider cell = %q, want │", i, got)
		}
		left, right := pickerSplitPaneText(line, layout)
		if got := ansi.StringWidth(left); got != layout.listWidth {
			t.Errorf("body row %d left pane = %d cells, want %d", i, got, layout.listWidth)
		}
		if got := ansi.StringWidth(right); got != layout.detailWidth {
			t.Errorf("body row %d right pane = %d cells, want %d", i, got, layout.detailWidth)
		}
	}
	if !strings.Contains(stripANSI(view), "…") {
		t.Fatalf("long unicode name or reference was not clipped with an ellipsis:\n%s", stripANSI(view))
	}
}

// TestProfilePickerSplitTwoColumnUnicodeFitsPanes checks wide-character
// profile names stay inside the narrow list pane and CJK and emoji references
// fit the two-column detail pane.
func TestProfilePickerSplitTwoColumnUnicodeFitsPanes(t *testing.T) {
	t.Parallel()
	styles := testStyles(theme.AccentAmber)
	preview := interactive.ProfilePreview{
		DefaultModel:       interactive.ProfileAssignment{Reference: strings.Repeat("モデル", 20)},
		Advisor:            interactive.ProfileAssignment{Reference: strings.Repeat("🚀", 20)},
		CompactionFallback: interactive.ProfileAssignment{Reference: strings.Repeat("薄圧", 20)},
		SubAgents: []interactive.ProfileRoleAssignment{
			{Key: "code", Assignment: interactive.ProfileAssignment{Reference: strings.Repeat("サブ", 20)}},
			{Key: "review", Assignment: interactive.ProfileAssignment{Reference: strings.Repeat("確認", 20)}},
		},
	}
	for _, tc := range []struct {
		name     string
		selected string
	}{
		{name: "cjk name", selected: strings.Repeat("名", 20)},
		{name: "emoji name", selected: "🚀" + strings.Repeat("🚀", 20)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			p := newProfilePickerOverlay(styles).OpenWithPreviews(
				[]string{tc.selected}, tc.selected, map[string]interactive.ProfilePreview{tc.selected: preview},
			)
			const contentW, height = 120, 30
			layout := p.layout(contentW, height, 0)
			if !layout.split || layout.detailWidth < profilePreviewWideMinWidth {
				t.Fatalf("layout = %+v, want a split with a two-column detail pane", layout)
			}
			view := p.ViewWithGeometry(contentW, height, 0)
			body := pickerSplitBodyLines(t, view, layout)
			dividerCol := pickerSplitTextStart + layout.listWidth
			columns := false
			rightClipped := false
			for i, line := range body {
				if got, maxWidth := ansi.StringWidth(line), contentW; got > maxWidth {
					t.Fatalf("body row %d width = %d, want at most %d", i, got, maxWidth)
				}
				if got := stripANSI(ansi.Cut(line, dividerCol, dividerCol+1)); got != "│" {
					t.Fatalf("body row %d divider cell = %q, want │", i, got)
				}
				left, right := pickerSplitPaneText(line, layout)
				if got := ansi.StringWidth(left); got != layout.listWidth {
					t.Fatalf("body row %d left pane = %d cells, want %d", i, got, layout.listWidth)
				}
				if got := ansi.StringWidth(right); got != layout.detailWidth {
					t.Fatalf("body row %d right pane = %d cells, want %d", i, got, layout.detailWidth)
				}
				plainRight := stripANSI(right)
				if core, sub := strings.Index(plainRight, "Core"), strings.Index(plainRight, "Sub-agents"); core >= 0 && sub > core {
					columns = true
				}
				if strings.Contains(plainRight, "…") {
					rightClipped = true
				}
			}
			if !columns {
				t.Fatalf("detail pane did not render Core and Sub-agents side by side:\n%s", stripANSI(view))
			}
			if !rightClipped {
				t.Fatalf("wide-character references were not clipped in the detail pane:\n%s", stripANSI(view))
			}
			focused, _ := pickerSplitPaneText(body[len(body)-1], layout)
			if got := strings.TrimRight(stripANSI(focused), " "); !strings.HasSuffix(got, "…") {
				t.Fatalf("focused list row = %q, want a clipped wide-character name", got)
			}
		})
	}
}

// TestProfilePickerLegendStyle keeps the whole clipped legend light gray and
// italic, marker included.
func TestProfilePickerLegendStyle(t *testing.T) {
	useTrueColor(t)
	styles := testStyles(theme.AccentAmber)
	legend := profilePreviewMarker + " inherited from the profile default"
	legendWidth := ansi.StringWidth(legend)
	dim := strings.ToLower(theme.FgDim)

	line := previewLegendLine(80, styles)
	if got := strings.TrimRight(ansi.Strip(line), " "); got != legend {
		t.Fatalf("legend = %q, want %q", got, legend)
	}
	cells := cellGrid(line, 80)
	assertPickerCellsForeground(t, cells, 0, legendWidth, dim)
	assertPickerCellsItalic(t, cells, 0, legendWidth, true)

	for width := 1; width < legendWidth; width++ {
		clipped := previewLegendLine(width, styles)
		if got := ansi.StringWidth(clipped); got != width {
			t.Fatalf("width %d: legend is %d cells", width, got)
		}
		plain := strings.TrimRight(ansi.Strip(clipped), " ")
		if !strings.HasPrefix(plain, profilePreviewMarker) {
			t.Fatalf("width %d: legend = %q, want the marker kept", width, plain)
		}
		if trimmed := strings.TrimSuffix(plain, "…"); !strings.HasPrefix(legend, trimmed) {
			t.Fatalf("width %d: legend = %q, want a clipped prefix of %q", width, plain, legend)
		}
		cells := cellGrid(clipped, width)
		textWidth := ansi.StringWidth(plain)
		assertPickerCellsForeground(t, cells, 0, textWidth, dim)
		assertPickerCellsItalic(t, cells, 0, textWidth, true)
	}
	if got := ansi.Strip(previewLegendLine(1, styles)); got != profilePreviewMarker {
		t.Errorf("width 1 legend = %q, want just the marker", got)
	}

	if hint := previewChromeLine("shift+up/down scroll details", 40); !strings.HasPrefix(hint, styles.FgMute.Render("shift+up/down scroll details")) {
		t.Errorf("scroll hint = %q, want unchanged FgMute chrome", hint)
	}
}

// TestProfilePickerLegendSeparator puts one blank row directly above the legend
// when the detail pane has a spare row in either layout, and drops it when the
// detail rows or the scroll hint need it.
func TestProfilePickerLegendSeparator(t *testing.T) {
	t.Parallel()
	styles := testStyles(theme.AccentAmber)
	previews := pickerPreviewMap("default")
	inherited := previews["default"]
	inherited.Advisor.Inherited = true
	previews["default"] = inherited

	for _, tc := range []struct {
		name     string
		contentW int
		height   int
		split    bool
		wantGap  bool
	}{
		{name: "split room", contentW: 120, height: 40, split: true, wantGap: true},
		{name: "split tight", contentW: 120, height: 21, split: true},
		{name: "split overflow", contentW: 120, height: 18, split: true},
		{name: "stacked room", contentW: 70, height: 60, wantGap: true},
		{name: "stacked tight", contentW: 70, height: 30},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			p := newProfilePickerOverlay(styles).OpenWithPreviews([]string{"default"}, "default", previews)
			layout := p.layout(tc.contentW, tc.height, 0)
			if layout.split != tc.split {
				t.Fatalf("split = %v, want %v: %+v", layout.split, tc.split, layout)
			}
			if !layout.showLegend {
				t.Fatalf("layout = %+v, want the inherited legend", layout)
			}
			if layout.showLegendGap != tc.wantGap {
				t.Fatalf("showLegendGap = %v, want %v: %+v", layout.showLegendGap, tc.wantGap, layout)
			}
			details := p.previewRows(layout.detailWidth)
			if len(details) == 0 {
				t.Fatal("setup: no preview detail rows")
			}
			if tc.wantGap && layout.detailRows < len(details) {
				t.Fatalf("detailRows = %d, want all %d rows visible with the separator", layout.detailRows, len(details))
			}
			if !tc.wantGap && layout.detailRows > len(details) {
				t.Fatalf("detailRows = %d, want at most %d rows without the separator", layout.detailRows, len(details))
			}
			view := p.ViewWithGeometry(tc.contentW, tc.height, 0)
			if got := len(strings.Split(view, "\n")); got > tc.height {
				t.Fatalf("view rows = %d, want at most %d", got, tc.height)
			}
			lines := pickerDetailLines(t, view, layout)
			legendRow := pickerLineIndex(lines, "inherited from the profile default")
			detailStart := pickerLineIndex(lines, "Core")
			if legendRow < 1 || detailStart < 0 {
				t.Fatalf("legend row = %d, detail start = %d, want a detail row above the legend:\n%s", legendRow, detailStart, stripANSI(view))
			}
			wantLegendOffset := min(len(details), layout.detailRows)
			if tc.wantGap {
				wantLegendOffset++
			}
			if got := legendRow - detailStart; got != wantLegendOffset {
				t.Fatalf("legend offset = %d, want %d with %d detail rows: no extra separator\n%s", got, wantLegendOffset, layout.detailRows, stripANSI(view))
			}
			if tc.wantGap {
				above := strings.TrimSpace(stripANSI(lines[legendRow-1]))
				if above != "" {
					t.Fatalf("row above legend = %q, want blank:\n%s", above, stripANSI(view))
				}
				if before := strings.TrimSpace(stripANSI(lines[legendRow-2])); before == "" {
					t.Fatalf("row above the separator is blank too:\n%s", stripANSI(view))
				}
			}
			if layout.showScrollHint {
				if hintRow := pickerLineIndex(lines, "shift+up/down scroll details"); hintRow != legendRow+1 {
					t.Fatalf("scroll hint row = %d, want %d directly below the legend:\n%s", hintRow, legendRow+1, stripANSI(view))
				}
			}
		})
	}

	explicit := newProfilePickerOverlay(styles).OpenWithPreviews([]string{"default"}, "default", map[string]interactive.ProfilePreview{
		"default": {DefaultModel: interactive.ProfileAssignment{Reference: "example/default"}},
	})
	if layout := explicit.layout(120, 40, 0); layout.showLegend || layout.showLegendGap {
		t.Fatalf("layout = %+v, want no legend or separator without inherited rows", layout)
	}
}

// pickerDetailLines returns the view rows that carry the detail pane: the right
// pane in split mode, or the inner body of the stacked rows.
func pickerDetailLines(t *testing.T, view string, layout profilePickerLayout) []string {
	t.Helper()
	if !layout.split {
		lines := strings.Split(view, "\n")
		for i, line := range lines {
			lines[i] = ansi.Cut(line, pickerSplitTextStart, pickerSplitTextStart+layout.innerWidth)
		}
		return lines
	}
	body := pickerSplitBodyLines(t, view, layout)
	lines := make([]string, len(body))
	for i, line := range body {
		_, lines[i] = pickerSplitPaneText(line, layout)
	}
	return lines
}

func pickerLineIndex(lines []string, want string) int {
	for i, line := range lines {
		if strings.Contains(ansi.Strip(line), want) {
			return i
		}
	}
	return -1
}

// TestProfilePickerSplitShowsLegendAndHints keeps the inherited-marker legend,
// the detail scroll hint and the list overflow footer in their panes.
func TestProfilePickerSplitShowsLegendAndHints(t *testing.T) {
	t.Parallel()
	styles := testStyles(theme.AccentAmber)
	inherited := profilePreviewFixture()
	inherited.Advisor.Inherited = true
	names := pickerFooterNames(12)
	previews := make(map[string]interactive.ProfilePreview, len(names))
	for _, name := range names {
		previews[name] = inherited
	}
	p := newProfilePickerOverlay(styles).OpenWithPreviews(names, names[0], previews)

	const contentW, height = 80, 18
	layout := p.layout(contentW, height, 0)
	if !layout.split || !layout.showMore || !layout.showLegend || !layout.showScrollHint {
		t.Fatalf("layout = %+v, want split with footer, legend and scroll hint", layout)
	}
	if layout.showLegendGap {
		t.Fatalf("layout = %+v, want no separator while the details overflow", layout)
	}
	view := stripANSI(p.ViewWithGeometry(contentW, height, 0))
	for _, want := range []string{"… and 4 more", "* inherited from the profile default", "shift+up/down scroll details"} {
		if !strings.Contains(view, want) {
			t.Errorf("view missing %q:\n%s", want, view)
		}
	}
	body := pickerSplitBodyLines(t, view, layout)
	footerInLeft := false
	for _, line := range body {
		left, _ := pickerSplitPaneText(line, layout)
		if strings.Contains(stripANSI(left), "… and 4 more") {
			footerInLeft = true
			break
		}
	}
	if !footerInLeft {
		t.Errorf("overflow footer is not in the left pane:\n%s", stripANSI(view))
	}
}

// TestProfilePickerSplitClampsStoredDetailScrollAfterResize checks a stored
// detail offset above the grown pane's maximum moves from the visible end on
// the next shift key.
func TestProfilePickerSplitClampsStoredDetailScrollAfterResize(t *testing.T) {
	t.Parallel()
	styles := testStyles(theme.AccentAmber)
	p := newProfilePickerOverlay(styles).OpenWithPreviews([]string{"default"}, "default", pickerPreviewMap("default"))

	const contentW = 120
	short := p.layout(contentW, 18, 0)
	for range 40 {
		p = p.scrollDetail(1, contentW, 18, 0)
	}
	wantMax := len(p.previewRows(short.detailWidth)) - short.detailRows
	if p.previewScroll != wantMax {
		t.Fatalf("previewScroll = %d, want clamp at %d while short", p.previewScroll, wantMax)
	}
	grown := p.layout(contentW, 40, 0)
	if !grown.split || grown.detailRows <= short.detailRows {
		t.Fatalf("setup: grown layout = %+v, want a taller split detail pane", grown)
	}
	p = p.scrollDetail(-1, contentW, 40, 0)
	grownMax := max(0, len(p.previewRows(grown.detailWidth))-grown.detailRows)
	if want := max(0, grownMax-1); p.previewScroll != want {
		t.Fatalf("previewScroll = %d after resize and shift+up, want %d", p.previewScroll, want)
	}
}

func TestProfilePickerFocusBackground(t *testing.T) {
	useTrueColor(t)
	styles := testStyles(theme.AccentPresets["amber"])
	picker := newProfilePickerOverlay(styles).OpenWithPreviews([]string{"fast", "careful"}, "fast", pickerPreviewMap("fast", "careful"))
	picker.matchIndexes = [][]int{{0, 1}, nil}
	const contentW, height = 120, 40
	layout := picker.layout(contentW, height, 0)
	if !layout.split {
		t.Fatalf("layout = %+v, want split layout", layout)
	}
	line := pickerLineWith(t, picker.ViewWithGeometry(contentW, height, 0), "> fast")
	cells, prefixStart, nameEnd := pickerCellsForRun(t, line, "> fast")
	focusHex := theme.ColorHex(styles.PaletteItemActive.GetBackground())
	rowStart := prefixStart
	rowEnd := rowStart + layout.listWidth
	assertFocusBackground(t, cells, rowStart, rowEnd, focusHex)
	if got := cells[rowStart].Content; got != ">" {
		t.Fatalf("cursor cell = %q, want selection prefix", got)
	}
	assertPickerCellsUnderlined(t, cells, nameEnd-4, nameEnd-2, true)
	assertPickerCellsForeground(t, cells, nameEnd-4, nameEnd, theme.ColorHex(styles.AccentColor))
	assertPickerCellsBold(t, cells, nameEnd-4, nameEnd, true)
	for i := rowEnd; i < len(cells); i++ {
		if got := theme.ColorHex(cells[i].Style.Bg); got == focusHex {
			t.Fatalf("cell %d (%q) leaked focus background into divider or detail pane", i, cells[i].Content)
		}
	}
	if got, want := ansi.StringWidth(line), layout.innerWidth+4; got != want {
		t.Fatalf("line width = %d, want %d", got, want)
	}
}

// TestProfilePickerCurrentValueStyle checks the applied profile renders as
// bold accent text independent of the focused row and of query matches.
func TestProfilePickerCurrentValueStyle(t *testing.T) {
	useTrueColor(t)
	amber := strings.ToLower(theme.AccentPresets["amber"])
	styles := testStyles(amber)
	names := []string{"default", "fast"}

	focused := newProfilePickerOverlay(styles).Open(names, "fast")
	view := focused.ViewWithGeometry(60, 30, 0)
	cells, start, end := pickerCellsForRun(t, pickerLineWith(t, view, "> fast"), "fast")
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
	cells, start, end = pickerCellsForRun(t, pickerLineWith(t, view, "default"), "default")
	assertPickerCellsBold(t, cells, start, end, false)
	assertPickerCellsForeground(t, cells, start, end, theme.Fg)

	// The current value stays bold accent once the cursor leaves its row.
	unfocused, _ := focused.UpdateWithPageSize(tea.KeyPressMsg{Code: tea.KeyUp}, 8)
	if got, ok := unfocused.SelectedName(); !ok || got != "default" {
		t.Fatalf("selection = %q, want cursor moved off the current profile", got)
	}
	cells, start, end = pickerCellsForRun(t, pickerLineWith(t, unfocused.ViewWithGeometry(60, 30, 0), "fast"), "fast")
	assertPickerCellsBold(t, cells, start, end, true)
	assertPickerCellsForeground(t, cells, start, end, amber)

	// Matched glyphs underline on top of the bold current style, unmatched
	// glyphs stay bold without an underline.
	matched, _ := newProfilePickerOverlay(styles).Open(names, "fast").UpdateWithPageSize(tea.PasteMsg{Content: "fa"}, 8)
	cells, start, end = pickerCellsForRun(t, pickerLineWith(t, matched.ViewWithGeometry(60, 30, 0), "fast"), "fast")
	assertPickerCellsBold(t, cells, start, end, true)
	assertPickerCellsUnderlined(t, cells, start, start+2, true)
	assertPickerCellsUnderlined(t, cells, start+2, end, false)

	// The applied value follows accent changes.
	blue := strings.ToLower(theme.AccentPresets["blue"])
	blueView := newProfilePickerOverlay(testStyles(blue)).Open(names, "fast").ViewWithGeometry(60, 30, 0)
	cells, start, end = pickerCellsForRun(t, pickerLineWith(t, blueView, "> fast"), "fast")
	assertPickerCellsForeground(t, cells, start, end, blue)
}
