package tui

import (
	"slices"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"

	"github.com/luispabon/steiner/internal/session"
	"github.com/luispabon/steiner/internal/tui/theme"
)

func searchPickerFixture(count int) (pickerQuery, int, int, []string, []string, func(string, []string) []string) {
	all := make([]string, count)
	for i := range count {
		all[i] = string(rune('a' + i))
	}
	filter := func(query string, entries []string) []string {
		var out []string
		for _, entry := range entries {
			if strings.HasPrefix(entry, query) {
				out = append(out, entry)
			}
		}
		return out
	}
	return newPickerQuery(), 0, 0, append([]string(nil), all...), all, filter
}

func TestUpdateSearchPickerNavigationKeys(t *testing.T) {
	t.Parallel()
	count := maxDisplay * 2
	cases := []struct {
		name       string
		msg        tea.Msg
		wantSel    int
		wantScroll int
	}{
		{"down moves one", tea.KeyPressMsg{Code: tea.KeyDown}, 1, 0},
		{"ctrl+n moves one", tea.KeyPressMsg{Code: 'n', Mod: tea.ModCtrl}, 1, 0},
		{"ctrl+p at the top stays", tea.KeyPressMsg{Code: 'p', Mod: tea.ModCtrl}, 0, 0},
		{"up at the top stays", tea.KeyPressMsg{Code: tea.KeyUp}, 0, 0},
		{"pgdown moves a page", tea.KeyPressMsg{Code: tea.KeyPgDown}, maxDisplay, 1},
		{"pgup at the top stays", tea.KeyPressMsg{Code: tea.KeyPgUp}, 0, 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			query, selection, scrollOffset, candidates, allEntries, filter := searchPickerFixture(count)
			result := updateSearchPicker(&query, &selection, &scrollOffset, &candidates, allEntries, tc.msg, filter)
			if result != searchPickerHandled {
				t.Fatalf("result = %v, want searchPickerHandled", result)
			}
			if selection != tc.wantSel {
				t.Fatalf("selection = %d, want %d", selection, tc.wantSel)
			}
			if scrollOffset != tc.wantScroll {
				t.Fatalf("scrollOffset = %d, want %d", scrollOffset, tc.wantScroll)
			}
		})
	}
}

func TestUpdateSearchPickerClampsNavigation(t *testing.T) {
	t.Parallel()
	query, _, scrollOffset, candidates, allEntries, filter := searchPickerFixture(3)
	selection := 2
	updateSearchPicker(&query, &selection, &scrollOffset, &candidates, allEntries, tea.KeyPressMsg{Code: tea.KeyDown}, filter)
	if selection != 2 {
		t.Fatalf("selection = %d, want 2 (clamped at the end)", selection)
	}
	updateSearchPicker(&query, &selection, &scrollOffset, &candidates, allEntries, tea.KeyPressMsg{Code: tea.KeyPgDown}, filter)
	if selection != 2 {
		t.Fatalf("selection = %d, want 2 (pgdown clamps at the end)", selection)
	}
}

func TestUpdateSearchPickerQueryChangeResetsSelection(t *testing.T) {
	t.Parallel()
	query, selection, scrollOffset, candidates, allEntries, filter := searchPickerFixture(maxDisplay * 2)
	updateSearchPicker(&query, &selection, &scrollOffset, &candidates, allEntries, tea.KeyPressMsg{Code: tea.KeyPgDown}, filter)
	if selection == 0 || scrollOffset == 0 {
		t.Fatalf("selection = %d, scrollOffset = %d, want moved", selection, scrollOffset)
	}
	result := updateSearchPicker(&query, &selection, &scrollOffset, &candidates, allEntries, tea.KeyPressMsg{Code: 'a', Text: "a"}, filter)
	if result != searchPickerHandled {
		t.Fatalf("result = %v, want searchPickerHandled", result)
	}
	if query.Value() != "a" {
		t.Fatalf("query = %q, want a", query.Value())
	}
	if selection != 0 || scrollOffset != 0 {
		t.Fatalf("selection = %d, scrollOffset = %d, want both 0", selection, scrollOffset)
	}
	if len(candidates) != 1 {
		t.Fatalf("candidates = %d, want 1", len(candidates))
	}
}

