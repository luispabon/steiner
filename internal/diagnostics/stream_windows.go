//go:build windows

package diagnostics

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
)

// openStreamFile opens the active stream for append through os.Root, which opens
// with FILE_SHARE_DELETE. A plain os.OpenFile handle instead refuses every later
// rotation or retention rename of the stream while a peer holds it open.
func openStreamFile(path string) (*os.File, error) {
	target, err := streamOpenTarget(path)
	if err != nil {
		return nil, fmt.Errorf("open diagnostics stream: %w", err)
	}
	root, err := os.OpenRoot(filepath.Dir(target))
	if err != nil {
		return nil, fmt.Errorf("open diagnostics stream: %w", err)
	}
	defer func() {
		// Best-effort: the stream file holds its own handle.
		_ = root.Close()
	}()
	file, err := root.OpenFile(filepath.Base(target), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return nil, fmt.Errorf("open diagnostics stream: %w", err)
	}
	if err := file.Chmod(0o600); err != nil {
		_ = file.Close()
		return nil, fmt.Errorf("secure diagnostics stream: %w", err)
	}
	return file, nil
}

// streamOpenTarget returns the path to open through a root. os.Root refuses a
// symlink whose target is absolute or leaves the root, while os.OpenFile
// followed it, so an existing link is resolved first. A dangling link is
// resolved from its own target so the open still creates it.
func streamOpenTarget(path string) (string, error) {
	if resolved, err := filepath.EvalSymlinks(path); err == nil {
		return resolved, nil
	} else if !errors.Is(err, fs.ErrNotExist) {
		return "", err
	}
	// A path that does not exist has no link to follow; a dangling one does.
	info, err := os.Lstat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return path, nil
	}
	if err != nil {
		return "", err
	}
	if info.Mode()&os.ModeSymlink == 0 {
		return path, nil
	}
	dest, err := os.Readlink(path)
	if err != nil {
		return "", err
	}
	if !filepath.IsAbs(dest) {
		dest = filepath.Join(filepath.Dir(path), dest)
	}
	return dest, nil
}

// replaceStream replaces path with tmpPath using Root.Rename, which asks for
// POSIX-semantics replacement: a plain rename fails while a share-delete peer
// holds the target open, POSIX semantics succeeds, and the peer detects the
// replacement with os.SameFile and reopens. A filesystem without POSIX rename
// support falls back to the plain rename and can still refuse. Tests replace it
// to inject a failed replacement.
var replaceStream = func(tmpPath, path string) error {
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
