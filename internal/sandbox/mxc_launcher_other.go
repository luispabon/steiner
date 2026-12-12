//go:build !windows

package sandbox

import (
	"fmt"
	"runtime"
)

// mxcLauncherDeps returns adapters that refuse every staging step on platforms
// without the Windows handle and Authenticode implementations. Staging fails
// closed with an explicit unsupported error rather than running without the
// holds it requires. The cache directory, running executable and embedded
// payload keep their platform defaults.
//
//nolint:unused // wired into the launch path by the step that consumes staging
func mxcLauncherDeps() launcherDeps {
	unsupported := func(target string) error {
		return fmt.Errorf("protected MXC launch staging requires Windows file handles: cannot hold or verify %s on %s", target, runtime.GOOS)
	}
	return launcherDeps{
		HoldDir: func(path string) (heldFile, error) {
			return nil, unsupported(path)
		},
		OpenHeld: func(path string) (heldReadableFile, error) {
			return nil, unsupported(path)
		},
		VerifySignature: func(heldReadableFile) error {
			return unsupported("an Authenticode signature")
		},
	}
}
