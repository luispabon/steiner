//go:build windows

package tool

import (
	"errors"
	"path/filepath"
	"strings"

	"golang.org/x/sys/windows"
)

// expandShortNames replaces 8.3 short names in path with their long forms. It
// expands only the existing prefix, re-appends any missing suffix unchanged,
// and never resolves symlinks or junctions. Any failure returns path unchanged
// so callers keep failing closed.
func expandShortNames(path string) string {
	// Generated 8.3 names always contain "~N", and a long name containing "~"
	// costs only one wasted call below.
	if !strings.Contains(path, "~") {
		return path
	}
	expanded, err := resolveExistingAncestor(path, longPathName)
	if err != nil {
		return path
	}
	return filepath.Clean(expanded)
}

// longPathName returns path with 8.3 short names expanded. It never resolves
// symlinks or junctions.
func longPathName(path string) (string, error) {
	ptr, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return "", err
	}
	buf := make([]uint16, 64)
	for {
		n, err := windows.GetLongPathName(ptr, &buf[0], uint32(len(buf)))
		if err != nil {
			return "", err
		}
		if n == 0 {
			return "", errors.New("get long path name: empty result")
		}
		if int(n) < len(buf) {
			return windows.UTF16ToString(buf[:n]), nil
		}
		// A short buffer reports the required size, terminator included.
		buf = make([]uint16, n)
	}
}
