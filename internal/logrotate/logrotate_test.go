package logrotate

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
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
			name: "generations beyond keep are dropped",
			files: map[string]string{
				"app.log":   "newest",
				"app.log.1": "one",
				"app.log.2": "two",
				"app.log.3": "three",
			},
			maxBytes: 6,
			keep:     2,
			want: map[string]string{
				"app.log.1": "newest",
				"app.log.2": "one",
			},
		},
		{
			name: "gap above keep does not shield later generations",
			files: map[string]string{
				"app.log":             "newest",
				"app.log.1":           "one",
				"app.log.2":           "two",
				"app.log.4":           "four",
				"app.log.4.tmp":       "decoy",
				"app.log.rotate.lock": "decoy",
			},
			maxBytes: 6,
			keep:     2,
			want: map[string]string{
				"app.log.1":     "newest",
				"app.log.2":     "one",
				"app.log.4.tmp": "decoy",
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
			name: "keep of one drops generations above it",
			files: map[string]string{
				"app.log":   "new",
				"app.log.1": "one",
				"app.log.2": "two",
				"app.log.3": "three",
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
	dir := t.TempDir()
	path := filepath.Join(dir, "app.log")
	writeFile(t, path, "0123456789")
	resetRotationClaims()
	t.Cleanup(resetRotationClaims)
	lock, err := filelock.TryAcquire(path + rotateLockSuffix)
	if err != nil {
		t.Fatalf("hold rotate lock: %v", err)
	}
	t.Cleanup(func() { _ = lock.Release() })

	if err := RotateIfLarge(path, 10, DefaultKeep); err != nil {
		t.Fatalf("RotateIfLarge() error = %v", err)
	}
	if got := readFile(t, path); got != "0123456789" {
		t.Errorf("held log content = %q, want %q", got, "0123456789")
	}

	if err := lock.Release(); err != nil {
		t.Fatalf("release rotate lock: %v", err)
	}
	// A fresh process opens the log now that the lock is free.
	resetRotationClaims()
	if err := RotateIfLarge(path, 10, DefaultKeep); err != nil {
		t.Fatalf("RotateIfLarge() after release error = %v", err)
	}
	if got := readFile(t, path+".1"); got != "0123456789" {
		t.Errorf("rotated content = %q, want %q", got, "0123456789")
	}
}

// TestRotateIfLargeSkipsSecondCallInProcess pins that a log rotates at most
// once per process: a later open of the same path leaves the file alone even
// after it has grown past the cap again, so a live writer in this process
// cannot have its log split under it.
func TestRotateIfLargeSkipsSecondCallInProcess(t *testing.T) {
	resetRotationClaims()
	t.Cleanup(resetRotationClaims)
	path := filepath.Join(t.TempDir(), "app.log")
	writeFile(t, path, "0123456789")

	if err := RotateIfLarge(path, 10, DefaultKeep); err != nil {
		t.Fatalf("first RotateIfLarge() error = %v", err)
	}
	if got := readFile(t, path+".1"); got != "0123456789" {
		t.Fatalf("first call did not rotate: generation = %q", got)
	}

	writeFile(t, path, "0123456789abc")
	if err := RotateIfLarge(path, 10, DefaultKeep); err != nil {
		t.Fatalf("second RotateIfLarge() error = %v", err)
	}
	if got := readFile(t, path); got != "0123456789abc" {
		t.Errorf("live log = %q, want %q", got, "0123456789abc")
	}
	if got := readFile(t, path+".1"); got != "0123456789" {
		t.Errorf("generation .1 = %q, want %q", got, "0123456789")
	}
	if _, err := os.Stat(path + ".2"); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("second call shifted generations: err = %v", err)
	}
}

// TestRotateIfLargeShiftFailureLeavesLogs pins the partial-failure contract: a
// generation that cannot move fails the rotation, the live log keeps its
// content, and every generation below the failure keeps its content too.
func TestRotateIfLargeShiftFailureLeavesLogs(t *testing.T) {
	resetRotationClaims()
	t.Cleanup(resetRotationClaims)
	dir := t.TempDir()
	path := filepath.Join(dir, "app.log")
	writeFile(t, path, "newest")
	writeFile(t, path+".1", "one")
	// A non-empty directory at path.2 cannot be replaced by renaming path.1.
	if err := os.Mkdir(path+".2", 0o700); err != nil {
		t.Fatalf("mkdir blocked generation: %v", err)
	}
	writeFile(t, filepath.Join(path+".2", "keep.txt"), "x")

	err := RotateIfLarge(path, 6, DefaultKeep)
	if err == nil {
		t.Fatal("RotateIfLarge() error = nil, want the rename failure")
	}
	if got := readFile(t, path); got != "newest" {
		t.Errorf("live log = %q, want %q", got, "newest")
	}
	if got := readFile(t, path+".1"); got != "one" {
		t.Errorf("generation .1 = %q, want %q", got, "one")
	}
}

// TestRotateIfLargeStatError pins that a stat failure is returned, leaves the
// log alone, and claims nothing, so a later open in the same process can still
// rotate the log.
func TestRotateIfLargeStatError(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("directory permissions are not enforced on Windows")
	}
	if os.Geteuid() == 0 {
		t.Skip("root bypasses directory permissions")
	}
	resetRotationClaims()
	t.Cleanup(resetRotationClaims)
	dir := t.TempDir()
	sealed := filepath.Join(dir, "sealed")
	if err := os.Mkdir(sealed, 0o700); err != nil {
		t.Fatalf("mkdir sealed: %v", err)
	}
	path := filepath.Join(sealed, "app.log")
	writeFile(t, path, "0123456789")
	if err := os.Chmod(sealed, 0o000); err != nil {
		t.Fatalf("seal directory: %v", err)
	}
	t.Cleanup(func() {
		if err := os.Chmod(sealed, 0o700); err != nil {
			t.Errorf("restore directory mode: %v", err)
		}
	})

	if err := RotateIfLarge(path, 10, DefaultKeep); err == nil {
		t.Fatal("RotateIfLarge() error = nil, want the stat failure")
	}
	if err := os.Chmod(sealed, 0o700); err != nil {
		t.Fatalf("unseal directory: %v", err)
	}
	if _, err := os.Stat(path + ".1"); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("log rotated despite the stat failure: err = %v", err)
	}
	if got := readFile(t, path); got != "0123456789" {
		t.Errorf("live log = %q, want %q", got, "0123456789")
	}

	// The stat failure claimed nothing, so the next open can still rotate.
	if err := RotateIfLarge(path, 10, DefaultKeep); err != nil {
		t.Fatalf("RotateIfLarge() after unseal error = %v", err)
	}
	if got := readFile(t, path+".1"); got != "0123456789" {
		t.Errorf("rotated content = %q, want %q", got, "0123456789")
	}
}

