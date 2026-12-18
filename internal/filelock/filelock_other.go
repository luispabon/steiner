//go:build (!unix && !windows) || aix

package filelock

import (
	"context"
	"errors"
	"os"
)

// errUnsupportedPlatform explains why Acquire, AcquireShared, and TryAcquire
// cannot lock here.
var errUnsupportedPlatform = errors.New("platform has no flock")

// Acquire reports an unsupported Lock on platforms without file locking,
// currently aix and other non-unix, non-windows targets. It creates no lock
// file and never fails: two such processes can modify the protected data concurrently, and the
// caller decides through Lock.Unsupported whether that is acceptable.
func Acquire(_ context.Context, path string) (*Lock, error) {
	return unsupportedLock(path, errUnsupportedPlatform), nil
}

// AcquireShared reports an unsupported Lock on platforms without file locking,
// exactly as Acquire does. It creates no lock file and never fails; the caller
// decides through Lock.Unsupported whether running without a shared claim is
// acceptable.
func AcquireShared(_ context.Context, path string) (*Lock, error) {
	return unsupportedLock(path, errUnsupportedPlatform), nil
}

// TryAcquire reports an unsupported Lock on platforms without file locking and
// creates no lock file, because this platform has no lock to take. It never
// fails, matching Acquire.
func TryAcquire(path string) (*Lock, error) {
	return unsupportedLock(path, errUnsupportedPlatform), nil
}

// TryAcquireExisting reports a missing path exactly as the locking platforms
// do, and otherwise returns an unsupported Lock. It creates no lock file;
// opening the file only proves it exists, because this platform has no lock to
// take.
func TryAcquireExisting(path string) (*Lock, error) {
	return tryLock(path, false, func(*os.File) (lockOutcome, func() error, error) {
		return lockUnavailable, nil, errUnsupportedPlatform
	})
}
