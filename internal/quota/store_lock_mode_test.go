package quota

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"
)

func TestAppendTightensLockFileMode(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX file modes are not enforced on Windows")
	}
	requireFileLocking(t)
	path := filepath.Join(t.TempDir(), "quota-history.json")
	lockPath := path + ".lock"
	if err := os.WriteFile(lockPath, nil, 0o600); err != nil {
		t.Fatalf("create lock file: %v", err)
	}
	store := NewStore(path)
	snapshots := []Snapshot{sampleSnapshot("a", testBase, 10), sampleSnapshot("b", testBase.Add(time.Minute), 20)}
	for i, snap := range snapshots {
		if err := os.Chmod(lockPath, 0o644); err != nil {
			t.Fatalf("loosen lock file before append %d: %v", i, err)
		}
		if err := store.Append(snap, snap.FetchedAt); err != nil {
			t.Fatalf("Append %d: %v", i, err)
		}
		info, err := os.Stat(lockPath)
		if err != nil {
			t.Fatalf("stat lock file after append %d: %v", i, err)
		}
		if perm := info.Mode().Perm(); perm != 0o600 {
			t.Errorf("lock file mode after append %d = %o, want 600", i, perm)
		}
	}
}