// resetRotationClaims clears the process-level claim set so a test can act as a
// fresh process. Tests that call it run sequentially so a clear cannot reach
// into a parallel test's rotation.
func resetRotationClaims() {
	rotationMu.Lock()
	defer rotationMu.Unlock()
	rotationClaims = map[string]struct{}{}
}

func writeFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
}

func readFile(t *testing.T, path string) string {
	t.Helper()
	content, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	return string(content)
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

// TestRemoveOldGenerationsReportsFirstFailureAndContinues seeds two blocked
// non-empty directories as generation files, so their removals fail with a
// platform ENOTEMPTY-style error, and checks cleanup continues past both
// failures and reports the first one.
func TestRemoveOldGenerationsReportsFirstFailureAndContinues(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	path := filepath.Join(dir, "app.log")
	writeFile(t, path, "0123456789")

	// Two non-empty directories named like generation files fail os.Remove
	// with ENOTEMPTY on Unix and ERROR_DIR_NOT_EMPTY on Windows. os.ReadDir
	// returns entries sorted by filename, so with two failures the first one
	// encountered is deterministically app.log.3.
	for _, name := range []string{"app.log.3", "app.log.5"} {
		blocked := filepath.Join(dir, name)
		if err := os.Mkdir(blocked, 0o755); err != nil {
			t.Fatalf("mkdir blocked generation %s: %v", name, err)
		}
		writeFile(t, filepath.Join(blocked, "inner"), "x")
	}
	writeFile(t, filepath.Join(dir, "app.log.7"), "0123456789")
	writeFile(t, filepath.Join(dir, "app.log.7.tmp"), "decoy")

	err := removeOldGenerations(path, 2)
	if err == nil {
		t.Fatal("expected removal failure error, got nil")
	}
	var pathErr *fs.PathError
	if !errors.As(err, &pathErr) {
		t.Fatalf("expected *fs.PathError naming app.log.3, got %T: %v", err, err)
	}
	// Pins "first failure, not last": the lowest-numbered failing generation
	// in os.ReadDir's sorted order. A last-error implementation would name
	// app.log.5 instead.
	if filepath.Base(pathErr.Path) != "app.log.3" {
		t.Errorf("first failure should name app.log.3, got %q", pathErr.Path)
	}

	names := map[string]bool{}
	entries, readErr := os.ReadDir(dir)
	if readErr != nil {
		t.Fatalf("read dir: %v", readErr)
	}
	for _, entry := range entries {
		names[entry.Name()] = true
	}
	if names["app.log.7"] {
		t.Error("app.log.7 should have been removed; cleanup did not continue past the failures")
	}
	if !names["app.log.3"] {
		t.Error("app.log.3 should still exist because its removal failed")
	}
	if !names["app.log.5"] {
		t.Error("app.log.5 should still exist because its removal failed")
	}
	if !names["app.log.7.tmp"] {
		t.Error("app.log.7.tmp decoy should be left alone")
	}
}
