// Package filelock provides exclusive and shared cross-process advisory locks
// for steiner's on-disk stores.
//
// A lock protects a data file through a stable sibling lock file, for example
// sessions-index.json.lock. The lock file is created with mode 0600 on Unix
// when missing. Windows uses the inherited directory ACL, not a restrictive ACL
// set by this package. The path is never deleted: data files are rewritten by
// rename, so the lock must live on a stable path.
//
// Exclusive locks exclude every other holder: Acquire waits for one and
// TryAcquire makes a single non-blocking attempt. Shared locks coexist with
// other shared locks and exclude exclusive holders: AcquireShared waits for
// one, so a caller can hold a shared claim that a peer's TryAcquire reports as
// held. Unix targets other than aix use flock, and Windows uses LockFileEx.
// Elsewhere, and on filesystems that report locking as unsupported, Acquire,
// AcquireShared, and TryAcquire degrade to an unlocked Lock instead of failing,
// and the caller inspects Lock.Unsupported to decide whether continuing without
// cross-process exclusion is acceptable.
//
// TryAcquireExisting probes an existing lock file without creating it and
// without waiting, so a caller can ask whether the lock is held right now.
//
// The package never writes warnings itself. Lock.Warning carries the message
// for every unsupported Lock, not once per process, so a caller that cannot
// surface it does not consume it for later callers. Callers own deduplication:
// ReleaseWarnOnce guards a warning sink with a caller-supplied *sync.Once.
package filelock

import (
	"context"
	"errors"
	"fmt"
	"os"
	"sync"
)

// ErrLocked reports that TryAcquire or TryAcquireExisting found the lock held
// by another handle. Acquire and AcquireShared never return it, because they
// wait for the lock instead of reporting the contention.
var ErrLocked = errors.New("lock is held by another process")

// lockOutcome classifies one non-blocking lock attempt. Each platform file maps
// its own error codes onto it, so Acquire and TryAcquireExisting agree on what
// counts as contention, as a filesystem that cannot lock, and as a real
// failure.
type lockOutcome int

const (
	lockAcquired    lockOutcome = iota
	lockBusy                    // another process holds the lock
	lockUnavailable             // the platform or filesystem cannot lock at all
	lockFailed                  // any other lock error
)

// lockMode selects whether a lock excludes every other holder or shares the
// path with other shared holders.
type lockMode int

const (
	lockExclusive lockMode = iota
	lockShared
)

// Handle is the lock behaviour a caller depends on: release the lock, ask
// whether it excludes other processes, and read why it does not. *Lock
// implements it; callers that swap an acquisition for a test fake implement it
// to stand in for the degraded Lock a platform or filesystem returns.
type Handle interface {
	// Release drops the lock. It is a no-op after the first call.
	Release() error
	// Unsupported reports whether the lock excludes other processes.
	Unsupported() bool
	// Warning describes why an unsupported lock excludes nothing.
	Warning() string
}

// Lock is a cross-process exclusive or shared lock, or a placeholder reported
// through Unsupported when the platform or filesystem could not provide one.
// Release it when the protected work finishes.
//
// Lock holds its lock file descriptor until Release, so the kernel lock lasts
// exactly as long as the Lock value.
//
// A Lock is not reentrant: while one Lock holds a path exclusively, a second
// Acquire, AcquireShared, or TryAcquire of the same path in the same process
// waits or fails, because flock binds to the open file description rather than
// the process. Shared holders coexist, so two AcquireShared calls on one path
// both succeed. A Lock is also not safe for concurrent use: concurrent Release
// calls, or Release racing another Lock method, are unsupported and may report
// a close error, so release a Lock once, from the goroutine that acquired it,
// when the lock protects shared state.
type Lock struct {
	file        *os.File
	unlock      func() error
	unsupported bool
	warning     string
}

// Unsupported reports whether l holds no cross-process lock, so another process
// can modify the protected data concurrently.
func (l *Lock) Unsupported() bool { return l.unsupported }

// Warning returns the message a caller should route to its warning sink when
// Unsupported reports true. It is empty for a real lock.
//
// Warning is not consumed by reading it, and it repeats for every unsupported
// Lock, so a caller without a sink cannot hide the degradation from the next
// one. Callers that surface it own any deduplication.
func (l *Lock) Warning() string { return l.warning }

