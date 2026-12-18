//go:build windows

package filelock

import (
	"context"
	"errors"
	"os"

	"golang.org/x/sys/windows"
)

type lockFileExFunc func(windows.Handle, uint32, uint32, uint32, uint32, *windows.Overlapped) error

// Acquire takes an exclusive LockFileEx lock on the fixed first byte of path.
// The persistent sibling lock file is created when missing with mode 0600, but
// Windows applies the inherited directory ACL. This package does not set a
// restrictive ACL. The lock file is never deleted.
func Acquire(ctx context.Context, path string) (*Lock, error) {
	return acquireWindows(ctx, path, lockExclusive, windows.LockFileEx)
}

// AcquireShared takes a shared LockFileEx lock on the fixed first byte of path.
// Shared holders coexist with each other, and an exclusive holder excludes
// them. The persistent sibling lock file is created when missing with mode
// 0600, but Windows applies the inherited directory ACL. This package does not
// set a restrictive ACL. The lock file is never deleted.
func AcquireShared(ctx context.Context, path string) (*Lock, error) {
	return acquireWindows(ctx, path, lockShared, windows.LockFileEx)
}

func acquireWindows(ctx context.Context, path string, mode lockMode, lockFileEx lockFileExFunc) (*Lock, error) {
	// One Overlapped value spans the attempts of this call, so the unlock
	// closure uses the value that acquired the lock.
	overlapped := &windows.Overlapped{}
	return acquireWith(ctx, path, lockWindowsAttempt(lockFileEx, mode, overlapped))
}

// TryAcquire takes an exclusive LockFileEx lock on the fixed first byte of path
// in a single non-blocking attempt, creating the persistent sibling lock file
// when missing with mode 0600. Windows applies the inherited directory ACL;
// this package does not set a restrictive ACL.
//
// A lock another handle holds returns an error satisfying
// errors.Is(err, ErrLocked) without waiting. Locking the platform or filesystem
// cannot do at all returns an unsupported Lock and no error, exactly as Acquire
// does. TryAcquire holds the lock file descriptor until Release.
func TryAcquire(path string) (*Lock, error) {
	return tryAcquireWindows(path, windows.LockFileEx)
}

func tryAcquireWindows(path string, lockFileEx lockFileExFunc) (*Lock, error) {
	// One Overlapped value spans the attempt, so the unlock closure uses the
	// value that acquired the lock.
	overlapped := &windows.Overlapped{}
	return tryLock(path, true, lockWindowsAttempt(lockFileEx, lockExclusive, overlapped))
}

// TryAcquireExisting takes an exclusive LockFileEx lock on the fixed first byte
// of path only when the lock file already exists and is free right now. It opens
// path without creating it and makes a single non-blocking attempt, so it never
// waits for a peer.
//
// A missing path returns an error satisfying errors.Is(err, fs.ErrNotExist), and
// a lock another handle holds returns an error satisfying
// errors.Is(err, ErrLocked). Locking the platform or filesystem cannot do at all
// returns an unsupported Lock and no error, exactly as Acquire does. The Lock
// holds the lock file descriptor until Release.
func TryAcquireExisting(path string) (*Lock, error) {
	return tryAcquireExistingWindows(path, windows.LockFileEx)
}

func tryAcquireExistingWindows(path string, lockFileEx lockFileExFunc) (*Lock, error) {
	overlapped := &windows.Overlapped{}
	return tryLock(path, false, lockWindowsAttempt(lockFileEx, lockExclusive, overlapped))
}

// lockWindowsAttempt builds the per-attempt closure for LockFileEx with the
// given mode and overlapped value.
func lockWindowsAttempt(lockFileEx lockFileExFunc, mode lockMode, overlapped *windows.Overlapped) func(*os.File) (lockOutcome, func() error, error) {
	return func(file *os.File) (lockOutcome, func() error, error) {
		outcome, err := attemptLockWindows(file, mode, overlapped, lockFileEx)
		if outcome != lockAcquired {
			return outcome, nil, err
		}
		return outcome, unlockFunc(file, overlapped), nil
	}
}

// unlockFunc releases the first-byte LockFileEx lock held through file.
func unlockFunc(file *os.File, overlapped *windows.Overlapped) func() error {
	return func() error {
		return windows.UnlockFileEx(windows.Handle(file.Fd()), 0, 1, 0, overlapped)
	}
}

// attemptLockWindows makes one non-blocking LockFileEx attempt with mode on the
// fixed first byte of file and classifies the result.
func attemptLockWindows(file *os.File, mode lockMode, overlapped *windows.Overlapped, lockFileEx lockFileExFunc) (lockOutcome, error) {
	flags := uint32(windows.LOCKFILE_FAIL_IMMEDIATELY)
	if mode == lockExclusive {
		flags |= windows.LOCKFILE_EXCLUSIVE_LOCK
	}
	err := lockFileEx(windows.Handle(file.Fd()), flags, 0, 1, 0, overlapped)
	switch {
	case err == nil:
		return lockAcquired, nil
	case errors.Is(err, windows.ERROR_LOCK_VIOLATION):
		return lockBusy, nil
	// ERROR_CALL_NOT_IMPLEMENTED means "not supported on this system", the
	// same degradation as ERROR_NOT_SUPPORTED, though LockFileEx has not been
	// observed returning it. ERROR_INVALID_FUNCTION stays unmapped: a generic
	// failure is not evidence that the filesystem can never lock.
	case errors.Is(err, windows.ERROR_NOT_SUPPORTED), errors.Is(err, windows.ERROR_CALL_NOT_IMPLEMENTED):
		return lockUnavailable, err
	}
	return lockFailed, err
}
