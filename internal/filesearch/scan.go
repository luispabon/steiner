package filesearch

import (
	"context"
	"errors"
	"path"
	"path/filepath"
	"sync"

	"github.com/luispabon/steiner/internal/tool"
)

const (
	// maxIndexEntries caps one snapshot. Matching stays fast past this, but every
	// entry costs memory in the snapshot and in the searcher's query cache, and a
	// picker listing more paths than this is unusable anyway.
	maxIndexEntries = 500_000
	// scanBatchSize is how many paths one emit call carries.
	scanBatchSize = 4096
)

// errScanStopped aborts a fastwalk walk once the collector is capped or the
// scan context is done. It never reaches scan's caller.
var errScanStopped = errors.New("filesearch: scan stopped")

// scanSummary is what a completed scan reports besides its emitted batches.
type scanSummary struct {
	truncated bool
	// deleted lists root-relative tracked files missing from the worktree. The
	// git stream emits them before the deletion list has been read, so the
	// sorted snapshot drops them at completion.
	deleted map[string]struct{}
}

// scan emits root-relative slash paths in batches of about scanBatchSize, with
// directory entries ending in "/". Entries come from git when root is inside a
// repository, and from a filesystem walk otherwise. emit must not retain the
// batch slice after it returns.
func scan(ctx context.Context, root string, maxEntries int, emit func([]string)) (scanSummary, error) {
	if maxEntries <= 0 {
		maxEntries = maxIndexEntries
	}
	if err := ctx.Err(); err != nil {
		return scanSummary{}, err
	}
	resolved := resolveRoot(root)
	excluder := tool.NewWorkspaceExcluderWithIncludes(resolved, tool.FilePickerExcludePaths, nil, tool.FilePickerAlwaysInclude)
	collector := newPathCollector(ctx, resolved, excluder, maxEntries, emit)

	deleted, gitEntries, gitErr := scanGit(ctx, collector)
	if gitErr != nil || gitEntries == 0 {
		// Not a repository, git is missing, or an empty one: the walker is the
		// source of truth, and the collector drops anything git already emitted
		// before a mid-stream failure.
		if err := ctx.Err(); err != nil {
			return scanSummary{}, err
		}
		if err := walkEntries(collector, resolved); err != nil {
			return scanSummary{}, err
		}
		deleted = nil
	}
	collector.flush()
	if err := ctx.Err(); err != nil {
		return scanSummary{}, err
	}
	return scanSummary{truncated: collector.isTruncated(), deleted: deleted}, nil
}

// resolveRoot resolves symlinks in root so a symlinked root is indexed by its
// target. The original root is returned when resolution fails, leaving the scan
// to report the underlying access error.
func resolveRoot(root string) string {
	resolved, err := filepath.EvalSymlinks(root)
	if err != nil {
		return root
	}
	return resolved
}

// pathCollector batches, de-duplicates, filters and caps the paths a scan
// produces. fastwalk calls it from several goroutines, so every entry point
// takes its mutex; emit runs while that mutex is held.
type pathCollector struct {
	ctx      context.Context
	root     string
	excluder tool.WorkspaceExcluder
	max      int
	emit     func([]string)

	mu        sync.Mutex
	batch     []string
	seen      map[string]struct{}
	dirState  map[string]bool // true when the directory is excluded
	count     int
	truncated bool
}

func newPathCollector(ctx context.Context, root string, excluder tool.WorkspaceExcluder, maxEntries int, emit func([]string)) *pathCollector {
	return &pathCollector{
		ctx:      ctx,
		root:     root,
		excluder: excluder,
		max:      maxEntries,
		emit:     emit,
		batch:    make([]string, 0, scanBatchSize),
		seen:     make(map[string]struct{}, 1024),
		dirState: make(map[string]bool, 256),
	}
}

// add records one root-relative slash path. It reports false when the entry is
// excluded, which lets the walker skip an excluded directory.
func (c *pathCollector) add(rel string, isDir bool) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if isDir {
		return c.addDirLocked(rel)
	}
	return c.addFileLocked(rel)
}

func (c *pathCollector) addFileLocked(rel string) bool {
	if parent := path.Dir(rel); parent != "." && !c.addDirLocked(parent) {
		return false
	}
	if c.stoppedLocked() {
		return false
	}
	if _, ok := c.seen[rel]; ok {
		return true
	}
	if c.excluder.ExcludeEntry(c.root, c.absPath(rel), false) {
		return false
	}
	c.appendLocked(rel)
	return true
}

func (c *pathCollector) addDirLocked(rel string) bool {
	if excluded, known := c.dirState[rel]; known {
		return !excluded
	}
	if parent := path.Dir(rel); parent != "." && !c.addDirLocked(parent) {
		c.dirState[rel] = true
		return false
	}
	if c.excluder.ExcludeEntry(c.root, c.absPath(rel), true) {
		c.dirState[rel] = true
		return false
	}
	c.dirState[rel] = false
	if !c.stoppedLocked() {
		c.appendLocked(rel + "/")
	}
	return true
}

func (c *pathCollector) absPath(rel string) string {
	return filepath.Join(c.root, filepath.FromSlash(rel))
}

func (c *pathCollector) stoppedLocked() bool {
	return c.truncated || c.ctx.Err() != nil
}

func (c *pathCollector) stopped() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.stoppedLocked()
}

func (c *pathCollector) appendLocked(rel string) {
	if _, ok := c.seen[rel]; ok {
		return
	}
	if c.count >= c.max {
		c.truncated = true
		return
	}
	c.seen[rel] = struct{}{}
	c.batch = append(c.batch, rel)
	c.count++
	if len(c.batch) >= scanBatchSize {
		c.flushLocked()
	}
}

func (c *pathCollector) flushLocked() {
	if len(c.batch) == 0 {
		return
	}
	c.emit(c.batch)
	c.batch = c.batch[:0]
}

func (c *pathCollector) flush() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.flushLocked()
}

func (c *pathCollector) isTruncated() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.truncated
}
