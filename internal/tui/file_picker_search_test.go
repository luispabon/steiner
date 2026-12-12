package tui

import (
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/luispabon/steiner/internal/filesearch"
)

// seedFilePicker gives f a full result set without running a scan.
func seedFilePicker(f filePickerOverlay, paths []string, query string) filePickerOverlay {
	f = f.applyIndex(filesearch.Snapshot{Items: make([]filesearch.Item, len(paths))})
	return f.applyResults(query, paths, len(paths))
}

// updateModelCmds is updateModel for callers that need the returned command.
func updateModelCmds(t *testing.T, m *Model, msg tea.Msg) (*Model, tea.Cmd) {
	t.Helper()
	next, cmd := m.Update(msg)
	updated, ok := next.(*Model)
	if !ok {
		t.Fatalf("unexpected model type %T", next)
	}
	return updated, cmd
}

// runPickerCmd runs cmd and reports its message. Commands that block (the
// re-arming index wait, cursor blink ticks) report ok=false so the caller never
// waits on them.
func runPickerCmd(cmd tea.Cmd) (tea.Msg, bool) {
	done := make(chan tea.Msg, 1)
	go func() { done <- cmd() }()
	select {
	case msg := <-done:
		return msg, true
	case <-time.After(50 * time.Millisecond):
		return nil, false
	}
}

// pumpFilePicker feeds the file picker's async messages back into the model the
// way the Bubble Tea runtime would. Other messages are dropped: tests drive
// index updates with fileIndexUpdatedMsg instead of waiting on the next scan
// notification.
func pumpFilePicker(t *testing.T, m *Model, cmd tea.Cmd) *Model {
	t.Helper()
	queue := []tea.Cmd{cmd}
	for len(queue) > 0 {
		next := queue[0]
		queue = queue[1:]
		if next == nil {
			continue
		}
		msg, ok := runPickerCmd(next)
		if !ok {
			continue
		}
		switch msg := msg.(type) {
		case nil:
		case tea.BatchMsg:
			queue = append(queue, msg...)
		case fileSearchResultMsg, fileIndexUpdatedMsg:
			var follow tea.Cmd
			m, follow = updateModelCmds(t, m, msg)
			queue = append(queue, follow)
		}
	}
	return m
}

// settleFileIndex waits for the running scan, applies its snapshot as an index
// update would, and settles the search it triggers.
func settleFileIndex(t *testing.T, m *Model) *Model {
	t.Helper()
	if m.fileIndex == nil {
		t.Fatal("no file index to settle")
	}
	deadline := time.Now().Add(5 * time.Second)
	for m.fileIndex.Snapshot().Scanning {
		if time.Now().After(deadline) {
			t.Fatal("index scan did not finish")
		}
		time.Sleep(time.Millisecond)
	}
	var cmd tea.Cmd
	m, cmd = updateModelCmds(t, m, fileIndexUpdatedMsg{idx: m.fileIndex, ok: true})
	return pumpFilePicker(t, m, cmd)
}

// filePickerRune builds a printable key press.
func filePickerRune(r rune) tea.KeyPressMsg {
	return tea.KeyPressMsg{Code: r, Text: string(r)}
}

var (
	filePickerDown  = tea.KeyPressMsg{Code: tea.KeyDown}
	filePickerEsc   = tea.KeyPressMsg{Code: tea.KeyEsc}
	filePickerTab   = tea.KeyPressMsg{Code: tea.KeyTab}
	filePickerEnter = tea.KeyPressMsg{Code: tea.KeyEnter}
)

// pressFilePickerKey dispatches one key press and settles the commands it
// returns.
func pressFilePickerKey(t *testing.T, m *Model, msg tea.KeyPressMsg) *Model {
	t.Helper()
	var cmd tea.Cmd
	m, cmd = updateModelCmds(t, m, msg)
	return pumpFilePicker(t, m, cmd)
}

// typeFilePickerQuery types text into the composer with the picker open,
// settling each keystroke's search.
func typeFilePickerQuery(t *testing.T, m *Model, text string) *Model {
	t.Helper()
	for _, r := range text {
		m = pressFilePickerKey(t, m, filePickerRune(r))
	}
	return m
}

