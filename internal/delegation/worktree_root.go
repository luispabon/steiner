package delegation

import (
	"fmt"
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
func sameWorktreeFile(a, b string) bool {
	statA, err := os.Stat(a)
	if err != nil {
		return false
	}
	statB, err := os.Stat(b)
	if err != nil {
		return false
	}
	return os.SameFile(statA, statB)
}
