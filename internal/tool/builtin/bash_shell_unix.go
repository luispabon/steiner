//go:build !windows

package builtin

// bashProbe holds the Unix host lookups the resolver needs. Tests inject their
// own so resolution never depends on the real filesystem.
type bashProbe struct {
	// stat returns nil when path exists and is not a directory.
	stat func(path string) error
}

// hostBashProbe wires the Unix resolver to the real filesystem.
func hostBashProbe() bashProbe {
	return bashProbe{stat: statPath}
}

// resolvePlatformBashLaunch resolves bash on Unix: /bin/bash unless
// shell.bash_path names an existing file.
func resolvePlatformBashLaunch(override string, probe bashProbe) (bashLaunch, error) {
	if override == "" {
		return bashLaunch{Path: "/bin/bash", Args: bashLaunchArgs}, nil
	}
	if err := probe.stat(override); err != nil {
		return bashLaunch{}, bashPathNotFound(override, err)
	}
	return bashLaunch{Path: override, Args: bashLaunchArgs}, nil
}
