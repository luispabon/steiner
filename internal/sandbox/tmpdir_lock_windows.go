//go:build windows

package sandbox

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	"golang.org/x/sys/windows"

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

// tmpDirOwnerAccess is the access the session requests for the tmp directory
// handle: list the directory and read its attributes, which is all the identity
// checks need.
const tmpDirOwnerAccess = windows.FILE_LIST_DIRECTORY | windows.FILE_READ_ATTRIBUTES

// releaseTmpDirOwnershipChecked releases both holds and joins their errors. Both
// are always attempted, and neither is retried afterwards: filelock.Lock.Release
// drops its file reference before unlocking and closing, so a reported error
// leaves a handle in an unknown state.
func releaseTmpDirOwnershipChecked(o tmpDirOwnership) error {
	var errs []error
	if o.owner != nil {
		if err := tmpOwnerClose(o.owner); err != nil {
			errs = append(errs, fmt.Errorf("close sandbox tmp dir owner: %w", err))
		}
	}
	if o.liveness != nil {
		if err := o.liveness.Release(); err != nil {
			errs = append(errs, fmt.Errorf("release sandbox tmp dir liveness lock: %w", err))
		}
	}
	return errors.Join(errs...)
}

// tmpCleanupFailure marks a non-ownership cleanup failure while keeping the
// operation and cause errors. It outranks a collision retry and the
// degraded-lock fallback, but it says nothing about ownership handles.
func tmpCleanupFailure(err error) error {
	if err == nil {
		return nil
	}
	return fmt.Errorf("%w: %w", ErrSandboxCleanup, err)
}

// tmpOwnershipFailure marks a failed owner or liveness release: it is both a
// cleanup failure and an uncertain ownership release. Recovery stops
// permanently on the latter because the handle may still be open.
func tmpOwnershipFailure(err error) error {
	if err == nil {
		return nil
	}
	return fmt.Errorf("%w: %w: %w", ErrSandboxCleanup, errTmpOwnershipUncertain, err)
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

// removeLockedOrphan removes one orphan directory whose liveness lock is free.
// The caller must hold the parent lock. The liveness lock file is deleted only
// after the directory is gone, so a failed removal stays sweepable.
func removeLockedOrphan(dir string, dirLock func(string) string, cutoff time.Time) bool {
	if !tmpDirOrphanCandidate(dir, cutoff) {
		return false
	}
	name := filepath.Base(dir)
	probe, err := tmpLockProbe(dirLock(name))
	if err != nil {
		// A missing lock file, a held lock and an unsupported probe are all
		// reasons to leave the directory alone.
		return false
	}
	if probe.Unsupported() {
		_ = probe.Release()
		return false
	}
	// Release before removing: the probe handle is opened without delete
	// sharing, so its lock file could not be deleted while the handle is open.
	if err := probe.Release(); err != nil {
		return false
	}
	// Re-check after the probe: the name must still hold the same kind of old
	// directory before anything is deleted.
	if !tmpDirOrphanCandidate(dir, cutoff) {
		return false
	}
	if err := removeTmpDirTree(dir); err != nil {
		return false
	}
	_ = os.Remove(dirLock(name))
	return true
}

// tmpDirOrphanCandidate reports whether dir is a real directory older than
// cutoff, so it is old enough to be an orphan and is not a symlink or junction.
func tmpDirOrphanCandidate(dir string, cutoff time.Time) bool {
	info, err := os.Lstat(dir)
	if err != nil || !tmpDirIsRealDirectory(info) {
		return false
	}
	return info.ModTime().Before(cutoff)
}

// removeTmpDirTree removes a directory and its contents, clearing read-only
// attributes first so a sandboxed process cannot pin a file or directory by
// marking it read-only. Best-effort: walk and chmod errors are ignored.
func removeTmpDirTree(path string) error {
	_ = filepath.WalkDir(path, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if d.Type()&fs.ModeSymlink == 0 {
			_ = os.Chmod(p, 0o666)
		}
		return nil
	})
	return os.RemoveAll(path)
}

