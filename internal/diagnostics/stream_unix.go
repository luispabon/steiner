//go:build !windows

package diagnostics

import (
	"fmt"
	"os"
)

// openStreamFile opens the active stream for append. Unix has no sharing modes,
// so a peer that keeps the stream open never blocks a later rename of it.
func openStreamFile(path string) (*os.File, error) {
	file, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return nil, fmt.Errorf("open diagnostics stream: %w", err)
	}
	if err := file.Chmod(0o600); err != nil {
		_ = file.Close()
		return nil, fmt.Errorf("secure diagnostics stream: %w", err)
	}
	return file, nil
}

// replaceStream replaces path with tmpPath. A Unix rename over a file another
// process holds open already replaces it.
func replaceStream(tmpPath, path string) error {
	return os.Rename(tmpPath, path)
}
