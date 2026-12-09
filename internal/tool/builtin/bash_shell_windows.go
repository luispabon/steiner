//go:build windows

package builtin

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"golang.org/x/sys/windows/registry"
)

// errBashNotFound tells the user how to get a usable bash on Windows.
var errBashNotFound = errors.New("no bash found: install Git for Windows (https://git-scm.com/download/win) or set shell.bash_path in your steiner config")

// gitBashToolchains are the MSYS2 toolchains Git for Windows ships, most
// preferred first.
var gitBashToolchains = []string{"ucrt64", "mingw64", "clangarm64"}

// registryHive names a Windows registry root holding the Git for Windows
// install path.
type registryHive int

const (
	registryLocalMachine registryHive = iota
	registryCurrentUser
)

// bashProbe holds the Windows host lookups the resolver needs. Tests inject
// their own so resolution never depends on the real filesystem, PATH or
// registry.
type bashProbe struct {
	// stat returns nil when path exists and is not a directory.
	stat func(path string) error
	// statExists returns nil when path exists, directory or not.
	statExists func(path string) error
	// lookPath resolves an executable name on PATH.
	lookPath func(file string) (string, error)
	// registryRoot reads InstallPath under SOFTWARE\GitForWindows from hive.
	registryRoot func(hive registryHive) (string, error)
	// getenv reads an environment variable.
	getenv func(key string) string
	// environ is the environment a launched bash would inherit.
	environ []string
}

// hostBashProbe wires the Windows resolver to the real host.
func hostBashProbe() bashProbe {
	return bashProbe{
		stat:         statPath,
		statExists:   statExists,
		lookPath:     exec.LookPath,
		registryRoot: windowsRegistryInstallPath,
		getenv:       os.Getenv,
		environ:      os.Environ(),
	}
}

// resolvePlatformBashLaunch resolves bash on Windows: shell.bash_path wins,
// otherwise Git for Windows is discovered.
func resolvePlatformBashLaunch(override string, probe bashProbe) (bashLaunch, error) {
	if override != "" {
		return resolveWindowsOverride(override, probe)
	}
	for _, root := range gitRootCandidates(probe) {
		if launch, ok := gitRootLaunch(root, probe); ok {
			return launch, nil
		}
	}
	return bashLaunch{}, errBashNotFound
}

// resolveWindowsOverride resolves a user-supplied shell.bash_path. A bad value
// is an error; it never falls back to discovery.
func resolveWindowsOverride(override string, probe bashProbe) (bashLaunch, error) {
	if isBlockedBashPath(override, windowsSystemRoot(probe)) {
		return bashLaunch{}, fmt.Errorf("shell.bash_path %q is under System32 or WindowsApps (WSL launcher and Store aliases live there), not Git Bash; install Git for Windows (https://git-scm.com/download/win) and point shell.bash_path at its bash.exe", override)
	}
	// The configured path must exist itself; remapping a bin\ path to usr\bin
	// never rescues a missing override.
	if err := probe.stat(override); err != nil {
		return bashLaunch{}, bashPathNotFound(override, err)
	}
	if root, ok := gitRootForBash(override); ok {
		if launch, ok := gitRootLaunch(root, probe); ok {
			return launch, nil
		}
	}
	return bashLaunch{Path: override, Args: bashLaunchArgs, Env: stripBashStartupVars(probe.environ)}, nil
}

// gitRootCandidates lists Git install roots in discovery order: registry,
// git.exe on PATH, then the standard install locations.
func gitRootCandidates(probe bashProbe) []string {
	var roots []string
	if probe.registryRoot != nil {
		for _, hive := range []registryHive{registryLocalMachine, registryCurrentUser} {
			path, err := probe.registryRoot(hive)
			// A missing or unreadable key just means this hive has nothing to offer.
			if err == nil && path != "" {
				roots = append(roots, path)
			}
		}
	}
	if probe.lookPath != nil {
		// No git.exe on PATH leaves only the standard install locations.
		if gitPath, err := probe.lookPath("git.exe"); err == nil {
			roots = append(roots, pathAncestors(filepath.Dir(gitPath))...)
		}
	}
	for _, candidate := range []struct{ env, sub string }{
		{"ProgramFiles", "Git"},
		{"ProgramFiles(x86)", "Git"},
		{"LOCALAPPDATA", filepath.Join("Programs", "Git")},
	} {
		if base := probe.getenv(candidate.env); base != "" {
			roots = append(roots, filepath.Join(base, candidate.sub))
		}
	}
	return roots
}

