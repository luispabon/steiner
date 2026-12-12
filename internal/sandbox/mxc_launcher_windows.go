//go:build windows

package sandbox

import (
	"errors"
	"fmt"
	"os"
	"unsafe"

	"golang.org/x/sys/windows"
)

// mxcLauncherDeps returns the Windows adapters for the protected launch
// staging core: directory and file holds over native handles, and Authenticode
// verification through the held launcher handle. The cache directory, running
// executable, and embedded payload keep their platform defaults.
func mxcLauncherDeps() launcherDeps {
	return launcherDeps{
		HoldDir:         holdMXCWindowsDir,
		OpenHeld:        openMXCHeldFile,
		VerifySignature: verifyMXCAuthenticode,
	}
}

// mxcWindowsHeldDir is a protected directory held open for the session. It
// shares read and write but not delete, so no other handle can rename, replace
// or remove the directory while the session runs. Path keeps the original
// absolute launch spelling; later operations must use it rather than re-resolve
// the path.
type mxcWindowsHeldDir struct {
	path   string
	handle windows.Handle
}

// Path returns the absolute launch path the directory was held by.
func (h *mxcWindowsHeldDir) Path() string { return h.path }

// Close releases the directory handle. It is idempotent.
func (h *mxcWindowsHeldDir) Close() error {
	handle := h.handle
	h.handle = 0
	if handle == 0 || handle == windows.InvalidHandle {
		return nil
	}
	if err := windows.CloseHandle(handle); err != nil {
		return fmt.Errorf("close %s: %w", h.path, err)
	}
	return nil
}

// holdMXCWindowsDir opens an existing directory and keeps its handle for the
// session. FILE_FLAG_OPEN_REPARSE_POINT opens the object the caller spelled
// instead of following it, so a junction or symlink is refused rather than
// impersonating the protected directory, and FILE_FLAG_BACKUP_SEMANTICS is
// what lets a directory be opened at all. The handle shares read and write but
// not DELETE, which is what keeps the directory from being renamed or removed
// under a running session. It asks for list-directory access as well as
// read-attribute access because Windows only applies data-access share checks,
// so the delete sharing violation would never be raised for an
// attribute-only handle.
func holdMXCWindowsDir(path string) (heldFile, error) {
	handle, err := mxcOpenHeldHandle(path, windows.FILE_READ_ATTRIBUTES|windows.FILE_LIST_DIRECTORY,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE,
		windows.FILE_FLAG_BACKUP_SEMANTICS|windows.FILE_FLAG_OPEN_REPARSE_POINT)
	if err != nil {
		return nil, err
	}
	info, err := mxcInspectHeld(path, handle)
	if err != nil {
		_ = windows.CloseHandle(handle)
		return nil, err
	}
	if info.FileAttributes&windows.FILE_ATTRIBUTE_DIRECTORY == 0 {
		_ = windows.CloseHandle(handle)
		return nil, fmt.Errorf("%w: protected path %s is not a directory", ErrSandboxIntegrity, path)
	}
	return &mxcWindowsHeldDir{path: path, handle: handle}, nil
}

// mxcWindowsHeldFile is a protected file held open for the session. The native
// handle stays open behind the *os.File that owns its lifetime, so Authenticode
// verification and every read run against the file the caller opened rather
// than a path that could be repointed after the checks.
type mxcWindowsHeldFile struct {
	path   string
	handle windows.Handle
	file   *os.File
	size   int64
}

// Path returns the absolute launch path the file was held by.
func (h *mxcWindowsHeldFile) Path() string { return h.path }

// ReadAt reads through the held handle at the given offset.
func (h *mxcWindowsHeldFile) ReadAt(p []byte, off int64) (int, error) { return h.file.ReadAt(p, off) }

// Size returns the file size reported by the held handle.
func (h *mxcWindowsHeldFile) Size() int64 { return h.size }

// Close releases the file handle. It is idempotent, and further verification
// attempts are refused because the retained handle is cleared.
func (h *mxcWindowsHeldFile) Close() error {
	if h.handle == 0 {
		return nil
	}
	h.handle = 0
	if err := h.file.Close(); err != nil {
		return fmt.Errorf("close %s: %w", h.path, err)
	}
	return nil
}

