package quota

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

// requireFileLocking skips the test when the platform cannot take the lock
// that Append relies on.
func requireFileLocking(t *testing.T) {
	t.Helper()
	f, err := os.CreateTemp(t.TempDir(), "probe")
	if err != nil {
		t.Fatalf("create probe file: %v", err)
	}
	defer f.Close() //nolint:errcheck // Probe handle only; nothing is written.
	if err := lockFile(f.Fd(), f.Name()); err != nil {
		t.Skipf("file locking unavailable: %v", err)
	}
	_ = unlockFile(f.Fd())
}

// TestAppendCreatesSiblingLockFile pins that Append creates the sibling .lock
// file. TestAppendWaitsForAnotherWriterAndMerges proves the lock lives there:
// a writer holding path+".lock" blocks Append.
func TestAppendCreatesSiblingLockFile(t *testing.T) {
	requireFileLocking(t)
	path := filepath.Join(t.TempDir(), "quota-history.json")
	if err := NewStore(path).Append(sampleSnapshot("a", testBase, 10), testBase); err != nil {
		t.Fatalf("Append: %v", err)
	}
	if _, err := os.Stat(path + ".lock"); err != nil {
		t.Errorf("stat lock file: %v", err)
	}
}

// TestAppendWaitsForAnotherWriterAndMerges pins the hand off between two store
// writers: the blocked writer takes the lock once the holder releases it, then
// merges with the held writer's snapshots instead of overwriting them.
func TestAppendWaitsForAnotherWriterAndMerges(t *testing.T) {
	requireFileLocking(t)
	path := filepath.Join(t.TempDir(), "quota-history.json")
	store := NewStore(path)
	first := sampleSnapshot("a", testBase, 10)
	if err := store.Append(first, testBase); err != nil {
		t.Fatalf("Append(first): %v", err)
	}

	holder, err := os.OpenFile(path+".lock", os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		t.Fatalf("open store lock: %v", err)
	}
	if err := lockFile(holder.Fd(), path); err != nil {
		t.Fatalf("lock store: %v", err)
	}
	holding := true
	appended := make(chan error, 1)
	finished := make(chan struct{})
	t.Cleanup(func() {
		if holding {
			_ = unlockFile(holder.Fd())
		}
		// Let the blocked writer finish before the temp dir goes away.
		select {
		case <-finished:
		case <-time.After(10 * time.Second):
			t.Error("Append did not return after the store lock was released")
		}
		_ = holder.Close()
	})

	second := sampleSnapshot("b", testBase.Add(time.Minute), 20)
	go func() {
		appended <- store.Append(second, second.FetchedAt)
		close(finished)
	}()
	select {
	case err := <-appended:
		t.Fatalf("Append returned (%v) while another writer holds the store lock", err)
	case <-time.After(100 * time.Millisecond):
	}

	if err := unlockFile(holder.Fd()); err != nil {
		t.Fatalf("unlock store: %v", err)
	}
	holding = false
	select {
	case err := <-appended:
		if err != nil {
			t.Fatalf("Append after hand off: %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("Append did not proceed after the lock was released")
	}

	stored, err := store.readAll()
	if err != nil {
		t.Fatalf("readAll: %v", err)
	}
	if len(stored) != 2 {
		t.Fatalf("stored %d snapshots, want the first writer's and the second's", len(stored))
	}
	if !sameState(stored[0], first) || !sameState(stored[1], second) {
		t.Errorf("stored %+v, want %+v then %+v", stored, first, second)
	}
}