// openFilePickerForTest presses @, settles the index scan and the first search.
func openFilePickerForTest(t *testing.T, m *Model) *Model {
	t.Helper()
	m = pressFilePickerKey(t, m, tea.KeyPressMsg{Code: '@', Text: "@"})
	return settleFileIndex(t, m)
}

// openFilePickerAwaitIndex presses @ and delivers the completed index snapshot
// and its first search without the pump's per-command deadline, which drops a
// slow command's result instead of reporting it.
func openFilePickerAwaitIndex(t *testing.T, m *Model) *Model {
	t.Helper()
	m, _ = updateModelCmds(t, m, tea.KeyPressMsg{Code: '@', Text: "@"})
	if m.fileIndex == nil {
		t.Fatal("no file index to settle")
	}
	timeout := time.After(30 * time.Second)
	for m.fileIndex.Snapshot().Scanning {
		select {
		case <-m.fileIndex.Updates():
		case <-timeout:
			t.Fatal("index scan did not finish")
		}
	}
	if snap := m.fileIndex.Snapshot(); snap.Err != nil {
		t.Fatalf("index scan of %q failed: %v", m.fileIndex.Root(), snap.Err)
	}
	var cmd tea.Cmd
	m, cmd = updateModelCmds(t, m, fileIndexUpdatedMsg{idx: m.fileIndex, ok: true})
	if cmd == nil {
		t.Fatal("expected the index update to start a search")
	}
	return updateModel(t, m, awaitFileSearchResult(t, cmd))
}

// fileSearchResultWait bounds the wait for the index update's search result. It
// is generous because a busy host can delay a search that normally returns in
// microseconds.
const fileSearchResultWait = 30 * time.Second

// awaitFileSearchResult runs the commands the index update handler returned and
// returns the file search result it schedules. The handler batches one search
// with the re-armed index wait, which blocks until the index closes, so every
// command runs in its own goroutine and teardown's closeFileIndex releases the
// wait instead of this helper waiting on it.
func awaitFileSearchResult(t *testing.T, cmd tea.Cmd) tea.Msg {
	t.Helper()
	// Room for a late index wait message after the search result returns.
	done := make(chan tea.Msg, 4)
	run := func(c tea.Cmd) {
		go func() { done <- c() }()
	}
	pending := 1
	run(cmd)
	timeout := time.After(fileSearchResultWait)
	for pending > 0 {
		select {
		case msg := <-done:
			pending--
			if batch, ok := msg.(tea.BatchMsg); ok {
				for _, c := range batch {
					run(c)
				}
				pending += len(batch)
				continue
			}
			if result, ok := msg.(fileSearchResultMsg); ok {
				return result
			}
		case <-timeout:
			t.Fatal("index update returned no file search result")
		}
	}
	t.Fatal("index update returned no file search result")
	return nil
}

// filePickerSearchFixture writes a small tree with a nested directory, a file
// name containing a space and a matching pair of Go files.
func filePickerSearchFixture(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	mustMkdir(t, root, "internal/tui")
	mustWriteFile(t, root, "internal/tui/model.go", "package tui\n")
	mustWriteFile(t, root, "internal/tui/file_picker.go", "package tui\n")
	mustWriteFile(t, root, "docs/my notes.md", "notes\n")
	mustWriteFile(t, root, "README.md", "readme\n")
	return root
}

// newFilePickerModel returns a sized model rooted at root whose index is closed
// when the test ends, releasing the blocked index wait commands.
func newFilePickerModel(t *testing.T, root string) *Model {
	t.Helper()
	m := newModel(Config{WorkingDir: root}, nil)
	m = updateModel(t, m, tea.WindowSizeMsg{Width: 100, Height: 30})
	t.Cleanup(m.closeFileIndex)
	return m
}

