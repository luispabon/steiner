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

// assertPrivateMode checks only that path exists: Windows synthesises FileMode
// from ACLs, so a POSIX mode assertion cannot show the file is private.
func assertPrivateMode(t *testing.T, path string, _ os.FileMode) {
	t.Helper()
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("stat %s: %v", path, err)
	}
}

// TestSyncDirIsNoOp pins the Windows fallback: directory handles cannot be
// flushed, so syncDir never reports an error, not even for a missing directory.
func TestSyncDirIsNoOp(t *testing.T) {
	if err := syncDir(filepath.Join(t.TempDir(), "absent")); err != nil {
		t.Fatalf("syncDir() = %v, want nil", err)
	}
}
