package quota

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// fakeStoreLock is a storeFileLock a test controls, standing in for the
// unsupported, failing, and retained locks.
type fakeStoreLock struct {
	unsupported bool
	chmodErr    error
	chmods      []os.FileMode
	releases    int
}

func (f *fakeStoreLock) Unsupported() bool { return f.unsupported }

func (f *fakeStoreLock) Chmod(mode os.FileMode) error {
	f.chmods = append(f.chmods, mode)
	return f.chmodErr
}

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
	return len(heldLocks.byPath)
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
	if want := errLockingUnsupported.Error() + ": " + lockedPath; err.Error() != want {
		t.Errorf("Append error = %q, want %q", err, want)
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
	if want := "lock " + path + ".lock: " + acquireErr.Error(); err.Error() != want {
		t.Errorf("Append error = %q, want %q without a duplicate prefix", err, want)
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

// TestAppendChmodsLockThroughHeldHandle pins that Append tightens the lock file
// to 0600 through the retained lock handle, the same mode on every append.
func TestAppendChmodsLockThroughHeldHandle(t *testing.T) {
	path := filepath.Join(t.TempDir(), "quota-history.json")
	lock := &fakeStoreLock{}
	stubAcquireStoreLock(t, func(context.Context, string) (storeFileLock, error) {
		return lock, nil
	})

	for i, snap := range []Snapshot{
		sampleSnapshot("a", testBase, 10),
		sampleSnapshot("b", testBase.Add(time.Minute), 20),
	} {
		if err := NewStore(path).Append(snap, snap.FetchedAt); err != nil {
			t.Fatalf("Append %d: %v", i, err)
		}
	}
	if len(lock.chmods) != 2 {
		t.Fatalf("chmod calls = %v, want one 600 per append", lock.chmods)
	}
	for i, mode := range lock.chmods {
		if mode != 0o600 {
			t.Errorf("chmod mode after append %d = %o, want 600", i, mode)
		}
	}
}

// TestAppendFailsClosedWhenLockChmodFails pins that a failed mode tightening
// stops the append without writing the history file.
func TestAppendFailsClosedWhenLockChmodFails(t *testing.T) {
	path := filepath.Join(t.TempDir(), "quota-history.json")
	chmodErr := errors.New("chmod lock file: operation not permitted")
	lock := &fakeStoreLock{chmodErr: chmodErr}
	stubAcquireStoreLock(t, func(context.Context, string) (storeFileLock, error) {
		return lock, nil
	})

	err := NewStore(path).Append(sampleSnapshot("a", testBase, 10), testBase)
	if !errors.Is(err, chmodErr) {
		t.Fatalf("Append error = %v, want the chmod error", err)
	}
	if len(lock.chmods) != 1 || lock.chmods[0] != 0o600 {
		t.Errorf("chmod calls = %v, want one call with 600", lock.chmods)
	}
	if lock.releases != 1 {
		t.Errorf("lock released %d times, want 1", lock.releases)
	}
	if held := heldLockCount(); held != 0 {
		t.Errorf("%d locks retained after a failed append, want 0", held)
	}
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("history file written after a failed chmod: stat err %v", err)
	}
}

func TestLockFileRetainsLockByPath(t *testing.T) {
	lock := &fakeStoreLock{}
	var lockedPath string
	stubAcquireStoreLock(t, func(_ context.Context, p string) (storeFileLock, error) {
		lockedPath = p
		return lock, nil
	})
	dataPath := filepath.Join(t.TempDir(), "quota-history.json")

	if _, err := lockFile(dataPath); err != nil {
		t.Fatalf("lockFile: %v", err)
	}
	if want := dataPath + ".lock"; lockedPath != want {
		t.Errorf("locked path = %q, want %q", lockedPath, want)
	}
	if held := heldLockCount(); held != 1 {
		t.Errorf("%d locks retained, want 1", held)
	}

	if err := unlockFile(dataPath); err != nil {
		t.Fatalf("unlockFile: %v", err)
	}
	if lock.releases != 1 {
		t.Errorf("lock released %d times, want 1", lock.releases)
	}
	if held := heldLockCount(); held != 0 {
		t.Errorf("%d locks retained after unlock, want 0", held)
	}
	if err := unlockFile(dataPath); err != nil {
		t.Fatalf("second unlockFile: %v", err)
	}
	if lock.releases != 1 {
		t.Errorf("lock released %d times after a second unlock, want 1", lock.releases)
	}
}
