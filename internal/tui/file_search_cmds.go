package tui

import (
	"context"
	"log/slog"
	"path/filepath"
	"strings"
	"sync"
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/luispabon/steiner/internal/filesearch"
)

const (
	// fileSearchLimit caps how many matches one search returns; the picker shows
	// a page at a time and the query narrows fast, so a larger set is dead weight.
	fileSearchLimit = 500
	// filePickerMRULimit caps the accepted-path recency list that boosts results.
	filePickerMRULimit = 50
)

// fileSearchResultMsg delivers one search result. Query and Gen are carried on
// Result, so the picker can tell which query the matches belong to.
type fileSearchResultMsg struct {
	seq    uint64
	root   string
	result filesearch.Result
	paths  []string
}

// fileIndexUpdatedMsg reports that idx published a new snapshot. ok is false
// once the index closed its update channel.
type fileIndexUpdatedMsg struct {
	idx *filesearch.Index
	ok  bool
}

// fileSearcher serialises searches on one filesearch.Searcher. The searcher
// caches per query and a cancelled search may still be running when the next
// one starts, so calls must not overlap.
type fileSearcher struct {
	mu sync.Mutex
	s  *filesearch.Searcher
}

func newFileSearcher() *fileSearcher {
	return &fileSearcher{s: filesearch.NewSearcher()}
}

func (f *fileSearcher) search(ctx context.Context, req filesearch.Request) (filesearch.Result, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.s.Search(ctx, req)
}

// waitForFileIndexUpdate waits for the index's next snapshot notification and
// re-arms from the handler, like waitForModelEntries.
func waitForFileIndexUpdate(idx *filesearch.Index) tea.Cmd {
	return func() tea.Msg {
		_, ok := <-idx.Updates()
		return fileIndexUpdatedMsg{idx: idx, ok: ok}
	}
}

// ensureFileIndex starts (or reuses) the index for root. A new index is
// followed by one update waiter, which handleFileIndexUpdatedMsg re-arms; an
// existing index is only refreshed, so repeated opens never arm a second one.
func (m *Model) ensureFileIndex(root string) tea.Cmd {
	resolved := resolveWalkRoot(root)
	if m.fileIndex != nil && m.fileIndex.Root() != resolved {
		m.closeFileIndex()
	}
	if m.fileIndex != nil {
		m.fileIndex.Refresh()
		return nil
	}
	m.fileIndex = filesearch.NewIndex(resolved)
	m.fileSearcher = newFileSearcher()
	m.fileIndex.Refresh()
	return waitForFileIndexUpdate(m.fileIndex)
}

// closeFileIndex cancels the running search, closes the picker and stops the
// index.
func (m *Model) closeFileIndex() {
	m.cancelFileSearch()
	m.filePicker = m.filePicker.Close()
	if idx := m.fileIndex; idx != nil {
		m.fileIndex = nil
		// Close waits for a running scan, so it must not hold the update loop;
		// Close stays safe to call twice and from any goroutine.
		// Best-effort: the process may have closed the slog file before this
		// detached goroutine finishes.
		go func() {
			start := time.Now()
			idx.Close()
			slog.Info("file index closed", "elapsed", time.Since(start))
		}()
	}
	m.fileSearcher = nil
}

// cancelFileSearch cancels the in-flight search and invalidates its sequence
// number, so a result already on its way is dropped.
func (m *Model) cancelFileSearch() {
	if m.fileSearchCancel != nil {
		m.fileSearchCancel()
		m.fileSearchCancel = nil
	}
	m.fileSearchSeq++
}

// startFileSearch cancels the previous search and returns the command that runs
// query off the update goroutine. An empty command means there is nothing to
// search yet.
func (m *Model) startFileSearch(query string) tea.Cmd {
	if m.fileIndex == nil || m.fileSearcher == nil || !m.filePicker.IsOpen() {
		return nil
	}
	m.cancelFileSearch()
	seq := m.fileSearchSeq
	ctx, cancel := context.WithCancel(context.Background())
	m.fileSearchCancel = cancel
	snap := m.fileIndex.Snapshot()
	req := filesearch.Request{
		Items: snap.Items,
		Gen:   snap.Gen,
		Query: query,
		Limit: fileSearchLimit,
		Boost: m.fileSearchBoost(m.filePicker.root),
	}
	root := m.fileIndex.Root()
	searcher := m.fileSearcher
	return func() tea.Msg {
		result, err := searcher.search(ctx, req)
		if err != nil {
			return nil
		}
		return fileSearchResultMsg{seq: seq, root: root, result: result, paths: matchPaths(req.Items, result.Matches)}
	}
}