func TestUpdateSearchPickerPasteFilters(t *testing.T) {
	t.Parallel()
	query, selection, scrollOffset, candidates, allEntries, filter := searchPickerFixture(4)
	result := updateSearchPicker(&query, &selection, &scrollOffset, &candidates, allEntries, tea.PasteMsg{Content: "b"}, filter)
	if result != searchPickerHandled {
		t.Fatalf("result = %v, want searchPickerHandled", result)
	}
	if query.Value() != "b" {
		t.Fatalf("query = %q, want b", query.Value())
	}
	if len(candidates) != 1 || candidates[0] != "b" {
		t.Fatalf("candidates = %v, want [b]", candidates)
	}
}

func TestUpdateSearchPickerIgnoresOtherMessages(t *testing.T) {
	t.Parallel()
	query, selection, scrollOffset, candidates, allEntries, filter := searchPickerFixture(2)
	result := updateSearchPicker(&query, &selection, &scrollOffset, &candidates, allEntries, tea.WindowSizeMsg{Width: 80, Height: 24}, filter)
	if result != searchPickerIgnored {
		t.Fatalf("result = %v, want searchPickerIgnored", result)
	}
}

func TestUpdateSearchPickerEscAndEnter(t *testing.T) {
	t.Parallel()
	query, selection, scrollOffset, candidates, allEntries, filter := searchPickerFixture(2)
	if got := updateSearchPicker(&query, &selection, &scrollOffset, &candidates, allEntries, tea.KeyPressMsg{Code: tea.KeyEsc}, filter); got != searchPickerClosed {
		t.Fatalf("esc result = %v, want searchPickerClosed", got)
	}
	if got := updateSearchPicker(&query, &selection, &scrollOffset, &candidates, allEntries, tea.KeyPressMsg{Code: tea.KeyEnter}, filter); got != searchPickerHandled {
		t.Fatalf("enter result = %v, want searchPickerHandled", got)
	}
}

func TestSearchPickerDefaultWrappersStayEightRows(t *testing.T) {
	t.Parallel()
	query, selection, scrollOffset, candidates, allEntries, filter := searchPickerFixture(maxDisplay * 2)
	updateSearchPicker(&query, &selection, &scrollOffset, &candidates, allEntries, tea.KeyPressMsg{Code: tea.KeyPgDown}, filter)
	if selection != maxDisplay || scrollOffset != 1 {
		t.Fatalf("pgdown selection = %d, scrollOffset = %d, want %d, 1", selection, scrollOffset, maxDisplay)
	}

	selection, scrollOffset = maxDisplay-1, 0
	moveSearchPickerSelection(&selection, &scrollOffset, len(candidates), 1)
	if selection != maxDisplay || scrollOffset != 1 {
		t.Fatalf("down selection = %d, scrollOffset = %d, want %d, 1", selection, scrollOffset, maxDisplay)
	}

	selection, scrollOffset = maxDisplay, 0
	scrollSearchPickerIntoView(&selection, &scrollOffset)
	if scrollOffset != 1 {
		t.Fatalf("scrollOffset = %d, want 1", scrollOffset)
	}
}

func TestUpdateSearchPickerWithPageSizeMatchesDefault(t *testing.T) {
	t.Parallel()
	msgs := []tea.Msg{
		tea.KeyPressMsg{Code: tea.KeyDown},
		tea.KeyPressMsg{Code: tea.KeyPgDown},
		tea.KeyPressMsg{Code: tea.KeyPgDown},
		tea.KeyPressMsg{Code: tea.KeyUp},
		tea.KeyPressMsg{Code: tea.KeyPgUp},
		tea.PasteMsg{Content: "c"},
		tea.KeyPressMsg{Code: tea.KeyPgDown},
		tea.KeyPressMsg{Code: 'a', Text: "a"},
	}
	wantQuery, wantSelection, wantScroll, wantCandidates, wantAll, wantFilter := searchPickerFixture(maxDisplay * 4)
	gotQuery, gotSelection, gotScroll, gotCandidates, gotAll, gotFilter := searchPickerFixture(maxDisplay * 4)
	for i, msg := range msgs {
		wantResult := updateSearchPicker(&wantQuery, &wantSelection, &wantScroll, &wantCandidates, wantAll, msg, wantFilter)
		gotResult := updateSearchPickerWithPageSize(&gotQuery, &gotSelection, &gotScroll, &gotCandidates, gotAll, maxDisplay, msg, gotFilter)
		if wantResult != gotResult {
			t.Fatalf("step %d (%T): result = %v, want %v", i, msg, gotResult, wantResult)
		}
		if wantQuery.Value() != gotQuery.Value() || wantSelection != gotSelection || wantScroll != gotScroll || !slices.Equal(wantCandidates, gotCandidates) {
			t.Fatalf("step %d (%T): got query %q selection %d scroll %d candidates %v, want %q selection %d scroll %d candidates %v",
				i, msg, gotQuery.Value(), gotSelection, gotScroll, gotCandidates, wantQuery.Value(), wantSelection, wantScroll, wantCandidates)
		}
	}
}

