//go:build !windows

package sandbox

import (
	"errors"
	"io"
	"os"
)

// errLaunchUnsupported reports that a sandboxed launch has no implementation on
// this platform. It is explicit rather than a silent success: a caller that
// re-executed the helper must never mistake the refusal for a launched child.
var errLaunchUnsupported = errors.New("sandbox-launch is only supported on Windows")

// RunLaunchHelper runs the sandbox-launch helper. Sandboxed launches exist only
// on Windows, so every other platform prints the unsupported message and returns
// helperSetupExitCode. The caller is the process boundary and must exit with the
// returned code.
func RunLaunchHelper(_ []string) int {
	return reportLaunchHelperError(os.Stderr, errLaunchUnsupported)
}

// createSessionDesktop reports that this platform has no session desktop. An
// empty name is what selects "no hidden desktop", and the non-nil no-op closer
// keeps callers free of platform branches.
//
//nolint:unused // wired into the sandbox runtime by the step that launches sessions
func createSessionDesktop() (string, io.Closer, error) {
	return "", noopCloser{}, nil
}