// openMXCHeldFile opens an existing protected file and returns a hold that
// reads and closes it. It requests GENERIC_READ, shares read only, and opens
// the object the caller spelled: while the hold lives nothing can write,
// rename, replace or delete that file, and a reparse point, a directory, or a
// file with an extra hard link is refused instead of being verified in place of
// the pinned launcher. FILE_FLAG_BACKUP_SEMANTICS is what lets the same handle
// open a directory so the shape check can refuse it rather than failing with a
// permission error that would hide a directory standing in for the launcher.
func openMXCHeldFile(path string) (heldReadableFile, error) {
	handle, err := mxcOpenHeldHandle(path, windows.GENERIC_READ, windows.FILE_SHARE_READ,
		windows.FILE_FLAG_BACKUP_SEMANTICS|windows.FILE_FLAG_OPEN_REPARSE_POINT)
	if err != nil {
		return nil, err
	}
	info, err := mxcInspectHeld(path, handle)
	if err != nil {
		_ = windows.CloseHandle(handle)
		return nil, err
	}
	if info.FileAttributes&windows.FILE_ATTRIBUTE_DIRECTORY != 0 {
		_ = windows.CloseHandle(handle)
		return nil, fmt.Errorf("%w: protected file %s is a directory", ErrSandboxIntegrity, path)
	}
	if info.NumberOfLinks != 1 {
		_ = windows.CloseHandle(handle)
		return nil, fmt.Errorf("%w: protected file %s has %d hard links", ErrSandboxIntegrity, path, info.NumberOfLinks)
	}
	size := int64(info.FileSizeHigh)<<32 | int64(info.FileSizeLow)
	return &mxcWindowsHeldFile{path: path, handle: handle, file: os.NewFile(uintptr(handle), path), size: size}, nil
}

// mxcOpenHeldHandle opens an existing object without following a reparse point
// and requires the handle's final DOS path to name the same object as the
// requested path. Both sides are compared on a case folded, separator-normalized
// key after the requested path is expanded to its long spelling, so case, slash
// and an 8.3 short name of that same object all compare equal, while a junction
// target or any other spelling that names a different object does not. Genuine
// absence keeps its missing classification; every other creation failure is
// reported as it is so the caller never mistakes a refused handle for a stale
// cache entry.
func mxcOpenHeldHandle(path string, access, share, flags uint32) (windows.Handle, error) {
	if _, err := precheckMXCWindowsPath(path); err != nil {
		return 0, fmt.Errorf("hold protected path %q: %w", path, err)
	}
	pathp, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return 0, fmt.Errorf("encode path %q: %w", path, err)
	}
	handle, err := windows.CreateFile(pathp, access, share, nil, windows.OPEN_EXISTING, flags, 0)
	if err != nil {
		return 0, fmt.Errorf("open protected path %s: %w", path, err)
	}
	final, err := mxcFinalPath(handle)
	if err != nil {
		_ = windows.CloseHandle(handle)
		return 0, fmt.Errorf("%w: %w", ErrSandboxIntegrity, err)
	}
	match, err := mxcHeldPathMatches(final, path, mxcLongPathSpelling)
	if err != nil {
		_ = windows.CloseHandle(handle)
		return 0, fmt.Errorf("%w: %w", ErrSandboxIntegrity, err)
	}
	if !match {
		_ = windows.CloseHandle(handle)
		return 0, fmt.Errorf("%w: protected path %s opened as %s", ErrSandboxIntegrity, path, final)
	}
	return handle, nil
}

// mxcLongPathSpelling expands an existing path's 8.3 short names to the long
// names the file system records, which is the spelling a handle reports for the
// object it holds. It expands names only: it does not follow a reparse point,
// so a junction or symlink keeps the spelling it was given and still differs
// from the final path of the object behind it.
func mxcLongPathSpelling(path string) (string, error) {
	pathp, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return "", fmt.Errorf("encode path %q: %w", path, err)
	}
	buf := make([]uint16, windows.MAX_PATH)
	for {
		n, err := windows.GetLongPathName(pathp, &buf[0], uint32(len(buf)))
		if err != nil {
			return "", fmt.Errorf("long path of %s: %w", path, err)
		}
		if int(n) <= len(buf) {
			return windows.UTF16ToString(buf[:n]), nil
		}
		// A short buffer reports the required size instead of truncating.
		buf = make([]uint16, n)
	}
}

