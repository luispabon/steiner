//go:build !windows

package builtin

import "fmt"

// bashProbe holds the Unix host lookups the resolver needs. Tests inject their
// own so resolution never depends on the real filesystem.
type bashProbe struct {
	// stat returns the error from stating path; nil means the path exists.
	stat func(path string) error
}

// hostBashProbe wires the Unix resolver to the real filesystem.
func hostBashProbe() bashProbe {
	return bashProbe{stat: statPath}
}

// resolvePlatformBashLaunch resolves bash on Unix: /bin/bash unless
// shell.bash_path names an existing executable.
func resolvePlatformBashLaunch(override string, probe bashProbe) (bashLaunch, error) {
	if override == "" {
		return bashLaunch{Path: "/bin/bash", Args: bashLaunchArgs}, nil
	}
	if err := probe.stat(override); err != nil {
		return bashLaunch{}, fmt.Errorf("bash not found at %q (shell.bash_path)", override)
	}
	return bashLaunch{Path: override, Args: bashLaunchArgs}, nil
}
