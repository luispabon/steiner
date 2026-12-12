//go:build windows

package filelock

import (
	"context"
	"errors"
	"fmt"
	"os"
	"time"

	"golang.org/x/sys/windows"
)

const retryInterval = 10 * time.Millisecond

type lockFileExFunc func(windows.Handle, uint32, uint32, uint32, uint32, *windows.Overlapped) error

// Acquire takes an exclusive LockFileEx lock on the fixed first byte of path.
// The persistent sibling lock file is created when missing with mode 0600, but
// Windows applies the inherited directory ACL. This package does not set a
// restrictive ACL. The lock file is never deleted.
func Acquire(ctx context.Context, path string) (*Lock, error) {
	return acquireWindows(ctx, path, windows.LockFileEx)
}

func acquireWindows(ctx context.Context, path string, lockFileEx lockFileExFunc) (*Lock, error) {
	file, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, fmt.Errorf("open lock file: %w", err)
	}
	overlapped := &windows.Overlapped{}
	for {
		outcome, lockErr := attemptLockWindows(file, overlapped, lockFileEx)
		switch outcome {
		case lockAcquired:
			return &Lock{file: file, unlock: unlockFunc(file, overlapped)}, nil
		case lockUnavailable:
			_ = file.Close() // best-effort close when locking is unsupported
			return unsupportedLock(path, lockErr), nil
		case lockFailed:
			_ = file.Close() // best-effort close after lock failure
			return nil, fmt.Errorf("lock file: %w", lockErr)
		}
		// ERROR_LOCK_VIOLATION: another handle holds the lock; retry until ctx
		// says stop.
		select {
		case <-ctx.Done():
			_ = file.Close() // best-effort close after cancellation
			return nil, fmt.Errorf("wait for lock file: %w", ctx.Err())
		case <-time.After(retryInterval):
		}
	}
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
	return tryLockOnce(path, func(file *os.File) (lockOutcome, func() error, error) {
		overlapped := &windows.Overlapped{}
		outcome, err := attemptLockWindows(file, overlapped, lockFileEx)
		if outcome != lockAcquired {
			return outcome, nil, err
		}
		return outcome, unlockFunc(file, overlapped), nil
	})
}

// unlockFunc releases the first-byte LockFileEx lock held through file.
func unlockFunc(file *os.File, overlapped *windows.Overlapped) func() error {
	return func() error {
		return windows.UnlockFileEx(windows.Handle(file.Fd()), 0, 1, 0, overlapped)
	}
}

// attemptLockWindows makes one exclusive non-blocking LockFileEx attempt on the
// fixed first byte of file and classifies the result.
func attemptLockWindows(file *os.File, overlapped *windows.Overlapped, lockFileEx lockFileExFunc) (lockOutcome, error) {
	err := lockFileEx(windows.Handle(file.Fd()), windows.LOCKFILE_EXCLUSIVE_LOCK|windows.LOCKFILE_FAIL_IMMEDIATELY, 0, 1, 0, overlapped)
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
