//go:build windows

package sandbox

import (
	"errors"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
	"unsafe"

	"golang.org/x/sys/windows"
)

// selftestFixturesAttest reports that the Windows fixture can bind its created
// object to the handle the host verifies and later deletes through.
func selftestFixturesAttest() bool { return true }

// selftestCreateAttested creates the fixture target with CREATE_NEW and write
// access, sharing read, write and delete. The delete share is what lets the host
// open the same object with DELETE access while this handle is still live; Go's
// os.OpenFile would withhold it and could not be used for the handshake.
func selftestCreateAttested(path string) (*os.File, error) {
	pathp, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return nil, &os.PathError{Op: "open", Path: path, Err: err}
	}
	handle, err := windows.CreateFile(pathp, windows.GENERIC_WRITE,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE,
		nil, windows.CREATE_NEW, windows.FILE_ATTRIBUTE_NORMAL, 0)
	if err != nil {
		return nil, &os.PathError{Op: "open", Path: path, Err: err}
	}
	return os.NewFile(uintptr(handle), path), nil
}

// selftestAttestObject reports the identity of the object the live fixture
// handle names on one framed stderr line. A filesystem that reports no object
// index has no identity to bind, so the fixture fails the handshake instead of
// letting the host assert one.
func selftestAttestObject(stderr io.Writer, token string, file *os.File) error {
	identity, err := mxcSealIdentityOf(windows.Handle(file.Fd()))
	if err != nil {
		return fmt.Errorf("identify the created fixture object: %w", err)
	}
	if identity.fileIndexHi == 0 && identity.fileIndexLo == 0 {
		return errors.New("the filesystem reported no stable object identity for the fixture file")
	}
	line := selftestAttestFramePrefix + token + selftestAttestFileField + identity.String() + "\n"
	if _, err := io.WriteString(stderr, line); err != nil {
		return fmt.Errorf("attest the created fixture object: %w", err)
	}
	return nil
}

// selftestWindowsFixtureHold is the fixture object the host verified and keeps
// open from attestation until cleanup. Only this handle's object is deleted.
type selftestWindowsFixtureHold struct {
	handle   windows.Handle
	path     string
	identity mxcSealIdentity
}

// holdSelftestFixture opens the probe at path for deletion without following a
// reparse point, requires a single-link regular file, and checks the object
// identity the fixture attested. The handle is kept open, so the object cannot
// be replaced before the self-test disposes of it through that same handle.
func holdSelftestFixture(path, attested string) (selftestFixtureHold, error) {
	want, err := selftestParseIdentity(attested)
	if err != nil {
		return nil, err
	}
	pathp, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return nil, fmt.Errorf("encode probe path %q: %w", path, err)
	}
	handle, err := windows.CreateFile(pathp, windows.DELETE|windows.FILE_READ_ATTRIBUTES,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE, nil,
		windows.OPEN_EXISTING, windows.FILE_FLAG_OPEN_REPARSE_POINT, 0)
	if err != nil {
		return nil, fmt.Errorf("open attested fixture object %q: %w", path, err)
	}
	var info windows.ByHandleFileInformation
	if err := windows.GetFileInformationByHandle(handle, &info); err != nil {
		return nil, errors.Join(fmt.Errorf("inspect attested fixture object %q: %w", path, err), windows.CloseHandle(handle))
	}
	switch {
	case info.FileAttributes&windows.FILE_ATTRIBUTE_REPARSE_POINT != 0:
		return nil, errors.Join(fmt.Errorf("attested fixture object %q is a reparse point", path), windows.CloseHandle(handle))
	case info.FileAttributes&windows.FILE_ATTRIBUTE_DIRECTORY != 0:
		return nil, errors.Join(fmt.Errorf("attested fixture object %q is a directory", path), windows.CloseHandle(handle))
	case info.NumberOfLinks != 1:
		return nil, errors.Join(fmt.Errorf("attested fixture object %q has %d links, want 1", path, info.NumberOfLinks), windows.CloseHandle(handle))
	}
	got, err := mxcSealIdentityOf(handle)
	if err != nil {
		return nil, errors.Join(fmt.Errorf("identify attested fixture object %q: %w", path, err), windows.CloseHandle(handle))
	}
	if got.fileIndexHi == 0 && got.fileIndexLo == 0 {
		return nil, errors.Join(fmt.Errorf("attested fixture object %q has no usable object identity", path), windows.CloseHandle(handle))
	}
	if got != want {
		return nil, errors.Join(fmt.Errorf("attested fixture object %q is now file %s, not the attested %s", path, got, want), windows.CloseHandle(handle))
	}
	return &selftestWindowsFixtureHold{handle: handle, path: path, identity: want}, nil
}

// Remove marks the verified object for deletion and closes the handle, so the
// entry disappears when that handle closes. A name that now holds another file
// is reported and left in place; there is no path-based fallback.
func (h *selftestWindowsFixtureHold) Remove() error {
	if h == nil || h.handle == 0 || h.handle == windows.InvalidHandle {
		return errors.New("the verified fixture object is already released")
	}
	handle := h.handle
	h.handle = windows.InvalidHandle
	var removeErr error
	got, err := mxcSealIdentityOf(handle)
	switch {
	case err != nil:
		removeErr = fmt.Errorf("inspect the verified fixture object %q before removal: %w", h.path, err)
	case got != h.identity:
		removeErr = fmt.Errorf("the verified fixture object %q is now file %s, not the attested %s; left in place", h.path, got, h.identity)
	default:
		disposition := mxcSealDisposition{DeleteFile: 1}
		if err := windows.SetFileInformationByHandle(handle, windows.FileDispositionInfo,
			(*byte)(unsafe.Pointer(&disposition)), uint32(unsafe.Sizeof(disposition))); err != nil {
			removeErr = fmt.Errorf("mark the verified fixture object %q for deletion: %w", h.path, err)
		}
	}
	if err := windows.CloseHandle(handle); err != nil {
		return errors.Join(removeErr, fmt.Errorf("close the verified fixture object %q: %w", h.path, err))
	}
	return removeErr
}

// selftestParseIdentity parses the identity the fixture attested. Only the
// canonical lowercase spelling is accepted, so the host compares exactly the
// volume-qualified pair the fixture reported.
func selftestParseIdentity(text string) (mxcSealIdentity, error) {
	volume, index, ok := strings.Cut(text, ":")
	if !ok || len(volume) != 8 || len(index) != 16 {
		return mxcSealIdentity{}, fmt.Errorf("attested identity %q is not <8 hex>:<16 hex>", text)
	}
	serial, err := strconv.ParseUint(volume, 16, 32)
	if err != nil {
		return mxcSealIdentity{}, fmt.Errorf("attested identity %q: %w", text, err)
	}
	hi, err := strconv.ParseUint(index[:8], 16, 32)
	if err != nil {
		return mxcSealIdentity{}, fmt.Errorf("attested identity %q: %w", text, err)
	}
	lo, err := strconv.ParseUint(index[8:], 16, 32)
	if err != nil {
		return mxcSealIdentity{}, fmt.Errorf("attested identity %q: %w", text, err)
	}
	identity := mxcSealIdentity{volumeSerial: uint32(serial), fileIndexHi: uint32(hi), fileIndexLo: uint32(lo)}
	if identity.String() != text {
		return mxcSealIdentity{}, fmt.Errorf("attested identity %q is not canonical", text)
	}
	if identity.fileIndexHi == 0 && identity.fileIndexLo == 0 {
		return mxcSealIdentity{}, fmt.Errorf("attested identity %q has no object index", text)
	}
	return identity, nil
}
