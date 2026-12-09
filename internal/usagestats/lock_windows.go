//go:build windows

package usagestats

import (
	"context"
	"fmt"
	"sync"

	"github.com/luispabon/steiner/internal/filelock"
)

// storeFileLock is the part of a *filelock.Lock the locker uses. Narrowing it
// lets a test drive windowsFileLocker's unsupported-lock path.
type storeFileLock interface {
	Unsupported() bool
	Release() error
}

// acquireStoreLock takes the sibling-file lock. Only tests replace it, to reach
// the unsupported and acquisition-error paths of windowsFileLocker.
var acquireStoreLock = func(ctx context.Context, path string) (storeFileLock, error) {
	lock, err := filelock.Acquire(ctx, path)
	if err != nil {
		return nil, err
	}
	return lock, nil
}

// windowsFileLocker takes LockFileEx locks through internal/filelock. A
// byte-range lock belongs to the handle that took it and lasts until released,
// so the locker keeps that handle open between lock and unlock, keyed by data
// path. The descriptor the store passes is its own handle on the same lock file
// and cannot carry the lock.
type windowsFileLocker struct {
	mu    sync.Mutex
	locks map[string]*windowsLock
}

// windowsLock is the per-path lock state. holder serializes the callers that
// share one locker before they touch the kernel lock: a second LockFileEx inside
// this process would wait on the first one's handle, which never completes.
type windowsLock struct {
	holder sync.Mutex
	lock   storeFileLock
}

func newFileLocker() fileLocker {
	return &windowsFileLocker{locks: make(map[string]*windowsLock)}
}

func (l *windowsFileLocker) lock(_ uintptr, dataPath string) error {
	path := dataPath + ".lock"
	entry := l.entry(path)
	entry.holder.Lock()
	lock, err := acquireStoreLock(context.Background(), path)
	if err != nil {
		entry.holder.Unlock()
		return fmt.Errorf("acquire store lock: %w", err)
	}
	if lock.Unsupported() {
		// Fail closed. An unsupported Lock holds no handle, so Release only
		// drops it; the lock's own warning is not used because it says the
		// write continues without exclusion, which is what must not happen.
		_ = lock.Release() //nolint:errcheck // no handle to lose on an unsupported lock
		entry.holder.Unlock()
		return fmt.Errorf("%w: %s", errLockingUnsupported, path)
	}
	entry.lock = lock
	return nil
}

func (l *windowsFileLocker) unlock(_ uintptr, dataPath string) error {
	path := dataPath + ".lock"
	l.mu.Lock()
	entry, ok := l.locks[path]
	l.mu.Unlock()
	if !ok {
		return fmt.Errorf("release store lock: %s not held", path)
	}
	// The caller that locked this path holds entry.holder, so reading entry.lock
	// here is safe.
	lock := entry.lock
	if lock == nil {
		return fmt.Errorf("release store lock: %s not held", path)
	}
	entry.lock = nil
	err := lock.Release()
	entry.holder.Unlock()
	if err != nil {
		return fmt.Errorf("release store lock: %w", err)
	}
	return nil
}

// entry returns the lock state for path, creating it on first use.
func (l *windowsFileLocker) entry(path string) *windowsLock {
	l.mu.Lock()
	defer l.mu.Unlock()
	entry, ok := l.locks[path]
	if !ok {
		entry = &windowsLock{}
		l.locks[path] = entry
	}
	return entry
}
