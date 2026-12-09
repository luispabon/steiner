package modelcatalog

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/luispabon/steiner/internal/filelock"
)

// fakeCatalogLock is a lock whose Unsupported and Warning results a test
// chooses, standing in for the degraded lock filelock returns on platforms and
// filesystems without advisory locking.
type fakeCatalogLock struct {
	unsupported bool
	warning     string
	released    bool
}

func (f *fakeCatalogLock) Release() error    { f.released = true; return nil }
func (f *fakeCatalogLock) Unsupported() bool { return f.unsupported }
func (f *fakeCatalogLock) Warning() string   { return f.warning }

// useFakeLock replaces the lock acquisition for the test and restores it after.
func useFakeLock(t *testing.T, acquire func() (filelock.Handle, error)) {
	t.Helper()
	restore := acquireLockFile
	acquireLockFile = func(context.Context, string) (filelock.Handle, error) { return acquire() }
	t.Cleanup(func() { acquireLockFile = restore })
}

// holdFileLock takes path's real lock for the test, skipping platforms that
// cannot lock files, and releases it at cleanup.
func holdFileLock(t *testing.T, path string) *filelock.Lock {
	t.Helper()
	holder, err := filelock.Acquire(context.Background(), path)
	if err != nil {
		t.Fatalf("Acquire() error = %v", err)
	}
	if holder.Unsupported() {
		t.Skip("platform cannot lock files")
	}
	t.Cleanup(func() {
		if err := holder.Release(); err != nil {
			t.Errorf("Release() error = %v", err)
		}
	})
	return holder
}

func TestAcquireFileLockReturnsAcquireError(t *testing.T) {
	wantErr := errors.New("open lock file: permission denied")
	useFakeLock(t, func() (filelock.Handle, error) { return nil, wantErr })

	release, err := acquireFileLock(context.Background(), filepath.Join(t.TempDir(), "x.lock"))
	if release != nil {
		t.Error("acquireFileLock returned a release closure alongside an error")
	}
	if !errors.Is(err, wantErr) {
		t.Fatalf("error = %v, want %v", err, wantErr)
	}
}

// TestAcquireLockFileReturnsNilHandleOnFailure keeps the seam from handing back
// a typed nil *Lock, which reads as acquired to a nil interface check.
func TestAcquireLockFileReturnsNilHandleOnFailure(t *testing.T) {
	lock, err := acquireLockFile(context.Background(), filepath.Join(t.TempDir(), "missing", "x.lock"))
	if err == nil {
		t.Fatal("acquireLockFile error = nil, want the open failure")
	}
	if lock != nil {
		t.Errorf("acquireLockFile lock = %#v, want a nil Handle on failure", lock)
	}
}

func TestAcquireFileLockExcludesOtherHandles(t *testing.T) {
	path := filepath.Join(t.TempDir(), "cache.lock")
	holder := holdFileLock(t, path)

	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	release, err := acquireFileLock(ctx, path)
	if err == nil {
		release()
		t.Fatal("acquireFileLock passed a lock another handle holds")
	}
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("error = %v, want context.DeadlineExceeded", err)
	}

	if err := holder.Release(); err != nil {
		t.Fatalf("Release() error = %v", err)
	}
	release, err = acquireFileLock(context.Background(), path)
	if err != nil {
		t.Fatalf("acquireFileLock after release error = %v", err)
	}
	release()
}

func TestAcquireFileLockHonorsCanceledContext(t *testing.T) {
	path := filepath.Join(t.TempDir(), "popularity.lock")
	holdFileLock(t, path)

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	release, err := acquireFileLock(ctx, path)
	if err == nil {
		release()
		t.Fatal("acquireFileLock ignored a canceled context")
	}
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("error = %v, want context.Canceled", err)
	}
}

