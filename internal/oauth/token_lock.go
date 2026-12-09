package oauth

import (
	"context"
	"fmt"
	"log/slog"
	"sync"

	"github.com/luispabon/steiner/internal/filelock"
)

// acquireTokenFileLock takes the token's sibling lock file. Tests replace it to
// present a degraded or failed lock on platforms where locking works.
var acquireTokenFileLock = func(ctx context.Context, path string) (filelock.Handle, error) {
	lock, err := filelock.Acquire(ctx, path)
	if lock == nil {
		return nil, err
	}
	return lock, nil
}

// tokenLockWarnOnce keeps the degraded-lock warning to one per process: a
// refresh cycle acquires the token lock repeatedly.
var tokenLockWarnOnce sync.Once

// acquireTokenLock takes the exclusive cross-process lock on path+".lock" and
// returns its release function, which is never nil on success. The lock file is
// created when missing and never deleted, so every cooperating process locks the
// same file.
//
// Acquisition retries until ctx is done instead of parking in a blocking lock,
// so ctx's deadline bounds the wait while another process or caller holds it.
//
// A platform or filesystem without advisory locking degrades to a lock that
// excludes nothing: the refresh still proceeds, so Codex auth keeps working, and
// the warning is logged once per process. Two processes can then refresh the
// same token file concurrently, where the atomic save is last-wins.
func acquireTokenLock(ctx context.Context, path string) (func(), error) {
	lock, err := acquireTokenFileLock(ctx, path+".lock")
	if err != nil {
		return nil, fmt.Errorf("lock token file: %w", err)
	}
	return filelock.ReleaseFunc(lock, func(warning string) {
		tokenLockWarnOnce.Do(func() {
			slog.Warn("token lock unavailable; concurrent token refreshes are not excluded across processes", "warning", warning)
		})
	}), nil
}
