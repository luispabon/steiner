package sandbox

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestCreateTmpDirRetriesCollision(t *testing.T) {
	root := t.TempDir()
	parent := filepath.Join(root, ".steiner", "tmp", "sandbox-tmp")
	if err := os.MkdirAll(parent, 0o755); err != nil {
		t.Fatalf("mkdir parent: %v", err)
	}
	// The collided ID belongs to another session: its contents must survive.
	existing := filepath.Join(parent, "0101010101010101")
	if err := os.Mkdir(existing, 0o755); err != nil {
		t.Fatalf("mkdir existing: %v", err)
	}
	marker := filepath.Join(existing, "marker")
	if err := os.WriteFile(marker, []byte("live"), 0o644); err != nil {
		t.Fatalf("write marker: %v", err)
	}

	restore := stubTmpRand(t, [][]byte{bytes.Repeat([]byte{0x01}, 8), bytes.Repeat([]byte{0x02}, 8)})
	defer restore()

	got, err := CreateTmpDir(parent)
	if err != nil {
		t.Fatalf("CreateTmpDir: %v", err)
	}
	want := filepath.Join(parent, "0202020202020202")
	if got != want {
		t.Fatalf("CreateTmpDir = %q, want %q", got, want)
	}
	if _, err := os.Stat(marker); err != nil {
		t.Fatalf("expected the collided directory to survive: %v", err)
	}
}

func TestCreateTmpDirGivesUpAfterCollisions(t *testing.T) {
	root := t.TempDir()
	parent := filepath.Join(root, ".steiner", "tmp", "sandbox-tmp")
	if err := os.MkdirAll(parent, 0o755); err != nil {
		t.Fatalf("mkdir parent: %v", err)
	}
	if err := os.Mkdir(filepath.Join(parent, "0303030303030303"), 0o755); err != nil {
		t.Fatalf("mkdir colliding dir: %v", err)
	}

	restore := stubTmpRand(t, [][]byte{bytes.Repeat([]byte{0x03}, 8)})
	defer restore()

	if _, err := CreateTmpDir(parent); err == nil {
		t.Fatal("expected an error once every attempt collided")
	}
}

func TestCreateTmpDirRejectsSymlinkedGeneratedID(t *testing.T) {
	root := t.TempDir()
	parent := filepath.Join(root, ".steiner", "tmp", "sandbox-tmp")
	if err := os.MkdirAll(parent, 0o755); err != nil {
		t.Fatalf("mkdir parent: %v", err)
	}
	target := t.TempDir()
	linked := filepath.Join(parent, "0404040404040404")
	mustSymlink(t, target, linked)

	restore := stubTmpRand(t, [][]byte{bytes.Repeat([]byte{0x04}, 8)})
	defer restore()

	_, err := CreateTmpDir(parent)
	if err == nil {
		t.Fatal("expected a hard error for a symlink at the generated id")
	}
	if !strings.Contains(err.Error(), "is not a real directory") {
		t.Fatalf("error = %v, want unsafe sandbox tmp dir", err)
	}
	// The symlink is neither followed nor removed.
	info, statErr := os.Lstat(linked)
	if statErr != nil || info.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("expected the symlink to survive, info=%v err=%v", info, statErr)
	}
}

func TestCreateTmpDirReportsEntropyFailure(t *testing.T) {
	root := t.TempDir()
	parent := filepath.Join(root, ".steiner", "tmp", "sandbox-tmp")
	if err := os.MkdirAll(parent, 0o755); err != nil {
		t.Fatalf("mkdir parent: %v", err)
	}

	prev := tmpRandRead
	t.Cleanup(func() { tmpRandRead = prev })
	tmpRandRead = func([]byte) (int, error) {
		return 0, errors.New("entropy unavailable")
	}

	_, err := CreateTmpDir(parent)
	if err == nil || !strings.Contains(err.Error(), "generate sandbox tmp id: entropy unavailable") {
		t.Fatalf("CreateTmpDir error = %v, want entropy failure", err)
	}
	entries, readErr := os.ReadDir(parent)
	if readErr != nil || len(entries) != 0 {
		t.Errorf("parent entries = %d, read error = %v, want empty", len(entries), readErr)
	}
}

func TestCreateSandboxTmpDirRejectsSymlinkedParent(t *testing.T) {
	root := t.TempDir()
	external := t.TempDir()
	steiner := filepath.Join(root, ".steiner")
	mustSymlink(t, external, steiner)

	if _, err := CreateTmpDir(filepath.Join(steiner, "tmp", "sandbox-tmp")); err == nil {
		t.Fatal("expected symlinked sandbox tmp parent to be rejected")
	}
	if _, err := os.Stat(filepath.Join(external, "tmp")); !os.IsNotExist(err) {
		t.Fatalf("expected no external tmp directory, got err=%v", err)
	}
}

func TestCreateSandboxTmpDirRejectsSymlinkedSandboxTmpParent(t *testing.T) {
	root := t.TempDir()
	parent := filepath.Join(root, ".steiner", "tmp", "sandbox-tmp")
	if err := os.MkdirAll(parent, 0o755); err != nil {
		t.Fatalf("mkdir parent: %v", err)
	}
	// The random name is not controllable, so verify an unsafe parent instead.
	mustSymlink(t, t.TempDir(), filepath.Join(root, ".steiner", "tmp", "sandbox-tmp-link"))
	if _, err := CreateTmpDir(filepath.Join(root, ".steiner", "tmp", "sandbox-tmp-link")); err == nil {
		t.Fatal("expected symlinked tmp path to be rejected")
	}
}

// stubTmpRand replaces the ID generator with a sequence of fixed IDs,
// repeating the last one once the sequence is exhausted.
func stubTmpRand(t *testing.T, ids [][]byte) func() {
	t.Helper()
	prev := tmpRandRead
	calls := 0
	tmpRandRead = func(b []byte) (int, error) {
		idx := calls
		if idx >= len(ids) {
			idx = len(ids) - 1
		}
		calls++
		return copy(b, ids[idx]), nil
	}
	return func() { tmpRandRead = prev }
}