func TestUpdateSearchPickerWithPageSizeNavigation(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name              string
		msg               tea.Msg
		pageSize          int
		startSelection    int
		startScrollOffset int
		wantSelection     int
		wantScrollOffset  int
	}{
		{"pgdown moves one page", tea.KeyPressMsg{Code: tea.KeyPgDown}, 3, 0, 0, 3, 1},
		{"pgdown again", tea.KeyPressMsg{Code: tea.KeyPgDown}, 3, 3, 1, 6, 4},
		{"pgup scrolls back up", tea.KeyPressMsg{Code: tea.KeyPgUp}, 3, 6, 4, 3, 3},
		{"down keeps focus inside the viewport", tea.KeyPressMsg{Code: tea.KeyDown}, 3, 2, 2, 3, 2},
		{"down scrolls when focus leaves", tea.KeyPressMsg{Code: tea.KeyDown}, 3, 4, 2, 5, 3},
		{"pgdown clamps at the end", tea.KeyPressMsg{Code: tea.KeyPgDown}, 3, 9, 7, 9, 7},
		{"pgup clamps at the top", tea.KeyPressMsg{Code: tea.KeyPgUp}, 3, 1, 1, 0, 0},
		{"one row page follows focus", tea.KeyPressMsg{Code: tea.KeyPgDown}, 1, 0, 0, 1, 1},
		{"zero page moves one row", tea.KeyPressMsg{Code: tea.KeyPgDown}, 0, 0, 0, 1, 1},
		{"negative page moves one row", tea.KeyPressMsg{Code: tea.KeyPgDown}, -4, 0, 0, 1, 1},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			query, selection, scrollOffset, candidates, allEntries, filter := searchPickerFixture(10)
			selection, scrollOffset = tc.startSelection, tc.startScrollOffset
			result := updateSearchPickerWithPageSize(&query, &selection, &scrollOffset, &candidates, allEntries, tc.pageSize, tc.msg, filter)
			if result != searchPickerHandled {
				t.Fatalf("result = %v, want searchPickerHandled", result)
			}
			if selection != tc.wantSelection || scrollOffset != tc.wantScrollOffset {
				t.Fatalf("selection = %d, scrollOffset = %d, want %d, %d", selection, scrollOffset, tc.wantSelection, tc.wantScrollOffset)
			}
		})
	}
}

func TestUpdateSearchPickerWithPageSizeQueryResetsScroll(t *testing.T) {
	t.Parallel()
	query, selection, scrollOffset, candidates, allEntries, filter := searchPickerFixture(10)
	updateSearchPickerWithPageSize(&query, &selection, &scrollOffset, &candidates, allEntries, 3, tea.KeyPressMsg{Code: tea.KeyPgDown}, filter)
	if selection == 0 || scrollOffset == 0 {
		t.Fatalf("setup selection = %d, scrollOffset = %d, want moved", selection, scrollOffset)
	}
	result := updateSearchPickerWithPageSize(&query, &selection, &scrollOffset, &candidates, allEntries, 3, tea.KeyPressMsg{Code: 'd', Text: "d"}, filter)
	if result != searchPickerHandled {
		t.Fatalf("result = %v, want searchPickerHandled", result)
	}
	if selection != 0 || scrollOffset != 0 {
		t.Fatalf("selection = %d, scrollOffset = %d, want both 0", selection, scrollOffset)
	}
	if !slices.Equal(candidates, []string{"d"}) {
		t.Fatalf("candidates = %v, want [d]", candidates)
	}
}

