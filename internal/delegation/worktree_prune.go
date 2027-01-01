package delegation

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// PruneCodeWorktree removes the worktree identified by relID (relative path
// under .steiner/worktrees/) if and only if it is owned by delegation
// (branch starts with "delegate/"). It skips a worktree a live steiner process
// holds, returning ErrWorktreeInUse, and one whose use lock cannot be checked,
// returning ErrWorktreeLockCheck. Removed is true once git deregistered the
// worktree (including when it was already gone), and false if nothing was
// found. After a successful git removal, the stale path, admin dir, and branch
// cleanup runs best-effort: any failures there are aggregated and returned
// alongside Removed=true. It tolerates "not a working tree" errors
// (already-removed paths) and missing branches as idempotent no-ops, but
// refuses to remove worktrees not owned by delegation.
func PruneCodeWorktree(ctx context.Context, projectRoot, relID string) (PruneResult, error) {
	return PruneCodeWorktreeWithHostGit(ctx, projectRoot, relID, HostGitOptions{})
}

// PruneCodeWorktreeWithHostGit removes an owned worktree using the supplied
// host Git options. It takes the non-blocking exclusive worktree-use lock for
// an existing worktree, so a worktree a live steiner process runs a child in is
// skipped instead of removed.
func PruneCodeWorktreeWithHostGit(ctx context.Context, projectRoot, relID string, options HostGitOptions) (PruneResult, error) {
	worktreeMu.Lock()
	defer worktreeMu.Unlock()
	return pruneCodeWorktreeWithUseLock(ctx, projectRoot, relID, options)
}

// pruneTarget is a delegation worktree a prune validated and may remove.
type pruneTarget struct {
	path            string
	entry           CodeWorktree
	newlineFallback bool
}

// resolvePruneTarget validates relID under the delegation base and finds the
// registered delegation worktree it names. A nil target with a nil error is the
// idempotent no-op case: git lists no matching worktree. It never touches the
// filesystem, so no lock file exists for a worktree that is not there.
func resolvePruneTarget(ctx context.Context, root, relID string, options HostGitOptions) (*pruneTarget, error) {
	delegationBase := canonicalDelegationWorktreeBase(root)
	worktreePath := filepath.Clean(filepath.Join(delegationBase, relID))

	// The delegation base is never a worktree of its own. Removing it would take
	// every sibling checkout, and their uncommitted work, with it.
	if samePath(worktreePath, delegationBase) {
		return nil, fmt.Errorf("prune worktree: %w: %q is the delegation base", ErrWorktreePathEscape, relID)
	}

	// Verify the resolved path is strictly inside the delegation base directory.
	// Reject path traversal attempts (e.g., relID containing ".." segments).
	if !hasPathPrefix(worktreePath, delegationBase+string(filepath.Separator)) {
		return nil, fmt.Errorf("prune worktree: %w", ErrWorktreePathEscape)
	}

	// Check if the worktree is known to git and what branch it has.
	listing, err := listWorktreeListingHost(ctx, root, options)
	if err != nil {
		return nil, err
	}

	// Look for a matching worktree in the list. Entry paths are normalized at
	// parse time; samePath folds case on Windows so a differently-cased
	// projectRoot resolves to the worktree git recorded.
	foundEntry := findWorktreeEntry(listing.entries, worktreePath)

	// Only proceed with removal if the worktree is known to git AND delegation-owned.
	if foundEntry == nil {
		// Worktree not found in git list: either already-removed or unrecognized path.
		// Treat as idempotent no-op (nothing to remove).
		return nil, nil
	}

	// Verify it's delegation-owned (branch starts with "delegate/").
	if !strings.HasPrefix(foundEntry.Branch, "delegate/") {
		return nil, fmt.Errorf("prune worktree: %w: branch %q does not start with \"delegate/\"",
			ErrWorktreeNotDelegation, foundEntry.Branch)
	}

	// Newline porcelain has no field delimiters, so a fallback listing may hold
	// a phantom entry built from a path containing a newline. Confirm path and
	// branch with Git itself before touching the worktree or its branch.
	if listing.newlineFallback {
		if err := verifyFallbackWorktreeEntry(ctx, *foundEntry, options); err != nil {
			return nil, err
		}
	}

	return &pruneTarget{path: worktreePath, entry: *foundEntry, newlineFallback: listing.newlineFallback}, nil
}

// removePruneTarget removes a validated target's worktree and cleans up after
// it. Removed is true once git deregistered the worktree; the remaining stale
// path and branch cleanup is best-effort and its failures are joined alongside
// Removed=true. It leaves the worktree-use lock file to its caller.
func removePruneTarget(ctx context.Context, root string, target *pruneTarget, options HostGitOptions) (bool, error) {
	// Attempt to remove via git worktree remove. A fallback entry passes
	// verification only as a directory identity, not as a registered worktree,
	// so any removal error there fails closed before cleanup.
	err := runHostGit(ctx, root, options, "worktree", "remove", "--force", target.path)
	if err := removalError(target.newlineFallback, err); err != nil {
		return false, err
	}

	// Git removal succeeded, so the worktree is considered removed.
	var cleanupErrs []error

	// Remove stale checkout path.
	if err := removeAll(target.path); err != nil {
		cleanupErrs = append(cleanupErrs, fmt.Errorf("remove worktree path: %w", err))
	}

	// Delete the branch ref if it exists and is non-empty.
	if target.entry.Branch != "" {
		if err := runHostGit(ctx, root, options, "branch", "-D", target.entry.Branch); err != nil && !isGitBranchNotFound(err) {
			cleanupErrs = append(cleanupErrs, err)
		}
	}

	return true, errors.Join(cleanupErrs...)
}

// pruneCodeWorktreeLockedHost removes one worktree for an in-process caller.
// It requires the caller to hold worktreeMu and never takes the CLI exclusive
// worktree-use check: in-process paths rely on the Supervisor's shared lock, so
// a job's own lock cannot block its discard. A removed worktree still drops its
// lock file best-effort.
func pruneCodeWorktreeLockedHost(ctx context.Context, projectRoot, relID string, options HostGitOptions) (bool, error) {
	root, err := worktreeRoot(projectRoot)
	if err != nil {
		return false, err
	}
	target, err := resolvePruneTarget(ctx, root, relID, options)
	if err != nil || target == nil {
		return false, err
	}
	removed, err := removePruneTarget(ctx, root, target, options)
	if removed && err == nil {
		finishPrunedWorktree(root, target.path)
	}
	return removed, err
}

// finishPrunedWorktree drops a removed worktree's stale use-lock file and then
// removes its now-empty parent directories up to, but never including, the
// delegation base. Git only deregisters the leaf, so without this the parent
// skeleton of every pruned worktree stays behind. Removal stops at the first
// non-empty parent.
func finishPrunedWorktree(root, worktreePath string) {
	removeWorktreeUseLockFile(worktreePath)
	basePrefix := canonicalDelegationWorktreeBase(root) + string(filepath.Separator)
	for dir := filepath.Dir(worktreePath); hasPathPrefix(dir, basePrefix); dir = filepath.Dir(dir) {
		if err := os.Remove(dir); err != nil {
			return
		}
	}
}

// removalError reports the error that must stop the prune before checkout and
// branch cleanup. Only an entry from NUL porcelain treats Git's missing-path
// error as an idempotent no-op; a legacy fallback listing proves nothing was
// removed, so every error fails closed.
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
func findWorktreeEntry(entries []CodeWorktree, worktreePath string) *CodeWorktree {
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

	delegationBase := canonicalDelegationWorktreeBase(root)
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
