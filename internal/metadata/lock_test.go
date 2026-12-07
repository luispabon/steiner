package metadata

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/luispabon/steiner/internal/filelock"
)

// holdCacheLock takes a real lock on path for the test to hold, skipping when
// the platform cannot lock files.
func holdCacheLock(t *testing.T, path string) *filelock.Lock {
	t.Helper()
	lock, err := filelock.Acquire(context.Background(), path)
	if err != nil {
		t.Fatalf("Acquire(%s) error = %v", path, err)
	}
	if lock.Unsupported() {
		_ = lock.Release()
		t.Skip("platform cannot lock files")
	}
	t.Cleanup(func() { _ = lock.Release() })
	return lock
}

func TestAcquireFileLockExcludesConcurrentAcquire(t *testing.T) {
	path := filepath.Join(t.TempDir(), lockFilename)
	held := holdCacheLock(t, path)

	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	if _, err := acquireFileLock(ctx, path); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("acquireFileLock() error = %v, want context.DeadlineExceeded while another holder owns the lock", err)
	}

	if err := held.Release(); err != nil {
		t.Fatalf("Release() error = %v", err)
	}
	release, err := acquireFileLock(context.Background(), path)
	if err != nil {
		t.Fatalf("acquireFileLock() after release error = %v, want nil", err)
	}
	release()

	again, err := acquireFileLock(context.Background(), path)
	if err != nil {
		t.Fatalf("acquireFileLock() after release closure error = %v, want nil", err)
	}
	again()
}

func TestAcquireFileLockHonorsCancellation(t *testing.T) {
	path := filepath.Join(t.TempDir(), lockFilename)
	holdCacheLock(t, path)

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := acquireFileLock(ctx, path); !errors.Is(err, context.Canceled) {
		t.Fatalf("acquireFileLock() error = %v, want context.Canceled", err)
	}
}

// lockWaiter is one acquireFileLock call run on its own goroutine.
type lockWaiter struct {
	release func()
	err     error
}

func TestAcquireFileLockHandsOffToWaiter(t *testing.T) {
	path := filepath.Join(t.TempDir(), lockFilename)
	held := holdCacheLock(t, path)

	waiterCtx, waiterCancel := context.WithTimeout(context.Background(), 30*time.Second)
	t.Cleanup(waiterCancel)
	// Buffered, so a failed test never strands the waiter on its send.
	acquired := make(chan lockWaiter, 1)
	go func() {
		release, err := acquireFileLock(waiterCtx, path)
		acquired <- lockWaiter{release: release, err: err}
	}()

	// A waiter must not slip past the holder.
	select {
	case got := <-acquired:
		t.Fatalf("acquireFileLock() before the holder released the lock returned err = %v, want a blocked waiter", got.err)
	case <-time.After(100 * time.Millisecond):
	}

	if err := held.Release(); err != nil {
		t.Fatalf("Release() error = %v", err)
	}

	var got lockWaiter
	select {
	case got = <-acquired:
	case <-time.After(5 * time.Second):
		t.Fatal("waiter did not acquire the lock after the holder released it")
	}
	if got.err != nil {
		t.Fatalf("waiter acquire error after release = %v, want nil", got.err)
	}
	t.Cleanup(got.release)

	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	if _, err := acquireFileLock(ctx, path); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("acquireFileLock() while the handed-off lock is held error = %v, want context.DeadlineExceeded", err)
	}
}