// acquireTmpDirOwnershipWindows takes the ownership of dir through the
// lock-file protocol and reports the ownership that remains when it fails: the
// previous hold when the parent lock cannot be taken, and nothing once the
// previous holds were released for a replacement that then failed.
//
// The parent lock comes first, so a failure there leaves the session's existing
// hold in place. Only then is previous released, because Windows cannot lock one
// liveness lock file twice from one process; adoption only happens after the
// previously locked directory was lost or replaced, so the previous holds
// protect nothing. A release is attempted once: a failure leaves the handles in
// an unknown state, so they are neither retried nor reinstalled.
func acquireTmpDirOwnershipWindows(dir, locksDir string, previous tmpDirOwnership) (tmpDirOwnership, error) {
	if locksDir == "" {
		// The protocol is not wired, so the directory runs unprotected exactly as
		// Windows sandboxing did before the tmp-dir lock existed.
		return previous, errTmpDirLockUnsupported
	}
	ctx, cancel := tmpLockWaitContext()
	defer cancel()
	parent, dirLock, err := lockTmpParent(ctx, locksDir, filepath.Dir(dir))
	if err != nil {
		return previous, err
	}
	if releaseErr := releaseTmpDirOwnershipChecked(previous); releaseErr != nil {
		return tmpDirOwnership{}, errors.Join(tmpOwnershipFailure(releaseErr), tmpCleanupFailure(releaseTmpDirLock(parent)))
	}
	ownership, lockErr := lockTmpDirOwnership(ctx, dir, dirLock(filepath.Base(dir)))
	if lockErr != nil {
		return tmpDirOwnership{}, errors.Join(lockErr, tmpCleanupFailure(releaseTmpDirLock(parent)))
	}
	return releaseTmpParentLock(parent, ownership)
}

// installTmpDirOwnershipWindows adopts an ownership that already passed
// acquisition under the parent lock, so previous was released there and must
// not be released a second time. A next that no longer names dir is released
// here, because nothing establishes that the path is the directory it claims.
func installTmpDirOwnershipWindows(dir, locksDir string, next, _ tmpDirOwnership) (tmpDirOwnership, error) {
	if tmpDirOwnerNamesPath(next.owner, dir) {
		return next, nil
	}
	releaseErr := releaseRejectedTmpDirOwnershipWindows(dir, locksDir, next)
	if releaseErr != nil {
		return tmpDirOwnership{}, errors.Join(errTmpDirNotOwned, releaseErr)
	}
	return tmpDirOwnership{}, errTmpDirNotOwned
}

// releaseRejectedTmpDirOwnershipWindows releases the holds of an ownership that
// failed final identity validation, without deleting anything: the path is not
// proven to be the directory next names. The parent lock is reacquired first so
// the release cannot interleave with a creator, adopter or sweeper; when it
// cannot be taken the local handles are still released, because leaving them
// open cannot be retried safely.
func releaseRejectedTmpDirOwnershipWindows(dir, locksDir string, o tmpDirOwnership) error {
	if locksDir == "" {
		return tmpOwnershipFailure(releaseTmpDirOwnershipChecked(o))
	}
	ctx, cancel := tmpLockWaitContext()
	defer cancel()
	parent, _, err := lockTmpParent(ctx, locksDir, filepath.Dir(dir))
	if err != nil {
		// The parent acquisition failed before any release, so it is not an
		// uncertain ownership release; only a failed checked release is marked.
		return errors.Join(err, tmpOwnershipFailure(releaseTmpDirOwnershipChecked(o)))
	}
	return errors.Join(tmpOwnershipFailure(releaseTmpDirOwnershipChecked(o)), tmpCleanupFailure(releaseTmpDirLock(parent)))
}

