//go:build (unix && !aix) || windows

package filelock

import (
	"context"
	"fmt"
	"os"
	"time"
)

// retryInterval is the pause between non-blocking lock attempts while another
// process holds the lock.
const retryInterval = 10 * time.Millisecond

// acquireWith opens the persistent lock file with mode 0600 and retries the
// platform attempt until it acquires the lock, fails, degrades, or ctx is done.
// It closes the file on every path that returns no Lock.
func acquireWith(ctx context.Context, path string, attempt func(*os.File) (lockOutcome, func() error, error)) (*Lock, error) {
	file, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, fmt.Errorf("open lock file: %w", err)
	}
	for {
		outcome, unlock, lockErr := attempt(file)
		switch outcome {
		case lockAcquired:
			return &Lock{file: file, unlock: unlock}, nil
		case lockUnavailable:
			_ = file.Close() // best-effort close when locking is unsupported
			return unsupportedLock(path, lockErr), nil
		case lockFailed:
			_ = file.Close() // best-effort close after lock failure
			return nil, fmt.Errorf("lock file: %w", lockErr)
		}
		// Another process holds the lock; retry until ctx says stop.
		select {
		case <-ctx.Done():
			_ = file.Close() // best-effort close after cancellation
			return nil, fmt.Errorf("wait for lock file: %w", ctx.Err())
		case <-time.After(retryInterval):
		}
	}
}
