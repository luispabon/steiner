package history

import (
	"context"
	"log/slog"

	"github.com/luispabon/steiner/internal/filelock"
)

// acquireHistoryLock takes the writer's stable sibling lock file. Tests replace
// it to exercise lock failures and degraded locks.
var acquireHistoryLock = func(ctx context.Context, path string) (filelock.Handle, error) {
	lock, err := filelock.Acquire(ctx, path)
	if lock == nil {
		return nil, err
	}
	return lock, nil
}

// warnUnsupportedLock reports a lock that excludes nothing once per writer, so
// a long session does not repeat the warning on every read and write.
func (w *Writer) warnUnsupportedLock(lock filelock.Handle) {
	if !lock.Unsupported() {
		return
	}
	w.warnUnsupported.Do(func() {
		slog.Warn("history: cross-process lock unavailable", "file", w.lockPath(), "reason", lock.Warning())
	})
}
