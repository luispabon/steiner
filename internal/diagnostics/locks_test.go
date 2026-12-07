package diagnostics

import (
	"context"
	"errors"
	"runtime"
	"testing"
	"time"
)

// TestStreamLockTimeout pins the platform bound and the deadline lockStream
// hands the lock. Windows peers hold the stream lock across a whole append, so
// the Unix bound loses records there.
func TestStreamLockTimeout(t *testing.T) {
	want := 100 * time.Millisecond
	if runtime.GOOS == "windows" {
		want = 5 * time.Second
	}
	if streamLockTimeout != want {
		t.Errorf("streamLockTimeout = %s, want %s on %s", streamLockTimeout, want, runtime.GOOS)
	}

	orig := acquireStreamFileLock
	t.Cleanup(func() { acquireStreamFileLock = orig })
	var deadline time.Duration
	acquireStreamFileLock = func(ctx context.Context, _ string) (streamLock, error) {
		d, ok := ctx.Deadline()
		if !ok {
			return nil, errors.New("lock acquire context has no deadline")
		}
		deadline = time.Until(d)
		return nil, errors.New("boom")
	}

	w := &Writer{dir: t.TempDir()}
	if _, ok := w.lockStream("test stream lock", KindCache); ok {
		t.Fatal("lockStream() = true, want false when the lock cannot be acquired")
	}
	if deadline <= 0 || deadline > want {
		t.Errorf("lock deadline = %s, want at most %s", deadline, want)
	}
}
