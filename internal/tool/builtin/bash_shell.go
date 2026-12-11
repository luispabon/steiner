package builtin

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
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

// BashLaunchInfo is a resolved bash executable and, on Windows, the Git for
// Windows installation root containing it.
type BashLaunchInfo struct {
	// Path is the executable BashSession launches for the same override.
	Path string
	// GitRoot is the Git install root of a root\usr\bin or root\bin layout,
	// empty off Windows and when Path proves no such root.
	GitRoot string
}

// ResolveBashLaunchInfo resolves the bash executable the way BashSession does,
// without starting it, so startup can pass the path and, on Windows, the Git
// install root to the sandbox.
//
// Errors pass through resolveBashLaunch unchanged. On Windows, a non-empty
// override that fails to resolve keeps its shell.bash_path message and is never
// reported as absence; only a failing empty override means no Git for Windows
// install was found. Callers distinguish the two by whether they configured an
// override.
//
// A nil error with an empty GitRoot means the resolved path proves no Git root,
// such as a custom shell.bash_path outside a Git layout. The root is not
// invented: a caller that needs one fails its capability probe after
// configuration validation instead of falling back.
func ResolveBashLaunchInfo(override string) (BashLaunchInfo, error) {
	launch, err := resolveBashLaunch(override)
	if err != nil {
		return BashLaunchInfo{}, err
	}
	info := BashLaunchInfo{Path: launch.Path}
	if runtime.GOOS == "windows" {
		if root, ok := gitRootForBash(launch.Path); ok {
			info.GitRoot = root
		}
	}
	return info, nil
}

// gitRootForBash reports the Git install root when path is root\usr\bin\bash.exe
// or root\bin\bash.exe. The caller remaps root\bin to root\usr\bin when the
// latter exists.
func gitRootForBash(path string) (string, bool) {
	if !strings.EqualFold(filepath.Base(path), "bash.exe") {
		return "", false
	}
	binDir := filepath.Dir(path)
	if !strings.EqualFold(filepath.Base(binDir), "bin") {
		return "", false
	}
	root := filepath.Dir(binDir)
	if strings.EqualFold(filepath.Base(root), "usr") {
		root = filepath.Dir(root)
	}
	return root, true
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
