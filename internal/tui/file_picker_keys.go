package tui

import (
	"slices"
	"strings"
	"unicode"

	"charm.land/bubbles/v2/key"
	tea "charm.land/bubbletea/v2"
)

// handleFilePickerKey routes a key press while the composer-driven file picker
// is open. Editing keys edit the composer and re-sync the picker query;
// navigation moves the highlight and previews the highlighted path in the
// composer's @token.
func (m *Model) handleFilePickerKey(msg tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	switch {
	case msg.Code == tea.KeyEsc:
		if m.filePicker.previewing {
			m.restoreFilePickerTypedQuery()
			return m, nil
		}
		m.replaceFilePickerToken("")
		m.closeFilePicker()
		m.relayoutInput()
		return m, nil
	case msg.Code == tea.KeyEnter:
		m.acceptFilePickerSelection()
		return m, nil
	case msg.Code == tea.KeyTab:
		return m, m.filePickerTab()
	case key.Matches(msg, searchPickerUpKeys):
		m.moveFilePickerSelection(-1)
		return m, nil
	case key.Matches(msg, searchPickerDownKeys):
		m.moveFilePickerSelection(1)
		return m, nil
	case msg.Code == tea.KeyPgUp:
		m.moveFilePickerSelection(-maxDisplay)
		return m, nil
	case msg.Code == tea.KeyPgDown:
		m.moveFilePickerSelection(maxDisplay)
		return m, nil
	}
	return m, m.applyFilePickerEdit(msg)
}

// moveFilePickerSelection moves the highlight by delta and previews the new
// path without re-filtering.
func (m *Model) moveFilePickerSelection(delta int) {
	before := m.filePicker.selection
	moveSearchPickerSelection(&m.filePicker.selection, &m.filePicker.scrollOffset, len(m.filePicker.candidates), delta)
	if m.filePicker.selection == before {
		return
	}
	m.previewFilePickerSelection()
}

// previewFilePickerSelection rewrites the composer's @token to the highlighted
// path. The token range is recorded on the first preview so later edits,
// restores and accepts rewrite exactly that range, which keeps paths with
// spaces intact.
func (m *Model) previewFilePickerSelection() {
	path := m.filePicker.highlightedPath()
	if path == "" {
		return
	}
	if !m.filePicker.previewing {
		_, start, end, ok := m.activeComposerToken('@')
		if !ok {
			return
		}
		m.filePicker.previewing = true
		m.filePicker.typedQuery = m.filePicker.query
		m.filePicker.tokenStart = start
		m.filePicker.tokenLen = end - start
	}
	replacement := "@" + path
	m.replaceFilePickerRange(m.filePicker.tokenStart, m.filePicker.tokenLen, replacement)
	m.filePicker.tokenLen = len([]rune(replacement))
	m.relayoutInput()
}

// restoreFilePickerTypedQuery puts the query the user typed back into the
// previewed token, leaving the picker open.
func (m *Model) restoreFilePickerTypedQuery() {
	replacement := "@" + m.filePicker.typedQuery
	m.replaceFilePickerRange(m.filePicker.tokenStart, m.filePicker.tokenLen, replacement)
	m.filePicker.tokenLen = len([]rune(replacement))
	m.filePicker.previewing = false
	m.relayoutInput()
}

// applyFilePickerEdit routes an edit to the composer and derives the picker
// query from the edited text. While previewing, the edited token becomes the
// new query; otherwise the whitespace-delimited token does.
func (m *Model) applyFilePickerEdit(msg tea.Msg) tea.Cmd {
	keyMsg, isKey := msg.(tea.KeyPressMsg)
	beforeValue := m.input.Value()
	before := len([]rune(beforeValue))
	var cmd tea.Cmd
	if isKey {
		cmd = m.updateComposerInput(keyMsg)
	} else {
		m.input, cmd = m.input.Update(msg)
	}

	var searchCmd tea.Cmd
	switch {
	case !m.filePicker.previewing:
		searchCmd = m.syncFilePickerWithComposer()
	case m.input.Value() == beforeValue:
		// A cursor move keeps the preview until the cursor leaves the token.
		if !m.filePickerCursorInToken() {
			m.closeFilePicker()
		}
	default:
		searchCmd = m.editFilePickerPreview(before, insertsSpace(msg))
	}

	if isKey && len(m.imageMarkers) > 0 {
		m = m.applyMarkerPostEdit(keyMsg)
	}
	m.relayoutInput()
	return tea.Batch(cmd, searchCmd)
}

// filePickerCursorInToken reports whether the composer cursor sits inside the
// previewed token range.
func (m *Model) filePickerCursorInToken() bool {
	cursor := composerCursorOffset(m.input)
	start := m.filePicker.tokenStart
	return cursor >= start && cursor <= start+m.filePicker.tokenLen
}

// insertsSpace reports whether an edit types or pastes whitespace.
func insertsSpace(msg tea.Msg) bool {
	switch msg := msg.(type) {
	case tea.KeyPressMsg:
		return strings.ContainsFunc(msg.Text, unicode.IsSpace)
	case tea.PasteMsg:
		return strings.ContainsFunc(msg.Content, unicode.IsSpace)
	}
	return false
}

