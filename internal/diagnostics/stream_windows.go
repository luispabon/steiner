//go:build windows

package diagnostics

import (
	"fmt"
	"os"
	"path/filepath"
)

// openStreamFile opens the active stream for append through os.Root, which opens
// with FILE_SHARE_DELETE. A plain os.OpenFile handle instead refuses every later
// rotation or retention rename of the stream while a peer holds it open.
func openStreamFile(path string) (*os.File, error) {
	root, err := os.OpenRoot(filepath.Dir(path))
	if err != nil {
		return nil, fmt.Errorf("open diagnostics stream: %w", err)
	}
	defer func() {
		// Best-effort: the returned descriptor keeps the root alive.
		_ = root.Close()
	}()
	file, err := root.OpenFile(filepath.Base(path), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return nil, fmt.Errorf("open diagnostics stream: %w", err)
	}
	if err := file.Chmod(0o600); err != nil {
		_ = file.Close()
		return nil, fmt.Errorf("secure diagnostics stream: %w", err)
	}
	return file, nil
}

// replaceStream replaces path with tmpPath using Root.Rename, which asks for
// POSIX-semantics replacement: a plain rename fails while a share-delete peer
// holds the target open, POSIX semantics succeeds, and the peer detects the
// replacement with os.SameFile and reopens. A filesystem without POSIX rename
// support falls back to the plain rename and can still refuse.
func replaceStream(tmpPath, path string) error {
	root, err := os.OpenRoot(filepath.Dir(path))
	if err != nil {
		return err
	}
	defer func() {
		// Best-effort: the rename has already run.
		_ = root.Close()
	}()
	return root.Rename(filepath.Base(tmpPath), filepath.Base(path))
}
