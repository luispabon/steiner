//go:build windows

package fixtureserver

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
)

// WriteWrapper hard-links or copies the executable at exe to dir/name.exe and
// returns its path plus envVar=1, which callers must add to the helper's
// environment. Windows cannot run a shell script that re-execs the test binary,
// so the binary itself is linked or copied and the returned environment makes
// TestMain call Main instead of running tests.
//
// The link runs the same image without writing tens of megabytes per wrapper.
// A filesystem that refuses hard links, such as one on another volume, gets a
// copy instead. Both are created exclusively, unlike the Unix script, so a stale
// file at the destination is an error rather than being overwritten. If the copy
// or its close fails, the partial file is removed; a removal failure is joined
// into the returned error. Unlike the Unix script, the race runtime's exit sleep
// is left alone: the Windows CI job does not run the race detector.
func WriteWrapper(dir, name, envVar, exe string) (string, []string, error) {
	path := filepath.Join(dir, name+".exe")
	if err := os.Link(exe, path); err == nil {
		return path, []string{envVar + "=1"}, nil
	}
	return copyWrapper(path, envVar, exe)
}

// copyWrapper copies exe to path, which must not exist, and returns the copy's
// path plus envVar=1. It reports the failure to create the destination, so a
// destination left over from an earlier wrapper is an error.
func copyWrapper(path, envVar, exe string) (string, []string, error) {
	src, err := os.Open(exe)
	if err != nil {
		return "", nil, fmt.Errorf("open executable: %w", err)
	}
	// Close error intentionally ignored: the source handle is read-only, so a
	// failure cannot change the bytes already copied.
	defer func() { _ = src.Close() }()

	dst, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o755) //nolint:gosec // wrapper must be executable
	if err != nil {
		return "", nil, fmt.Errorf("create wrapper: %w", err)
	}
	if _, err := io.Copy(dst, src); err != nil {
		return "", nil, discardPartialWrapper(path, dst, fmt.Errorf("copy wrapper: %w", err))
	}
	if err := dst.Close(); err != nil {
		return "", nil, discardPartialWrapper(path, nil, fmt.Errorf("close wrapper: %w", err))
	}
	return path, []string{envVar + "=1"}, nil
}

// discardPartialWrapper removes a partially written wrapper and joins its
// close and removal errors into cause, so a file left on disk is reported
// rather than hidden by the original failure.
func discardPartialWrapper(path string, file *os.File, cause error) error {
	errs := []error{cause}
	if file != nil {
		if err := file.Close(); err != nil {
			errs = append(errs, fmt.Errorf("close partial wrapper: %w", err))
		}
	}
	if err := os.Remove(path); err != nil {
		errs = append(errs, fmt.Errorf("remove partial wrapper: %w", err))
	}
	return errors.Join(errs...)
}
