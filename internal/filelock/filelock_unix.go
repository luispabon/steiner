//go:build unix && !aix

package filelock

import (
	"context"
	"errors"
	"os"

	"golang.org/x/sys/unix"
)

// flockFunc is the flock primitive, replaced in tests to exercise filesystems
// that report locking as unsupported.
type flockFunc func(fd, how int) error

// Acquire takes an exclusive advisory lock on path, creating the lock file with
// 0600 permissions when it is missing. The lock file is never deleted, so every
// cooperating process locks the same inode.
//
// Acquisition retries a non-blocking flock until it succeeds or ctx is done,
// because a blocking flock would park in the kernel past ctx's deadline.
// Acquire holds the lock file descriptor until Release.
//
// When the platform or filesystem reports locking as unsupported (ENOLCK,
// ENOTSUP, EOPNOTSUPP), Acquire returns an unsupported Lock and no error. Any
// other flock failure is returned.
func Acquire(ctx context.Context, path string) (*Lock, error) {
	return acquire(ctx, path, unix.Flock)
}

func acquire(ctx context.Context, path string, flock flockFunc) (*Lock, error) {
	return acquireWith(ctx, path, func(file *os.File) (lockOutcome, func() error, error) {
		outcome, err := attemptLock(file, flock)
		return outcome, nil, err
	})
}

// TryAcquireExisting takes an exclusive advisory lock on path only when the
// lock file already exists and is free right now. It opens path without
// creating it and makes a single non-blocking attempt, so it never waits for a
// peer.
//
// A missing path returns an error satisfying errors.Is(err, fs.ErrNotExist), and
// a lock another process holds returns an error satisfying
// errors.Is(err, ErrLocked). Locking the platform or filesystem cannot do at all
// returns an unsupported Lock and no error, exactly as Acquire does. Acquire
// holds the lock file descriptor until Release.
func TryAcquireExisting(path string) (*Lock, error) {
	return tryAcquireExisting(path, unix.Flock)
}

func tryAcquireExisting(path string, flock flockFunc) (*Lock, error) {
	return tryLockOnce(path, func(file *os.File) (lockOutcome, func() error, error) {
		outcome, err := attemptLock(file, flock)
		return outcome, nil, err
	})
}

// FlockClassify reports whether a flock error means another process holds the
// lock (busy) or that the platform or filesystem cannot lock at all
// (unavailable). Any other error is neither.
func FlockClassify(err error) (busy, unavailable bool) {
	switch {
	case errors.Is(err, unix.EWOULDBLOCK), errors.Is(err, unix.EAGAIN):
		return true, false
	case errors.Is(err, unix.ENOLCK), errors.Is(err, unix.ENOTSUP), errors.Is(err, unix.EOPNOTSUPP):
		return false, true
	}
	return false, false
}

// attemptLock makes one exclusive non-blocking flock attempt on file and
// classifies the result.
func attemptLock(file *os.File, flock flockFunc) (lockOutcome, error) {
	err := flock(int(file.Fd()), unix.LOCK_EX|unix.LOCK_NB)
	if err == nil {
		return lockAcquired, nil
	}
	busy, unavailable := FlockClassify(err)
	switch {
	case busy:
		return lockBusy, nil
	case unavailable:
		return lockUnavailable, err
	}
	return lockFailed, err
}