// searchFilePickerNow runs query synchronously and shows its results. It backs
// the accept path when the visible rows belong to an older query; the searcher
// query cache makes it a cheap rescan.
func (m *Model) searchFilePickerNow(query string) []string {
	if m.fileIndex == nil || m.fileSearcher == nil {
		return nil
	}
	m.cancelFileSearch()
	snap := m.fileIndex.Snapshot()
	req := filesearch.Request{
		Items: snap.Items,
		Gen:   snap.Gen,
		Query: query,
		Limit: fileSearchLimit,
		Boost: m.fileSearchBoost(m.filePicker.root),
	}
	result, err := m.fileSearcher.search(context.Background(), req)
	if err != nil {
		return nil
	}
	paths := matchPaths(req.Items, result.Matches)
	m.filePicker = m.filePicker.applySearchResult(result, m.fileIndex.Root(), paths)
	return paths
}

// matchPaths resolves match indexes to the snapshot paths they name.
func matchPaths(items []filesearch.Item, matches []filesearch.Match) []string {
	paths := make([]string, 0, len(matches))
	for _, match := range matches {
		if idx := int(match.Index); idx >= 0 && idx < len(items) {
			paths = append(paths, items[idx].Path)
		}
	}
	return paths
}

// fileSearchBoost ranks the paths the picker shows first: accepted paths, most
// recent first, then the worktree's git-changed files.
func (m *Model) fileSearchBoost(root string) map[string]int {
	boost := make(map[string]int, len(m.filePickerMRU))
	add := func(path string) {
		if path == "" {
			return
		}
		if _, ok := boost[path]; ok {
			return
		}
		boost[path] = len(boost)
	}
	for _, path := range m.filePickerMRU {
		add(path)
	}
	for _, path := range m.gitChangedPickerPaths(root) {
		add(path)
	}
	return boost
}

// gitChangedPickerPaths returns the worktree's changed paths relative to root,
// dropping files outside it. The TUI's git status holds repo-relative paths.
func (m *Model) gitChangedPickerPaths(root string) []string {
	snap := m.git.Snapshot()
	if snap.repoRoot == "" || len(snap.modifiedFiles) == 0 {
		return nil
	}
	paths := make([]string, 0, len(snap.modifiedFiles))
	for _, file := range snap.modifiedFiles {
		rel, err := filepath.Rel(root, filepath.Join(snap.repoRoot, filepath.FromSlash(file.Path)))
		if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			continue
		}
		paths = append(paths, filepath.ToSlash(rel))
	}
	return paths
}

// pushFilePickerMRU records path as the most recently accepted one.
func (m *Model) pushFilePickerMRU(path string) {
	if path == "" {
		return
	}
	next := make([]string, 0, min(len(m.filePickerMRU)+1, filePickerMRULimit))
	next = append(next, path)
	for _, prev := range m.filePickerMRU {
		if prev == path || len(next) == filePickerMRULimit {
			continue
		}
		next = append(next, prev)
	}
	m.filePickerMRU = next
}

// handleFileIndexUpdatedMsg applies a new snapshot and re-runs the open picker's
// query against it, re-arming the update wait while the channel is live.
func (m *Model) handleFileIndexUpdatedMsg(msg fileIndexUpdatedMsg) (tea.Model, tea.Cmd) {
	if msg.idx == nil || msg.idx != m.fileIndex {
		return m, nil
	}
	m.filePicker = m.filePicker.applyIndex(msg.idx.Snapshot())
	if !msg.ok {
		return m, nil
	}
	cmd := waitForFileIndexUpdate(msg.idx)
	if !m.filePicker.IsOpen() {
		return m, cmd
	}
	return m, tea.Batch(cmd, m.startFileSearch(m.filePicker.query))
}

// handleFileSearchResultMsg shows a search result unless a newer search or a
// different picker root has superseded it.
func (m *Model) handleFileSearchResultMsg(msg fileSearchResultMsg) (tea.Model, tea.Cmd) {
	if msg.seq != m.fileSearchSeq || !m.filePicker.IsOpen() || msg.root != m.filePicker.root {
		return m, nil
	}
	m.filePicker = m.filePicker.applySearchResult(msg.result, msg.root, msg.paths)
	return m, nil
}
