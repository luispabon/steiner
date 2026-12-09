package delegation

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
)

// PruneCodeWorktree removes the worktree identified by relID (relative path
// under .steiner/worktrees/) if and only if it is owned by delegation
// (branch starts with "delegate/"). Returns (removed, error) where removed is true
// once git deregistered the worktree (including when it was already gone), and false
// if nothing was found. After a successful git removal, the stale path, admin dir,
// and branch cleanup runs best-effort: any failures there are aggregated and returned
// alongside removed=true.
// It tolerates "not a working tree" errors (already-removed paths) and missing branches
// as idempotent no-ops, but refuses to remove worktrees not owned by delegation.
func PruneCodeWorktree(ctx context.Context, projectRoot, relID string) (bool, error) {
	return PruneCodeWorktreeWithHostGit(ctx, projectRoot, relID, HostGitOptions{})
}

// PruneCodeWorktreeWithHostGit removes an owned worktree using the supplied host Git options.
func PruneCodeWorktreeWithHostGit(ctx context.Context, projectRoot, relID string, options HostGitOptions) (bool, error) {
	worktreeMu.Lock()
	defer worktreeMu.Unlock()
	return pruneCodeWorktreeLockedHost(ctx, projectRoot, relID, options)
}

// pruneCodeWorktreeLocked implements PruneCodeWorktree's removal logic and
// requires the caller to hold worktreeMu. The public wrapper takes the mutex;
// the prune-all helpers hold it across their whole sweep and call this directly
// so they never re-enter a non-reentrant mutex through the public helper.
func pruneCodeWorktreeLocked(ctx context.Context, projectRoot, relID string) (bool, error) {
	return pruneCodeWorktreeLockedHost(ctx, projectRoot, relID, HostGitOptions{})
}

func pruneCodeWorktreeLockedHost(ctx context.Context, projectRoot, relID string, options HostGitOptions) (bool, error) {
	root, err := worktreeRoot(projectRoot)
	if err != nil {
		return false, err
	}
	delegationBase := filepath.Clean(filepath.Join(root, ".steiner", "worktrees"))
	worktreePath := filepath.Clean(filepath.Join(delegationBase, relID))

	// The delegation base is never a worktree of its own. Removing it would take
	// every sibling checkout, and their uncommitted work, with it.
	if samePath(worktreePath, delegationBase) {
		return false, fmt.Errorf("prune worktree: %w: %q is the delegation base", ErrWorktreePathEscape, relID)
	}

	// Verify the resolved path is strictly inside the delegation base directory.
	// Reject path traversal attempts (e.g., relID containing ".." segments).
	if !hasPathPrefix(worktreePath, delegationBase+string(filepath.Separator)) {
		return false, fmt.Errorf("prune worktree: %w", ErrWorktreePathEscape)
	}

	// Check if the worktree is known to git and what branch it has.
	entries, err := listWorktreeEntriesHost(ctx, root, options)
	if err != nil {
		return false, err
	}

	// Look for a matching worktree in the list. Entry paths are normalized at
	// parse time; samePath folds case on Windows so a differently-cased
	// projectRoot resolves to the worktree git recorded.
	foundEntry := findWorktreeEntry(entries, worktreePath)

	// Only proceed with removal if the worktree is known to git AND delegation-owned.
	if foundEntry == nil {
		// Worktree not found in git list: either already-removed or unrecognized path.
		// Treat as idempotent no-op (nothing to remove).
		return false, nil
	}

	// Verify it's delegation-owned (branch starts with "delegate/").
	if !strings.HasPrefix(foundEntry.Branch, "delegate/") {
		return false, fmt.Errorf("prune worktree: %w: branch %q does not start with \"delegate/\"",
			ErrWorktreeNotDelegation, foundEntry.Branch)
	}

	// Newline porcelain has no field delimiters, so a fallback-listed entry may
	// be a phantom built from a path containing a newline. Confirm path and
	// branch with Git itself before touching the worktree or its branch.
	if foundEntry.newlineFallback {
		if err := verifyFallbackWorktreeEntry(ctx, foundEntry.CodeWorktree, options); err != nil {
			return false, err
		}
	}

	// Attempt to remove via git worktree remove. A fallback entry passes
	// verification only as a directory identity, not as a registered worktree,
	// so any removal error there fails closed before cleanup.
	err = runHostGit(ctx, root, options, "worktree", "remove", "--force", worktreePath)
	if err := removalError(foundEntry.newlineFallback, err); err != nil {
		return false, err
	}

	// Git removal succeeded, so the worktree is considered removed. The
	// remaining stale path/admin/branch cleanup is best-effort: attempt each
	// step even if an earlier one fails, aggregate the errors, and still report
	// removed=true.
	var cleanupErrs []error

	// Remove stale checkout path.
	if err := removeAll(worktreePath); err != nil {
		cleanupErrs = append(cleanupErrs, fmt.Errorf("remove worktree path: %w", err))
	}

	// Delete the branch ref if it exists and is non-empty.
	if foundEntry.Branch != "" {
		if err := runHostGit(ctx, root, options, "branch", "-D", foundEntry.Branch); err != nil && !isGitBranchNotFound(err) {
			cleanupErrs = append(cleanupErrs, err)
		}
	}

	return true, errors.Join(cleanupErrs...)
}