func TestAcquireFileLockHandsOffOnRelease(t *testing.T) {
	path := filepath.Join(t.TempDir(), "handoff.lock")
	holder := holdFileLock(t, path)

	type acquisition struct {
		release func()
		err     error
	}
	acquired := make(chan acquisition, 1)
	waiterDone := make(chan struct{})
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	go func() {
		release, err := acquireFileLock(ctx, path)
		acquired <- acquisition{release: release, err: err}
		close(waiterDone)
	}()
	// A waiter still blocked at the end of a failed test is canceled and then
	// awaited, because cancellation is asynchronous: a late acquisition after
	// the cancel still returns a lock. The buffered send precedes waiterDone,
	// so the drain cannot race the result, and a result already consumed by the
	// test leaves the channel empty, so nothing is released twice.
	t.Cleanup(func() {
		cancel()
		select {
		case <-waiterDone:
		case <-time.After(5 * time.Second):
			t.Error("waiter did not finish after cancellation")
			return
		}
		select {
		case got := <-acquired:
			if got.release != nil {
				got.release()
			}
		default:
		}
	})

	select {
	case got := <-acquired:
		if got.release != nil {
			got.release()
		}
		t.Fatalf("waiter returned while the lock was held: %v", got.err)
	case <-time.After(100 * time.Millisecond):
	}

	if err := holder.Release(); err != nil {
		t.Fatalf("Release() error = %v", err)
	}
	select {
	case got := <-acquired:
		if got.err != nil {
			t.Fatalf("waiter error after handoff = %v", got.err)
		}
		got.release()
	case <-time.After(5 * time.Second):
		t.Fatal("waiter did not acquire the lock after release")
	}
}

func TestAcquireFileLockCanceledWhileWaiting(t *testing.T) {
	path := filepath.Join(t.TempDir(), "cancel.lock")
	holdFileLock(t, path)

	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	waited := make(chan error, 1)
	go func() {
		release, err := acquireFileLock(ctx, path)
		if release != nil {
			release()
		}
		waited <- err
	}()

	select {
	case err := <-waited:
		t.Fatalf("acquireFileLock returned while the lock was held: %v", err)
	case <-time.After(100 * time.Millisecond):
	}

	cancel()
	select {
	case err := <-waited:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("error after cancel = %v, want context.Canceled", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("acquireFileLock ignored cancellation while waiting")
	}
}

func TestAcquireFileLockWarnsOnceWhenUnsupported(t *testing.T) {
	var logs bytes.Buffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
	t.Cleanup(func() { slog.SetDefault(previous) })

	// Tests share the process-wide once, so start each run from a clean state.
	unsupportedLockWarned = sync.Once{}
	lock := &fakeCatalogLock{unsupported: true, warning: "file lock /tmp/x.lock unavailable: no locks available"}
	useFakeLock(t, func() (filelock.Handle, error) { return lock, nil })

	for range 3 {
		release, err := acquireFileLock(context.Background(), "/tmp/x.lock")
		if err != nil {
			t.Fatalf("acquireFileLock error = %v", err)
		}
		release()
	}
	if !lock.released {
		t.Error("release closure did not release the unsupported lock")
	}
	if got := strings.Count(logs.String(), "level=WARN"); got != 1 {
		t.Fatalf("warnings = %d, want 1 bounded per process; log:\n%s", got, logs.String())
	}
	if !strings.Contains(logs.String(), lock.warning) {
		t.Errorf("warning log does not carry %q; log:\n%s", lock.warning, logs.String())
	}
}

func TestLockPathsUnchanged(t *testing.T) {
	digest := sha256.Sum256([]byte("provider"))
	wantCacheLock := hex.EncodeToString(digest[:])[:16] + ".lock"

	dir := t.TempDir()
	cache := &Cache{Dir: dir}
	release, err := cache.lock("provider")
	if err != nil {
		t.Fatalf("cache lock error = %v", err)
	}
	release()
	if _, err := os.Stat(filepath.Join(dir, wantCacheLock)); err != nil {
		t.Errorf("cache lock file = %v, want %s in %s", err, wantCacheLock, dir)
	}

	store := NewStore(filepath.Join(t.TempDir(), popularityFilename))
	if err := store.Record("provider", "model"); err != nil {
		t.Fatalf("Record() error = %v", err)
	}
	if _, err := os.Stat(store.path + ".lock"); err != nil {
		t.Errorf("popularity lock file = %v, want %s.lock", err, store.path)
	}
}
