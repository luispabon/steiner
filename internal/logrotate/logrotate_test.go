package logrotate

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/luispabon/steiner/internal/filelock"
)

func TestRotateIfLarge(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name     string
		files    map[string]string
		maxBytes int64
		keep     int
		want     map[string]string
	}{
		{
			name:     "below threshold untouched",
			files:    map[string]string{"app.log": "0123456789"},
			maxBytes: 11,
			keep:     2,
			want:     map[string]string{"app.log": "0123456789"},
		},
		{
			name:     "at threshold rotated",
			files:    map[string]string{"app.log": "0123456789"},
			maxBytes: 10,
			keep:     2,
			want:     map[string]string{"app.log.1": "0123456789"},
		},
		{
			name:     "above threshold rotated",
			files:    map[string]string{"app.log": "0123456789abc"},
			maxBytes: 10,
			keep:     2,
			want:     map[string]string{"app.log.1": "0123456789abc"},
		},
		{
			name: "generations shift up to keep",
			files: map[string]string{
				"app.log":   "new",
				"app.log.1": "one",
				"app.log.2": "two",
			},
			maxBytes: 3,
			keep:     3,
			want: map[string]string{
				"app.log.1": "new",
				"app.log.2": "one",
				"app.log.3": "two",
			},
		},
		{
			name: "oldest dropped at keep",
			files: map[string]string{
				"app.log":   "newest",
				"app.log.1": "one",
				"app.log.2": "two",
			},
			maxBytes: 6,
			keep:     2,
			want: map[string]string{
				"app.log.1": "newest",
				"app.log.2": "one",
			},
		},
		{
			name: "keep of one replaces the single generation",
			files: map[string]string{
				"app.log":   "new",
				"app.log.1": "old",
			},
			maxBytes: 3,
			keep:     1,
			want:     map[string]string{"app.log.1": "new"},
		},
		{
			name:     "missing file",
			maxBytes: 10,
			keep:     2,
			want:     map[string]string{},
		},
		{
			name:     "zero max bytes disables rotation",
			files:    map[string]string{"app.log": "0123456789"},
			maxBytes: 0,
			keep:     2,
			want:     map[string]string{"app.log": "0123456789"},
		},
		{
			name:     "zero keep disables rotation",
			files:    map[string]string{"app.log": "0123456789"},
			maxBytes: 10,
			keep:     0,
			want:     map[string]string{"app.log": "0123456789"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			for name, content := range tt.files {
				if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o600); err != nil {
					t.Fatalf("seed %s: %v", name, err)
				}
			}

			if err := RotateIfLarge(filepath.Join(dir, "app.log"), tt.maxBytes, tt.keep); err != nil {
				t.Fatalf("RotateIfLarge() error = %v", err)
			}

			if got := treeContents(t, dir); !reflect.DeepEqual(got, tt.want) {
				t.Errorf("files after rotation = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestRotateIfLargeEmptyPath(t *testing.T) {
	t.Parallel()
	if err := RotateIfLarge("", 1, DefaultKeep); err != nil {
		t.Errorf("RotateIfLarge(\"\") error = %v", err)
	}
}

// TestRotateIfLargeLeavesNoLockForSmallLog pins that the guard lock file is
// created only when a rotation is actually due.
func TestRotateIfLargeLeavesNoLockForSmallLog(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	path := filepath.Join(dir, "app.log")
	if err := os.WriteFile(path, []byte("small"), 0o600); err != nil {
		t.Fatalf("seed log: %v", err)
	}

	if err := RotateIfLarge(path, DefaultMaxBytes, DefaultKeep); err != nil {
		t.Fatalf("RotateIfLarge() error = %v", err)
	}
	if _, err := os.Stat(path + rotateLockSuffix); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("lock file exists for a log below the cap: err = %v", err)
	}
}

// TestRotateIfLargeSkipsHeldLock pins that a peer holding the rotation lock
// leaves the log alone, and that the next rotation runs once the lock frees.
func TestRotateIfLargeSkipsHeldLock(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	path := filepath.Join(dir, "app.log")
	if err := os.WriteFile(path, []byte("0123456789"), 0o600); err != nil {
		t.Fatalf("seed log: %v", err)
	}
	lock, err := filelock.TryAcquire(path + rotateLockSuffix)
	if err != nil {
		t.Fatalf("hold rotate lock: %v", err)
	}
	t.Cleanup(func() { _ = lock.Release() })

	if err := RotateIfLarge(path, 10, DefaultKeep); err != nil {
		t.Fatalf("RotateIfLarge() error = %v", err)
	}
	if _, err := os.Stat(path + ".1"); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("log rotated while a peer held the lock: err = %v", err)
	}
	content, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read held log: %v", err)
	}
	if string(content) != "0123456789" {
		t.Errorf("held log content = %q, want %q", string(content), "0123456789")
	}

	if err := lock.Release(); err != nil {
		t.Fatalf("release rotate lock: %v", err)
	}
	if err := RotateIfLarge(path, 10, DefaultKeep); err != nil {
		t.Fatalf("RotateIfLarge() after release error = %v", err)
	}
	rotated, err := os.ReadFile(path + ".1")
	if err != nil {
		t.Fatalf("read rotated log: %v", err)
	}
	if string(rotated) != "0123456789" {
		t.Errorf("rotated content = %q, want %q", string(rotated), "0123456789")
	}
}

// treeContents maps every file in dir to its content, skipping the rotation
// lock files, which are created once and never deleted.
func treeContents(t *testing.T, dir string) map[string]string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("read dir: %v", err)
	}
	out := make(map[string]string, len(entries))
	for _, entry := range entries {
		if strings.HasSuffix(entry.Name(), rotateLockSuffix) {
			continue
		}
		content, err := os.ReadFile(filepath.Join(dir, entry.Name()))
		if err != nil {
			t.Fatalf("read %s: %v", entry.Name(), err)
		}
		out[entry.Name()] = string(content)
	}
	return out
}
