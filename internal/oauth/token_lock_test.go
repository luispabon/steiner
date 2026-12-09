package oauth

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/luispabon/steiner/internal/filelock"
)

// fakeTokenFileLock stands in for the degraded lock filelock returns when the
// platform or filesystem cannot lock.
type fakeTokenFileLock struct {
	releases    int
	unsupported bool
	warning     string
}

func (f *fakeTokenFileLock) Release() error    { f.releases++; return nil }
func (f *fakeTokenFileLock) Unsupported() bool { return f.unsupported }
func (f *fakeTokenFileLock) Warning() string   { return f.warning }

// captureSlogTokens routes slog output to a buffer for the rest of the test.
func captureSlogTokens(t *testing.T) *bytes.Buffer {
	t.Helper()
	var logs bytes.Buffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
	t.Cleanup(func() { slog.SetDefault(previous) })
	return &logs
}

func TestAcquireTokenLockHonoursContext(t *testing.T) {
	if !tokenLockSupported {
		t.Skip("cross-process token lock is unavailable on this platform")
	}

	path := filepath.Join(t.TempDir(), "token.json")
	release, err := acquireTokenLock(context.Background(), path)
	if err != nil {
		t.Fatalf("acquireTokenLock() error = %v", err)
	}
	// Release is a no-op after the first call, so cleanup also covers the
	// explicit release below.
	t.Cleanup(release)

	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	if _, err := acquireTokenLock(ctx, path); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("acquireTokenLock() error = %v, want context.DeadlineExceeded", err)
	}

	release()
	reacquired, err := acquireTokenLock(context.Background(), path)
	if err != nil {
		t.Fatalf("acquireTokenLock() after release error = %v, want the lock to be free", err)
	}
	reacquired()
}

func TestAcquireTokenLockFileMode(t *testing.T) {
	if !tokenLockSupported {
		t.Skip("cross-process token lock is unavailable on this platform")
	}
	if runtime.GOOS == "windows" {
		t.Skip("Windows applies the inherited directory ACL and reports a synthesized mode")
	}

	path := filepath.Join(t.TempDir(), "token.json")
	release, err := acquireTokenLock(context.Background(), path)
	if err != nil {
		t.Fatalf("acquireTokenLock() error = %v", err)
	}
	defer release()

	info, err := os.Stat(path + ".lock")
	if err != nil {
		t.Fatalf("Stat() error = %v", err)
	}
	if mode := info.Mode().Perm(); mode != 0o600 {
		t.Errorf("lock file mode = %o, want 0o600", mode)
	}
}

func TestAcquireTokenLockWarnsOnceWhenUnsupported(t *testing.T) {
	restoreAcquire := acquireTokenFileLock
	t.Cleanup(func() { acquireTokenFileLock = restoreAcquire })
	tokenLockWarnOnce = sync.Once{}
	t.Cleanup(func() { tokenLockWarnOnce = sync.Once{} })
	logs := captureSlogTokens(t)

	var locks []*fakeTokenFileLock
	acquireTokenFileLock = func(context.Context, string) (filelock.Handle, error) {
		lock := &fakeTokenFileLock{unsupported: true, warning: "file lock unavailable in test"}
		locks = append(locks, lock)
		return lock, nil
	}

	for attempt := 1; attempt <= 2; attempt++ {
		path := filepath.Join(t.TempDir(), "token.json")
		release, err := acquireTokenLock(context.Background(), path)
		if err != nil {
			t.Fatalf("attempt %d acquireTokenLock() error = %v, want the refresh to continue without exclusion", attempt, err)
		}
		release()
	}
	for i, lock := range locks {
		if lock.releases != 1 {
			t.Errorf("lock %d Release calls = %d, want 1", i+1, lock.releases)
		}
	}
	if got := strings.Count(logs.String(), "token lock unavailable"); got != 1 {
		t.Errorf("degraded token lock warnings = %d, want 1 per process; logs:\n%s", got, logs.String())
	}
}

func TestAcquireTokenLockReportsLockFailure(t *testing.T) {
	restoreAcquire := acquireTokenFileLock
	t.Cleanup(func() { acquireTokenFileLock = restoreAcquire })
	acquireTokenFileLock = func(context.Context, string) (filelock.Handle, error) {
		return nil, errors.New("open lock file: permission denied")
	}

	release, err := acquireTokenLock(context.Background(), filepath.Join(t.TempDir(), "token.json"))
	if err == nil {
		t.Fatal("acquireTokenLock() error = nil, want the lock failure")
	}
	if release != nil {
		t.Error("acquireTokenLock() returned a release func alongside the error")
	}
	if want := "lock token file"; !strings.Contains(err.Error(), want) {
		t.Errorf("acquireTokenLock() error = %v, want it to name the token lock", err)
	}
}