func TestFilePickerOpensInstantlyWithoutWalk(t *testing.T) {
	t.Parallel()
	m := newFilePickerModel(t, filePickerSearchFixture(t))

	m, cmd := updateModelCmds(t, m, tea.KeyPressMsg{Code: '@', Text: "@"})
	if !m.filePicker.IsOpen() {
		t.Fatal("expected the picker to open on @")
	}
	if cmd == nil {
		t.Fatal("expected an index wait or search command from @")
	}
	if len(m.filePicker.candidates) != 0 {
		t.Fatalf("candidates = %v before any search, want none", m.filePicker.candidates)
	}

	m = pumpFilePicker(t, m, cmd)
	m = settleFileIndex(t, m)
	if len(m.filePicker.candidates) == 0 {
		t.Fatal("expected candidates once the index and search settle")
	}
	if !containsString(m.filePicker.candidates, "internal/tui/model.go") {
		t.Fatalf("candidates = %v, want the indexed tree", m.filePicker.candidates)
	}
}

func TestFilePickerDropsStaleSeqAndOldRoot(t *testing.T) {
	t.Parallel()
	m := newFilePickerModel(t, filePickerSearchFixture(t))
	m = openFilePickerForTest(t, m)
	before := append([]string(nil), m.filePicker.candidates...)

	stale := fileSearchResultMsg{
		seq:    m.fileSearchSeq - 1,
		root:   m.filePicker.root,
		result: filesearch.Result{Query: "stale", Total: 1},
		paths:  []string{"stale.go"},
	}
	m = updateModel(t, m, stale)
	if !slicesEqual(before, m.filePicker.candidates) {
		t.Fatalf("candidates = %v after a stale seq, want %v", m.filePicker.candidates, before)
	}

	oldRoot := fileSearchResultMsg{
		seq:    m.fileSearchSeq,
		root:   filepath.Join(m.filePicker.root, "elsewhere"),
		result: filesearch.Result{Query: "", Total: 1},
		paths:  []string{"elsewhere.go"},
	}
	m = updateModel(t, m, oldRoot)
	if !slicesEqual(before, m.filePicker.candidates) {
		t.Fatalf("candidates = %v after an old-root result, want %v", m.filePicker.candidates, before)
	}
}

func TestFilePickerDownPreviewsWithoutResearch(t *testing.T) {
	t.Parallel()
	m := newFilePickerModel(t, filePickerSearchFixture(t))
	m = openFilePickerForTest(t, m)
	if len(m.filePicker.candidates) < 2 {
		t.Fatalf("candidates = %v, want at least two", m.filePicker.candidates)
	}
	before := append([]string(nil), m.filePicker.candidates...)
	want := before[1]

	m = pressFilePickerKey(t, m, filePickerDown)

	if got, wantValue := m.input.Value(), "@"+want; got != wantValue {
		t.Fatalf("composer = %q, want %q", got, wantValue)
	}
	if !m.filePicker.previewing {
		t.Fatal("expected preview mode after moving the highlight")
	}
	if !slicesEqual(before, m.filePicker.candidates) {
		t.Fatalf("candidates = %v after preview, want %v (no re-search)", m.filePicker.candidates, before)
	}
	if m.filePicker.selection != 1 {
		t.Fatalf("selection = %d, want 1", m.filePicker.selection)
	}
}

func TestFilePickerTypingAfterPreviewNarrowsFromPreviewedPath(t *testing.T) {
	t.Parallel()
	m := newFilePickerModel(t, filePickerSearchFixture(t))
	m = openFilePickerForTest(t, m)
	m = typeFilePickerQuery(t, m, "docs")
	if len(m.filePicker.candidates) == 0 {
		t.Fatal("expected docs candidates")
	}
	m = pressFilePickerKey(t, m, filePickerDown)
	previewed := m.filePicker.highlightedPath()
	if previewed == "" {
		t.Fatal("expected a highlighted path")
	}

	m = pressFilePickerKey(t, m, filePickerRune('x'))

	wantQuery := previewed + "x"
	if got := m.filePicker.query; got != wantQuery {
		t.Fatalf("picker query = %q, want %q", got, wantQuery)
	}
	if m.filePicker.previewing {
		t.Fatal("expected preview mode to end after an edit")
	}
	if got, want := m.input.Value(), "@"+wantQuery; got != want {
		t.Fatalf("composer = %q, want %q", got, want)
	}
	if len(m.filePicker.candidates) != 0 {
		t.Fatalf("candidates = %v, want none for a non-matching query", m.filePicker.candidates)
	}
}

