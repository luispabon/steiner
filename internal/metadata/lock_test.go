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

// lockWaitContext returns a context bounded by timeout and cancelled when the
// test ends.
func lockWaitContext(t *testing.T, timeout time.Duration) context.Context {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	t.Cleanup(cancel)
	return ctx
}

// lockAttempt is one acquireFileLock call run on its own goroutine, so a test
// bounds its observation instead of hanging on a lock call that never returns.
type lockAttempt struct {
	// started closes just before the goroutine calls acquireFileLock. It shows
	// the call has begun, not that it reached the kernel wait.
	started  chan struct{}
	results  chan lockResult
	done     chan struct{}
	stopOnce sync.Once
}

// lockResult is one acquireFileLock outcome. acquired reports whether the call
// took the lock; the release closure stays with the attempt goroutine, which is
// its only caller.
type lockResult struct {
	acquired bool
	err      error
}

// startLockAttempt runs one acquireFileLock call on its own goroutine. The
// attempt releases whatever it acquires: a result the test never received is
// released when it arrives after stop, and one the test received is released
// when the test ends.
func startLockAttempt(ctx context.Context, t *testing.T, path string) *lockAttempt {
	t.Helper()
	a := &lockAttempt{
		started: make(chan struct{}),
		results: make(chan lockResult, 1), // buffered, so no reader can strand the sender
		done:    make(chan struct{}),
	}
	t.Cleanup(a.stop)
	go func() {
		close(a.started)
		release, err := acquireFileLock(ctx, path)
		// The attempt keeps the release closure: the test never receives it, so
		// only the goroutine that acquired the lock can release it.
		select {
		case a.results <- lockResult{acquired: release != nil, err: err}:
		case <-a.done:
			releaseLock(release)
			return
		}
		<-a.done
		releaseLock(release)
	}()
	return a
}

// resultWithin returns the attempt's outcome when it arrives within timeout.
func (a *lockAttempt) resultWithin(timeout time.Duration) (lockResult, bool) {
	select {
	case got := <-a.results:
		return got, true
	case <-time.After(timeout):
		return lockResult{}, false
	}
}

// stop tells the attempt its result is no longer needed. The release runs
// asynchronously on the attempt goroutine once done closes, so stop never waits
// on the acquire call: a lock call that ignores its context and never returns
// still leaks that goroutine, and the test reports the timeout instead of
// hanging.
func (a *lockAttempt) stop() {
	a.stopOnce.Do(func() { close(a.done) })
}

func releaseLock(release func()) {
	if release != nil {
		release()
	}
}

func TestAcquireFileLockExcludesConcurrentAcquire(t *testing.T) {
	path := filepath.Join(t.TempDir(), lockFilename)
	held := holdCacheLock(t, path)

	probe := startLockAttempt(lockWaitContext(t, 100*time.Millisecond), t, path)
	<-probe.started
	got, ok := probe.resultWithin(5 * time.Second)
	if !ok {
		t.Fatal("acquireFileLock() did not return while another holder owned the lock")
	}
	if !errors.Is(got.err, context.DeadlineExceeded) {
		t.Fatalf("acquireFileLock() error = %v, want context.DeadlineExceeded while another holder owns the lock", got.err)
	}
	if got.acquired {
		t.Error("acquireFileLock() reported acquiring the lock along with an error")
	}

	if err := held.Release(); err != nil {
		t.Fatalf("Release() error = %v", err)
	}

	first := startLockAttempt(lockWaitContext(t, 5*time.Second), t, path)
	<-first.started
	firstResult, ok := first.resultWithin(5 * time.Second)
	if !ok {
		t.Fatal("acquireFileLock() did not return after the holder released the lock")
	}
	if firstResult.err != nil {
		t.Fatalf("acquireFileLock() after release error = %v, want nil", firstResult.err)
	}
	if !firstResult.acquired {
		t.Fatal("acquireFileLock() succeeded without acquiring the lock")
	}
	first.stop()

	second := startLockAttempt(lockWaitContext(t, 5*time.Second), t, path)
	<-second.started
	secondResult, ok := second.resultWithin(5 * time.Second)
	if !ok {
		t.Fatal("acquireFileLock() did not return after the first attempt stopped")
	}
	if secondResult.err != nil {
		t.Fatalf("acquireFileLock() after the first attempt stopped error = %v, want nil", secondResult.err)
	}
}

