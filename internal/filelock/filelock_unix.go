//go:build unix && !aix

package filelock

import (
	"context"
	"errors"
	"fmt"
	"os"
	"time"

	"golang.org/x/sys/unix"
)

// retryInterval is the pause between non-blocking flock attempts while another
// process holds the lock.
const retryInterval = 10 * time.Millisecond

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
	file, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, fmt.Errorf("open lock file: %w", err)
	}
	for {
		outcome, lockErr := attemptLock(file, flock)
		switch outcome {
		case lockAcquired:
			return &Lock{file: file}, nil
		case lockUnavailable:
			_ = file.Close() // best-effort: the lock is unavailable either way
			return unsupportedLock(path, lockErr), nil
		case lockFailed:
			_ = file.Close() // best-effort close on lock failure
			return nil, fmt.Errorf("lock file: %w", lockErr)
		}
		// Another process holds the lock; retry until ctx says stop.
		select {
		case <-ctx.Done():
			_ = file.Close() // best-effort close on lock failure
			return nil, fmt.Errorf("wait for lock file: %w", ctx.Err())
		case <-time.After(retryInterval):
		}
	}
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

// attemptLock makes one exclusive non-blocking flock attempt on file and
// classifies the result.
func attemptLock(file *os.File, flock flockFunc) (lockOutcome, error) {
	err := flock(int(file.Fd()), unix.LOCK_EX|unix.LOCK_NB)
	switch {
	case err == nil:
		return lockAcquired, nil
	case errors.Is(err, unix.EWOULDBLOCK), errors.Is(err, unix.EAGAIN):
		return lockBusy, nil
	case errors.Is(err, unix.ENOLCK), errors.Is(err, unix.ENOTSUP), errors.Is(err, unix.EOPNOTSUPP):
		return lockUnavailable, err
	}
	return lockFailed, err
}