func TestFilePickerEscWhilePreviewingRestoresTypedQuery(t *testing.T) {
	t.Parallel()
	m := newFilePickerModel(t, filePickerSearchFixture(t))
	m = openFilePickerForTest(t, m)
	m = typeFilePickerQuery(t, m, "docs")
	m = pressFilePickerKey(t, m, filePickerDown)
	if !m.filePicker.previewing {
		t.Fatal("expected preview mode")
	}

	m = pressFilePickerKey(t, m, filePickerEsc)
	if !m.filePicker.IsOpen() {
		t.Fatal("expected the picker to stay open on esc while previewing")
	}
	if m.filePicker.previewing {
		t.Fatal("expected preview mode to end")
	}
	if got, want := m.input.Value(), "@docs"; got != want {
		t.Fatalf("composer = %q, want %q", got, want)
	}

	m = pressFilePickerKey(t, m, filePickerEsc)
	if m.filePicker.IsOpen() {
		t.Fatal("expected the picker to close on the second esc")
	}
	if got := m.input.Value(); got != "" {
		t.Fatalf("composer = %q, want empty after removing the token", got)
	}
}

func TestFilePickerTabDrillsIntoDirectory(t *testing.T) {
	t.Parallel()
	m := newFilePickerModel(t, filePickerSearchFixture(t))
	m = openFilePickerForTest(t, m)
	m = typeFilePickerQuery(t, m, "docs")
	if got := m.filePicker.highlightedPath(); !strings.HasSuffix(got, "/") {
		t.Fatalf("highlighted = %q, want a directory entry", got)
	}

	m = pressFilePickerKey(t, m, filePickerTab)

	if !m.filePicker.IsOpen() {
		t.Fatal("expected the picker to stay open after drilling into a directory")
	}
	if got, want := m.input.Value(), "@docs/"; got != want {
		t.Fatalf("composer = %q, want %q", got, want)
	}
	if got := m.filePicker.query; got != "docs/" {
		t.Fatalf("picker query = %q, want docs/", got)
	}
	if len(m.filePicker.candidates) == 0 || !strings.HasPrefix(m.filePicker.candidates[0], "docs/") {
		t.Fatalf("candidates = %v, want docs entries", m.filePicker.candidates)
	}
}

func TestFilePickerTabAndEnterAcceptWithTrailingSpace(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name string
		key  tea.KeyPressMsg
	}{
		{name: "tab", key: tea.KeyPressMsg{Code: tea.KeyTab}},
		{name: "enter", key: tea.KeyPressMsg{Code: tea.KeyEnter}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			m := newFilePickerModel(t, filePickerSearchFixture(t))
			m = openFilePickerForTest(t, m)
			m = typeFilePickerQuery(t, m, "model")
			if got := m.filePicker.highlightedPath(); got != "internal/tui/model.go" {
				t.Fatalf("highlighted = %q, want internal/tui/model.go", got)
			}

			m = pressFilePickerKey(t, m, tt.key)

			if m.filePicker.IsOpen() {
				t.Fatal("expected the picker to close on accept")
			}
			if got, want := m.input.Value(), "@internal/tui/model.go "; got != want {
				t.Fatalf("composer = %q, want %q", got, want)
			}
		})
	}
}

func TestFilePickerMRUListsAcceptedPathFirst(t *testing.T) {
	t.Parallel()
	m := newFilePickerModel(t, filePickerSearchFixture(t))
	m.filePickerMRU = []string{"internal/tui/file_picker.go"}
	m = openFilePickerForTest(t, m)

	if len(m.filePicker.candidates) == 0 {
		t.Fatal("expected candidates for the empty query")
	}
	if got := m.filePicker.candidates[0]; got != "internal/tui/file_picker.go" {
		t.Fatalf("first candidate = %q, want the MRU path", got)
	}
}

