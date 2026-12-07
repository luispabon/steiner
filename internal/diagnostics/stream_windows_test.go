//go:build windows

package diagnostics

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"syscall"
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

// TestExtendedLengthPath covers the conversion CreateFile needs beyond
// MAX_PATH: extended, device and NT prefixed paths are unchanged whatever the
// separator, long local and UNC paths gain the extended prefix, longer relative
// paths are made absolute, and short paths stay as written even when the
// working directory makes their absolute form long.
func TestExtendedLengthPath(t *testing.T) {
	deep := t.TempDir()
	for i := 0; i < 3; i++ {
		deep = filepath.Join(deep, strings.Repeat(string(rune('a'+i)), 80))
	}
	mustMkdirAll(t, deep)
	if len(deep)+len(`\cache.jsonl`) <= maxPathWithoutPrefix {
		t.Fatalf("working directory is %d bytes, want one that makes a short name long", len(deep))
	}

	tests := []struct {
		name  string
		chdir string
		path  string
		check func(t *testing.T, got string)
	}{
		{
			name: "short path",
			path: "cache.jsonl",
			check: func(t *testing.T, got string) {
				if got != "cache.jsonl" {
					t.Errorf("got %q, want the short path unchanged", got)
				}
			},
		},
		{
			name: "extended prefix",
			path: `\\?\` + `C:\` + strings.Repeat("e", 260),
			check: func(t *testing.T, got string) {
				want := `\\?\` + `C:\` + strings.Repeat("e", 260)
				if got != want {
					t.Errorf("got %q, want the extended path unchanged", got)
				}
			},
		},
		{
			name: "extended prefix with slashes",
			path: `//?/` + `C:/` + strings.Repeat("s", 260),
			check: func(t *testing.T, got string) {
				want := `//?/` + `C:/` + strings.Repeat("s", 260)
				if got != want {
					t.Errorf("got %q, want the slash-prefixed path unchanged", got)
				}
			},
		},
		{
			name: "extended prefix with mixed separators",
			path: `\/?\` + `C:\` + strings.Repeat("m", 260),
			check: func(t *testing.T, got string) {
				want := `\/?\` + `C:\` + strings.Repeat("m", 260)
				if got != want {
					t.Errorf("got %q, want the mixed-separator path unchanged", got)
				}
			},
		},
		{
			name: "device prefix",
			path: `\\.\` + strings.Repeat("v", 260),
			check: func(t *testing.T, got string) {
				want := `\\.\` + strings.Repeat("v", 260)
				if got != want {
					t.Errorf("got %q, want the device path unchanged", got)
				}
			},
		},
		{
			name: "device prefix with slashes",
			path: `//./` + strings.Repeat("w", 260),
			check: func(t *testing.T, got string) {
				want := `//./` + strings.Repeat("w", 260)
				if got != want {
					t.Errorf("got %q, want the slash device path unchanged", got)
				}
			},
		},
		{
			name: "NT prefix",
			path: `\??\` + `C:\` + strings.Repeat("t", 260),
			check: func(t *testing.T, got string) {
				want := `\??\` + `C:\` + strings.Repeat("t", 260)
				if got != want {
					t.Errorf("got %q, want the NT path unchanged", got)
				}
			},
		},
		{
			name: "long local path",
			path: filepath.Join(t.TempDir(), strings.Repeat("l", 250)),
			check: func(t *testing.T, got string) {
				if !strings.HasPrefix(got, `\\?\`) || !strings.HasSuffix(got, strings.Repeat("l", 250)) {
					t.Errorf("got %q, want the absolute path with the extended prefix", got)
				}
			},
		},
		{
			name: "long UNC path",
			path: `\\server\share\` + strings.Repeat("u", 250),
			check: func(t *testing.T, got string) {
				want := `\\?\UNC\server\share\` + strings.Repeat("u", 250)
				if got != want {
					t.Errorf("got %q, want %q", got, want)
				}
			},
		},
		{
			name: "long relative path",
			path: strings.Repeat("r", 249),
			check: func(t *testing.T, got string) {
				if !strings.HasPrefix(got, `\\?\`) || !strings.HasSuffix(got, strings.Repeat("r", 249)) {
					t.Errorf("got %q, want the relative path made absolute with the extended prefix", got)
				}
			},
		},
		{
			name: "normalization",
			path: t.TempDir() + `\sub\..\` + strings.Repeat("n", 250),
			check: func(t *testing.T, got string) {
				if strings.Contains(got, `..`) {
					t.Errorf("got %q, want the .. segment removed", got)
				}
				if !strings.HasPrefix(got, `\\?\`) || !strings.HasSuffix(got, strings.Repeat("n", 250)) {
					t.Errorf("got %q, want the normalized absolute path with the extended prefix", got)
				}
			},
		},
		{
			name:  "short relative under long working directory",
			chdir: deep,
			path:  "cache.jsonl",
			check: func(t *testing.T, got string) {
				if !strings.HasPrefix(got, `\\?\`) || !strings.HasSuffix(got, `cache.jsonl`) {
					t.Errorf("got %q, want the short name extended for the long working directory", got)
				}
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if tt.chdir != "" {
				t.Chdir(tt.chdir)
			}
			got, err := extendedLengthPath(tt.path)
			if err != nil {
				t.Fatalf("extendedLengthPath() error = %v", err)
			}
			tt.check(t, got)
		})
	}
}

// TestOpenStreamFileShortRelativeUnderLongWorkingDir exercises the case the
// raw-length test missed: a short relative stream name in a working directory
// long enough that its absolute form passes MAX_PATH.
func TestOpenStreamFileShortRelativeUnderLongWorkingDir(t *testing.T) {
	deep := t.TempDir()
	for i := 0; i < 3; i++ {
		deep = filepath.Join(deep, strings.Repeat(string(rune('a'+i)), 80))
	}
	mustMkdirAll(t, deep)
	const name = "cache.jsonl"
	absolute := filepath.Join(deep, name)
	if len(name) >= maxPathWithoutPrefix {
		t.Fatalf("relative name is %d bytes, want a short one", len(name))
	}
	if len(absolute) <= 260 {
		t.Fatalf("absolute path is %d bytes, want more than MAX_PATH", len(absolute))
	}
	t.Chdir(deep)

	file, err := openStreamFile(name)
	if err != nil {
		t.Fatalf("openStreamFile(%q) from a long working directory error = %v", name, err)
	}
	defer func() {
		// Best-effort: the test's assertions already ran.
		_ = file.Close()
	}()
	if _, err := file.Write([]byte("probe\n")); err != nil {
		t.Fatalf("append through the relative name: %v", err)
	}
	if _, err := file.Stat(); err != nil {
		t.Fatalf("Stat on the relative-name handle: %v", err)
	}
	data, err := os.ReadFile(absolute)
	if err != nil {
		t.Fatalf("read absolute path: %v", err)
	}
	if string(data) != "probe\n" {
		t.Errorf("absolute path contents = %q, want %q", data, "probe\n")
	}
}

// TestOpenStreamFileLongPath exercises a stream past MAX_PATH end to end: the
// open, append, Stat, Chmod and read, then a POSIX rename over the path while
// the handle is open.
func TestOpenStreamFileLongPath(t *testing.T) {
	deep := t.TempDir()
	for i := 0; i < 3; i++ {
		deep = filepath.Join(deep, strings.Repeat(string(rune('a'+i)), 90))
	}
	mustMkdirAll(t, deep)
	path := filepath.Join(deep, "cache.jsonl")
	if len(path) <= 260 {
		t.Fatalf("path is %d bytes, want more than MAX_PATH", len(path))
	}

	file, err := openStreamFile(path)
	if err != nil {
		t.Fatalf("openStreamFile(long path) error = %v", err)
	}
	defer func() {
		// Best-effort: the test's assertions already ran.
		_ = file.Close()
	}()

	info, err := file.Stat()
	if err != nil {
		t.Fatalf("Stat on long path handle: %v", err)
	}
	if err := file.Chmod(0o400); err != nil {
		t.Fatalf("Chmod(0o400) on long path handle: %v", err)
	}
	if err := file.Chmod(0o600); err != nil {
		t.Fatalf("Chmod(0o600) on long path handle: %v", err)
	}
	if _, err := file.Write([]byte("probe\n")); err != nil {
		t.Fatalf("append to long path: %v", err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read long path: %v", err)
	}
	if string(data) != "probe\n" {
		t.Errorf("long path contents = %q, want %q", data, "probe\n")
	}

	tmp, err := os.CreateTemp(deep, "replacement-*")
	if err != nil {
		t.Fatalf("create replacement in long path: %v", err)
	}
	if _, err := tmp.Write([]byte("new\n")); err != nil {
		t.Fatalf("write replacement: %v", err)
	}
	if err := tmp.Close(); err != nil {
		t.Fatalf("close replacement: %v", err)
	}
	root, err := os.OpenRoot(deep)
	if err != nil {
		t.Fatalf("OpenRoot on long path: %v", err)
	}
	if err := root.Rename(filepath.Base(tmp.Name()), filepath.Base(path)); err != nil {
		t.Fatalf("POSIX rename over the open long path handle: %v", err)
	}
	if err := root.Close(); err != nil {
		t.Fatalf("close root: %v", err)
	}
	active, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat replaced long path: %v", err)
	}
	if os.SameFile(info, active) {
		t.Error("SameFile still matches after the long path replacement")
	}
	data, err = os.ReadFile(path)
	if err != nil {
		t.Fatalf("read replaced long path: %v", err)
	}
	if string(data) != "new\n" {
		t.Errorf("replaced long path contents = %q, want %q", data, "new\n")
	}
}

// TestOpenStreamFileDirectoryIsEISDIR pins the syscall.Open mapping: opening a
// directory for append reports EISDIR, not the raw access error, and the error
// keeps the original path.
func TestOpenStreamFileDirectoryIsEISDIR(t *testing.T) {
	dir := t.TempDir()
	_, err := openStreamFile(dir)
	if !errors.Is(err, syscall.EISDIR) {
		t.Fatalf("openStreamFile(dir) error = %v, want EISDIR", err)
	}
	var pathErr *os.PathError
	if !errors.As(err, &pathErr) {
		t.Fatalf("error = %v, want an *os.PathError", err)
	}
	if pathErr.Path != dir {
		t.Errorf("PathError path = %q, want the original %q", pathErr.Path, dir)
	}
}

// TestStreamHandleShareDeleteThroughSymlink covers the retention case: a stream
// opened through a symlink still shares delete, so a POSIX rename replaces the
// stream's directory entry while the handle is open. The link is replaced and
// TestStreamHandleShareDeleteThroughSymlink isolates FILE_SHARE_DELETE on a
// handle opened through a symlink: a POSIX rename replaces the link's target
// while that handle is open, which only succeeds because the open shares delete.
// The link keeps naming the target.
func TestStreamHandleShareDeleteThroughSymlink(t *testing.T) {
	dir := t.TempDir()
	targetDir := t.TempDir()
	target := filepath.Join(targetDir, "target.jsonl")
	mustWrite(t, target, "old\n")
	link := linkOrSkip(t, target, filepath.Join(dir, "cache.jsonl"))

	file, err := openStreamFile(link)
	if err != nil {
		t.Fatalf("openStreamFile(symlink) error = %v", err)
	}
	defer func() {
		// Best-effort: the test's assertions already ran.
		_ = file.Close()
	}()
	held, err := file.Stat()
	if err != nil {
		t.Fatalf("Stat on symlinked stream handle: %v", err)
	}
	targetInfo, err := os.Stat(target)
	if err != nil {
		t.Fatalf("stat target: %v", err)
	}
	if !os.SameFile(held, targetInfo) {
		t.Error("stream handle does not name the symlink target")
	}

	tmp, err := os.CreateTemp(targetDir, "replacement-*")
	if err != nil {
		t.Fatalf("create replacement: %v", err)
	}
	if _, err := tmp.Write([]byte("new\n")); err != nil {
		t.Fatalf("write replacement: %v", err)
	}
	if err := tmp.Close(); err != nil {
		t.Fatalf("close replacement: %v", err)
	}
	root, err := os.OpenRoot(targetDir)
	if err != nil {
		t.Fatalf("OpenRoot: %v", err)
	}
	if err := root.Rename(filepath.Base(tmp.Name()), filepath.Base(target)); err != nil {
		t.Fatalf("POSIX rename over the open symlink target: %v", err)
	}
	if err := root.Close(); err != nil {
		t.Fatalf("close root: %v", err)
	}

	if _, err := file.Stat(); err != nil {
		t.Errorf("Stat after replacing the target: %v", err)
	}
	active, err := os.Stat(target)
	if err != nil {
		t.Fatalf("stat replaced target: %v", err)
	}
	if os.SameFile(held, active) {
		t.Error("SameFile still matches after the replacement, want the handle to name the old target")
	}
	data, err := os.ReadFile(target)
	if err != nil {
		t.Fatalf("read replaced target: %v", err)
	}
	if string(data) != "new\n" {
		t.Errorf("target contents = %q, want %q", data, "new\n")
	}
	linkInfo, err := os.Lstat(link)
	if err != nil {
		t.Fatalf("lstat symlink: %v", err)
	}
	if linkInfo.Mode()&os.ModeSymlink == 0 {
		t.Error("stream path is no longer a symlink, want the link left in place")
	}
	data, err = os.ReadFile(link)
	if err != nil {
		t.Fatalf("read through the symlink: %v", err)
	}
	if string(data) != "new\n" {
		t.Errorf("link contents = %q, want the replaced target through the link", data)
	}
}
