//go:build !windows

package prefs

import (
	"os"
	"path/filepath"
	"testing"
)

// wantLoadErrorWhenConfigDirIsFile is true because Unix reports a path through
// a regular file as not-a-directory, which Load surfaces as an error.
const wantLoadErrorWhenConfigDirIsFile = true

// assertPrivateMode fails when path's POSIX mode differs from want.
func assertPrivateMode(t *testing.T, path string, want os.FileMode) {
	t.Helper()
	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat %s: %v", path, err)
	}
	if mode := info.Mode().Perm(); mode != want {
		t.Errorf("%s perms: got %o, want %o", path, mode, want)
	}
}

func TestSyncDirFlushesDirectory(t *testing.T) {
	if err := syncDir(t.TempDir()); err != nil {
		t.Fatalf("syncDir() = %v, want nil", err)
	}
}

func TestSyncDirReportsOpenError(t *testing.T) {
	if err := syncDir(filepath.Join(t.TempDir(), "absent")); err == nil {
		t.Fatal("syncDir() on a missing directory returned nil")
	}
}

// TestSavePrivatePermissions pins the POSIX modes Save applies. Windows derives
// FileMode from ACLs, so the assertions only hold on Unix.
func TestSavePrivatePermissions(t *testing.T) {
	home := t.TempDir()
	setUserHome(t, home)
	if err := Save(Prefs{Accent: "mint", ShowThinking: true}); err != nil {
		t.Fatalf("Save() = %v", err)
	}

	cfgDir := filepath.Join(home, ".config", "steiner")
	assertPrivateMode(t, cfgDir, 0o700)
	assertPrivateMode(t, filepath.Join(cfgDir, "prefs.yaml"), 0o600)
}