func TestFilePickerAcceptPushesMRU(t *testing.T) {
	t.Parallel()
	m := newFilePickerModel(t, filePickerSearchFixture(t))
	m = openFilePickerForTest(t, m)
	m = typeFilePickerQuery(t, m, "model")
	m = pressFilePickerKey(t, m, filePickerEnter)

	if len(m.filePickerMRU) != 1 || m.filePickerMRU[0] != "internal/tui/model.go" {
		t.Fatalf("MRU = %v, want the accepted path first", m.filePickerMRU)
	}

	m.pushFilePickerMRU("internal/tui/model.go")
	if len(m.filePickerMRU) != 1 {
		t.Fatalf("MRU = %v, want a deduped entry", m.filePickerMRU)
	}
	for i := range 60 {
		m.pushFilePickerMRU(fmt.Sprintf("path_%d.go", i))
	}
	if len(m.filePickerMRU) != filePickerMRULimit {
		t.Fatalf("MRU length = %d, want the cap %d", len(m.filePickerMRU), filePickerMRULimit)
	}
}

func TestFilePickerPreviewOfPathWithSpaceAccepts(t *testing.T) {
	t.Parallel()
	m := newFilePickerModel(t, filePickerSearchFixture(t))
	m = openFilePickerForTest(t, m)
	// The empty query lists the tree in path order; step to the entry whose
	// name contains a space and accept the previewed path.
	m = pressFilePickerKey(t, m, filePickerDown)
	m = pressFilePickerKey(t, m, filePickerDown)
	if got := m.filePicker.highlightedPath(); got != "docs/my notes.md" {
		t.Fatalf("highlighted = %q, want docs/my notes.md", got)
	}
	if got, want := m.input.Value(), "@docs/my notes.md"; got != want {
		t.Fatalf("composer = %q, want the previewed path", got)
	}

	m = pressFilePickerKey(t, m, filePickerEnter)

	if got, want := m.input.Value(), "@docs/my notes.md "; got != want {
		t.Fatalf("composer = %q, want %q", got, want)
	}
}

func TestFilePickerEnterKeepsTextAfterToken(t *testing.T) {
	t.Parallel()
	m := newFilePickerModel(t, filePickerSearchFixture(t))
	m.input.SetValue("before @model after\nsecond line")
	m.restoreCursorFromRuneOffset(m.input.Value(), len([]rune("before @model")))

	m = pumpFilePicker(t, m, m.openFilePicker(m.sidebar.workingDir))
	m = settleFileIndex(t, m)
	m = pumpFilePicker(t, m, m.syncFilePickerWithComposer())
	m = pressFilePickerKey(t, m, filePickerEnter)

	want := "before @internal/tui/model.go  after\nsecond line"
	if got := m.input.Value(); got != want {
		t.Fatalf("composer = %q, want %q", got, want)
	}
	wantCursor := len([]rune("before @internal/tui/model.go "))
	if got := composerCursorOffset(m.input); got != wantCursor {
		t.Fatalf("cursor offset = %d, want %d", got, wantCursor)
	}
}

func TestFilePickerEnterUsesFreshResultForCurrentQuery(t *testing.T) {
	t.Parallel()
	m := newFilePickerModel(t, filePickerSearchFixture(t))
	m = openFilePickerForTest(t, m)
	m = typeFilePickerQuery(t, m, "file")

	// This keystroke starts a search whose result never arrives, so the shown
	// rows belong to "file" while the query is "file_".
	m, _ = updateModelCmds(t, m, filePickerRune('_'))
	if m.filePicker.resultsQuery == m.filePicker.query {
		t.Fatalf("resultsQuery = %q, want it to lag the query", m.filePicker.resultsQuery)
	}

	m = pressFilePickerKey(t, m, filePickerEnter)

	if got, want := m.input.Value(), "@internal/tui/file_picker.go "; got != want {
		t.Fatalf("composer = %q, want the fresh result %q", got, want)
	}
}

func TestFilePickerCtrlWInTokenResyncsQuery(t *testing.T) {
	t.Parallel()
	m := newFilePickerModel(t, filePickerSearchFixture(t))
	m = openFilePickerForTest(t, m)
	m = typeFilePickerQuery(t, m, "internal/tui/")

	m = pressFilePickerKey(t, m, tea.KeyPressMsg{Code: 'w', Mod: tea.ModCtrl})

	if got, want := m.filePicker.query, "internal/"; got != want {
		t.Fatalf("picker query = %q, want %q", got, want)
	}
	if len(m.filePicker.candidates) == 0 {
		t.Fatal("expected candidates for the resynced query")
	}
}

