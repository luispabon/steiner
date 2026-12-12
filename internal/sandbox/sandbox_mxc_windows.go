//go:build windows

package sandbox

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"path/filepath"
	"sync"
	"unsafe"

	"golang.org/x/sys/windows"
)

// A sealed policy entry is a random 16 hex character name and a .json suffix in
// the caller's held run directory. A taken name gets a fresh name instead of
// adopting an entry another attempt may have left.
const (
	mxcSealSuffix     = ".json"
	mxcSealNameLength = 16
	mxcSealAttempts   = 3
)

// mxcSealRandName returns the random name stem of a sealed policy entry. Tests
// replace it to force a name collision.
var mxcSealRandName = mxcSealRandomName

// mxcSealTestDuringWrite runs while the exclusive writer still holds the entry,
// so a test can prove nothing else can open, rewrite or rename it.
var mxcSealTestDuringWrite func(path string)

// mxcSealTestAfterWriterClose runs between the writer close and the read
// reopen, so a test can stand a replacement file where the sealed entry was.
var mxcSealTestAfterWriterClose func(path string)

// mxcSealIdentity is the identity of the file object a handle names: its volume
// serial number and file index. The pair stays fixed for the life of the file,
// so it tells the sealed entry apart from a file that replaced the same name.
type mxcSealIdentity struct {
	volumeSerial uint32
	fileIndexHi  uint32
	fileIndexLo  uint32
}

// String spells the identity for error text.
func (id mxcSealIdentity) String() string {
	return fmt.Sprintf("%08x:%08x%08x", id.volumeSerial, id.fileIndexHi, id.fileIndexLo)
}

// mxcSealDisposition is FILE_DISPOSITION_INFO: one BOOLEAN that marks the
// handle's file for deletion when its last handle closes.
type mxcSealDisposition struct {
	DeleteFile byte
}

// sealMXCPolicy writes policy into a fresh entry of the held run directory and
// returns its path, the hex SHA-256 of the policy, and the release that closes
// the retained read hold and removes that entry. Verification runs through the
// reopened hold: the entry must be the same file object the writer created and
// must hash to the policy, so a rewrite or a replacement fails the seal instead
// of being adopted. The returned release is idempotent and is the entry's only
// close and delete owner.
func sealMXCPolicy(runDir string, policy []byte) (path, digest string, release func() error, err error) {
	dir, err := mxcSealDir(runDir)
	if err != nil {
		return "", "", nil, err
	}
	digest = sha256Hex(policy)
	for range mxcSealAttempts {
		name, err := mxcSealRandName()
		if err != nil {
			return "", "", nil, fmt.Errorf("seal mxc policy: %w", err)
		}
		if err := mxcSealCheckName(name); err != nil {
			return "", "", nil, fmt.Errorf("seal mxc policy: %w", err)
		}
		path := filepath.Join(dir, name+mxcSealSuffix)
		identity, err := mxcSealWriteExclusive(path, policy)
		if err != nil {
			if errors.Is(err, windows.ERROR_FILE_EXISTS) || errors.Is(err, windows.ERROR_ALREADY_EXISTS) {
				// Only a taken name is retried; every other failure stands as it is.
				continue
			}
			return "", "", nil, err
		}
		held, err := mxcSealReopen(path, identity)
		if err != nil {
			return "", "", nil, err
		}
		if err := mxcSealVerifyHeld(held, path, identity, digest); err != nil {
			return "", "", nil, errors.Join(err, held.Close(), mxcSealRemoveOwned(path, identity))
		}
		return path, digest, mxcSealReleaser(held, path, identity), nil
	}
	return "", "", nil, fmt.Errorf("seal mxc policy in %s: name collision", dir)
}

// mxcSealDir validates the caller's held run directory spelling and returns the
// cleaned path entries are created under. The caller holds and has already
// resolved that directory; anything that is not an absolute DOS path could name
// a different directory here.
func mxcSealDir(runDir string) (string, error) {
	cleaned, err := precheckMXCWindowsPath(runDir)
	if err != nil {
		return "", fmt.Errorf("seal mxc policy: run directory %q: %w", runDir, err)
	}
	return cleaned, nil
}

// mxcSealRandomName returns a fresh 16 hex character name stem.
func mxcSealRandomName() (string, error) {
	var raw [mxcSealNameLength / 2]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", fmt.Errorf("read random bytes: %w", err)
	}
	return hex.EncodeToString(raw[:]), nil
}

