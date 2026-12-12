//go:build !windows

package sandbox

import "context"

// CheckPlatform reports platform availability on every platform without the
// verified Windows launch context. It returns the bubblewrap prerequisite
// unchanged, so Linux keeps its existing unsupported-platform and missing-bwrap
// error text; MXC availability checks exist only on Windows.
func CheckPlatform(_ context.Context, _ AvailabilityOptions) (Availability, error) {
	return Availability{}, PrereqCheck()
}
