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
	resolved, err := resolveWorktreeRoot(projectRoot)
	if err != nil {
		return "", fmt.Errorf("resolve worktree root: %w", err)
	}
	return resolved, nil
}

// resolveWorktreeRoot canonicalizes projectRoot and returns the failure
// unwrapped, so a caller that reports its own context does not nest a second
// "resolve worktree root" prefix.
func resolveWorktreeRoot(projectRoot string) (string, error) {
	abs, err := filepath.Abs(projectRoot)
	if err != nil {
		return "", err
	}
	return tool.ResolvePathWithMissing(abs)
}

// canonicalDelegationWorktreeBase returns the directory delegation worktree
// IDs are relative to under an already canonical worktree root.
func canonicalDelegationWorktreeBase(root string) string {
	return filepath.Join(root, ".steiner", "worktrees")
}

// WorktreeBase returns the canonical delegation worktree base for projectRoot,
// in the form Git reports worktree paths. A resolution failure is returned
// unwrapped so the caller can report it in its own terms; callers must still
// treat it as fatal, because an unresolved base yields IDs that do not match
// Git's listing.
func WorktreeBase(projectRoot string) (string, error) {
	root, err := resolveWorktreeRoot(projectRoot)
	if err != nil {
		return "", err
	}
	return canonicalDelegationWorktreeBase(root), nil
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