// editFilePickerPreview turns an edit made inside the previewed token into the
// new query. An edit that types whitespace ends the token, so it falls back to
// the normal composer token sync; an edit that moves the cursor out of the
// token closes the picker.
func (m *Model) editFilePickerPreview(before int, insertedSpace bool) tea.Cmd {
	f := &m.filePicker
	f.tokenLen += len([]rune(m.input.Value())) - before
	cursor := composerCursorOffset(m.input)
	if cursor < f.tokenStart+1 || cursor > f.tokenStart+f.tokenLen {
		m.closeFilePicker()
		return nil
	}
	value := []rune(m.input.Value())
	query := string(value[f.tokenStart+1 : cursor])
	f.previewing = false
	f.typedQuery = ""
	if insertedSpace {
		return m.syncFilePickerWithComposer()
	}
	f.query = query
	return m.startFileSearch(query)
}

// filePickerTab drills into the highlighted directory, or accepts the
// highlighted file like enter does.
func (m *Model) filePickerTab() tea.Cmd {
	path, ok := m.selectedFilePickerPath()
	if !ok {
		return nil
	}
	if !strings.HasSuffix(path, "/") {
		m.acceptFilePickerPath(path)
		return nil
	}
	m.replaceFilePickerToken("@" + path)
	m.filePicker.query = path
	m.filePicker.typedQuery = ""
	m.filePicker.previewing = false
	m.relayoutInput()
	return m.startFileSearch(path)
}

// acceptFilePickerSelection accepts the highlighted path with a trailing space.
func (m *Model) acceptFilePickerSelection() {
	path, ok := m.selectedFilePickerPath()
	if !ok {
		return
	}
	m.acceptFilePickerPath(path)
}

func (m *Model) acceptFilePickerPath(path string) {
	m.replaceFilePickerToken("@" + path + " ")
	m.pushFilePickerMRU(path)
	m.closeFilePicker()
	m.relayoutInput()
}

// selectedFilePickerPath returns the path to accept. When the shown rows belong
// to an older query, snapshot or root it searches again synchronously and keeps
// the highlighted path if the fresh results still contain it.
func (m *Model) selectedFilePickerPath() (string, bool) {
	f := &m.filePicker
	highlighted := f.highlightedPath()
	if !m.filePickerResultsCurrent() {
		fresh := m.searchFilePickerNow(f.query)
		if !slices.Contains(fresh, highlighted) {
			highlighted = ""
			if len(fresh) > 0 {
				highlighted = fresh[0]
			}
		}
	}
	if highlighted == "" {
		return "", false
	}
	return highlighted, true
}

// filePickerResultsCurrent reports whether the shown rows match the current
// query, picker root and index snapshot generation.
func (m *Model) filePickerResultsCurrent() bool {
	f := m.filePicker
	if f.resultsQuery != f.query {
		return false
	}
	if m.fileIndex == nil || f.resultsRoot != m.fileIndex.Root() {
		return false
	}
	return f.resultsGen == int64(m.fileIndex.Snapshot().Gen)
}

// replaceFilePickerToken replaces the picker's token with replacement. While
// previewing it rewrites the recorded range; otherwise it rewrites the
// whitespace-delimited token at the cursor. The cursor lands right after the
// inserted text, so text after the token keeps its place.
func (m *Model) replaceFilePickerToken(replacement string) {
	if m.filePicker.previewing {
		m.replaceFilePickerRange(m.filePicker.tokenStart, m.filePicker.tokenLen, replacement)
		m.filePicker.previewing = false
		return
	}
	_, start, end, ok := m.activeComposerToken('@')
	if !ok {
		return
	}
	m.replaceFilePickerRange(start, end-start, replacement)
}

// replaceFilePickerRange replaces length runes at start with replacement and
// moves the cursor to its end.
func (m *Model) replaceFilePickerRange(start, length int, replacement string) {
	value := []rune(m.input.Value())
	if start < 0 || start > len(value) {
		return
	}
	end := min(start+length, len(value))
	next := string(value[:start]) + replacement + string(value[end:])
	m.restoreCursorFromRuneOffset(next, start+len([]rune(replacement)))
}

// syncFilePickerWithComposer starts a search when the composer's @token query
// differs from the one the picker shows, and closes the picker when the token
// is gone.
func (m *Model) syncFilePickerWithComposer() tea.Cmd {
	if !m.filePicker.IsOpen() {
		return nil
	}
	token, _, _, ok := m.activeComposerToken('@')
	if !ok {
		m.closeFilePicker()
		return nil
	}
	if m.filePicker.previewing {
		return nil
	}
	query := strings.TrimPrefix(token, "@")
	if query == m.filePicker.query {
		return nil
	}
	m.filePicker.query = query
	return m.startFileSearch(query)
}

// closeFilePicker cancels the in-flight search and closes the overlay.
func (m *Model) closeFilePicker() {
	m.cancelFileSearch()
	m.filePicker = m.filePicker.Close()
}

// openFilePicker opens the picker for root on the current index snapshot, with
// no synchronous walk.
func (m *Model) openFilePicker(root string) tea.Cmd {
	waitCmd := m.ensureFileIndex(root)
	m.filePicker = m.filePicker.Open(m.fileIndex.Root())
	m.filePicker = m.filePicker.applyIndex(m.fileIndex.Snapshot())
	m.filePicker.width = m.width
	m.filePicker.height = m.height
	return tea.Batch(waitCmd, m.startFileSearch(m.filePicker.query))
}

// reopenFilePicker reopens the picker when the composer's cursor sits in an
// @token and an index exists from an earlier open.
func (m *Model) reopenFilePicker() tea.Cmd {
	if m.filePicker.IsOpen() || m.fileIndex == nil {
		return nil
	}
	if _, _, _, ok := m.activeComposerToken('@'); !ok {
		return nil
	}
	return tea.Batch(m.openFilePicker(m.fileIndex.Root()), m.syncFilePickerWithComposer())
}
