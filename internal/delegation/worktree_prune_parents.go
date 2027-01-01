package delegation

import (
	"os"
	"path/filepath"
)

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
