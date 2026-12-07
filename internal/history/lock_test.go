package history

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/luispabon/steiner/internal/filelock"
)

// requireFileLocking skips a test on a platform or filesystem without advisory
// locking, where cross-process exclusion cannot be observed.
func requireFileLocking(t *testing.T) {
	t.Helper()
	probe, err := filelock.Acquire(context.Background(), filepath.Join(t.TempDir(), "probe.lock"))
	if err != nil {
		t.Fatalf("probe Acquire: %v", err)
	}
	if probe.Unsupported() {
		_ = probe.Release()
		t.Skip("platform cannot lock files")
	}
	if err := probe.Release(); err != nil {
		t.Fatalf("probe Release: %v", err)
	}
}

// stubHistoryLock presents a lock with caller-chosen capabilities, so tests can
// exercise the degraded and release-failure paths on any platform.
type stubHistoryLock struct {
	unsupported bool
	releaseErr  error
	releases    int
}

func (l *stubHistoryLock) Unsupported() bool { return l.unsupported }

func (l *stubHistoryLock) Warning() string { return "stub lock unavailable" }

func (l *stubHistoryLock) Release() error {
	l.releases++
	return l.releaseErr
}

// useStubLock replaces lock acquisition for the duration of the test.
func useStubLock(t *testing.T, lock *stubHistoryLock) {
	t.Helper()
	original := acquireHistoryLock
	acquireHistoryLock = func(context.Context, string) (historyLock, error) {
		return lock, nil
	}
	t.Cleanup(func() { acquireHistoryLock = original })
}

func TestWithLock_WaitsForAnotherWriter(t *testing.T) {
	requireFileLocking(t)
	path := filepath.Join(t.TempDir(), "history.log")
	holder, err := NewWriter(path)
	if err != nil {
		t.Fatalf("NewWriter(holder): %v", err)
	}
	waiter, err := NewWriter(path)
	if err != nil {
		t.Fatalf("NewWriter(waiter): %v", err)
	}

	holding := make(chan struct{})
	release := make(chan struct{})
	holderDone := make(chan error, 1)
	go func() {
		holderDone <- holder.withLock(func() error {
			close(holding)
			<-release
			return nil
		})
	}()
	<-holding

	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	entered := false
	err = waiter.withLockContext(ctx, func() error {
		entered = true
		return nil
	})
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("withLockContext error = %v, want context.DeadlineExceeded while another writer holds the lock", err)
	}
	if entered {
		t.Error("second writer entered the critical section while the first held the lock")
	}

	close(release)
	if err := <-holderDone; err != nil {
		t.Errorf("holding writer error = %v", err)
	}
}

func TestWithLock_ContextCancellation(t *testing.T) {
	requireFileLocking(t)
	w := mustOpenWriter(t, t.TempDir())

	held, err := filelock.Acquire(context.Background(), w.lockPath())
	if err != nil {
		t.Fatalf("Acquire(%q): %v", w.lockPath(), err)
	}
	defer func() {
		if err := held.Release(); err != nil {
			t.Errorf("release held lock: %v", err)
		}
	}()

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	entered := false
	err = w.withLockContext(ctx, func() error {
		entered = true
		return nil
	})
	if !errors.Is(err, context.Canceled) {
		t.Errorf("withLockContext error = %v, want context.Canceled", err)
	}
	if err == nil || !strings.Contains(err.Error(), "lock history") {
		t.Errorf("withLockContext error = %v, want a history lock context", err)
	}
	if entered {
		t.Error("callback ran without acquiring the lock")
	}
}

func TestWithLock_WarnsOnceWhenLockUnsupported(t *testing.T) {
	var buf bytes.Buffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, nil)))
	t.Cleanup(func() { slog.SetDefault(previous) })

	lock := &stubHistoryLock{unsupported: true}
	useStubLock(t, lock)

	w := mustOpenWriter(t, t.TempDir())
	for _, prompt := range []string{"first", "second"} {
		if err := w.Record(prompt); err != nil {
			t.Fatalf("Record(%q): %v", prompt, err)
		}
	}

	const message = "history: cross-process lock unavailable"
	if got := strings.Count(buf.String(), message); got != 1 {
		t.Errorf("unsupported lock warnings = %d, want 1; log: %s", got, buf.String())
	}
	if !strings.Contains(buf.String(), lock.Warning()) {
		t.Errorf("warning does not carry the lock reason: %s", buf.String())
	}
	if lock.releases != 2 {
		t.Errorf("stub lock released %d times, want 2", lock.releases)
	}
}

func TestWithLock_JoinsReleaseError(t *testing.T) {
	lock := &stubHistoryLock{releaseErr: errors.New("close lock file: boom")}
	useStubLock(t, lock)

	w := mustOpenWriter(t, t.TempDir())
	fnErr := errors.New("record failed")
	err := w.withLock(func() error { return fnErr })
	if !errors.Is(err, fnErr) {
		t.Errorf("withLock error = %v, want it to wrap the callback error", err)
	}
	if !errors.Is(err, lock.releaseErr) {
		t.Errorf("withLock error = %v, want it to wrap the release error", err)
	}
}
