//go:build !windows

package builtin

// symlinkNeedsPrivilege is always false where symlink creation needs no
// privilege, so callers keep treating every symlink error as a failure.
func symlinkNeedsPrivilege(error) bool {
	return false
}
