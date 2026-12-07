package metadata

import (
	"context"
	"errors"
	"log/slog"
	"sync"

	"github.com/luispabon/steiner/internal/filelock"
)

// cacheLock is the part of filelock.Lock this package uses. A test replaces
// acquireLock to present the degraded lock filelock returns only when the
// platform or filesystem cannot lock.
type cacheLock interface {
	Unsupported() bool
	Warning() string
	Release() error
}

// acquireLock takes the cache lock. Tests replace it to exercise degraded
// locking, which a real filesystem cannot force.
var acquireLock = func(ctx context.Context, path string) (cacheLock, error) {
	lock, err := filelock.Acquire(ctx, path)
	if lock == nil {
		return nil, err
	}
	return lock, nil
}

// unsupportedLockWarnOnce keeps the degraded-lock warning to one per process:
// every Refresh would otherwise repeat it on a platform or filesystem without
// advisory locking.
var unsupportedLockWarnOnce sync.Once

// acquireFileLock takes the stable cross-process lock on path and returns its
// release closure. The lock file is never deleted, so every process locks the
// same inode. A platform or filesystem without advisory locking warns once per
// process and proceeds unlocked: the cache is best effort, and a concurrent
// writer costs at most a redundant fetch.
func acquireFileLock(ctx context.Context, path string) (func(), error) {
	lock, err := acquireLock(ctx, path)
	if err != nil {
		return nil, err
	}
	if lock == nil {
		return nil, errors.New("lock cache: no lock returned")
	}
	if lock.Unsupported() {
		unsupportedLockWarnOnce.Do(func() {
			slog.Warn("models.dev cache lock degraded", "warning", lock.Warning())
		})
	}
	return func() {
		// A close failure only leaks the descriptor until exit, and the kernel
		// releases the lock with it.
		_ = lock.Release()
	}, nil
}
