//go:build windows

package sandbox

import "os"

// newWindowsStartupDeps returns the Windows implementations of the startup
// side effects: the user cache directory that holds the protected launch
// directory, the platform check, the locked tmp dir lifecycle, the protected
// orphan sweep, and the attached-runtime probe and self-test.
func newWindowsStartupDeps() windowsStartupDeps {
	return windowsStartupDeps{
		CacheDir:      os.UserCacheDir,
		CheckPlatform: CheckPlatform,
		CreateTmpDir:  CreateLockedTmpDir,
		AdoptTmpDir:   (*Sandbox).AdoptLockedTmpDir,
		RemoveTmpDir:  RemoveLockedTmpDir,
		SweepOrphans:  CleanupLockedTmpOrphans,
	}
}