// removalError reports the error that must stop the prune before checkout and
// branch cleanup. Only a NUL-derived entry treats Git's missing-path error as
// an idempotent no-op; a legacy fallback entry proves nothing was removed, so
// every error fails closed.
func removalError(newlineFallback bool, err error) error {
	if err == nil {
		return nil
	}
	if !newlineFallback && isGitWorktreeRemovalMissingPath(err) {
		return nil
	}
	return err
}

// findWorktreeEntry returns the listed entry for worktreePath, or nil. An exact
// spelling wins over the case-folded comparison so a query for one of two
// entries that differ only by case selects the one it names.
func findWorktreeEntry(entries []worktreeEntry, worktreePath string) *worktreeEntry {
	for i := range entries {
		if entries[i].Path == worktreePath {
			return &entries[i]
		}
	}
	for i := range entries {
		if samePath(entries[i].Path, worktreePath) {
			return &entries[i]
		}
	}
	return nil
}

// verifyFallbackWorktreeEntry independently confirms a newline-porcelain
// entry before any removal. Git does not delimit paths in that format, so a
// path containing a newline can be misread as attributes; only Git asked from
// the listed directory can confirm the path and its checked-out branch. A
// missing directory cannot be verified and fails closed.
func verifyFallbackWorktreeEntry(ctx context.Context, entry CodeWorktree, options HostGitOptions) error {
	topLevel, err := gitOutputHost(ctx, entry.Path, options, "rev-parse", "--show-toplevel")
	if err != nil {
		return fmt.Errorf("prune worktree: verify legacy porcelain path %q: %w", entry.Path, err)
	}
	resolved := filepath.Clean(filepath.FromSlash(strings.TrimRight(topLevel, "\r\n")))
	if !samePath(resolved, entry.Path) {
		return fmt.Errorf("prune worktree: verify legacy porcelain path %q: Git reports top level %q", entry.Path, resolved)
	}
	branch, err := gitOutputHost(ctx, entry.Path, options, "symbolic-ref", "--short", "HEAD")
	if err != nil {
		return fmt.Errorf("prune worktree: verify legacy porcelain branch for %q: %w", entry.Path, err)
	}
	if got := strings.TrimRight(branch, "\r\n"); got != entry.Branch {
		return fmt.Errorf("prune worktree: verify legacy porcelain branch for %q: Git reports %q, listing claimed %q", entry.Path, got, entry.Branch)
	}
	return nil
}

// isProtectedWorktree reports whether path names one of the protected
// worktrees. Both sides are canonicalized like every other worktree root so a
// short or aliased spelling of the same directory still matches; Windows also
// folds case because the same directory can be spelled with different casing
// across calls, while other hosts compare exactly. A path that cannot be
// resolved may still name a protected worktree, so it counts as protected:
// skipping a prune is recoverable, removing kept work is not.
func isProtectedWorktree(path string, protected []string) bool {
	if len(protected) == 0 {
		return false
	}
	resolvedPath, err := worktreeRoot(path)
	if err != nil {
		return true
	}
	for _, candidate := range protected {
		resolvedCandidate, err := worktreeRoot(candidate)
		if err != nil {
			return true
		}
		if samePath(resolvedPath, resolvedCandidate) {
			return true
		}
	}
	return false
}