// mxcSealCheckName refuses a name the seal cannot own unambiguously. The
// generator is in-process, so this only guards a changed generator.
func mxcSealCheckName(name string) error {
	if len(name) != mxcSealNameLength {
		return fmt.Errorf("sealed policy name %q is not %d characters", name, mxcSealNameLength)
	}
	if _, err := hex.DecodeString(name); err != nil {
		return fmt.Errorf("sealed policy name %q: %w", name, err)
	}
	return nil
}

// mxcSealWriteExclusive creates path with CREATE_NEW and writes policy through
// a writer no other handle can share: zero sharing keeps every other opener out,
// so nothing can rewrite, rename or delete the entry until that writer closes.
// The identity is read first, while only this handle can reach the entry, so
// every later failure can remove exactly this file.
func mxcSealWriteExclusive(path string, policy []byte) (mxcSealIdentity, error) {
	pathp, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return mxcSealIdentity{}, fmt.Errorf("encode sealed policy path %q: %w", path, err)
	}
	handle, err := windows.CreateFile(pathp, windows.GENERIC_WRITE, 0, nil,
		windows.CREATE_NEW, windows.FILE_ATTRIBUTE_NORMAL, 0)
	if err != nil {
		return mxcSealIdentity{}, fmt.Errorf("create sealed policy %s: %w", path, err)
	}
	identity, err := mxcSealIdentityOf(handle)
	if err != nil {
		// Without an identity there is nothing to prove ownership with, so the
		// entry is left behind rather than deleted by name.
		closeErr := windows.CloseHandle(handle)
		return mxcSealIdentity{}, errors.Join(fmt.Errorf("create sealed policy %s: %w", path, err), closeErr)
	}
	if err := mxcSealWriteAll(handle, policy); err != nil {
		return mxcSealIdentity{}, mxcSealDiscard(handle, path, identity, fmt.Errorf("write sealed policy %s: %w", path, err))
	}
	if err := windows.FlushFileBuffers(handle); err != nil {
		return mxcSealIdentity{}, mxcSealDiscard(handle, path, identity, fmt.Errorf("flush sealed policy %s: %w", path, err))
	}
	if hook := mxcSealTestDuringWrite; hook != nil {
		hook(path)
	}
	if err := windows.CloseHandle(handle); err != nil {
		return mxcSealIdentity{}, errors.Join(fmt.Errorf("close sealed policy writer %s: %w", path, err),
			mxcSealRemoveOwned(path, identity))
	}
	if hook := mxcSealTestAfterWriterClose; hook != nil {
		hook(path)
	}
	return identity, nil
}

// mxcSealWriteAll writes every byte of data to the handle, resuming after a
// short write.
func mxcSealWriteAll(handle windows.Handle, data []byte) error {
	for len(data) > 0 {
		var written uint32
		if err := windows.WriteFile(handle, data, &written, nil); err != nil {
			return err
		}
		if written == 0 {
			return errors.New("wrote no bytes")
		}
		data = data[written:]
	}
	return nil
}

// mxcSealDiscard closes the writer and removes the entry it created, keeping
// the original failure first.
func mxcSealDiscard(handle windows.Handle, path string, identity mxcSealIdentity, cause error) error {
	closeErr := windows.CloseHandle(handle)
	return errors.Join(cause, closeErr, mxcSealRemoveOwned(path, identity))
}

// mxcSealReopen opens the sealed entry through the protected-file hold, which
// requests read sharing only, refuses reparse points, directories and extra hard
// links, and keeps the handle the verification and the caller's reads use. A
// failed reopen removes only this attempt's entry.
func mxcSealReopen(path string, identity mxcSealIdentity) (heldReadableFile, error) {
	held, err := openMXCHeldFile(path)
	if err != nil {
		return nil, errors.Join(
			fmt.Errorf("%w: reopen sealed policy %s: %w", ErrSandboxIntegrity, path, err),
			mxcSealRemoveOwned(path, identity))
	}
	return held, nil
}