func TestUpdateSearchPickerWithPageSizeEscEnterAndIgnored(t *testing.T) {
	t.Parallel()
	query, selection, scrollOffset, candidates, allEntries, filter := searchPickerFixture(4)
	if got := updateSearchPickerWithPageSize(&query, &selection, &scrollOffset, &candidates, allEntries, 3, tea.KeyPressMsg{Code: tea.KeyEsc}, filter); got != searchPickerClosed {
		t.Fatalf("esc result = %v, want searchPickerClosed", got)
	}
	if got := updateSearchPickerWithPageSize(&query, &selection, &scrollOffset, &candidates, allEntries, 3, tea.KeyPressMsg{Code: tea.KeyEnter}, filter); got != searchPickerHandled {
		t.Fatalf("enter result = %v, want searchPickerHandled", got)
	}
	if got := updateSearchPickerWithPageSize(&query, &selection, &scrollOffset, &candidates, allEntries, 3, tea.WindowSizeMsg{Width: 80, Height: 24}, filter); got != searchPickerIgnored {
		t.Fatalf("window size result = %v, want searchPickerIgnored", got)
	}
}

func TestScrollSearchPickerIntoViewWithPageSize(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name       string
		selection  int
		scroll     int
		pageSize   int
		wantScroll int
	}{
		{"focus below the window scrolls down", 5, 0, 3, 3},
		{"focus at the window top stays", 3, 3, 3, 3},
		{"focus above the window scrolls up", 2, 4, 3, 2},
		{"negative offset is clamped", 0, -3, 3, 0},
		{"zero page keeps focus visible", 4, 0, 0, 4},
		{"negative page keeps focus visible", 4, 0, -2, 4},
		{"out of range selection still yields a valid offset", 100, 0, 3, 98},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			selection, scrollOffset := tc.selection, tc.scroll
			scrollSearchPickerIntoViewWithPageSize(&selection, &scrollOffset, tc.pageSize)
			if scrollOffset != tc.wantScroll {
				t.Fatalf("scrollOffset = %d, want %d", scrollOffset, tc.wantScroll)
			}
			if scrollOffset < 0 {
				t.Fatalf("scrollOffset = %d, want non-negative", scrollOffset)
			}
		})
	}
}

func TestMoveSearchPickerSelectionWithPageSizeZeroCount(t *testing.T) {
	t.Parallel()
	selection, scrollOffset := 2, 1
	moveSearchPickerSelectionWithPageSize(&selection, &scrollOffset, 0, 3, 3)
	if selection != 2 || scrollOffset != 1 {
		t.Fatalf("selection = %d, scrollOffset = %d, want 2, 1", selection, scrollOffset)
	}
	selection, scrollOffset = 0, 0
	moveSearchPickerSelectionWithPageSize(&selection, &scrollOffset, 10, -1, 0)
	if selection != 0 || scrollOffset != 0 {
		t.Fatalf("selection = %d, scrollOffset = %d, want 0, 0", selection, scrollOffset)
	}
}

func TestClipMatchIndexes(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		indexes []int
		length  int
		want    []int
	}{
		{"keeps offsets below length", []int{0, 2, 4}, 3, []int{0, 2}},
		{"drops offsets at or past length", []int{1, 3}, 3, []int{1}},
		{"all dropped", []int{7}, 3, nil},
		{"nil stays empty", nil, 5, nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got := clipMatchIndexes(tt.indexes, tt.length); !slices.Equal(got, tt.want) {
				t.Fatalf("clipMatchIndexes(%v, %d) = %v, want %v", tt.indexes, tt.length, got, tt.want)
			}
		})
	}
}

func TestTruncateMatchedText(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name        string
		text        string
		matched     []int
		width       int
		wantText    string
		wantMatched []int
	}{
		{"fits unchanged", "abc", []int{1}, 5, "abc", []int{1}},
		{"cuts ascii and clips offsets", "abcdefgh", []int{0, 5, 7}, 5, "abcd…", []int{0}},
		{"cuts on rune boundary", "界界界界", []int{0, 3, 6}, 5, "界界…", []int{0, 3}},
		{"keeps only ellipsis", "abcdef", []int{4}, 1, "…", nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			gotText, gotMatched := truncateMatchedText(tt.text, tt.matched, tt.width)
			if gotText != tt.wantText || !slices.Equal(gotMatched, tt.wantMatched) {
				t.Fatalf("truncateMatchedText(%q, %v, %d) = %q, %v, want %q, %v", tt.text, tt.matched, tt.width, gotText, gotMatched, tt.wantText, tt.wantMatched)
			}
			if w := lipgloss.Width(gotText); w > tt.width {
				t.Fatalf("width of %q = %d, want at most %d", gotText, w, tt.width)
			}
		})
	}
}

