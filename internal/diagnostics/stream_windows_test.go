//go:build windows

package diagnostics

import (
	"os"
	"path/filepath"
	"testing"
)

// linkOrSkip creates a symlink, skipping the test where symlink creation is not
// permitted for this account.
func linkOrSkip(t *testing.T, oldname, newname string) string {
	t.Helper()
	if err := os.Symlink(oldname, newname); err != nil {
		t.Skipf("create symlink: %v", err)
	}
	return newname
}

// mustWrite writes data to path, failing the test on error.
func mustWrite(t *testing.T, path, data string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(data), 0o600); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
}

// mustMkdirAll creates dir, failing the test on error.
func mustMkdirAll(t *testing.T, dir string) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatalf("create %s: %v", dir, err)
	}
}

// assertStreamOpenWritesTarget opens link, appends one record and checks the
// target holds exactly want.
func assertStreamOpenWritesTarget(t *testing.T, link, target, want string) {
	t.Helper()
	file, err := openStreamFile(link)
	if err != nil {
		t.Fatalf("openStreamFile(%s) error = %v", link, err)
	}
	if _, err := file.Write([]byte("probe\n")); err != nil {
		t.Fatalf("write through %s: %v", link, err)
	}
	if err := file.Close(); err != nil {
		t.Fatalf("close %s: %v", link, err)
	}
	data, err := os.ReadFile(target)
	if err != nil {
		t.Fatalf("read target %s: %v", target, err)
	}
	if string(data) != want {
		t.Errorf("target %s = %q, want %q", target, data, want)
	}
}

// TestOpenStreamFileFollowsSymlink covers the os.OpenFile contract the direct
// CreateFile open keeps: the kernel resolves every link in the stream path,
// including absolute targets, dangling chains and relative .. steps below a
// symlinked ancestor.
func TestOpenStreamFileFollowsSymlink(t *testing.T) {
	t.Run("absolute link", func(t *testing.T) {
		dir := t.TempDir()
		target := filepath.Join(t.TempDir(), "cache.jsonl")
		mustWrite(t, target, "seed\n")
		link := linkOrSkip(t, target, filepath.Join(dir, "cache.jsonl"))
		assertStreamOpenWritesTarget(t, link, target, "seed\nprobe\n")
	})

	t.Run("dangling link", func(t *testing.T) {
		dir := t.TempDir()
		target := filepath.Join(t.TempDir(), "cache.jsonl")
		link := linkOrSkip(t, target, filepath.Join(dir, "cache.jsonl"))
		assertStreamOpenWritesTarget(t, link, target, "probe\n")
	})

	t.Run("dangling two-hop absolute chain", func(t *testing.T) {
		dir := t.TempDir()
		target := filepath.Join(t.TempDir(), "cache.jsonl")
		mid := linkOrSkip(t, target, filepath.Join(t.TempDir(), "mid.jsonl"))
		link := linkOrSkip(t, mid, filepath.Join(dir, "cache.jsonl"))
		assertStreamOpenWritesTarget(t, link, target, "probe\n")
	})

	t.Run("relative dotdot through symlinked ancestor", func(t *testing.T) {
		base := t.TempDir()
		realDir := filepath.Join(base, "real")
		yDir := filepath.Join(realDir, "y")
		zDir := filepath.Join(realDir, "z")
		mustMkdirAll(t, yDir)
		mustMkdirAll(t, zDir)
		ancestor := linkOrSkip(t, yDir, filepath.Join(base, "d"))
		linkOrSkip(t, filepath.Join("..", "z", "t3.jsonl"), filepath.Join(yDir, "l3"))
		assertStreamOpenWritesTarget(t, filepath.Join(ancestor, "l3"), filepath.Join(zDir, "t3.jsonl"), "probe\n")
	})
}

// TestStreamFileHandleSemantics covers the handle the direct CreateFile open
// returns: Stat, Chmod and SameFile work, and a POSIX-semantics rename can
// replace the path while the handle is open, after which SameFile reports the
// replacement.
func TestStreamFileHandleSemantics(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "cache.jsonl")
	mustWrite(t, path, "old\n")

	file, err := openStreamFile(path)
	if err != nil {
		t.Fatalf("openStreamFile() error = %v", err)
	}
	defer func() {
		// Best-effort: the test's assertions already ran.
		_ = file.Close()
	}()

	held, err := file.Stat()
	if err != nil {
		t.Fatalf("Stat on stream handle: %v", err)
	}
	active, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat %s: %v", path, err)
	}
	if !os.SameFile(held, active) {
		t.Error("stream handle does not name the active path")
	}
	// A read-only round trip exercises SetFileInformationByHandle as well as
	// GetFileInformationByHandle.
	if err := file.Chmod(0o400); err != nil {
		t.Fatalf("Chmod(0o400) on stream handle: %v", err)
	}
	if err := file.Chmod(0o600); err != nil {
		t.Fatalf("Chmod(0o600) on stream handle: %v", err)
	}

	tmp, err := os.CreateTemp(dir, "replacement-*")
	if err != nil {
		t.Fatalf("create replacement: %v", err)
	}
	if _, err := tmp.Write([]byte("new\n")); err != nil {
		t.Fatalf("write replacement: %v", err)
	}
	if err := tmp.Close(); err != nil {
		t.Fatalf("close replacement: %v", err)
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatalf("OpenRoot: %v", err)
	}
	if err := root.Rename(filepath.Base(tmp.Name()), filepath.Base(path)); err != nil {
		t.Fatalf("POSIX rename over the open stream handle: %v", err)
	}
	if err := root.Close(); err != nil {
		t.Fatalf("close root: %v", err)
	}

	if _, err := file.Stat(); err != nil {
		t.Errorf("Stat after replacement: %v", err)
	}
	active, err = os.Stat(path)
	if err != nil {
		t.Fatalf("stat replaced %s: %v", path, err)
	}
	if os.SameFile(held, active) {
		t.Error("SameFile still matches after the replacement, want the handle to name the old file")
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read replaced %s: %v", path, err)
	}
	if string(data) != "new\n" {
		t.Errorf("replaced contents = %q, want %q", data, "new\n")
	}
}