func TestAcquireFileLockHonorsCancellation(t *testing.T) {
	path := filepath.Join(t.TempDir(), lockFilename)
	holdCacheLock(t, path)

	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	cancel()

	attempt := startLockAttempt(ctx, t, path)
	<-attempt.started
	got, ok := attempt.resultWithin(5 * time.Second)
	if !ok {
		t.Fatal("acquireFileLock() did not return for a cancelled context")
	}
	if !errors.Is(got.err, context.Canceled) {
		t.Fatalf("acquireFileLock() error = %v, want context.Canceled", got.err)
	}
	if got.acquired {
		t.Error("acquireFileLock() reported acquiring the lock along with an error")
	}
}

func TestAcquireFileLockHandsOffToWaiter(t *testing.T) {
	path := filepath.Join(t.TempDir(), lockFilename)
	held := holdCacheLock(t, path)

	waiter := startLockAttempt(lockWaitContext(t, 30*time.Second), t, path)
	<-waiter.started
	// The call has begun; no outcome inside the window means it has not
	// acquired while the holder still owns the lock.
	if got, ok := waiter.resultWithin(100 * time.Millisecond); ok {
		t.Fatalf("acquireFileLock() before the holder released the lock returned err = %v, want a waiting call", got.err)
	}

	if err := held.Release(); err != nil {
		t.Fatalf("Release() error = %v", err)
	}

	got, ok := waiter.resultWithin(5 * time.Second)
	if !ok {
		t.Fatal("waiter did not acquire the lock after the holder released it")
	}
	if got.err != nil {
		t.Fatalf("waiter acquire error after release = %v, want nil", got.err)
	}
	if !got.acquired {
		t.Fatal("waiter succeeded without acquiring the lock")
	}

	probe := startLockAttempt(lockWaitContext(t, 100*time.Millisecond), t, path)
	<-probe.started
	probeResult, ok := probe.resultWithin(5 * time.Second)
	if !ok {
		t.Fatal("acquireFileLock() did not return while the handed-off lock was held")
	}
	if !errors.Is(probeResult.err, context.DeadlineExceeded) {
		t.Fatalf("acquireFileLock() while the handed-off lock is held error = %v, want context.DeadlineExceeded", probeResult.err)
	}
}

func TestAcquireFileLockCancelsWaiter(t *testing.T) {
	path := filepath.Join(t.TempDir(), lockFilename)
	holdCacheLock(t, path)

	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	waiter := startLockAttempt(ctx, t, path)
	<-waiter.started
	// The call has begun; no outcome inside the window means it has not
	// acquired while the holder still owns the lock.
	if got, ok := waiter.resultWithin(100 * time.Millisecond); ok {
		t.Fatalf("acquireFileLock() before cancellation returned err = %v, want a waiting call", got.err)
	}
	cancel()

	got, ok := waiter.resultWithin(5 * time.Second)
	if !ok {
		t.Fatal("acquireFileLock() did not return after cancellation")
	}
	if !errors.Is(got.err, context.Canceled) {
		t.Fatalf("acquireFileLock() error = %v, want context.Canceled", got.err)
	}
	if got.acquired {
		t.Error("acquireFileLock() reported acquiring the lock along with an error")
	}
}

func TestWriteLockedWarnsOnceAndProceedsWhenLockUnsupported(t *testing.T) {
	logs := captureLockLogs(t)
	lock := &fakeCacheLock{unsupported: true, warning: "platform has no flock"}
	restoreAcquire, restoreOnce := stubAcquireLock(t, func(context.Context, string) (filelock.Handle, error) {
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
		acquire func(context.Context, string) (filelock.Handle, error)
		want    string
		wantErr error
	}{
		{
			name: "acquire error",
			acquire: func(context.Context, string) (filelock.Handle, error) {
				return nil, errAcquire
			},
			want:    "lock cache: flock failed",
			wantErr: errAcquire,
		},
		{
			name: "no lock returned",
			acquire: func(context.Context, string) (filelock.Handle, error) {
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
func stubAcquireLock(t *testing.T, acquire func(context.Context, string) (filelock.Handle, error)) (restoreAcquire, restoreOnce func()) {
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
