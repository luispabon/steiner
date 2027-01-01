//go:build linux

package sandbox

import (
	"bytes"
	"errors"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// legacyCacheFixture creates the per-project private cache tree a retired
// project carries.
func legacyCacheFixture(t *testing.T, root string) {
	t.Helper()
	cacheDir := filepath.Join(root, ".steiner", "home", "cache")
	shard := filepath.Join(cacheDir, "go-build", "ab")
	if err := os.MkdirAll(shard, 0o755); err != nil {
		t.Fatalf("mkdir legacy cache: %v", err)
	}
	if err := os.WriteFile(filepath.Join(shard, cacheShardName("a", "-a")), []byte("cached"), 0o644); err != nil {
		t.Fatalf("write legacy cache file: %v", err)
	}
}

// holdSessionTmpDir creates a sandbox tmp dir under parent and holds its
// liveness lock as a live runtime does. The lock is released at test cleanup.
func holdSessionTmpDir(t *testing.T, parent string) string {
	t.Helper()
	dir, err := CreateTmpDir(parent)
	if err != nil {
		t.Fatalf("CreateTmpDir: %v", err)
	}
	lock, err := acquireTmpDirLock(dir)
	if err != nil {
		t.Fatalf("acquireTmpDirLock: %v", err)
	}
	t.Cleanup(func() {
		// Closing the descriptor releases the flock; the run is over, so a
		// close error has nothing left to report.
		_ = lock.Close()
	})
	return dir
}

// retiredCacheNames lists the remaining retired cache directories under the
// project home, so a foreign file under the same prefix is not counted.
func retiredCacheNames(t *testing.T, root string) []string {
	t.Helper()
	home := filepath.Join(root, ".steiner", "home")
	entries, err := os.ReadDir(home)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		t.Fatalf("read sandbox home: %v", err)
	}
	var names []string
	for _, entry := range entries {
		if !strings.HasPrefix(entry.Name(), legacyCachePrefix) {
			continue
		}
		info, err := entry.Info()
		if err == nil && info.IsDir() {
			names = append(names, entry.Name())
		}
	}
	return names
}

// waitLegacySweep waits for the background removal to finish.
func waitLegacySweep(t *testing.T, done <-chan struct{}) {
	t.Helper()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("legacy sandbox cache removal did not finish")
	}
}

