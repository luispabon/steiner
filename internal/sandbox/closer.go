package sandbox

import (
	"fmt"
	"io"
)

// reportLaunchHelperError writes the single setup-failure line and returns the
// helper's setup exit code.
func reportLaunchHelperError(stderr io.Writer, err error) int {
	_, _ = fmt.Fprintf(stderr, "steiner sandbox-launch: %v\n", err)
	return helperSetupExitCode
}

// noopCloser is the closer returned when no desktop was created.
type noopCloser struct{}

// Close does nothing.
func (noopCloser) Close() error { return nil }

// The non-Windows createSessionDesktop stub is the type's only reference on
// those builds, so the assertion keeps noopCloser referenced there.
var _ io.Closer = noopCloser{}
