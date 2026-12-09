package builtin

import (
	"errors"
	"fmt"
	"os"
)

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

// errBashPathDirectory marks a shell.bash_path naming a directory, which can
// never be executed.
var errBashPathDirectory = errors.New("is a directory")

// resolveBashLaunch resolves the bash executable for the current platform.
func resolveBashLaunch(override string) (bashLaunch, error) {
	return resolvePlatformBashLaunch(override, hostBashProbe())
}

// statPath returns nil when path exists and is not a directory. A directory is
// rejected here so a mistyped shell.bash_path fails at resolution, not at exec.
func statPath(path string) error {
	info, err := os.Stat(path)
	if err != nil {
		return err
	}
	if info.IsDir() {
		return errBashPathDirectory
	}
	return nil
}

// bashPathNotFound reports a shell.bash_path that cannot be launched. Only a
// directory states its reason; a missing path keeps the plain message.
func bashPathNotFound(path string, err error) error {
	if errors.Is(err, errBashPathDirectory) {
		return fmt.Errorf("bash not found at %q (shell.bash_path): %w", path, err)
	}
	return fmt.Errorf("bash not found at %q (shell.bash_path)", path)
}
