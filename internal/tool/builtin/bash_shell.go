package builtin

import "os"

// bashLaunch describes how to start bash. Env replaces the inherited
// environment when non-nil, and nil inherits it unchanged; Windows always sets
// it so BASH_ENV and ENV cannot reach bash.
type bashLaunch struct {
	Path string
	Args []string
	Env  []string
}

// bashLaunchArgs disable rc files so shell startup stays deterministic. The
// slice is shared by every launch and must not be modified.
var bashLaunchArgs = []string{"--norc", "--noprofile"}

// resolveBashLaunch resolves the bash executable for the current platform.
func resolveBashLaunch(override string) (bashLaunch, error) {
	return resolvePlatformBashLaunch(override, hostBashProbe())
}

// statPath returns the error from stating path, nil when it exists.
func statPath(path string) error {
	_, err := os.Stat(path)
	return err
}