// mxcInspectHeld classifies the object behind a held handle. A reparse point
// is always refused: the hold must be the object the caller spelled, never a
// link to another location.
func mxcInspectHeld(path string, handle windows.Handle) (windows.ByHandleFileInformation, error) {
	var info windows.ByHandleFileInformation
	if err := windows.GetFileInformationByHandle(handle, &info); err != nil {
		return windows.ByHandleFileInformation{}, fmt.Errorf("%w: inspect protected path %s: %w", ErrSandboxIntegrity, path, err)
	}
	if info.FileAttributes&windows.FILE_ATTRIBUTE_REPARSE_POINT != 0 {
		return windows.ByHandleFileInformation{}, fmt.Errorf("%w: protected path %s is a reparse point", ErrSandboxIntegrity, path)
	}
	return info, nil
}

// verifyMXCAuthenticode verifies the Authenticode signature of the exact file
// the hold opened. It type-asserts the native hold so verification always runs
// through the retained handle and a substituted or foreign hold fails instead
// of verifying some other file.
func verifyMXCAuthenticode(held heldReadableFile) error {
	file, ok := held.(*mxcWindowsHeldFile)
	if !ok || file == nil || file.handle == 0 || file.handle == windows.InvalidHandle {
		return fmt.Errorf("%w: Authenticode verification needs a held Windows file handle, got %T", ErrSandboxIntegrity, held)
	}
	if err := mxcVerifyAuthenticode(file.handle, file.path); err != nil {
		return fmt.Errorf("%w: Authenticode verification of %s failed: %w", ErrSandboxIntegrity, file.path, err)
	}
	return nil
}

// mxcVerifyAuthenticode runs the generic Authenticode policy over an open file
// handle: no UI, WTD_REVOKE_NONE so no revocation endpoint is consulted, and
// WTD_CACHE_ONLY_URL_RETRIEVAL so any chain or CTL retrieval is served from the
// local cache. Together they make startup verification offline: it never needs
// network access, and it never falls back to publishing a URL. A signature
// failure, an unsigned file, or an unsupported platform policy is returned as
// an error; verification is never skipped or downgraded. WinVerifyTrust
// allocates state for the verify action, so the close state action always runs
// to release it.
func mxcVerifyAuthenticode(handle windows.Handle, path string) error {
	pathp, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return fmt.Errorf("encode path %q: %w", path, err)
	}
	fileInfo := windows.WinTrustFileInfo{
		Size:     uint32(unsafe.Sizeof(windows.WinTrustFileInfo{})),
		FilePath: pathp,
		File:     handle,
	}
	data := windows.WinTrustData{
		Size:                            uint32(unsafe.Sizeof(windows.WinTrustData{})),
		UIChoice:                        windows.WTD_UI_NONE,
		RevocationChecks:                windows.WTD_REVOKE_NONE,
		ProvFlags:                       windows.WTD_CACHE_ONLY_URL_RETRIEVAL,
		UnionChoice:                     windows.WTD_CHOICE_FILE,
		FileOrCatalogOrBlobOrSgnrOrCert: unsafe.Pointer(&fileInfo),
		StateAction:                     windows.WTD_STATEACTION_VERIFY,
	}
	verifyErr := windows.WinVerifyTrustEx(windows.InvalidHWND, &windows.WINTRUST_ACTION_GENERIC_VERIFY_V2, &data)
	data.StateAction = windows.WTD_STATEACTION_CLOSE
	closeErr := windows.WinVerifyTrustEx(windows.InvalidHWND, &windows.WINTRUST_ACTION_GENERIC_VERIFY_V2, &data)
	if verifyErr != nil {
		return errors.Join(verifyErr, closeErr)
	}
	if closeErr != nil {
		return fmt.Errorf("release Authenticode verification state: %w", closeErr)
	}
	return nil
}
