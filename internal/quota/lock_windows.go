//go:build windows

package quota

import (
	"context"
	"fmt"
	"sync"

	"github.com/luispabon/steiner/internal/filelock"
)

// storeFileLock is the part of filelock.Lock this package uses. It is an
// interface so a test can present the unsupported or failing lock a Windows
// filesystem cannot force.
type storeFileLock interface {
	Unsupported() bool
	Warning() string
	Release() error
}

// acquireStoreLock takes the store lock. Tests replace it to exercise
// unsupported and failing acquisition.
var acquireStoreLock = func(ctx context.Context, path string) (storeFileLock, error) {
	lock, err := filelock.Acquire(ctx, path)
	if lock == nil {
		return nil, err
	}
	return lock, nil
}

// heldLocks keeps the locks lockFile takes until unlockFile releases them,
// keyed by the store's lock-file descriptor because the two functions share no
// other state.
var heldLocks = struct {
	sync.Mutex
	byFD map[uintptr]storeFileLock
}{byFD: make(map[uintptr]storeFileLock)}

// lockFile takes an exclusive lock on dataPath+".lock", blocking until it is
// available the way flock does. Windows has no flock, so fd only keys the
// retained lock for unlockFile. A lock that excludes nothing is released and
// reported through errLockingUnsupported, so Append never writes unlocked.
func lockFile(fd uintptr, dataPath string) error {
	lockPath := dataPath + ".lock"
	lock, err := acquireStoreLock(context.Background(), lockPath)
	if err != nil {
		return fmt.Errorf("lock %s: %w", lockPath, err)
	}
	if lock.Unsupported() {
		warning := lock.Warning()
		_ = lock.Release() // best-effort: there is no lock to keep either way
		return fmt.Errorf("%w: %s", errLockingUnsupported, warning)
	}
	heldLocks.Lock()
	defer heldLocks.Unlock()
	heldLocks.byFD[fd] = lock
	return nil
}

// unlockFile releases the lock lockFile retained for fd. It is a no-op when fd
// holds no lock.
func unlockFile(fd uintptr) error {
	heldLocks.Lock()
	lock := heldLocks.byFD[fd]
	delete(heldLocks.byFD, fd)
	heldLocks.Unlock()
	if lock == nil {
		return nil
	}
	return lock.Release()
}
