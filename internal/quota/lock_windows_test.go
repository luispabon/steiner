//go:build windows

package quota

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// fakeStoreLock is a storeFileLock a test controls, standing in for the
// unsupported, failing, and retained locks.
type fakeStoreLock struct {
	unsupported bool
	releases    int
}

func (f *fakeStoreLock) Unsupported() bool { return f.unsupported }

func (f *fakeStoreLock) Release() error {
	f.releases++
	return nil
}

// stubAcquireStoreLock replaces acquireStoreLock with acquire for one test.
func stubAcquireStoreLock(t *testing.T, acquire func(context.Context, string) (storeFileLock, error)) {
	t.Helper()
	original := acquireStoreLock
	acquireStoreLock = acquire
	t.Cleanup(func() { acquireStoreLock = original })
}

// heldLockCount returns how many locks lockFile is retaining.
func heldLockCount() int {
	heldLocks.Lock()
	defer heldLocks.Unlock()
	return len(heldLocks.byFD)
}

func TestAppendFailsClosedWhenLockingUnsupported(t *testing.T) {
	path := filepath.Join(t.TempDir(), "quota-history.json")
	lock := &fakeStoreLock{unsupported: true}
	var lockedPath string
	stubAcquireStoreLock(t, func(_ context.Context, p string) (storeFileLock, error) {
		lockedPath = p
		return lock, nil
	})

	err := NewStore(path).Append(sampleSnapshot("a", testBase, 10), testBase)
	if !errors.Is(err, errLockingUnsupported) {
		t.Fatalf("Append error = %v, want errLockingUnsupported", err)
	}
	if want := path + ".lock"; lockedPath != want {
		t.Errorf("locked path = %q, want %q", lockedPath, want)
	}
	if want := lockedPath; !strings.Contains(err.Error(), want) {
		t.Errorf("Append error = %v, want the lock path %q", err, want)
	}
	if strings.Contains(err.Error(), "continuing without") {
		t.Errorf("Append error = %v, claims the append continued", err)
	}
	if lock.releases != 1 {
		t.Errorf("unsupported lock released %d times, want 1", lock.releases)
	}
	if held := heldLockCount(); held != 0 {
		t.Errorf("%d locks retained after a failed append, want 0", held)
	}
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("history file written without a lock: stat err %v", err)
	}
}

func TestAppendFailsClosedWhenLockAcquireFails(t *testing.T) {
	path := filepath.Join(t.TempDir(), "quota-history.json")
	acquireErr := errors.New("open lock file: access denied")
	stubAcquireStoreLock(t, func(context.Context, string) (storeFileLock, error) {
		return nil, acquireErr
	})

	err := NewStore(path).Append(sampleSnapshot("a", testBase, 10), testBase)
	if !errors.Is(err, acquireErr) {
		t.Fatalf("Append error = %v, want the acquisition error", err)
	}
	if errors.Is(err, errLockingUnsupported) {
		t.Errorf("Append error = %v, must not report an unsupported lock", err)
	}
	if held := heldLockCount(); held != 0 {
		t.Errorf("%d locks retained after a failed acquire, want 0", held)
	}
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("history file written without a lock: stat err %v", err)
	}
}

func TestLockFileRetainsLockKeyedByDescriptor(t *testing.T) {
	lock := &fakeStoreLock{}
	var lockedPath string
	stubAcquireStoreLock(t, func(_ context.Context, p string) (storeFileLock, error) {
		lockedPath = p
		return lock, nil
	})
	dataPath := filepath.Join(t.TempDir(), "quota-history.json")
	fd := ^uintptr(0)

	if err := lockFile(fd, dataPath); err != nil {
		t.Fatalf("lockFile: %v", err)
	}
	if want := dataPath + ".lock"; lockedPath != want {
		t.Errorf("locked path = %q, want %q", lockedPath, want)
	}
	if held := heldLockCount(); held != 1 {
		t.Errorf("%d locks retained, want 1", held)
	}

	if err := unlockFile(fd); err != nil {
		t.Fatalf("unlockFile: %v", err)
	}
	if lock.releases != 1 {
		t.Errorf("lock released %d times, want 1", lock.releases)
	}
	if held := heldLockCount(); held != 0 {
		t.Errorf("%d locks retained after unlock, want 0", held)
	}
	if err := unlockFile(fd); err != nil {
		t.Fatalf("second unlockFile: %v", err)
	}
	if lock.releases != 1 {
		t.Errorf("lock released %d times after a second unlock, want 1", lock.releases)
	}
}
