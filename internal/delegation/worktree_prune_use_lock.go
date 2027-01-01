package delegation

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/luispabon/steiner/internal/filelock"
)

// ErrWorktreeInUse reports that a prune skipped a worktree a live steiner
// process holds a shared worktree-use lock on.
var ErrWorktreeInUse = errors.New("worktree is in use by a running steiner session")

// ErrWorktreeLockCheck reports that a prune could not determine whether a
// worktree is in use and skipped it. The lock failure is wrapped alongside it.
var ErrWorktreeLockCheck = errors.New("could not check whether it is in use")

// PruneResult reports one worktree prune's outcome.
type PruneResult struct {
	// Removed is true once git deregistered the worktree, including when it
	// was already gone.
	Removed bool
	// Unprotected is true when the platform or filesystem has no advisory
	// locking, so in-use protection could not apply.
	Unprotected bool
}

// PruneAllResult reports a prune-all sweep: how many worktrees were removed and
// which IDs were skipped.
type PruneAllResult struct {
	Removed int
	// InUse lists worktree IDs skipped because a live steiner process holds
	// their shared worktree-use lock.
	InUse []string
	// Unverified lists worktree IDs skipped because the use lock could not be
	// checked.
	Unverified []string
	// Unprotected is true when locking is unavailable, so in-use protection
	// could not apply to any worktree.
	Unprotected bool
}

// record adds one prune outcome to the sweep result. In-use and unverifiable
// skips are listed by ID instead of failing the sweep.
func (r *PruneAllResult) record(relID string, pruned PruneResult, err error) {
	if pruned.Removed {
		r.Removed++
	}
	if pruned.Unprotected {
		r.Unprotected = true
	}
	switch {
	case errors.Is(err, ErrWorktreeInUse):
		r.InUse = append(r.InUse, relID)
	case errors.Is(err, ErrWorktreeLockCheck):
		r.Unverified = append(r.Unverified, relID)
	}
}

// pruneCodeWorktreeWithUseLock performs a CLI prune: it takes the exclusive
// worktree-use lock before removing an existing worktree. It requires the
// caller to hold worktreeMu and never creates a lock file for a worktree git
// does not list or whose checkout directory is already gone.
func pruneCodeWorktreeWithUseLock(ctx context.Context, projectRoot, relID string, options HostGitOptions) (PruneResult, error) {
	root, err := worktreeRoot(projectRoot)
	if err != nil {
		return PruneResult{}, err
	}
	target, err := resolvePruneTarget(ctx, root, relID, options)
	if err != nil || target == nil {
		return PruneResult{}, err
	}
	if _, err := os.Stat(target.path); errors.Is(err, fs.ErrNotExist) {
		// A git-listed worktree whose checkout is already gone has no live user
		// to protect, so prune it without creating a lock file. This also covers
		// a listed worktree whose parent directories were removed.
		removed, removeErr := removePruneTarget(ctx, root, target, options)
		if removed && removeErr == nil {
			finishPrunedWorktree(root, target.path)
		}
		return PruneResult{Removed: removed}, removeErr
	}
	lock, err := filelock.TryAcquire(worktreeUseLockPath(target.path))
	if err != nil {
		if errors.Is(err, filelock.ErrLocked) {
			return PruneResult{}, ErrWorktreeInUse
		}
		return PruneResult{}, fmt.Errorf("%w: %w", ErrWorktreeLockCheck, err)
	}
	unprotected := lock.Unsupported()
	if unprotected {
		_ = lock.Release() // an unsupported lock holds no handle
		lock = nil
	}
	removed, removeErr := removePruneTarget(ctx, root, target, options)
	if lock != nil {
		_ = lock.Release() // release the exclusive lock before unlinking its file
	}
	if removed && removeErr == nil {
		finishPrunedWorktree(root, target.path)
	}
	return PruneResult{Removed: removed, Unprotected: unprotected}, removeErr
}

// PruneAllCodeWorktrees prunes all delegation-owned worktrees under projectRoot/.steiner/worktrees,
// collecting errors with errors.Join rather than stopping at the first failure.
// Worktrees a live steiner process holds are skipped and listed in InUse, and
// ones whose use lock could not be checked are skipped and listed in Unverified.
// Only worktrees known to git with branches starting with "delegate/" are
// considered.
func PruneAllCodeWorktrees(ctx context.Context, projectRoot string) (PruneAllResult, error) {
	worktreeMu.Lock()
	defer worktreeMu.Unlock()
	// The mutex wait is not ctx-bounded; the caller's goroutine is not awaited,
	// so a cancelled prune leaves the lock to the next holder.
	if err := ctx.Err(); err != nil {
		return PruneAllResult{}, err
	}

	root, err := worktreeRoot(projectRoot)
	if err != nil {
		return PruneAllResult{}, err
	}

	worktrees, err := ListCodeWorktrees(ctx, root)
	if err != nil {
		return PruneAllResult{}, err
	}

	delegationBase := canonicalDelegationWorktreeBase(root)
	var result PruneAllResult
	var errs []error
	for _, wt := range worktrees {
		// Extract the relative ID (path suffix under .steiner/worktrees/).
		relID, err := filepath.Rel(delegationBase, wt.Path)
		if err != nil {
			errs = append(errs, fmt.Errorf("extract relative worktree ID: %w", err))
			continue
		}
		if relID == "." {
			continue
		}
		pruned, err := pruneCodeWorktreeWithUseLock(ctx, root, relID, HostGitOptions{})
		result.record(relID, pruned, err)
		if err != nil && !errors.Is(err, ErrWorktreeInUse) && !errors.Is(err, ErrWorktreeLockCheck) {
			errs = append(errs, err)
		}
	}

	if len(errs) > 0 {
		return result, errors.Join(errs...)
	}
	return result, nil
}