func TestAcquireFileLockCancelsWaiter(t *testing.T) {
	path := filepath.Join(t.TempDir(), lockFilename)
	holdCacheLock(t, path)

	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	acquired := make(chan lockWaiter, 1)
	go func() {
		release, err := acquireFileLock(ctx, path)
		acquired <- lockWaiter{release: release, err: err}
	}()

	// Let the waiter block on the held lock, then cancel it mid-wait.
	select {
	case got := <-acquired:
		if got.release != nil {
			got.release()
		}
		t.Fatalf("acquireFileLock() before cancellation returned err = %v, want a blocked waiter", got.err)
	case <-time.After(100 * time.Millisecond):
	}
	cancel()

	select {
	case got := <-acquired:
		if got.release != nil {
			got.release()
		}
		if !errors.Is(got.err, context.Canceled) {
			t.Fatalf("acquireFileLock() error = %v, want context.Canceled", got.err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("acquireFileLock() did not return after cancellation")
	}
}

func TestWriteLockedWarnsOnceAndProceedsWhenLockUnsupported(t *testing.T) {
	logs := captureLockLogs(t)
	lock := &fakeCacheLock{unsupported: true, warning: "platform has no flock"}
	restoreAcquire, restoreOnce := stubAcquireLock(t, func(context.Context, string) (cacheLock, error) {
		return lock, nil
	})
	defer restoreAcquire()
	defer restoreOnce()

	c := newTestCache(t)
	writes := 0
	for range 3 {
		if err := c.writeLocked(context.Background(), func() error {
			writes++
			return nil
		}); err != nil {
			t.Fatalf("writeLocked() error = %v, want nil on an unsupported lock", err)
		}
	}
	if writes != 3 {
		t.Errorf("writes = %d, want 3: an unsupported lock must not skip the write", writes)
	}
	if lock.releases != 3 {
		t.Errorf("releases = %d, want 3", lock.releases)
	}

	records := logs.records()
	if len(records) != 1 {
		t.Fatalf("logged %d records, want exactly one warning per process", len(records))
	}
	if records[0].Level != slog.LevelWarn {
		t.Errorf("level = %v, want %v", records[0].Level, slog.LevelWarn)
	}
	var warning string
	records[0].Attrs(func(a slog.Attr) bool {
		if a.Key == "warning" {
			warning = a.Value.String()
		}
		return true
	})
	if !strings.Contains(warning, "platform has no flock") {
		t.Errorf("warning attr = %q, want it to carry the lock warning", warning)
	}
}

func TestWriteLockedFailsWhenLockUnavailable(t *testing.T) {
	errAcquire := errors.New("flock failed")
	tests := []struct {
		name    string
		acquire func(context.Context, string) (cacheLock, error)
		want    string
		wantErr error
	}{
		{
			name: "acquire error",
			acquire: func(context.Context, string) (cacheLock, error) {
				return nil, errAcquire
			},
			want:    "lock cache: flock failed",
			wantErr: errAcquire,
		},
		{
			name: "no lock returned",
			acquire: func(context.Context, string) (cacheLock, error) {
				return nil, nil
			},
			want: "no lock returned",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			restoreAcquire, _ := stubAcquireLock(t, tt.acquire)
			defer restoreAcquire()

			c := newTestCache(t)
			ran := false
			err := c.writeLocked(context.Background(), func() error {
				ran = true
				return nil
			})
			if err == nil {
				t.Fatal("writeLocked() error = nil, want a lock failure")
			}
			if !strings.Contains(err.Error(), tt.want) {
				t.Errorf("writeLocked() error = %v, want it to contain %q", err, tt.want)
			}
			if tt.wantErr != nil && !errors.Is(err, tt.wantErr) {
				t.Errorf("writeLocked() error = %v, want it to wrap %v", err, tt.wantErr)
			}
			if ran {
				t.Error("write ran without the lock")
			}
		})
	}
}

// TestRefreshFetchesBeforeTakingCacheLock proves the network fetch stays outside
// the local-write critical section: the HTTP handler holds the lock the whole
// time it responds, so a lock taken before the fetch would time it out.
func TestRefreshFetchesBeforeTakingCacheLock(t *testing.T) {
	c := newTestCache(t)
	lockPath := filepath.Join(c.Dir, lockFilename)
	probe := holdCacheLock(t, lockPath)
	if err := probe.Release(); err != nil {
		t.Fatalf("probe Release() error = %v", err)
	}

	probeErrs := make(chan error, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
		defer cancel()
		lock, err := filelock.Acquire(ctx, lockPath)
		if err == nil {
			_ = lock.Release()
		}
		probeErrs <- err
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"models":{}}`))
	}))
	defer srv.Close()

	c.HTTPClient = &http.Client{Transport: &redirectTransport{target: srv.URL}}
	if err := c.Refresh(context.Background()); err != nil {
		t.Fatalf("Refresh() error = %v", err)
	}
	select {
	case err := <-probeErrs:
		if err != nil {
			t.Fatalf("cache lock was held during the fetch: probe Acquire error = %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("HTTP handler never probed the cache lock")
	}
}

// fakeCacheLock stands in for the degraded lock filelock returns only when the
// platform or filesystem cannot lock.
type fakeCacheLock struct {
	unsupported bool
	warning     string
	releases    int
}

func (f *fakeCacheLock) Unsupported() bool { return f.unsupported }
func (f *fakeCacheLock) Warning() string   { return f.warning }

func (f *fakeCacheLock) Release() error {
	f.releases++
	return nil
}

// stubAcquireLock replaces the lock seam and clears the once-only warning state
// the test asserts on. Both restores must run when the test ends.
func stubAcquireLock(t *testing.T, acquire func(context.Context, string) (cacheLock, error)) (restoreAcquire, restoreOnce func()) {
	t.Helper()
	origAcquire := acquireLock
	acquireLock = acquire
	unsupportedLockWarnOnce = sync.Once{}
	return func() { acquireLock = origAcquire }, func() { unsupportedLockWarnOnce = sync.Once{} }
}

// lockLogCapture records every slog record so a test can assert the bounded
// degraded-lock warning.
type lockLogCapture struct {
	mu      sync.Mutex
	entries []slog.Record
}

func captureLockLogs(t *testing.T) *lockLogCapture {
	t.Helper()
	capture := &lockLogCapture{}
	previous := slog.Default()
	slog.SetDefault(slog.New(capture))
	t.Cleanup(func() { slog.SetDefault(previous) })
	return capture
}

func (c *lockLogCapture) Enabled(context.Context, slog.Level) bool { return true }

func (c *lockLogCapture) Handle(_ context.Context, r slog.Record) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.entries = append(c.entries, r.Clone())
	return nil
}

func (c *lockLogCapture) WithAttrs([]slog.Attr) slog.Handler { return c }
func (c *lockLogCapture) WithGroup(string) slog.Handler      { return c }

func (c *lockLogCapture) records() []slog.Record {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]slog.Record(nil), c.entries...)
}
