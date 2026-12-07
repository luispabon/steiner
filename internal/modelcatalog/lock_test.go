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
func useFakeLock(t *testing.T, acquire func() (catalogLock, error)) {
	t.Helper()
	restore := acquireLockFile
	acquireLockFile = func(context.Context, string) (catalogLock, error) { return acquire() }
	t.Cleanup(func() { acquireLockFile = restore })
}

func TestAcquireFileLockReturnsAcquireError(t *testing.T) {
	wantErr := errors.New("open lock file: permission denied")
	useFakeLock(t, func() (catalogLock, error) { return nil, wantErr })

	release, err := acquireFileLock(context.Background(), filepath.Join(t.TempDir(), "x.lock"))
	if release != nil {
		t.Error("acquireFileLock returned a release closure alongside an error")
	}
	if !errors.Is(err, wantErr) {
		t.Fatalf("error = %v, want %v", err, wantErr)
	}
}

func TestAcquireFileLockExcludesOtherHandles(t *testing.T) {
	path := filepath.Join(t.TempDir(), "cache.lock")
	holder, err := filelock.Acquire(context.Background(), path)
	if err != nil {
		t.Fatalf("Acquire() error = %v", err)
	}
	if holder.Unsupported() {
		t.Skip("platform cannot lock files")
	}
	defer func() {
		if err := holder.Release(); err != nil {
			t.Errorf("Release() error = %v", err)
		}
	}()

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
	holder, err := filelock.Acquire(context.Background(), path)
	if err != nil {
		t.Fatalf("Acquire() error = %v", err)
	}
	if holder.Unsupported() {
		t.Skip("platform cannot lock files")
	}
	defer func() {
		if err := holder.Release(); err != nil {
			t.Errorf("Release() error = %v", err)
		}
	}()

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

func TestAcquireFileLockWarnsOnceWhenUnsupported(t *testing.T) {
	var logs bytes.Buffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
	t.Cleanup(func() { slog.SetDefault(previous) })

	// Tests share the process-wide once, so start each run from a clean state.
	unsupportedLockWarned = sync.Once{}
	lock := &fakeCatalogLock{unsupported: true, warning: "file lock /tmp/x.lock unavailable: no locks available"}
	useFakeLock(t, func() (catalogLock, error) { return lock, nil })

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