// pathAncestors lists dir and every parent up to the volume root.
func pathAncestors(dir string) []string {
	ancestors := []string{dir}
	for {
		parent := filepath.Dir(dir)
		if parent == dir {
			return ancestors
		}
		ancestors = append(ancestors, parent)
		dir = parent
	}
}

// statExists returns the error from stating path; nil means it exists,
// directory or not.
func statExists(path string) error {
	_, err := os.Stat(path)
	return err
}

// gitRootLaunch builds the launch for a Git install rooted at root, or reports
// false when root is blocked or does not hold usr\bin\bash.exe.
func gitRootLaunch(root string, probe bashProbe) (bashLaunch, bool) {
	if root == "" || isBlockedBashPath(root, windowsSystemRoot(probe)) {
		return bashLaunch{}, false
	}
	bashPath := filepath.Join(root, "usr", "bin", "bash.exe")
	if err := probe.stat(bashPath); err != nil {
		return bashLaunch{}, false
	}
	return bashLaunch{Path: bashPath, Args: bashLaunchArgs, Env: gitBashEnv(root, probe)}, true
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

// defaultWindowsRoot is the conventional Windows directory used when neither
// SystemRoot nor windir is set, so System32 stays blocked without them.
const defaultWindowsRoot = `C:\Windows`

// windowsSystemRoot returns the Windows directory that bounds System32:
// SystemRoot, then windir, then defaultWindowsRoot.
func windowsSystemRoot(probe bashProbe) string {
	for _, key := range []string{"SystemRoot", "windir"} {
		if root := probe.getenv(key); root != "" {
			return root
		}
	}
	return defaultWindowsRoot
}

// isBlockedBashPath reports whether path is a bash steiner cannot use: one
// under <SystemRoot>\System32 (the WSL stub) or a Store alias with a
// WindowsApps component. Checks are lexical: device prefixes are stripped and
// the path is cleaned, but UNC paths, symlinks, junctions and short names are
// not resolved. Nearby names such as System32x and MyWindowsApps stay usable.
func isBlockedBashPath(path, systemRoot string) bool {
	if systemRoot == "" {
		systemRoot = defaultWindowsRoot
	}
	components := windowsPathComponents(cleanWindowsPath(path))
	for _, component := range components {
		if strings.EqualFold(component, "WindowsApps") {
			return true
		}
	}
	rootComponents := windowsPathComponents(cleanWindowsPath(systemRoot))
	if len(components) <= len(rootComponents) {
		return false
	}
	for i, component := range rootComponents {
		if !strings.EqualFold(components[i], component) {
			return false
		}
	}
	return strings.EqualFold(components[len(rootComponents)], "System32")
}

// cleanWindowsPath strips verbatim and device prefixes and cleans the result,
// so a prefixed path cannot hide a System32 or WindowsApps component.
func cleanWindowsPath(path string) string {
	path = strings.ReplaceAll(path, "/", `\`)
	prefixes := []string{`\\?\`, `\??\`, `\\.\`}
	for {
		stripped := false
		for _, prefix := range prefixes {
			if rest, ok := strings.CutPrefix(path, prefix); ok {
				path = rest
				stripped = true
				break
			}
		}
		if !stripped {
			return filepath.Clean(path)
		}
	}
}

// windowsPathComponents splits a path on either Windows separator.
func windowsPathComponents(path string) []string {
	return strings.FieldsFunc(path, isWindowsPathSeparator)
}

func isWindowsPathSeparator(r rune) bool {
	return r == '\\' || r == '/'
}

// windowsRegistryInstallPath reads InstallPath from SOFTWARE\GitForWindows
// under hive.
func windowsRegistryInstallPath(hive registryHive) (string, error) {
	root := registry.LOCAL_MACHINE
	if hive == registryCurrentUser {
		root = registry.CURRENT_USER
	}
	key, err := registry.OpenKey(root, `SOFTWARE\GitForWindows`, registry.QUERY_VALUE)
	if err != nil {
		return "", fmt.Errorf("open GitForWindows registry key: %w", err)
	}
	defer func() { _ = key.Close() }() // best-effort close after the lookup
	value, _, err := key.GetStringValue("InstallPath")
	if err != nil {
		return "", fmt.Errorf("read GitForWindows InstallPath: %w", err)
	}
	return value, nil
}
