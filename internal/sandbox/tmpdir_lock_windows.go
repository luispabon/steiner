//go:build windows

package sandbox

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"time"

	"github.com/luispabon/steiner/internal/filelock"
)

// The protocol keeps two kinds of coordination lock file outside every sandbox
// write grant: one parent lock per sandbox tmp parent, and one liveness lock per
// session tmp directory. The seams let tests exercise an unsupported or held
// lock without a filesystem that refuses locking.
var (
	tmpLockAcquire = func(ctx context.Context, path string) (filelock.Handle, error) {
		return filelock.Acquire(ctx, path)
	}
	tmpLockProbe = func(path string) (filelock.Handle, error) {
		return filelock.TryAcquireExisting(path)
	}
	// tmpOwnerClose closes the owner directory handle, so a test can report the
	// close failure Windows almost never surfaces.
	tmpOwnerClose = func(owner *os.File) error { return owner.Close() }
	// tmpOwnerOpen opens the owner directory handle, so a test can fail the open
	// after a liveness lock file exists.
	tmpOwnerOpen = openTmpDirOwner
)

// Windows cannot lock a directory inode the way Unix does, so it keeps liveness
// in a lock file and identity in an open directory handle. Install the
// lock-file protocol over the shared seams in tmpdir_lock.go, whose defaults are
// the Unix directory lock.
func init() {
	tmpDirOwnershipSeams = tmpDirOwnershipOps{
		Acquire:  acquireTmpDirOwnershipWindows,
		Install:  installTmpDirOwnershipWindows,
		Recreate: recreateTmpDirWindows,
		Release:  releaseTmpDirOwnershipWindows,
	}
}

// acquireTmpDirLock reports that Windows has no directory-inode lock, so the
// shared ownership default never applies here.
func acquireTmpDirLock(string) (*os.File, error) {
	return nil, errTmpDirLockUnsupported
}

// removeDirIfUnlocked removes nothing: the lock-file sweep runs through
// CleanupLockedTmpOrphans, the only Windows caller that knows the lock
// directory.
func removeDirIfUnlocked(string, time.Time) bool {
	return false
}

// CreateLockedTmpDir creates exactly tmpDir and takes the ownership a live
// session keeps on it: an open directory handle that denies deletion and rename
// to every other process, and a liveness lock file under locksDir. Creation runs
// under the parent lock that serialises tmp-dir creation, adoption and cleanup
// for the parent, so an orphan sweep never observes the new directory without
// its liveness lock.
//
// tmpDir is the exact path startup validated, below an existing parent
// directory. An existing path returns ErrTmpDirExists without touching it, so
// the caller picks a new name. A filesystem that cannot lock the parent lock or
// the liveness lock file returns an error wrapping ErrTmpDirLockUnsupported, and
// startup reports that as sandbox unavailability. A failed creation removes the
// directory it created and, when this attempt created the liveness lock file,
// that file too; a liveness lock file that already existed is left in place. A
// failed unwind is reported with ErrSandboxCleanup, so startup never retries a
// create whose unwind failed. A process that dies mid-create can still leave
// artifacts behind, and the orphan sweep leaves a directory without a liveness
// lock file alone.
//
// The caller owns the returned handles until it hands them to
// AdoptLockedTmpDir or releases them through RemoveLockedTmpDir.
func CreateLockedTmpDir(ctx context.Context, tmpDir, locksDir string) (*os.File, filelock.Handle, error) {
	parent, dirLock, err := lockTmpParent(ctx, locksDir, filepath.Dir(tmpDir))
	if err != nil {
		return nil, nil, err
	}
	ownership, err := createTmpDirLocked(ctx, tmpDir, dirLock)
	if err != nil {
		return nil, nil, errors.Join(err, tmpCleanupFailure(releaseTmpDirLock(parent)))
	}
	locked, err := releaseTmpParentLock(parent, ownership)
	if err != nil {
		return nil, nil, err
	}
	return locked.owner, locked.liveness, nil
}

// createTmpDirLocked creates exactly tmpDir and takes its ownership. The caller
// must hold the parent lock for filepath.Dir(tmpDir), so the new directory is
// never visible to an orphan sweep without its liveness lock.
func createTmpDirLocked(ctx context.Context, tmpDir string, dirLock func(string) string) (tmpDirOwnership, error) {
	if err := os.Mkdir(tmpDir, 0o700); err != nil {
		if errors.Is(err, fs.ErrExist) {
			return tmpDirOwnership{}, fmt.Errorf("%w: %s", ErrTmpDirExists, tmpDir)
		}
		return tmpDirOwnership{}, fmt.Errorf("create sandbox tmp dir: %w", err)
	}
	livenessPath := dirLock(filepath.Base(tmpDir))
	// A lock file that already existed may belong to another session, so only one
	// this create operation can prove it made is removed below.
	_, statErr := os.Lstat(livenessPath)
	ownership, err := lockTmpDirOwnership(ctx, tmpDir, livenessPath)
	if err != nil {
		if errors.Is(err, errTmpOwnershipUncertain) {
			// An ownership release already failed. Removing now could race a peer
			// that still sees a live lock, so the created artifacts are retained.
			return tmpDirOwnership{}, err
		}
		// The directory was created here and is still empty; remove it, and the
		// liveness lock file only when this attempt can prove it created that
		// file.
		var removeErr error
		if err := os.Remove(tmpDir); err != nil {
			removeErr = fmt.Errorf("remove created sandbox tmp dir: %w", err)
		} else if os.IsNotExist(statErr) {
			removeErr = removeTmpLivenessLock(livenessPath)
		}
		return tmpDirOwnership{}, errors.Join(err, tmpCleanupFailure(removeErr))
	}
	return ownership, nil
}

