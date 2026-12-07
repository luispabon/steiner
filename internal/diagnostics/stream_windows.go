//go:build windows

package diagnostics

import (
	"fmt"
	"os"
	"path/filepath"
	"syscall"
)

// streamFileAccess is the access package syscall requests for
// O_WRONLY|O_APPEND without O_TRUNC: append data plus the attribute and
// synchronisation rights GENERIC_WRITE grants, except FILE_WRITE_DATA. Package
// syscall does not export FILE_WRITE_EA, so its value is spelled out.
const streamFileAccess = syscall.FILE_APPEND_DATA |
	syscall.FILE_WRITE_ATTRIBUTES |
	0x10 | // FILE_WRITE_EA
	syscall.STANDARD_RIGHTS_WRITE |
	syscall.SYNCHRONIZE

// openStreamFile opens the active stream for append. CreateFile shares read,
// write and delete, so a peer holding the stream open does not block a later
// rotation or retention replacement of it, and it resolves symlinks in path in
// the kernel, as os.OpenFile does.
func openStreamFile(path string) (*os.File, error) {
	handle, err := createStreamFile(path)
	if err != nil {
		return nil, fmt.Errorf("open diagnostics stream: %w", err)
	}
	file := os.NewFile(uintptr(handle), path)
	if err := file.Chmod(0o600); err != nil {
		_ = file.Close()
		return nil, fmt.Errorf("secure diagnostics stream: %w", err)
	}
	return file, nil
}

// createStreamFile opens path for append, sharing read, write and delete. The
// creation and attribute arguments match syscall.Open for
// os.O_CREATE|os.O_WRONLY|os.O_APPEND.
func createStreamFile(path string) (syscall.Handle, error) {
	name, err := syscall.UTF16PtrFromString(path)
	if err != nil {
		return syscall.InvalidHandle, &os.PathError{Op: "open", Path: path, Err: err}
	}
	handle, err := syscall.CreateFile(
		name,
		streamFileAccess,
		syscall.FILE_SHARE_READ|syscall.FILE_SHARE_WRITE|syscall.FILE_SHARE_DELETE,
		nil,
		syscall.OPEN_ALWAYS,
		syscall.FILE_ATTRIBUTE_NORMAL,
		0,
	)
	if err != nil {
		return syscall.InvalidHandle, &os.PathError{Op: "open", Path: path, Err: err}
	}
	return handle, nil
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
