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