func TestFilePickerNoResultsLeavesComposerToken(t *testing.T) {
	t.Parallel()
	m := newFilePickerModel(t, filePickerSearchFixture(t))
	m = openFilePickerForTest(t, m)
	m = typeFilePickerQuery(t, m, "zzzznomatch")
	if len(m.filePicker.candidates) != 0 {
		t.Fatalf("candidates = %v, want none", m.filePicker.candidates)
	}

	m = pressFilePickerKey(t, m, filePickerEnter)
	if !m.filePicker.IsOpen() {
		t.Fatal("expected the picker to stay open with no matches")
	}
	if got, want := m.input.Value(), "@zzzznomatch"; got != want {
		t.Fatalf("composer = %q, want %q", got, want)
	}
}

func TestGitChangedPickerPathsConvertsToRootRelative(t *testing.T) {
	t.Parallel()
	repo := t.TempDir()
	m := newModel(Config{}, nil)
	m.git = &gitState{snapshot: gitSnapshot{
		repoRoot: repo,
		modifiedFiles: []gitModifiedFile{
			{Path: "internal/tui/model.go"},
			{Path: "docs/readme.md"},
			{Path: "../outside.go"},
		},
	}}

	if got, want := m.gitChangedPickerPaths(repo), []string{"internal/tui/model.go", "docs/readme.md"}; !slicesEqual(got, want) {
		t.Fatalf("paths = %v, want %v", got, want)
	}
	if got, want := m.gitChangedPickerPaths(filepath.Join(repo, "internal")), []string{"tui/model.go"}; !slicesEqual(got, want) {
		t.Fatalf("subdir paths = %v, want %v", got, want)
	}
}

func TestFileIndexClosedOnBridgeClose(t *testing.T) {
	t.Parallel()
	m := newFilePickerModel(t, filePickerSearchFixture(t))
	m = openFilePickerForTest(t, m)

	m = updateModel(t, m, bridgeClosedMsg{})
	if m.fileIndex != nil {
		t.Fatal("expected the file index to be closed when the bridge closes")
	}
	if m.filePicker.IsOpen() {
		t.Fatal("expected the file picker overlay to close when the bridge closes")
	}
}

func TestFileIndexWaiterArmedOncePerIndex(t *testing.T) {
	t.Parallel()
	root := filePickerSearchFixture(t)
	m := newFilePickerModel(t, root)

	if cmd := m.ensureFileIndex(root); cmd == nil {
		t.Fatal("first ensureFileIndex must arm the update waiter")
	}
	if cmd := m.ensureFileIndex(root); cmd != nil {
		t.Fatal("a second open of the same index must not arm another waiter")
	}
}

func TestFilePickerCursorMoveInPreviewKeepsPreview(t *testing.T) {
	t.Parallel()
	m := newFilePickerModel(t, filePickerSearchFixture(t))
	m = openFilePickerForTest(t, m)
	m = typeFilePickerQuery(t, m, "docs")
	m = pressFilePickerKey(t, m, filePickerDown)
	if !m.filePicker.previewing {
		t.Fatal("expected preview mode")
	}

	m = pressFilePickerKey(t, m, tea.KeyPressMsg{Code: tea.KeyLeft})
	if !m.filePicker.previewing {
		t.Fatal("expected a cursor move to keep the preview")
	}
	if got := m.filePicker.query; got != "docs" {
		t.Fatalf("picker query = %q, want docs", got)
	}

	m = pressFilePickerKey(t, m, filePickerEsc)
	if !m.filePicker.IsOpen() {
		t.Fatal("expected the picker to stay open on esc while previewing")
	}
	if got, want := m.input.Value(), "@docs"; got != want {
		t.Fatalf("composer = %q, want %q", got, want)
	}
}

