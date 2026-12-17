package sandbox

import (
	"errors"
	"fmt"
	"runtime"
)

// IsSupportedPlatform returns true when the host OS has a sandbox backend:
// Linux through bubblewrap and Windows through MXC.
func IsSupportedPlatform() bool {
	return runtime.GOOS == "linux" || runtime.GOOS == "windows"
}

// PrereqCheck returns nil if the platform is supported and bwrap is found on
// PATH and can create a namespace, or a descriptive error with install
// instructions. It checks the bubblewrap backend, so it only succeeds on Linux;
// the Windows backend has its own availability checks (CheckPlatform).
func PrereqCheck() error {
	if runtime.GOOS != "linux" {
		return fmt.Errorf(
			"unsupported platform: the sandbox supports Linux (bubblewrap) and Windows (MXC), current OS is %s",
			runtime.GOOS,
		)
	}
	bwrapPath, err := lookupBwrap("bwrap")
	if err != nil {
		return errors.New("bwrap not found on PATH: install bubblewrap: apt install bubblewrap / dnf install bubblewrap")
	}
	if err := probeBwrapUsable(bwrapPath); err != nil {
		return fmt.Errorf("bwrap found but unusable: %w", err)
	}
	return nil
}
