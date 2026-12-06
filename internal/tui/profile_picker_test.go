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
		wantInner   int
		wantList    int
		wantPadding int
		wantDivider bool
	}{
		{name: "wide caps inner", contentW: 200, height: 60, anchor: 4, wantValid: true, wantInner: 90, wantList: 8, wantPadding: 1, wantDivider: true},
		{name: "exact cap", contentW: 96, height: 60, anchor: 4, wantValid: true, wantInner: 90, wantList: 8, wantPadding: 1, wantDivider: true},
		{name: "narrow no floor", contentW: 40, height: 60, anchor: 4, wantValid: true, wantInner: 34, wantList: 8, wantPadding: 1, wantDivider: true},
		{name: "very narrow", contentW: 16, height: 60, anchor: 4, wantValid: true, wantInner: 10, wantList: 8, wantPadding: 1, wantDivider: true},
		{name: "too narrow", contentW: 6, height: 60, anchor: 4, wantValid: false},
		{name: "minimum rows", contentW: 80, height: 11, anchor: 4, wantValid: true, wantInner: 74, wantList: 1, wantPadding: 1, wantDivider: true},
		{name: "two list rows", contentW: 80, height: 12, anchor: 4, wantValid: true, wantInner: 74, wantList: 2, wantPadding: 1, wantDivider: true},
		{name: "compact padding", contentW: 80, height: 10, anchor: 4, wantValid: true, wantInner: 74, wantList: 2, wantPadding: 0, wantDivider: true},
		{name: "compact no divider", contentW: 80, height: 8, anchor: 4, wantValid: true, wantInner: 74, wantList: 1, wantPadding: 0, wantDivider: false},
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
			if layout.innerWidth != tc.wantInner {
				t.Errorf("innerWidth = %d, want %d", layout.innerWidth, tc.wantInner)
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
	rows := p.previewRows(layout.innerWidth)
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

	footerOnly := stripANSI(p.ViewWithGeometry(80, 15, 0))
	if !strings.Contains(footerOnly, "… and 4 more") {
		t.Fatalf("footer was not reserved before details:\n%s", footerOnly)
	}
	if strings.Contains(footerOnly, "Core") {
		t.Fatalf("details were rendered before the reserved footer:\n%s", footerOnly)
	}

	withDetails := stripANSI(p.ViewWithGeometry(80, 18, 0))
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

func assertPickerCellsForeground(t *testing.T, cells []*uv.Cell, start, end int, wantHex string) {
	t.Helper()
	for i := start; i < end; i++ {
		if got := theme.ColorHex(cells[i].Style.Fg); got != wantHex {
			t.Fatalf("cell %d (%q) foreground = %q, want %q", i, cells[i].Content, got, wantHex)
		}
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
