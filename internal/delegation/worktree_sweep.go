package delegation

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/luispabon/steiner/internal/filelock"
)

// worktreeSweepMaxAge is how old an unregistered leftover directory or
// orphaned worktree use-lock file must be before the sweep removes it, so a
// sweep never races a worktree that is being provisioned or pruned right now.
const worktreeSweepMaxAge = 7 * 24 * time.Hour

// SweepResult reports one stale-worktree sweep's outcome. RemovedDirs and
// RemovedLocks count what the sweep deleted. Skipped counts unregistered
// directories left in place because they are non-empty, newer than
// worktreeSweepMaxAge, or could not be removed.
type SweepResult struct {
	RemovedDirs  int
	RemovedLocks int
	Skipped      int
}

// SweepStaleWorktreeDirs removes old empty directories and orphaned worktree
// use-lock files left under projectRoot/.steiner/worktrees. Registered
// worktrees are protected: a path that is a registered worktree, contains one,
// or sits inside one is never removed or descended into. The worktree base
// itself is never removed. Only directories and lock files older than
// worktreeSweepMaxAge are removed, and the sweep holds worktreeMu so it cannot
// race an in-process provisioning or prune. It returns ctx.Err() when ctx is
// cancelled, leaving later paths untouched.
func SweepStaleWorktreeDirs(ctx context.Context, projectRoot string, now time.Time) (SweepResult, error) {
	worktreeMu.Lock()
	defer worktreeMu.Unlock()
	// The mutex wait is not ctx-bounded; the caller's goroutine is not awaited,
	// so a cancelled sweep leaves the lock to the next holder.
	if err := ctx.Err(); err != nil {
		return SweepResult{}, err
	}

	root, err := worktreeRoot(projectRoot)
	if err != nil {
		return SweepResult{}, err
	}
	entries, err := listWorktreeEntriesHost(ctx, root, HostGitOptions{})
	if err != nil {
		return SweepResult{}, err
	}
	base := canonicalDelegationWorktreeBase(root)
	registered := registeredWorktreePaths(entries, base)

	sweeper := &worktreeSweeper{
		ctx:        ctx,
		cutoff:     now.Add(-worktreeSweepMaxAge),
		registered: registered,
	}
	if err := sweeper.sweepChildren(base); err != nil {
		return sweeper.result, err
	}
	return sweeper.result, nil
}

// registeredWorktreePaths returns the listed worktree paths the sweep must
// protect. Only worktrees at or under base matter: the project's main worktree
// is a listed worktree at the project root, and treating it as protecting
// everything inside it would shield the whole sweep from its own base.
func registeredWorktreePaths(entries []CodeWorktree, base string) []string {
	basePrefix := base + string(filepath.Separator)
	registered := make([]string, 0, len(entries))
	for _, entry := range entries {
		if entry.Path == "" {
			continue
		}
		path := filepath.Clean(entry.Path)
		if hasPathPrefix(path, basePrefix) || samePath(path, base) {
			registered = append(registered, path)
		}
	}
	return registered
}

// worktreeSweeper walks one worktree base and records what it removed. It
// holds no lock of its own: SweepStaleWorktreeDirs holds worktreeMu for the
// whole walk.
type worktreeSweeper struct {
	ctx        context.Context
	cutoff     time.Time
	registered []string
	result     SweepResult
}

// sweepChildren processes the direct children of dir: directories recurse, and
// lock files are swept as orphans. A missing dir is a no-op so a project
// without delegation worktrees sweeps cleanly.
func (s *worktreeSweeper) sweepChildren(dir string) error {
	entries, err := os.ReadDir(dir)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		return fmt.Errorf("read worktree directory %s: %w", dir, err)
	}
	for _, entry := range entries {
		if err := s.ctx.Err(); err != nil {
			return err
		}
		child := filepath.Join(dir, entry.Name())
		if entry.IsDir() {
			if _, err := s.sweepDir(child); err != nil {
				return err
			}
			continue
		}
		if _, err := s.sweepLockFile(child); err != nil {
			return err
		}
	}
	return nil
}

