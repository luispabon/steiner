package delegation

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/luispabon/steiner/internal/tool"
)

// worktreeRoot canonicalizes a project root into the form Git reports in
// worktree list: real paths, with Windows 8.3 short names expanded. Comparing a
// raw root against Git's paths silently misses registered worktrees, which
// makes provisioning clobber them, so callers must treat an error as fatal.
func worktreeRoot(projectRoot string) (string, error) {
	abs, err := filepath.Abs(projectRoot)
	if err != nil {
		return "", fmt.Errorf("resolve worktree root: %w", err)
	}
	resolved, err := tool.ResolvePathWithMissing(abs)
	if err != nil {
		return "", fmt.Errorf("resolve worktree root: %w", err)
	}
	return resolved, nil
}

// delegationWorktreeBase returns the directory delegation worktree IDs are
// relative to under an already canonical worktree root.
func delegationWorktreeBase(root string) string {
	return filepath.Join(root, ".steiner", "worktrees")
}

// WorktreeBase returns the canonical delegation worktree base for projectRoot,
// in the form Git reports worktree paths. Callers that print or look up
// worktree IDs must treat an error as fatal: an unresolved base yields IDs that
// do not match Git's listing.
func WorktreeBase(projectRoot string) (string, error) {
	root, err := worktreeRoot(projectRoot)
	if err != nil {
		return "", err
	}
	return delegationWorktreeBase(root), nil
}

// sameWorktreeFile reports whether two differently spelled paths name the same
// directory. String comparison cannot see junction, subst, mapped-drive or
// symlink aliases, so the registered-worktree refusal also compares identity.
// Only a missing path is a definite non-match: every other stat error is
// returned so the caller can fail closed before any destructive cleanup.
func sameWorktreeFile(a, b string) (bool, error) {
	statA, err := os.Stat(a)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return false, nil
		}
		return false, fmt.Errorf("stat worktree path: %w", err)
	}
	statB, err := os.Stat(b)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return false, nil
		}
		return false, fmt.Errorf("stat worktree path: %w", err)
	}
	return os.SameFile(statA, statB), nil
}