// pickerLineContaining returns the first line of the stripped view that contains needle.
func pickerLineContaining(t *testing.T, view, needle string) string {
	t.Helper()
	plain := stripANSI(view)
	for _, line := range strings.Split(plain, "\n") {
		if strings.Contains(line, needle) {
			return line
		}
	}
	t.Fatalf("view has no line containing %q:\n%s", needle, plain)
	return ""
}

func TestSessionPickerWordEditingAndPaste(t *testing.T) {
	t.Parallel()
	styles := testStyles(theme.AccentPresets["amber"])
	opened := newSessionPickerOverlay(styles).Open(nil)

	opened, _ = opened.Update(tea.PasteMsg{Content: "see @internal/tui/model.go"})
	opened, _ = opened.Update(tea.KeyPressMsg{Code: 'w', Mod: tea.ModCtrl})
	if got := opened.query.Value(); got != "see @internal/tui/" {
		t.Fatalf("query after ctrl+w = %q, want %q", got, "see @internal/tui/")
	}
	opened, _ = opened.Update(tea.KeyPressMsg{Code: tea.KeyBackspace, Mod: tea.ModAlt})
	if got := opened.query.Value(); got != "see @internal/" {
		t.Fatalf("query after alt+backspace = %q, want %q", got, "see @internal/")
	}
	opened, _ = opened.Update(tea.KeyPressMsg{Code: 'u', Mod: tea.ModCtrl})
	if got := opened.query.Value(); got != "" {
		t.Fatalf("query after ctrl+u = %q, want empty", got)
	}
}

func TestSessionPickerCursorInsertionFilters(t *testing.T) {
	t.Parallel()
	styles := testStyles(theme.AccentPresets["amber"])
	opened := newSessionPickerOverlay(styles).Open(nil)
	opened, _ = opened.Update(tea.KeyPressMsg{Text: "second"})
	opened, _ = opened.Update(tea.KeyPressMsg{Code: tea.KeyLeft})
	opened, _ = opened.Update(tea.KeyPressMsg{Code: 'X', Text: "X"})
	if got := opened.query.Value(); got != "seconXd" {
		t.Fatalf("query = %q, want seconXd", got)
	}
}

func TestSubAgentPickerWordEditingAndPaste(t *testing.T) {
	t.Parallel()
	m, _ := pickerModel(t)
	updateModel(t, m, altKey('a'))
	updateModel(t, m, tea.PasteMsg{Content: "task bb"})
	if got := m.subAgentPicker.query.Value(); got != "task bb" {
		t.Fatalf("query = %q, want %q", got, "task bb")
	}
	updateModel(t, m, tea.KeyPressMsg{Code: tea.KeyBackspace, Mod: tea.ModAlt})
	if got := m.subAgentPicker.query.Value(); got != "task " {
		t.Fatalf("query after alt+backspace = %q, want %q", got, "task ")
	}
	if got := selectedID(m); got != "ccc" {
		t.Fatalf("selection = %q, want the first card after the filter ran", got)
	}
}

func TestModelUpdatePasteRoutesToOpenPicker(t *testing.T) {
	t.Parallel()
	m := newModel(Config{
		Model: "one",
		Entries: []ModelEntry{
			{Ref: "one", Display: "First"},
			{Ref: "two", Display: "Second"},
		},
	}, nil)
	m.modelPicker = m.modelPicker.OpenEntries(m.modelPickerEntries(), "one")

	m = updateModel(t, m, tea.PasteMsg{Content: "second"})
	if got := m.modelPicker.query.Value(); got != "second" {
		t.Fatalf("picker query = %q, want second", got)
	}
	if got := m.input.Value(); got != "" {
		t.Fatalf("composer = %q, want untouched", got)
	}
	if got := len(m.modelPicker.candidates); got != 1 {
		t.Fatalf("candidates = %d, want 1", got)
	}
}

