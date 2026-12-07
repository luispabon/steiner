package modelcatalog

import (
	"context"
	"log/slog"
	"sync"

	"github.com/luispabon/steiner/internal/filelock"
)

// catalogLock is the part of a file lock acquireFileLock uses. It is an
// interface so a test can present the degraded lock filelock returns only when
// the platform or filesystem cannot lock.
type catalogLock interface {
	// Release drops the lock. It is a no-op after the first call.
	Release() error
	// Unsupported reports whether the lock excludes other processes.
	Unsupported() bool
	// Warning describes why an unsupported lock excludes nothing.
	Warning() string
}

// acquireLockFile takes a store's stable sibling lock file. Tests replace it to
// exercise lock failures and degraded locks.
var acquireLockFile = func(ctx context.Context, path string) (catalogLock, error) {
	return filelock.Acquire(ctx, path)
}

// unsupportedLockWarned bounds the degraded-lock warning to one per process:
// every cache and popularity lock would otherwise repeat it.
var unsupportedLockWarned sync.Once

// acquireFileLock takes an exclusive cross-process lock on path and returns the
// closure that releases it. The lock file is never deleted, so every
// cooperating process locks the same inode.
//
// A platform or filesystem without advisory locking degrades to an unlocked
// lock: the protected read-modify-write still runs, and the first such lock in
// the process warns once.
func acquireFileLock(ctx context.Context, path string) (func(), error) {
	lock, err := acquireLockFile(ctx, path)
	if err != nil {
		return nil, err
	}
	if lock.Unsupported() {
		unsupportedLockWarned.Do(func() {
			slog.Warn("model catalog file lock unavailable; continuing without cross-process exclusion", "warning", lock.Warning())
		})
	}
	return func() {
		// Release has no error return here, so a close failure has nowhere to go;
		// the kernel drops the lock with the leaked descriptor at process exit.
		_ = lock.Release()
	}, nil
}