// recreateTmpDirWindows creates a missing tmp directory and takes ownership of
// it in one parent-locked step, reporting the ownership that remains on failure
// on the same terms as acquireTmpDirOwnershipWindows. The parent lock is taken
// before any previous hold is released, and the directory is created while it is
// held, so a sweep never sees the new directory without its liveness lock.
//
// With locksDir empty the protocol is unwired, so it recreates through the
// shared default path and leaves the directory unprotected, exactly as Windows
// did before the protocol. root is otherwise unused: the protocol creates only
// the leaf under the parent startup already validated.
func recreateTmpDirWindows(root, dir, locksDir string, previous tmpDirOwnership) (tmpDirOwnership, error) {
	if locksDir == "" {
		return recreateTmpDirDefault(root, dir, locksDir, previous)
	}
	ctx, cancel := tmpLockWaitContext()
	defer cancel()
	parent, dirLock, err := lockTmpParent(ctx, locksDir, filepath.Dir(dir))
	if err != nil {
		return previous, fmt.Errorf("recreate sandbox tmp dir: %w", err)
	}
	if releaseErr := releaseTmpDirOwnershipChecked(previous); releaseErr != nil {
		return tmpDirOwnership{}, errors.Join(tmpOwnershipFailure(releaseErr), tmpCleanupFailure(releaseTmpDirLock(parent)))
	}
	ownership, createErr := createTmpDirLocked(ctx, dir, dirLock)
	if createErr != nil {
		return tmpDirOwnership{}, errors.Join(createErr, tmpCleanupFailure(releaseTmpDirLock(parent)))
	}
	return releaseTmpParentLock(parent, ownership)
}

// releaseTmpDirOwnershipWindows closes the holds and, when owned, removes dir
// and its liveness lock file. The parent lock is taken before anything is closed
// or removed, so a teardown never runs the protocol unlocked: when the parent
// lock cannot be taken, only this process's handles are released and the
// directory and its lock file are left for a later sweep. A release failure
// leaves the handles in an unknown state, so nothing is deleted then either. The
// caller must not hold the parent lock.
func releaseTmpDirOwnershipWindows(o tmpDirOwnership, dir, locksDir string, owned bool) error {
	if !owned || dir == "" {
		return tmpOwnershipFailure(releaseTmpDirOwnershipChecked(o))
	}
	if locksDir == "" {
		// The protocol is not wired; keep the pre-protocol teardown.
		return releaseTmpDirOwnershipDefault(o, dir, locksDir, true)
	}
	ctx, cancel := tmpLockWaitContext()
	defer cancel()
	parent, dirLock, err := lockTmpParent(ctx, locksDir, filepath.Dir(dir))
	if err != nil {
		// The parent acquisition failed before any release; only a failed checked
		// release is an uncertain release.
		return errors.Join(tmpOwnershipFailure(releaseTmpDirOwnershipChecked(o)), fmt.Errorf("remove sandbox tmp dir: %w", err))
	}
	// Re-check identity while the owner handle is still open and the parent lock
	// excludes every other creator, adopter and sweeper.
	if !tmpDirOwnerNamesPath(o.owner, dir) {
		return errors.Join(tmpOwnershipFailure(releaseTmpDirOwnershipChecked(o)), tmpCleanupFailure(releaseTmpDirLock(parent)))
	}
	// The owner handle is opened without FILE_SHARE_DELETE, so it has to be
	// closed before the directory can be removed or its lock file deleted.
	if releaseErr := releaseTmpDirOwnershipChecked(o); releaseErr != nil {
		return errors.Join(tmpOwnershipFailure(releaseErr), tmpCleanupFailure(releaseTmpDirLock(parent)))
	}
	var cleanupErr error
	if err := os.RemoveAll(dir); err != nil {
		cleanupErr = fmt.Errorf("remove sandbox tmp dir: %w", err)
	} else {
		cleanupErr = removeTmpLivenessLock(dirLock(filepath.Base(dir)))
	}
	return errors.Join(cleanupErr, tmpCleanupFailure(releaseTmpDirLock(parent)))
}

// tmpLockWaitTimeout bounds how long an internal coordination lock acquisition
// may wait. Windows lock acquisition polls until its context ends, and these
// paths run under tmpMu with no caller deadline, so the bound keeps a stalled
// peer from hanging the session. Tests shorten it.
var tmpLockWaitTimeout = 5 * time.Second

