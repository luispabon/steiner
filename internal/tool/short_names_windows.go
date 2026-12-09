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
	expanded, err := expandShortNamesErr(path)
	if err != nil {
		return path
	}
	return expanded
}

// expandShortNamesErr is expandShortNames with lookup failures reported. A
// missing path component is not an error; a failed lookup is, so callers that
// must not silently treat an alias as a separate path can fail.
func expandShortNamesErr(path string) (string, error) {
	// Generated 8.3 names always contain "~N", and a long name containing "~"
	// costs only one wasted call below.
	if !strings.Contains(path, "~") {
		return path, nil
	}
	expanded, err := resolveExistingAncestor(path, longPathNameFn)
	if err != nil {
		return "", err
	}
	return filepath.Clean(expanded), nil
}

// longPathNameFn resolves an existing path to its long form. Tests replace it
// to force a lookup failure.
var longPathNameFn = longPathName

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