// RemoveLockedTmpDir tears down a session tmp directory created by
// CreateLockedTmpDir: under the parent lock, it re-checks the owner handle
// against tmpDir, closes owner, releases liveness, removes tmpDir and then its
// liveness lock file. The directory and its lock file are left alone when owner
// is not an open handle on the real directory at tmpDir, and also when the
// parent lock cannot be taken; in that case only the local handles are released
// and the error is returned, because teardown never runs unlocked. A failed
// release leaves the directory and its lock file in place too, because deleting
// on an uncertain release could race a peer that still sees a live lock. It is
// the teardown for a startup that fails before AdoptLockedTmpDir; afterwards
// Sandbox.Cleanup owns the teardown.
func RemoveLockedTmpDir(owner *os.File, liveness filelock.Handle, tmpDir, locksDir string) error {
	ownership := tmpDirOwnership{owner: owner, liveness: liveness}
	return releaseTmpDirOwnershipWindows(ownership, tmpDir, locksDir, tmpDirOwnerNamesPath(owner, tmpDir))
}

// AdoptLockedTmpDir attaches a session tmp directory created by
// CreateLockedTmpDir to s. owner is the held directory handle and liveness the
// held liveness lock, both handed over to the Sandbox; locksDir is the held
// protected directory that keeps the coordination lock files used by
// recreation, teardown and orphan cleanup. s must have been created with the
// validated tmpDir.
//
// On success the Sandbox owns both handles and releases them from Cleanup. On
// error the caller keeps them and releases them through RemoveLockedTmpDir.
func (s *Sandbox) AdoptLockedTmpDir(owner *os.File, liveness filelock.Handle, locksDir string) error {
	s.tmpMu.Lock()
	defer s.tmpMu.Unlock()
	if s.tmpClosed {
		return errSandboxClosed
	}
	if s.tmpReleaseErr != nil {
		return s.tmpReleaseErr
	}
	switch {
	case s.tmpDir == "":
		return errors.New("adopt locked sandbox tmp dir: sandbox has no tmp dir")
	case locksDir == "":
		return errors.New("adopt locked sandbox tmp dir: lock directory is empty")
	case owner == nil || liveness == nil:
		return errors.New("adopt locked sandbox tmp dir: ownership is incomplete")
	case liveness.Unsupported():
		return errors.New("adopt locked sandbox tmp dir: liveness lock excludes nothing")
	case s.tmpLock != nil || s.tmpLiveness != nil || s.tmpLocksDir != "":
		return errors.New("adopt locked sandbox tmp dir: sandbox already holds a tmp dir lock")
	}
	if !tmpDirOwnerNamesPath(owner, s.tmpDir) {
		return errTmpDirNotOwned
	}
	s.tmpLock = owner
	s.tmpLiveness = liveness
	s.tmpLocksDir = locksDir
	s.tmpLockUnsupported = false
	return nil
}

// CleanupLockedTmpOrphans removes subdirectories of parentDir older than maxAge
// whose liveness lock is free, and returns how many it removed. The whole sweep
// holds the parent lock, so it cannot interleave with a creation, adoption or
// teardown that hands a directory to a live session. A directory with no
// liveness lock file, a held liveness lock, or a filesystem that cannot lock is
// left alone: deleting on a missing lock would race its creator. Best-effort
// startup cleanup that never reports errors.
func CleanupLockedTmpOrphans(parentDir, locksDir string, maxAge time.Duration) int {
	if locksDir == "" {
		return 0
	}
	info, err := os.Lstat(parentDir)
	if err != nil || !tmpDirIsRealDirectory(info) {
		return 0
	}
	ctx, cancel := tmpLockWaitContext()
	defer cancel()
	parent, dirLock, err := lockTmpParent(ctx, locksDir, parentDir)
	if err != nil {
		return 0
	}
	defer func() { _ = releaseTmpDirLock(parent) }()
	entries, err := os.ReadDir(parentDir)
	if err != nil {
		return 0
	}
	cutoff := time.Now().Add(-maxAge)
	removed := 0
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		if removeLockedOrphan(filepath.Join(parentDir, e.Name()), dirLock, cutoff) {
			removed++
		}
	}
	return removed
}
