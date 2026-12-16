//go:build windows

package sandbox

import (
	"fmt"
	"os"
	"strings"

	"golang.org/x/sys/windows"
)

// tmpDirOwnerAccess is the access the session requests for the tmp directory
// handle: list the directory and read its attributes, which is all the identity
// checks need.
const tmpDirOwnerAccess = windows.FILE_LIST_DIRECTORY | windows.FILE_READ_ATTRIBUTES

// openTmpDirOwner opens dir itself, not a file inside it, with backup semantics
// so a directory can be opened at all, and shares READ and WRITE while
// withholding DELETE: no other process, sandboxed or not, can delete, rename or
// replace the directory while the session holds it. Closing the handle releases
// that hold.
func openTmpDirOwner(dir string) (*os.File, error) {
	pathp, err := windows.UTF16PtrFromString(dir)
	if err != nil {
		return nil, fmt.Errorf("open sandbox tmp dir: %w", err)
	}
	handle, err := windows.CreateFile(pathp, tmpDirOwnerAccess, windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE, nil, windows.OPEN_EXISTING, windows.FILE_FLAG_BACKUP_SEMANTICS, 0)
	if err != nil {
		return nil, fmt.Errorf("open sandbox tmp dir: %w", err)
	}
	return os.NewFile(uintptr(handle), dir), nil
}

// resolveTmpDirParentPath returns the final path of the existing sandbox tmp
// parent through a directory handle, so every alias of one parent (a junction,
// another case spelling, an 8.3 short name) hashes to the same lock key. The
// handle is opened read-only and shared read/write/delete, so resolving never
// blocks a session. step-4's held parent handle can replace this later without
// changing tmpLockPaths' resolve seam.
func resolveTmpDirParentPath(path string) (string, error) {
	pathp, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return "", fmt.Errorf("open sandbox tmp parent: %w", err)
	}
	handle, err := windows.CreateFile(pathp, windows.FILE_READ_ATTRIBUTES, windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE, nil, windows.OPEN_EXISTING, windows.FILE_FLAG_BACKUP_SEMANTICS, 0)
	if err != nil {
		return "", fmt.Errorf("open sandbox tmp parent: %w", err)
	}
	defer func() { _ = windows.CloseHandle(handle) }()
	final, err := windowsFinalPath(handle)
	if err != nil {
		return "", fmt.Errorf("resolve sandbox tmp parent: %w", err)
	}
	return final, nil
}

// windowsFinalPath returns the final path of an open handle.
// GetFinalPathNameByHandle normalises the path, so short names and reparse
// points report the long target path; the \?\ prefix it adds for DOS volume
// paths is dropped.
func windowsFinalPath(handle windows.Handle) (string, error) {
	buf := make([]uint16, windows.MAX_PATH)
	for {
		n, err := windows.GetFinalPathNameByHandle(handle, &buf[0], uint32(len(buf)), 0)
		if err != nil {
			return "", err
		}
		if int(n) <= len(buf) {
			return trimWindowsFinalPathPrefix(windows.UTF16ToString(buf[:n])), nil
		}
		// A short buffer reports the required size instead of truncating.
		buf = make([]uint16, n)
	}
}

// trimWindowsFinalPathPrefix strips the \?\ prefix, and its UNC form, that
// GetFinalPathNameByHandle reports for DOS volume paths.
func trimWindowsFinalPathPrefix(path string) string {
	if rest, ok := strings.CutPrefix(path, `\\?\UNC\`); ok {
		return `\\` + rest
	}
	return strings.TrimPrefix(path, `\\?\`)
}
