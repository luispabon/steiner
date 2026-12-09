//go:build windows

package diagnostics

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
)

// maxPathWithoutPrefix is the absolute-path length from which a Windows path
// needs the \\?\ prefix; os.OpenFile applies the same conversion before opening.
const maxPathWithoutPrefix = 248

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
	name, err := extendedLengthPath(path)
	if err != nil {
		return syscall.InvalidHandle, &os.PathError{Op: "open", Path: path, Err: err}
	}
	namep, err := syscall.UTF16PtrFromString(name)
	if err != nil {
		return syscall.InvalidHandle, &os.PathError{Op: "open", Path: path, Err: err}
	}
	handle, err := syscall.CreateFile(
		namep,
		streamFileAccess,
		syscall.FILE_SHARE_READ|syscall.FILE_SHARE_WRITE|syscall.FILE_SHARE_DELETE,
		nil,
		syscall.OPEN_ALWAYS,
		syscall.FILE_ATTRIBUTE_NORMAL,
		0,
	)
	if err != nil {
		// CreateFile reports access denied for a directory opened for writing;
		// syscall.Open maps that to EISDIR, and the converted name inspects the
		// same file CreateFile tried.
		if errors.Is(err, syscall.ERROR_ACCESS_DENIED) {
			if attrs, attrErr := syscall.GetFileAttributes(namep); attrErr == nil && attrs&syscall.FILE_ATTRIBUTE_DIRECTORY != 0 {
				err = syscall.EISDIR
			}
		}
		return syscall.InvalidHandle, &os.PathError{Op: "open", Path: path, Err: err}
	}
	return handle, nil
}

// extendedLengthPath converts path for CreateFile beyond MAX_PATH, as
// os.OpenFile does before calling the same API: a path already carrying an
// extended, device or NT prefix passes through, a path whose absolute form is
// short is returned unchanged, and a long one is prefixed with \\?\ or
// \\?\UNC\ (syscall.FullPath also folds . and .. lexically).
func extendedLengthPath(path string) (string, error) {
	if hasWindowsPathPrefix(path) {
		return path, nil
	}
	absolute, err := syscall.FullPath(path)
	if err != nil {
		return "", err
	}
	if len(absolute) < maxPathWithoutPrefix {
		return path, nil
	}
	if strings.HasPrefix(absolute, `\\`) {
		return `\\?\UNC\` + absolute[2:], nil
	}
	return `\\?\` + absolute, nil
}

// hasWindowsPathPrefix reports whether path already names an extended, device
// or NT object path, which CreateFile must receive unchanged. Extended and
// device forms accept either separator at positions 0, 1 and 3, as os.OpenFile
// does.
func hasWindowsPathPrefix(path string) bool {
	if len(path) < 4 {
		return false
	}
	separator := func(b byte) bool { return b == '\\' || b == '/' }
	if separator(path[0]) && separator(path[1]) && (path[2] == '?' || path[2] == '.') && separator(path[3]) {
		return true
	}
	return separator(path[0]) && path[1] == '?' && path[2] == '?' && separator(path[3])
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