// TestRetireLegacyHomeCache covers the rename, the liveness and symlink guards
// and the background removal of every retired cache.
func TestRetireLegacyHomeCache(t *testing.T) {
	tests := []struct {
		name             string
		setup            func(t *testing.T, root, parent, ownTmp string)
		wantCachePresent bool
		wantRetired      []string
		wantAbsent       []string
		wantKept         []string
		wantRemovedLog   bool
	}{
		{
			name:           "renames then removes the private cache",
			setup:          func(t *testing.T, root, _, _ string) { legacyCacheFixture(t, root) },
			wantRemovedLog: true,
		},
		{
			name: "keeps the private cache while another session is live",
			setup: func(t *testing.T, root, parent, _ string) {
				legacyCacheFixture(t, root)
				holdSessionTmpDir(t, parent)
			},
			wantCachePresent: true,
		},
		{
			name: "keeps the private cache when liveness cannot be probed",
			setup: func(t *testing.T, root, _, _ string) {
				legacyCacheFixture(t, root)
				previous := tmpDirLockAcquire
				tmpDirLockAcquire = func(string) (*os.File, error) { return nil, errTmpDirLockUnsupported }
				t.Cleanup(func() { tmpDirLockAcquire = previous })
			},
			wantCachePresent: true,
		},
		{
			name: "keeps a symlinked private cache",
			setup: func(t *testing.T, root, _, _ string) {
				home := filepath.Join(root, ".steiner", "home")
				target := filepath.Join(root, ".steiner", "real-cache")
				if err := os.MkdirAll(target, 0o755); err != nil {
					t.Fatalf("mkdir symlink target: %v", err)
				}
				if err := os.MkdirAll(home, 0o755); err != nil {
					t.Fatalf("mkdir sandbox home: %v", err)
				}
				if err := os.WriteFile(filepath.Join(target, "keep"), []byte("host data"), 0o644); err != nil {
					t.Fatalf("write symlink target file: %v", err)
				}
				mustSymlink(t, target, privateCacheDir(home))
			},
			wantCachePresent: true,
			wantKept:         []string{".steiner/real-cache/keep"},
		},
		{
			name: "removes leftover retired caches and keeps foreign entries",
			setup: func(t *testing.T, root, _, _ string) {
				home := filepath.Join(root, ".steiner", "home")
				leftover := filepath.Join(home, legacyCachePrefix+"0f1e2d3c", "go-build", "ab")
				if err := os.MkdirAll(leftover, 0o755); err != nil {
					t.Fatalf("mkdir leftover retired cache: %v", err)
				}
				if err := os.WriteFile(filepath.Join(leftover, cacheShardName("b", "-d")), []byte("cached"), 0o444); err != nil {
					t.Fatalf("write leftover retired cache file: %v", err)
				}
				if err := os.WriteFile(filepath.Join(home, legacyCachePrefix+"note"), []byte("not ours"), 0o644); err != nil {
					t.Fatalf("write foreign entry: %v", err)
				}
			},
			wantKept:       []string{".steiner/home/" + legacyCachePrefix + "note"},
			wantRemovedLog: true,
		},
		{
			name: "skips a symlinked sandbox home",
			setup: func(t *testing.T, root, _, _ string) {
				realHome := filepath.Join(root, ".steiner", "real-home")
				if err := os.MkdirAll(filepath.Join(realHome, "cache"), 0o755); err != nil {
					t.Fatalf("mkdir real home: %v", err)
				}
				if err := os.MkdirAll(filepath.Join(realHome, legacyCachePrefix+"fedcba98"), 0o755); err != nil {
					t.Fatalf("mkdir leftover: %v", err)
				}
				mustSymlink(t, realHome, filepath.Join(root, ".steiner", "home"))
			},
			wantCachePresent: true,
			wantRetired:      []string{legacyCachePrefix + "fedcba98"},
			wantKept: []string{
				".steiner/real-home/" + legacyCachePrefix + "fedcba98",
			},
		},
		{
			name: "does not follow or remove a symlinked retired cache",
			setup: func(t *testing.T, root, _, _ string) {
				home := filepath.Join(root, ".steiner", "home")
				outside := filepath.Join(root, ".steiner", "outside")
				if err := os.MkdirAll(home, 0o755); err != nil {
					t.Fatalf("mkdir sandbox home: %v", err)
				}
				if err := os.MkdirAll(outside, 0o755); err != nil {
					t.Fatalf("mkdir outside: %v", err)
				}
				if err := os.WriteFile(filepath.Join(outside, "keep"), []byte("host data"), 0o644); err != nil {
					t.Fatalf("write outside file: %v", err)
				}
				mustSymlink(t, outside, filepath.Join(home, legacyCachePrefix+"link"))
			},
			wantKept: []string{
				".steiner/home/" + legacyCachePrefix + "link",
				".steiner/outside/keep",
			},
		},
		{
			name:       "leaves a project without a sandbox home alone",
			setup:      func(*testing.T, string, string, string) {},
			wantAbsent: []string{".steiner/home"},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var logs bytes.Buffer
			previous := slog.Default()
			slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
			t.Cleanup(func() { slog.SetDefault(previous) })

			root := t.TempDir()
			parent := filepath.Join(root, ".steiner", "tmp", "sandbox-tmp")
			if err := os.MkdirAll(parent, 0o755); err != nil {
				t.Fatalf("mkdir tmp parent: %v", err)
			}
			ownTmp := holdSessionTmpDir(t, parent)
			// A tmp dir of a session that is gone: its lock is free.
			if _, err := CreateTmpDir(parent); err != nil {
				t.Fatalf("create orphan tmp dir: %v", err)
			}
			tc.setup(t, root, parent, ownTmp)

			waitLegacySweep(t, RetireLegacyHomeCache(LegacyCacheCleanupOptions{
				ProjectRoot:  root,
				TmpDirParent: parent,
				OwnTmpDir:    ownTmp,
			}))

			if present := fileExists(filepath.Join(root, ".steiner", "home", "cache")); present != tc.wantCachePresent {
				t.Errorf("private cache present = %v, want %v", present, tc.wantCachePresent)
			}
			if leftovers := retiredCacheNames(t, root); !slices.Equal(leftovers, tc.wantRetired) {
				t.Errorf("retired cache entries = %q, want %q", leftovers, tc.wantRetired)
			}
			for _, rel := range tc.wantKept {
				if !fileExists(filepath.Join(root, filepath.FromSlash(rel))) {
					t.Errorf("expected %s to survive", rel)
				}
			}
			for _, rel := range tc.wantAbsent {
				if fileExists(filepath.Join(root, filepath.FromSlash(rel))) {
					t.Errorf("expected %s to be absent", rel)
				}
			}
			removedLogged := strings.Contains(logs.String(), "legacy sandbox cache removed")
			if removedLogged != tc.wantRemovedLog {
				t.Errorf("logs %q contain the removal record = %v, want %v", logs.String(), removedLogged, tc.wantRemovedLog)
			}
		})
	}
}

