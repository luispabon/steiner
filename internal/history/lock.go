package history

import (
	"context"
	"log/slog"

	"github.com/luispabon/steiner/internal/filelock"
)

// historyLock is the part of a history file lock withLock holds. It is an
// interface so a test can present the degraded lock filelock returns only when
// the platform or filesystem cannot lock.
type historyLock interface {
	// Release drops the lock and its lock file descriptor.
	Release() error
	// Unsupported reports whether the lock excludes other processes.
	Unsupported() bool
	// Warning describes why an unsupported lock excludes nothing.
	Warning() string
}

// acquireHistoryLock takes the writer's stable sibling lock file. Tests replace
// it to exercise lock failures and degraded locks.
var acquireHistoryLock = func(ctx context.Context, path string) (historyLock, error) {
	return filelock.Acquire(ctx, path)
}

// warnUnsupportedLock reports a lock that excludes nothing once per writer, so
// a long session does not repeat the warning on every read and write.
func (w *Writer) warnUnsupportedLock(lock historyLock) {
	if !lock.Unsupported() {
		return
	}
	w.warnUnsupported.Do(func() {
		slog.Warn("history: cross-process lock unavailable", "file", w.lockPath(), "reason", lock.Warning())
	})
}