// canonicalWorktreePath resolves path's aliases, falling back to its cleaned
// spelling so callers that only need a comparable path keep the spelling they
// had. Callers that must fail closed resolve through worktreeRoot instead.
func canonicalWorktreePath(path string) string {
	resolved, err := worktreeRoot(path)
	if err != nil {
		return filepath.Clean(path)
	}
	return resolved
}

// PruneAllCodeWorktrees prunes all delegation-owned worktrees under projectRoot/.steiner/worktrees,
// collecting errors with errors.Join rather than stopping at the first failure.
// Returns (removedCount, error) where removedCount is the number of worktrees git deregistered,
// counted even when a worktree's post-removal cleanup failed and err != nil
// (accurate under partial progress).
// Only prunes worktrees known to git with branches starting with "delegate/".
func PruneAllCodeWorktrees(ctx context.Context, projectRoot string) (int, error) {
	worktreeMu.Lock()
	defer worktreeMu.Unlock()

	root, err := worktreeRoot(projectRoot)
	if err != nil {
		return 0, err
	}

	worktrees, err := ListCodeWorktrees(ctx, root)
	if err != nil {
		return 0, err
	}

	delegationBase := filepath.Join(root, ".steiner", "worktrees")
	var errs []error
	removedCount := 0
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
		removed, err := pruneCodeWorktreeLocked(ctx, root, relID)
		if removed {
			removedCount++
		}
		if err != nil {
			errs = append(errs, err)
		}
	}

	if len(errs) > 0 {
		return removedCount, errors.Join(errs...)
	}
	return removedCount, nil
}

// PruneProcessCodeWorktrees prunes delegation-owned worktrees created by this process.
// It continues after per-worktree errors and returns the number of worktrees git
// deregistered, counting a worktree even when its post-removal cleanup failed and an
// aggregated error is returned. Worktrees at the protected paths are left in place.
func PruneProcessCodeWorktrees(ctx context.Context, projectRoot string, protected ...string) (int, error) {
	return PruneProcessCodeWorktreesWithHostGit(ctx, projectRoot, HostGitOptions{}, protected...)
}

// PruneProcessCodeWorktreesWithHostGit prunes this process's unprotected worktrees using the supplied host Git options.
func PruneProcessCodeWorktreesWithHostGit(ctx context.Context, projectRoot string, options HostGitOptions, protected ...string) (int, error) {
	worktreeMu.Lock()
	defer worktreeMu.Unlock()

	root, err := worktreeRoot(projectRoot)
	if err != nil {
		return 0, err
	}

	worktrees, err := ListCodeWorktreesWithHostGit(ctx, root, options)
	if err != nil {
		return 0, err
	}

	processWorktrees, err := filterProcessCodeWorktrees(worktrees)
	if err != nil {
		return 0, fmt.Errorf("get process hash: %w", err)
	}

	delegationBase := filepath.Join(root, ".steiner", "worktrees")
	var errs []error
	removedCount := 0
	for _, worktree := range processWorktrees {
		if isProtectedWorktree(worktree.Path, protected) {
			continue
		}
		relID, err := filepath.Rel(delegationBase, worktree.Path)
		if err != nil {
			errs = append(errs, fmt.Errorf("extract relative worktree ID: %w", err))
			continue
		}
		if relID == "." {
			continue
		}
		removed, err := pruneCodeWorktreeLockedHost(ctx, root, relID, options)
		if removed {
			removedCount++
		}
		if err != nil {
			errs = append(errs, err)
		}
	}

	if len(errs) > 0 {
		return removedCount, fmt.Errorf("prune process worktrees: %w", errors.Join(errs...))
	}
	return removedCount, nil
}