// sweepDir processes dir post-order and removes it when it is unregistered,
// older than the cutoff, and empty once its children were swept. It reports
// whether dir was removed. A directory's age is judged from the mtime it had
// before this sweep touched it, so removing an old child does not make its old
// parent look fresh.
func (s *worktreeSweeper) sweepDir(dir string) (bool, error) {
	if err := s.ctx.Err(); err != nil {
		return false, err
	}
	if s.isRegistered(dir) || s.insideRegistered(dir) {
		return false, nil
	}
	before, err := os.Lstat(dir)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return false, nil
		}
		return false, fmt.Errorf("stat worktree directory %s: %w", dir, err)
	}
	old := before.ModTime().Before(s.cutoff)
	changed, err := s.sweepDirChildren(dir)
	if err != nil {
		return false, err
	}
	if s.containsRegistered(dir) {
		return false, nil
	}
	if !old {
		s.result.Skipped++
		return false, nil
	}
	return s.removeSweptDir(dir, before, changed)
}

// sweepDirChildren sweeps dir's subdirectories and lock files, reporting
// whether anything inside dir was removed.
func (s *worktreeSweeper) sweepDirChildren(dir string) (bool, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return false, nil
		}
		return false, fmt.Errorf("read worktree directory %s: %w", dir, err)
	}
	changed := false
	for _, entry := range entries {
		child := filepath.Join(dir, entry.Name())
		if entry.IsDir() {
			removed, err := s.sweepDir(child)
			if err != nil {
				return false, err
			}
			changed = changed || removed
			continue
		}
		removed, err := s.sweepLockFile(child)
		if err != nil {
			return false, err
		}
		changed = changed || removed
	}
	return changed, nil
}

// removeSweptDir removes an old, unregistered dir with os.Remove only, so a
// non-empty directory is never deleted. It re-checks the directory immediately
// before removal: a concurrent writer that changed the mtime without any
// removal of ours means the directory is in use and left for a later sweep.
func (s *worktreeSweeper) removeSweptDir(dir string, before os.FileInfo, changed bool) (bool, error) {
	fresh, err := os.Lstat(dir)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return false, nil
		}
		return false, fmt.Errorf("stat worktree directory %s: %w", dir, err)
	}
	if !changed && !fresh.ModTime().Equal(before.ModTime()) {
		s.result.Skipped++
		return false, nil
	}
	if err := os.Remove(dir); err != nil {
		// A kept entry (or a removal failure) leaves the directory for a later
		// sweep instead of failing the whole walk.
		s.result.Skipped++
		return false, nil
	}
	s.result.RemovedDirs++
	return true, nil
}

// sweepLockFile removes path when it is an old worktree use-lock file whose
// worktree directory is gone and no process holds it. It reports whether the
// file was removed.
func (s *worktreeSweeper) sweepLockFile(path string) (bool, error) {
	if !strings.HasSuffix(path, ".lock") || s.insideRegistered(path) {
		return false, nil
	}
	info, err := os.Lstat(path)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return false, nil
		}
		return false, fmt.Errorf("stat worktree lock %s: %w", path, err)
	}
	if !info.Mode().IsRegular() || !info.ModTime().Before(s.cutoff) {
		return false, nil
	}
	// A lock whose worktree still exists belongs to a live or kept checkout.
	if _, err := os.Lstat(strings.TrimSuffix(path, ".lock")); !errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	lock, err := filelock.TryAcquire(path)
	if err != nil {
		if errors.Is(err, filelock.ErrLocked) {
			return false, nil
		}
		return false, fmt.Errorf("lock worktree use-lock %s: %w", path, err)
	}
	if lock.Unsupported() {
		_ = lock.Release()
		return false, nil
	}
	if err := lock.Release(); err != nil {
		return false, fmt.Errorf("release worktree use-lock %s: %w", path, err)
	}
	// Deliberate exception to filelock's never-delete rule, matching
	// removeWorktreeUseLockFile: the worktree has been gone for the whole max
	// age and no holder exists, so nothing can still be using this path.
	if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return false, fmt.Errorf("remove orphaned worktree lock %s: %w", path, err)
	}
	s.result.RemovedLocks++
	return true, nil
}

// isRegistered reports whether path is a listed worktree.
func (s *worktreeSweeper) isRegistered(path string) bool {
	for _, registered := range s.registered {
		if samePath(path, registered) {
			return true
		}
	}
	return false
}

// insideRegistered reports whether path sits inside a listed worktree.
func (s *worktreeSweeper) insideRegistered(path string) bool {
	for _, registered := range s.registered {
		if hasPathPrefix(path, registered+string(filepath.Separator)) {
			return true
		}
	}
	return false
}

// containsRegistered reports whether a listed worktree sits inside dir.
func (s *worktreeSweeper) containsRegistered(dir string) bool {
	prefix := dir + string(filepath.Separator)
	for _, registered := range s.registered {
		if hasPathPrefix(registered, prefix) {
			return true
		}
	}
	return false
}
