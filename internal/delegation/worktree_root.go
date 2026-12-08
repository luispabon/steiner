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
