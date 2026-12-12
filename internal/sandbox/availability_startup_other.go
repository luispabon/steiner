//go:build !windows

package sandbox

// newWindowsStartupDeps reports that the verified Windows startup exists only
// on Windows, so StartWindows fails closed instead of falling back to the Linux
// backend or creating a tmp directory nothing can lock.
func newWindowsStartupDeps() windowsStartupDeps {
	return windowsStartupDeps{Unsupported: errMXCUnsupported}
}