func TestFilePickerWhitespaceInPreviewFallsBackToTokenSync(t *testing.T) {
	t.Parallel()
	m := newFilePickerModel(t, filePickerSearchFixture(t))
	m = openFilePickerForTest(t, m)
	m = typeFilePickerQuery(t, m, "docs")
	m = pressFilePickerKey(t, m, filePickerDown)
	if !m.filePicker.previewing {
		t.Fatal("expected preview mode")
	}

	m = pressFilePickerKey(t, m, tea.KeyPressMsg{Code: ' ', Text: " "})

	if m.filePicker.IsOpen() {
		t.Fatal("expected the picker to close once whitespace ends the token")
	}
	if got, want := m.input.Value(), "@docs/my notes.md "; got != want {
		t.Fatalf("composer = %q, want %q", got, want)
	}
}

func TestFilePickerEnterWithNoRowsUsesFreshQuery(t *testing.T) {
	t.Parallel()
	m := newFilePickerModel(t, filePickerSearchFixture(t))
	m = openFilePickerForTest(t, m)
	m = typeFilePickerQuery(t, m, "modelx")
	if len(m.filePicker.candidates) != 0 {
		t.Fatalf("candidates = %v, want none", m.filePicker.candidates)
	}

	// Backspace narrows to a matching query, but its search never arrives.
	m, _ = updateModelCmds(t, m, tea.KeyPressMsg{Code: tea.KeyBackspace})
	if len(m.filePicker.candidates) != 0 {
		t.Fatalf("candidates = %v, want the stale empty rows", m.filePicker.candidates)
	}

	m = pressFilePickerKey(t, m, filePickerEnter)
	if got, want := m.input.Value(), "@internal/tui/model.go "; got != want {
		t.Fatalf("composer = %q, want the fresh result %q", got, want)
	}
}

func TestFilePickerReopenSearchesImmediately(t *testing.T) {
	t.Parallel()
	m := newFilePickerModel(t, filePickerSearchFixture(t))
	m = openFilePickerForTest(t, m)
	m = typeFilePickerQuery(t, m, "model")
	m = pressFilePickerKey(t, m, filePickerEnter)
	if m.filePicker.IsOpen() {
		t.Fatal("expected the picker to close on accept")
	}

	// Backspace moves the cursor into the accepted token, which reopens the
	// picker on the index that already finished scanning.
	m, cmd := updateModelCmds(t, m, tea.KeyPressMsg{Code: tea.KeyBackspace})
	if !m.filePicker.IsOpen() {
		t.Fatal("expected the picker to reopen inside the token")
	}
	m = pumpFilePicker(t, m, cmd)
	if len(m.filePicker.candidates) == 0 {
		t.Fatal("expected the reopen to search the finished index without a new notification")
	}
	if got := m.filePicker.highlightedPath(); got == "" {
		t.Fatal("expected a highlighted path after reopening")
	}
}

func TestFilePickerStaleGuardComparesSnapshotGen(t *testing.T) {
	t.Parallel()
	m := newFilePickerModel(t, filePickerSearchFixture(t))
	m = openFilePickerForTest(t, m)
	m = typeFilePickerQuery(t, m, "model")
	if !m.filePickerResultsCurrent() {
		t.Fatal("expected fresh results after the search settled")
	}

	m.fileIndex.Refresh()
	deadline := time.Now().Add(5 * time.Second)
	for m.fileIndex.Snapshot().Scanning {
		if time.Now().After(deadline) {
			t.Fatal("refresh did not finish")
		}
		time.Sleep(time.Millisecond)
	}
	if m.filePickerResultsCurrent() {
		t.Fatal("expected results for the previous generation to be stale")
	}

	m = pressFilePickerKey(t, m, filePickerEnter)
	if got, want := m.input.Value(), "@internal/tui/model.go "; got != want {
		t.Fatalf("composer = %q, want the re-searched result %q", got, want)
	}
}

func TestFilePickerStatusShowsIndexError(t *testing.T) {
	t.Parallel()
	f := newFilePickerOverlay(testStyles("#ff0000")).Open("root")
	f.width = 80
	f.height = 24
	f = f.applyIndex(filesearch.Snapshot{Err: errors.New("permission denied")})

	if plain := stripANSI(f.View()); !strings.Contains(plain, "index error") {
		t.Fatalf("view = %q, want an index error marker", plain)
	}
}

func slicesEqual(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}