// Chmod changes the mode of the held lock file through its open descriptor, so
// a symlink swapped in at the lock path cannot redirect the change. A released
// or unsupported Lock holds no descriptor and reports an error.
func (l *Lock) Chmod(mode os.FileMode) error {
	if l.file == nil {
		return errors.New("chmod lock file: lock holds no open lock file")
	}
	if err := l.file.Chmod(mode); err != nil {
		return fmt.Errorf("chmod lock file: %w", err)
	}
	return nil
}

// Release unlocks when needed and closes its file descriptor. Closing the last
// descriptor also releases the kernel lock.
// Release is a no-op after the first call, and an unsupported Lock has nothing
// to release. Concurrent Release calls are not supported.
//
// When both the unlock and the close fail, Release reports both errors, close
// first, so neither failure is lost.
func (l *Lock) Release() error {
	if l.file == nil {
		return nil
	}
	file := l.file
	l.file = nil
	var unlockErr error
	if l.unlock != nil {
		unlockErr = l.unlock()
		l.unlock = nil
	}
	var errs []error
	if err := file.Close(); err != nil {
		errs = append(errs, fmt.Errorf("close lock file: %w", err))
	}
	if unlockErr != nil {
		errs = append(errs, fmt.Errorf("unlock lock file: %w", unlockErr))
	}
	return errors.Join(errs...)
}

// ReleaseFunc returns the closure that releases handle, for a caller that hands
// out a release function instead of holding the lock itself. The closure
// discards the release error: a failed close only leaks the descriptor until
// process exit, and the kernel drops the lock with it.
//
// warn receives handle.Warning() when handle excludes nothing, so callers route
// it to their own warning sink. ReleaseFunc calls warn on every unsupported
// lock; a caller that wants one warning per process guards warn with its own
// sync.Once.
func ReleaseFunc(handle Handle, warn func(warning string)) func() {
	if handle.Unsupported() {
		warn(handle.Warning())
	}
	return func() { _ = handle.Release() }
}

// AcquireRequired acquires the lock on path for a caller that needs a Handle
// rather than a *Lock. On failure it returns a nil Handle, not the typed-nil
// *Lock that reads as acquired to an interface comparison; a nil Handle with a
// nil error never escapes.
func AcquireRequired(ctx context.Context, path string) (Handle, error) {
	lock, err := Acquire(ctx, path)
	if err != nil {
		return nil, err
	}
	if lock == nil {
		return nil, errors.New("acquire lock: no lock returned")
	}
	return lock, nil
}

// ReleaseWarnOnce is ReleaseFunc with once-per-process warning deduplication,
// so repeated unsupported locks call warn at most once for the given once.
func ReleaseWarnOnce(handle Handle, warn func(warning string), once *sync.Once) func() {
	return ReleaseFunc(handle, func(warning string) {
		once.Do(func() { warn(warning) })
	})
}

// openLockFile opens the lock file, creating it with mode 0600 when create is
// true and leaving a missing file as an fs.ErrNotExist error otherwise.
func openLockFile(path string, create bool) (*os.File, error) {
	flags := os.O_RDWR
	if create {
		flags |= os.O_CREATE
	}
	file, err := os.OpenFile(path, flags, 0o600)
	if err != nil {
		return nil, fmt.Errorf("open lock file: %w", err)
	}
	return file, nil
}

// tryLock makes one non-blocking attempt on path, creating the lock file with
// mode 0600 when create is true. It never retries, and it closes the file on
// every path that returns no real Lock.
func tryLock(path string, create bool, attempt func(*os.File) (lockOutcome, func() error, error)) (*Lock, error) {
	file, err := openLockFile(path, create)
	if err != nil {
		return nil, err
	}
	outcome, unlock, lockErr := attempt(file)
	switch outcome {
	case lockAcquired:
		return &Lock{file: file, unlock: unlock}, nil
	case lockUnavailable:
		_ = file.Close() // best-effort close when locking is unsupported
		return unsupportedLock(path, lockErr), nil
	case lockBusy:
		_ = file.Close() // best-effort close on contention
		return nil, fmt.Errorf("lock file %s: %w", path, ErrLocked)
	}
	_ = file.Close() // best-effort close after lock failure
	return nil, fmt.Errorf("lock file: %w", lockErr)
}

// unsupportedLock builds the placeholder Acquire returns when locking is
// unavailable. Every unsupported Lock carries its warning.
func unsupportedLock(path string, cause error) *Lock {
	return &Lock{
		unsupported: true,
		warning:     fmt.Sprintf("file lock %s unavailable: %v; continuing without cross-process exclusion", path, cause),
	}
}
