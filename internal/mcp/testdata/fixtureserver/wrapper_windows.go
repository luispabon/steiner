//go:build windows

package fixtureserver

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
)

// WriteWrapper copies the executable at exe to dir/name.exe and returns the
// copy's path plus envVar=1, which callers must add to the helper's
// environment. Windows cannot run a copied shell script that re-execs the test
// binary, so the binary itself is copied and the returned environment makes
// TestMain call Main instead of running tests. The destination is created
// exclusively and removed again if the copy fails, so a failed call leaves no
// partial artifact.
func WriteWrapper(dir, name, envVar, exe string) (string, []string, error) {
	src, err := os.Open(exe)
	if err != nil {
		return "", nil, fmt.Errorf("open executable: %w", err)
	}
	defer func() { _ = src.Close() }() // read-only handle; close errors carry no signal

	path := filepath.Join(dir, name+".exe")
	dst, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o755) //nolint:gosec // wrapper must be executable
	if err != nil {
		return "", nil, fmt.Errorf("create wrapper: %w", err)
	}
	if _, err := io.Copy(dst, src); err != nil {
		_ = dst.Close()
		_ = os.Remove(path)
		return "", nil, fmt.Errorf("copy wrapper: %w", err)
	}
	if err := dst.Close(); err != nil {
		_ = os.Remove(path)
		return "", nil, fmt.Errorf("close wrapper: %w", err)
	}
	return path, []string{envVar + "=1"}, nil
}