// tmpLockWaitContext returns the bounded context those internal acquisitions
// share, so a parent lock and the liveness lock it guards run against one
// deadline. Callers that supply their own context, such as CreateLockedTmpDir,
// do not use it.
func tmpLockWaitContext() (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.Background(), tmpLockWaitTimeout)
}

// lockTmpParent takes the parent lock for sandboxTmpParent and returns it with
// the function naming that parent's per-directory liveness lock files.
func lockTmpParent(ctx context.Context, locksDir, sandboxTmpParent string) (filelock.Handle, func(string) string, error) {
	parentLock, dirLock, err := tmpLockPaths(locksDir, sandboxTmpParent, resolveTmpDirParentPath)
	if err != nil {
		return nil, nil, err
	}
	lock, err := requireTmpDirLock(ctx, parentLock, false)
	if err != nil {
		return nil, nil, err
	}
	return lock, dirLock, nil
}

// lockTmpDirOwnership takes the liveness lock and the open owner handle that
// keep dir alive. The caller must hold the parent lock.
func lockTmpDirOwnership(ctx context.Context, dir, livenessPath string) (tmpDirOwnership, error) {
	liveness, err := requireTmpDirLock(ctx, livenessPath, true)
	if err != nil {
		// Ownership was never established, so a lock file this attempt created is
		// not this call's to remove: a peer that holds the lock has one too.
		return tmpDirOwnership{}, err
	}
	owner, err := tmpOwnerOpen(dir)
	if err != nil {
		// The caller decides whether the liveness file may be removed: this may
		// be an adoption of an existing directory, whose file must survive a
		// failed open.
		return tmpDirOwnership{}, errors.Join(err, tmpOwnershipFailure(releaseTmpDirLock(liveness)))
	}
	return tmpDirOwnership{owner: owner, liveness: liveness}, nil
}

// removeTmpLivenessLock deletes a liveness lock file this process no longer
// holds. The caller must hold the parent lock, which excludes every other
// creator, adopter and sweeper of that file.
func removeTmpLivenessLock(path string) error {
	if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("remove sandbox tmp dir lock: %w", err)
	}
	return nil
}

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

// requireTmpDirLock takes one coordination lock file and rejects a degraded
// lock: the protocol never runs with cross-process exclusion missing. ownership
// selects the classification of a failed release of that degraded handle: a
// tmp dir's liveness lock is an ownership hold, while the parent coordination
// lock is cleanup only.
func requireTmpDirLock(ctx context.Context, path string, ownership bool) (filelock.Handle, error) {
	lock, err := tmpLockAcquire(ctx, path)
	if err != nil {
		return nil, err
	}
	if lock.Unsupported() {
		releaseErr := releaseTmpDirLock(lock)
		marker := tmpCleanupFailure
		if ownership {
			marker = tmpOwnershipFailure
		}
		return nil, errors.Join(
			fmt.Errorf("file locking is not supported for %s: %w", path, errTmpDirLockUnsupported),
			marker(releaseErr),
		)
	}
	return lock, nil
}

// releaseTmpParentLock releases the parent lock and, on failure, the ownership it
// guarded, so a caller never receives handles together with an error. The parent
// release was already attempted, so this unwind cannot be assumed to run under a
// still-held parent lock.
func releaseTmpParentLock(parent filelock.Handle, ownership tmpDirOwnership) (tmpDirOwnership, error) {
	releaseErr := releaseTmpDirLock(parent)
	if releaseErr == nil {
		return ownership, nil
	}
	return tmpDirOwnership{}, errors.Join(tmpCleanupFailure(releaseErr), tmpOwnershipFailure(releaseTmpDirOwnershipChecked(ownership)))
}

// releaseTmpDirLock releases a coordination lock, turning a close failure into
// an error the caller joins into its own result.
func releaseTmpDirLock(lock filelock.Handle) error {
	if lock == nil {
		return nil
	}
	if err := lock.Release(); err != nil {
		return fmt.Errorf("release sandbox tmp dir lock: %w", err)
	}
	return nil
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