// mxcSealVerifyHeld requires a reopened hold to be the file object the writer
// created and to carry exactly the policy bytes. The identity is checked first,
// so a replacement is reported as one rather than as a digest mismatch.
func mxcSealVerifyHeld(held heldReadableFile, path string, identity mxcSealIdentity, digest string) error {
	file, ok := held.(*mxcWindowsHeldFile)
	if !ok || file == nil || file.handle == 0 || file.handle == windows.InvalidHandle {
		return fmt.Errorf("%w: sealed policy %s is not retained through a Windows file handle", ErrSandboxIntegrity, path)
	}
	got, err := mxcSealIdentityOf(file.handle)
	if err != nil {
		return fmt.Errorf("%w: sealed policy %s: %w", ErrSandboxIntegrity, path, err)
	}
	if got != identity {
		return fmt.Errorf("%w: sealed policy %s is file %s, not the sealed %s", ErrSandboxIntegrity, path, got, identity)
	}
	sum, err := hashHeldFile(held, held.Size())
	if err != nil {
		return fmt.Errorf("%w: sealed policy %s: %w", ErrSandboxIntegrity, path, err)
	}
	if sum != digest {
		return fmt.Errorf("%w: sealed policy %s sha256 %s, want %s", ErrSandboxIntegrity, path, sum, digest)
	}
	return nil
}

// mxcSealReleaser returns the single release owner of a sealed entry. The first
// call closes the read hold and removes the entry; later calls report the same
// result. Removal runs after the close because the hold withholds delete
// sharing, and it rechecks the identity because the name is reachable again
// once that hold is gone.
func mxcSealReleaser(held heldReadableFile, path string, identity mxcSealIdentity) func() error {
	var once sync.Once
	var releaseErr error
	return func() error {
		once.Do(func() {
			releaseErr = errors.Join(held.Close(), mxcSealRemoveOwned(path, identity))
		})
		return releaseErr
	}
}

// mxcSealRemoveOwned removes the entry at path only when it is still the file
// object identity names. It opens the name without following a reparse point
// and with every share withheld, rechecks the identity through that handle, and
// marks the same handle for deletion, so a replacement of the name is left
// untouched and reported. An entry that is already gone is not a failure.
func mxcSealRemoveOwned(path string, identity mxcSealIdentity) error {
	pathp, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return fmt.Errorf("encode sealed policy path %q: %w", path, err)
	}
	handle, err := windows.CreateFile(pathp, windows.DELETE, 0, nil,
		windows.OPEN_EXISTING, windows.FILE_FLAG_OPEN_REPARSE_POINT, 0)
	if err != nil {
		if mxcMissingPath(err) {
			return nil
		}
		return fmt.Errorf("open sealed policy %s for removal: %w", path, err)
	}
	removeErr := mxcSealDeleteHandle(handle, path, identity)
	closeErr := windows.CloseHandle(handle)
	if removeErr != nil {
		return errors.Join(removeErr, closeErr)
	}
	if closeErr != nil {
		return fmt.Errorf("close sealed policy %s: %w", path, closeErr)
	}
	return nil
}

// mxcSealDeleteHandle marks the object behind handle for deletion once that
// handle closes, after checking it is still the sealed object.
func mxcSealDeleteHandle(handle windows.Handle, path string, identity mxcSealIdentity) error {
	got, err := mxcSealIdentityOf(handle)
	if err != nil {
		return fmt.Errorf("inspect sealed policy %s for removal: %w", path, err)
	}
	if got != identity {
		return fmt.Errorf("%w: sealed policy %s is now file %s, not the sealed %s; leaving it in place",
			ErrSandboxIntegrity, path, got, identity)
	}
	disposition := mxcSealDisposition{DeleteFile: 1}
	if err := windows.SetFileInformationByHandle(handle, windows.FileDispositionInfo,
		(*byte)(unsafe.Pointer(&disposition)), uint32(unsafe.Sizeof(disposition))); err != nil {
		return fmt.Errorf("mark sealed policy %s for deletion: %w", path, err)
	}
	return nil
}

// mxcSealIdentityOf reads the identity of the file object behind handle.
func mxcSealIdentityOf(handle windows.Handle) (mxcSealIdentity, error) {
	var info windows.ByHandleFileInformation
	if err := windows.GetFileInformationByHandle(handle, &info); err != nil {
		return mxcSealIdentity{}, fmt.Errorf("inspect file handle: %w", err)
	}
	return mxcSealIdentity{
		volumeSerial: info.VolumeSerialNumber,
		fileIndexHi:  info.FileIndexHigh,
		fileIndexLo:  info.FileIndexLow,
	}, nil
}