// fileExists reports whether path exists, counting a symlink as present.
func fileExists(path string) bool {
	_, err := os.Lstat(path)
	return err == nil
}

// TestRetireLegacyHomeCache_LeavesSymlinkTargetMode covers a sandboxed process
// pointing the retirement at a directory outside the sandbox home: the retired
// tree is removed through the home handle and its chmod never follows the link,
// so the outside directory keeps its mode and contents.
func TestRetireLegacyHomeCache_LeavesSymlinkTargetMode(t *testing.T) {
	root := t.TempDir()
	parent := filepath.Join(root, ".steiner", "tmp", "sandbox-tmp")
	if err := os.MkdirAll(parent, 0o755); err != nil {
		t.Fatalf("mkdir tmp parent: %v", err)
	}
	ownTmp := holdSessionTmpDir(t, parent)
	outside := filepath.Join(root, ".steiner", "outside")
	if err := os.MkdirAll(outside, 0o755); err != nil {
		t.Fatalf("mkdir outside: %v", err)
	}
	if err := os.Chmod(outside, 0o750); err != nil {
		t.Fatalf("chmod outside: %v", err)
	}
	if err := os.WriteFile(filepath.Join(outside, "keep"), []byte("host data"), 0o644); err != nil {
		t.Fatalf("write outside file: %v", err)
	}
	retired := filepath.Join(root, ".steiner", "home", legacyCachePrefix+"0badc0de")
	if err := os.MkdirAll(filepath.Join(retired, "readonly"), 0o755); err != nil {
		t.Fatalf("mkdir retired cache: %v", err)
	}
	if err := os.WriteFile(filepath.Join(retired, "readonly", "file"), []byte("x"), 0o444); err != nil {
		t.Fatalf("write retired cache file: %v", err)
	}
	mustSymlink(t, outside, filepath.Join(retired, "readonly", "link"))

	waitLegacySweep(t, RetireLegacyHomeCache(LegacyCacheCleanupOptions{
		ProjectRoot:  root,
		TmpDirParent: parent,
		OwnTmpDir:    ownTmp,
	}))

	if fileExists(retired) {
		t.Error("expected the retired cache tree to be removed")
	}
	assertMode(t, outside, 0o750, "symlink target directory")
	if !fileExists(filepath.Join(outside, "keep")) {
		t.Error("expected the symlink target contents to survive")
	}
}
