//go:build windows

package prefs

import (
	"os"
	"path/filepath"
	"testing"
)

// wantLoadErrorWhenConfigDirIsFile is false because Windows reports a path
// through a regular file as not-exist, so Load falls back to the defaults.
const wantLoadErrorWhenConfigDirIsFile = false

// assertStoredPath checks that path exists. Windows synthesises FileMode from
// ACLs, so the POSIX mode that the Unix variant pins cannot be asserted here.
func assertStoredPath(t *testing.T, path string, _ os.FileMode) {
	t.Helper()
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("stat %s: %v", path, err)
	}
}

// TestSyncDirSkipsFlush pins the Windows fallback: the directory is opened, so
// a missing directory still fails, but it is never flushed.
func TestSyncDirSkipsFlush(t *testing.T) {
	dir := t.TempDir()
	if err := syncDir(dir); err != nil {
		t.Fatalf("syncDir(%q) = %v, want nil", dir, err)
	}
	if err := syncDir(filepath.Join(dir, "absent")); err == nil {
		t.Fatal("syncDir() on a missing directory returned nil")
	}
}