func TestModelUpdatePasteRoutesToSessionPickerQuery(t *testing.T) {
	t.Parallel()
	m := newModel(Config{}, nil)
	m = updateModel(t, m, tea.WindowSizeMsg{Width: 100, Height: 30})
	m.sessionPicker = m.sessionPicker.Open([]session.IndexEntry{
		{ID: "id1", Title: "alpha", Model: "m"},
		{ID: "id2", Title: "beta", Model: "m"},
	})

	m = updateModel(t, m, tea.PasteMsg{Content: "bet"})
	if got := m.sessionPicker.query.Value(); got != "bet" {
		t.Fatalf("picker query = %q, want bet", got)
	}
	if got := m.input.Value(); got != "" {
		t.Fatalf("composer = %q, want untouched", got)
	}
	if got := len(m.sessionPicker.candidates); got != 1 {
		t.Fatalf("candidates = %d, want 1", got)
	}
}

func TestModelUpdatePasteStaysInComposerForSlashOverlay(t *testing.T) {
	t.Parallel()
	m := newModel(Config{}, nil)
	m = updateModel(t, m, tea.WindowSizeMsg{Width: 100, Height: 30})
	m = updateModel(t, m, tea.KeyPressMsg{Code: '/', Text: "/"})
	if !m.slashOverlay.IsOpen() {
		t.Fatal("slash overlay must open on /")
	}
	before := m.slashOverlay.query

	m = updateModel(t, m, tea.PasteMsg{Content: "cl"})
	if got, want := m.input.Value(), "/cl"; got != want {
		t.Fatalf("composer = %q, want %q", got, want)
	}
	if got := m.slashOverlay.query; got != before {
		t.Fatalf("slash query = %q, want %q: the paste must stay in the composer", got, before)
	}
}

func TestModelUpdatePasteStaysInComposerForFilePicker(t *testing.T) {
	t.Parallel()
	m := newModel(Config{WorkingDir: filePickerFixtureDir(t)}, nil)
	m = updateModel(t, m, tea.WindowSizeMsg{Width: 80, Height: 24})
	m = updateModel(t, m, tea.KeyPressMsg{Code: '@', Text: "@"})

	m = updateModel(t, m, tea.PasteMsg{Content: "main"})
	if got := m.input.Value(); got != "@main" {
		t.Fatalf("composer = %q, want @main", got)
	}
	if !m.filePicker.IsOpen() {
		t.Fatal("file picker must stay open")
	}
	// The picker query catches up on the next composer key, as before.
	m = updateModel(t, m, tea.PasteMsg{Content: "x"})
	if got := m.input.Value(); got != "@mainx" {
		t.Fatalf("composer = %q, want @mainx", got)
	}
}

func TestModelPickerMemoInvalidatedByCursorMove(t *testing.T) {
	t.Parallel()
	p := newModelPickerOverlay(testStyles(theme.AccentPresets["amber"])).Open(
		[]string{"alpha", "beta"}, "alpha")
	p.width, p.height = 100, 30
	p, _ = p.Update(tea.KeyPressMsg{Code: 'b', Text: "b"})

	var memo renderMemo[modelPickerRenderKey]
	if first := p.memoView(&memo); first == "" {
		t.Fatal("overlay rendered empty")
	}
	memo.out = memoSentinel

	p, _ = p.Update(tea.KeyPressMsg{Code: tea.KeyLeft})
	if got := p.memoView(&memo); got == memoSentinel {
		t.Fatal("cursor-only change reused the memo")
	}
}

func TestModelPickerMemoTracksQueryEdits(t *testing.T) {
	t.Parallel()
	p := newModelPickerOverlay(testStyles(theme.AccentPresets["amber"])).Open(
		[]string{"alpha", "beta"}, "alpha")
	p.width, p.height = 100, 30

	var memo renderMemo[modelPickerRenderKey]
	first := stripANSI(p.memoView(&memo))
	if again := stripANSI(p.memoView(&memo)); again != first {
		t.Fatal("memo view must be stable without state changes")
	}

	p, _ = p.Update(tea.KeyPressMsg{Code: 'b', Text: "b"})
	after := stripANSI(p.memoView(&memo))
	if after == first {
		t.Fatal("memo served a stale render after the query changed")
	}
	if !strings.Contains(after, "> b") {
		t.Fatalf("view = %q, want the typed query", after)
	}
}
