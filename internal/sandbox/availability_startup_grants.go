package sandbox

import (
	"os"
	"path/filepath"

	"github.com/luispabon/steiner/internal/config"
)

// prospectiveMXCGrants computes the grants a wrap can use once the directories
// the policies need have been prepared: the Git logs directory ScopeWritesTo
// creates for a scoped session, and the plan-mode directories ensurePlanModeDirs
// creates before a read-only wrap. It reads the filesystem and never creates
// anything, so startup validates both policies before any path is staged.
func (s *Sandbox) prospectiveMXCGrants(readOnly bool, protectedDir, gitRoot string) (mxcGrants, error) {
	return s.prospectiveMXCGrantsWith(readOnly, protectedDir, gitRoot, mxcPlatformDeps())
}

// prospectiveMXCGrantsWith is prospectiveMXCGrants with injected path
// operations; only the grant inputs change, so the grant builder and the
// canonical D16 validation stay the ones every wrap uses.
func (s *Sandbox) prospectiveMXCGrantsWith(readOnly bool, protectedDir, gitRoot string, d mxcWrapDeps) (mxcGrants, error) {
	d.PlanDirs = s.prospectivePlanDirs
	d.ScopeCommonDirs = prospectiveScopeCommonDirs
	return s.mxcGrantsForWith(readOnly, protectedDir, gitRoot, d)
}

// prospectivePlanDirs projects the plan-mode directories a read-only wrap will
// grant. Only an unscoped wrap creates them: ensurePlanModeDirs runs on the
// project root, so a plan directory that does not exist below the scoped
// worktree is never prepared and stays ungranted.
func (s *Sandbox) prospectivePlanDirs(root string) []string {
	if s.scope != nil {
		return planModeWritableBinds(root)
	}
	return prospectivePlanModeWritableBinds(root)
}

// prospectiveScopeCommonDirs projects the Git common directories a scoped wrap
// will grant once ScopeWritesTo has created the logs directory.
func prospectiveScopeCommonDirs(scope WriteScope) ([]string, error) {
	return scopeGitCommonDirs(scope, true)
}

// prospectivePlanModeWritableBinds mirrors planModeWritableBinds, adding the
// directories ensurePlanModeDirs can create. It applies the same safe-component
// rules: a missing .steiner is creatable, an existing one must be a real
// directory, and a leaf is granted when it exists as a real directory inside the
// root or is missing directly under .steiner. Creation is best effort, so a
// failed mkdir leaves the eventual grant set smaller than this projection;
// wrap-time validation of the real grants stays authoritative.
func prospectivePlanModeWritableBinds(root string) []string {
	resolvedRoot, err := filepath.EvalSymlinks(root)
	if err != nil {
		return nil
	}
	rootInfo, err := os.Stat(root)
	if err != nil || !rootInfo.IsDir() {
		return nil
	}

	steinerPath := filepath.Join(root, ".steiner")
	steinerInfo, err := os.Lstat(steinerPath)
	switch {
	case os.IsNotExist(err):
	case err != nil:
		return nil
	case steinerInfo.Mode()&os.ModeSymlink != 0 || !steinerInfo.IsDir():
		return nil
	}

	var binds []string
	for _, dir := range config.PlanModeWritableDirs() {
		path := filepath.Join(root, filepath.FromSlash(dir))
		if prospectivePlanLeafGranted(resolvedRoot, steinerPath, path) {
			binds = append(binds, path)
		}
	}
	return binds
}

// prospectivePlanLeafGranted reports whether one plan-mode leaf is a projected
// grant: an existing real directory resolving inside the root, or a missing
// directory directly under .steiner that ensurePlanModeDirs creates.
func prospectivePlanLeafGranted(resolvedRoot, steinerPath, path string) bool {
	info, err := os.Lstat(path)
	switch {
	case os.IsNotExist(err):
		return filepath.Dir(path) == steinerPath
	case err != nil:
		return false
	case info.Mode()&os.ModeSymlink != 0 || !info.IsDir():
		return false
	}
	resolvedPath, err := filepath.EvalSymlinks(path)
	return err == nil && pathWithin(resolvedRoot, resolvedPath)
}
