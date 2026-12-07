//go:build windows

package builtin

import (
	"bytes"
	"errors"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

var bashArtifactNameRE = regexp.MustCompile(`^\.steiner/tmp/bash-output/[0-9a-f]{32}\.log$`)

// mustJunction creates a directory junction at link pointing at target.
// Junctions need no Windows symlink privilege, unlike symbolic links.
func mustJunction(t *testing.T, target, link string) {
	t.Helper()
	if out, err := exec.Command("cmd", "/c", "mklink", "/J", link, target).CombinedOutput(); err != nil {
		t.Fatalf("mklink /J %s %s: %v: %s", link, target, err, out)
	}
	t.Cleanup(func() {
		if err := os.Remove(link); err != nil && !errors.Is(err, fs.ErrNotExist) {
			t.Logf("remove junction %s: %v", link, err)
		}
	})
}

// assertTreeEmpty fails when dir contains any entry, including entries reached
// through a junction planted by the code under test.
func assertTreeEmpty(t *testing.T, dir string) {
	t.Helper()
	err := filepath.WalkDir(dir, func(p string, _ fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if p != dir {
			t.Errorf("unexpected entry %s in redirected directory", p)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("walk %s: %v", dir, err)
	}
}

func TestBashArtifactWindowsSavesFile(t *testing.T) {
	dir := t.TempDir()
	body := []byte("hello\noutput")
	rel, err := saveBashArtifact(dir, body)
	if err != nil {
		t.Fatalf("save: %v", err)
	}
	if !bashArtifactNameRE.MatchString(rel) {
		t.Fatalf("unexpected path %q", rel)
	}
	if strings.Contains(rel, `\`) {
		t.Errorf("returned path uses backslashes: %q", rel)
	}
	got, err := os.ReadFile(filepath.Join(dir, filepath.FromSlash(rel)))
	if err != nil || !bytes.Equal(got, body) {
		t.Fatalf("read back = %q, %v", got, err)
	}
	fi, err := os.Lstat(filepath.Join(dir, filepath.FromSlash(rel)))
	if err != nil || !fi.Mode().IsRegular() {
		t.Fatalf("artifact stat = %v, %v; want regular file", fi, err)
	}
	parent := dir
	for _, d := range bashArtifactDirs {
		parent = filepath.Join(parent, d)
		if fi, err := os.Lstat(parent); err != nil || !fi.IsDir() {
			t.Fatalf("%s stat = %v, %v; want directory", parent, fi, err)
		}
	}
}

func TestBashArtifactWindowsExclusiveNaming(t *testing.T) {
	dir := t.TempDir()
	first, err := saveBashArtifact(dir, []byte("one"))
	if err != nil {
		t.Fatalf("first save: %v", err)
	}
	second, err := saveBashArtifact(dir, []byte("two"))
	if err != nil {
		t.Fatalf("second save: %v", err)
	}
	if first == second {
		t.Fatalf("second save reused name %q", first)
	}
	for path, want := range map[string]string{first: "one", second: "two"} {
		got, err := os.ReadFile(filepath.Join(dir, filepath.FromSlash(path)))
		if err != nil || string(got) != want {
			t.Errorf("%s content = %q, %v; want %q", path, got, err, want)
		}
	}
}

func TestBashArtifactWindowsRejectsJunctions(t *testing.T) {
	tests := []struct {
		name  string
		setup func(t *testing.T, dir, outside string) []string
	}{
		{"steiner junction outside", func(t *testing.T, dir, outside string) []string {
			mustJunction(t, outside, filepath.Join(dir, ".steiner"))
			return []string{outside}
		}},
		{"steiner junction inside", func(t *testing.T, dir, _ string) []string {
			real := filepath.Join(dir, "real")
			mustMkdir(t, real)
			mustJunction(t, real, filepath.Join(dir, ".steiner"))
			return []string{real}
		}},
		{"steiner symlink inside", func(t *testing.T, dir, _ string) []string {
			real := filepath.Join(dir, "real")
			mustMkdir(t, real)
			mustSymlink(t, real, filepath.Join(dir, ".steiner"))
			return []string{real}
		}},
		{"tmp junction inside", func(t *testing.T, dir, _ string) []string {
			mustMkdir(t, filepath.Join(dir, ".steiner"))
			real := filepath.Join(dir, "real")
			mustMkdir(t, real)
			mustJunction(t, real, filepath.Join(dir, ".steiner", "tmp"))
			return []string{real}
		}},
		{"bash-output junction outside", func(t *testing.T, dir, outside string) []string {
			mustMkdir(t, filepath.Join(dir, ".steiner", "tmp"))
			mustJunction(t, outside, filepath.Join(dir, ".steiner", "tmp", "bash-output"))
			return []string{outside}
		}},
		{"steiner is plain file", func(t *testing.T, dir, _ string) []string {
			if err := os.WriteFile(filepath.Join(dir, ".steiner"), nil, 0o600); err != nil {
				t.Fatal(err)
			}
			return nil
		}},
		{"bash-output is plain file", func(t *testing.T, dir, _ string) []string {
			mustMkdir(t, filepath.Join(dir, ".steiner", "tmp"))
			if err := os.WriteFile(filepath.Join(dir, ".steiner", "tmp", "bash-output"), nil, 0o600); err != nil {
				t.Fatal(err)
			}
			return nil
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir, outside := t.TempDir(), t.TempDir()
			empty := tt.setup(t, dir, outside)
			rel, err := saveBashArtifact(dir, []byte("x"))
			if err == nil {
				t.Fatalf("expected error, got %q", rel)
			}
			if !strings.Contains(err.Error(), "bash artifact dir") {
				t.Errorf("error lacks stable prefix: %v", err)
			}
			for _, p := range empty {
				assertTreeEmpty(t, p)
			}
		})
	}
}

// TestBashArtifactWindowsSwapBeforeWriteDiscardsEmptyArtifact relocates the
// opened leaf directory outside workDir and plants a junction at its old path
// before the body is written. Observed on the Windows VM: that rename succeeds
// while only the leaf directory handle is open, and is denied once the artifact
// file handle exists. The pre-write verification must reject the moved path,
// discard the still-empty file, and never write the body; the store does not
// rely on the rename denial.
func TestBashArtifactWindowsSwapBeforeWriteDiscardsEmptyArtifact(t *testing.T) {
	dir, outside := t.TempDir(), t.TempDir()
	leaf := filepath.Join(dir, ".steiner", "tmp", "bash-output")
	moved := filepath.Join(outside, "bash-output")
	var wrote bool
	store := &bashArtifactStore{workDir: dir, hook: func(stage, _ string) {
		switch stage {
		case "before-create":
			if err := os.Rename(leaf, moved); err != nil {
				t.Fatalf("relocate leaf outside workDir: %v", err)
			}
			mustJunction(t, outside, leaf)
		case "after-write":
			wrote = true
		}
	}}

	rel, err := store.save([]byte("secret"))
	if err == nil {
		t.Fatalf("expected error after swap, got success %q", rel)
	}
	if wrote {
		t.Error("body was written to the relocated directory")
	}
	if !strings.Contains(err.Error(), "verify bash artifact path") {
		t.Errorf("err = %v, want pre-write verification failure", err)
	}
	entries, rerr := os.ReadDir(moved)
	if rerr != nil || len(entries) != 0 {
		t.Fatalf("relocated directory not cleaned up: %v, %v", entries, rerr)
	}
	if entries, rerr := os.ReadDir(outside); rerr != nil || len(entries) != 1 || entries[0].Name() != "bash-output" {
		t.Fatalf("outside directory gained entries: %v, %v", entries, rerr)
	}
	if fi, err := os.Lstat(leaf); err != nil || fi.Mode()&(fs.ModeSymlink|fs.ModeIrregular) == 0 {
		t.Fatalf("leaf path = %v, %v; want junction", fi, err)
	}
}

// TestBashArtifactWindowsRewalkRejectsJunctionSwap covers the verification
// walk itself: after the leaf is opened, a junction planted at its path must be
// refused instead of followed.
func TestBashArtifactWindowsRewalkRejectsJunctionSwap(t *testing.T) {
	dir := t.TempDir()
	decoy := filepath.Join(dir, "decoy")
	mustMkdir(t, decoy)
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close() //nolint:errcheck // read-only handle
	leaf, _, err := openArtifactLeaf(root, true)
	if err != nil {
		t.Fatalf("open leaf: %v", err)
	}
	if err := leaf.Close(); err != nil {
		t.Fatalf("close leaf: %v", err)
	}
	leafPath := filepath.Join(dir, ".steiner", "tmp", "bash-output")
	if err := os.Rename(leafPath, leafPath+".orig"); err != nil {
		t.Fatalf("rename leaf: %v", err)
	}
	mustJunction(t, decoy, leafPath)
	if check, _, err := openArtifactLeaf(root, false); err == nil {
		_ = check.Close()
		t.Fatal("rewalk followed the substituted junction")
	}
	assertTreeEmpty(t, decoy)
}

// TestBashArtifactWindowsDirectoryIdentityMismatchDiscardsArtifact exercises
// the pre-write leaf identity comparison directly. A real before-write rename
// is covered by TestBashArtifactWindowsSwapBeforeWriteDiscardsEmptyArtifact;
// once the artifact file exists, the Windows VM denies renaming its directory.
// The post-write call of verifyArtifactLocation cannot be reached by a
// filesystem swap for the same reason; it shares the helper exercised here.
func TestBashArtifactWindowsDirectoryIdentityMismatchDiscardsArtifact(t *testing.T) {
	dir := t.TempDir()
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close() //nolint:errcheck // read-only handle
	leaf, _, err := openArtifactLeaf(root, true)
	if err != nil {
		t.Fatalf("open leaf: %v", err)
	}
	defer leaf.Close() //nolint:errcheck // read-only handle
	decoy := filepath.Join(dir, "decoy")
	mustMkdir(t, decoy)
	other, err := os.OpenRoot(decoy)
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close() //nolint:errcheck // read-only handle
	otherInfo, err := other.Stat(".")
	if err != nil {
		t.Fatal(err)
	}

	name := strings.Repeat("ab", 16) + ".log"
	f, err := leaf.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	_, err = (&bashArtifactStore{workDir: dir}).finishArtifact(leaf, otherInfo, f, name, []byte("secret"))
	if err == nil || !strings.Contains(err.Error(), "bash artifact directory was replaced before write") {
		t.Fatalf("err = %v, want before-write directory replacement", err)
	}
	if _, err := leaf.Lstat(name); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("own artifact not cleaned up: %v", err)
	}
	assertTreeEmpty(t, decoy)
}

// TestBashArtifactWindowsFileSwapBeforeWriteDiscards swaps the created name
// before the pre-write check. No body byte may be written, the substitute must
// survive, and the error must name the pre-write stage.
func TestBashArtifactWindowsFileSwapBeforeWriteDiscards(t *testing.T) {
	dir := t.TempDir()
	var file string
	var wrote bool
	store := &bashArtifactStore{workDir: dir, hook: func(stage, name string) {
		switch stage {
		case "after-create":
			file = filepath.Join(dir, ".steiner", "tmp", "bash-output", name)
			if err := os.Remove(file); err != nil {
				t.Fatalf("remove created file: %v", err)
			}
			if err := os.WriteFile(file, []byte("other"), 0o600); err != nil {
				t.Fatalf("write substitute: %v", err)
			}
		case "after-write":
			wrote = true
		}
	}}

	rel, err := store.save([]byte("secret"))
	if err == nil {
		t.Fatalf("expected error, got success %q", rel)
	}
	if wrote {
		t.Error("body was written after the name was replaced")
	}
	if !strings.Contains(err.Error(), "bash artifact was replaced or removed before write") {
		t.Errorf("err = %v, want before-write replacement", err)
	}
	got, err := os.ReadFile(file)
	if err != nil || string(got) != "other" {
		t.Fatalf("substitute = %q, %v; want left untouched", got, err)
	}
}

func TestBashArtifactWindowsFileSwapDetected(t *testing.T) {
	tests := []struct {
		name string
		swap func(t *testing.T, file, decoyFile, decoyDir string)
		// wantKept is true when the substituted entry must survive untouched.
		wantKept bool
	}{
		{"unlinked", func(t *testing.T, file, _, _ string) {
			if err := os.Remove(file); err != nil {
				t.Fatal(err)
			}
		}, false},
		{"replaced by other regular file", func(t *testing.T, file, _, _ string) {
			if err := os.Remove(file); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(file, []byte("other"), 0o600); err != nil {
				t.Fatal(err)
			}
		}, true},
		{"replaced by junction", func(t *testing.T, file, _, decoyDir string) {
			if err := os.Remove(file); err != nil {
				t.Fatal(err)
			}
			mustJunction(t, decoyDir, file)
		}, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			decoyFile := filepath.Join(dir, "decoy.txt")
			if err := os.WriteFile(decoyFile, []byte("decoy"), 0o600); err != nil {
				t.Fatal(err)
			}
			decoyDir := filepath.Join(dir, "decoy")
			mustMkdir(t, decoyDir)
			var swapped string
			store := &bashArtifactStore{workDir: dir, hook: func(s, name string) {
				if s == "before-verify" {
					swapped = filepath.Join(dir, ".steiner", "tmp", "bash-output", name)
					tt.swap(t, swapped, decoyFile, decoyDir)
				}
			}}
			if rel, err := store.save([]byte("secret")); err == nil {
				t.Fatalf("expected error, got success %q", rel)
			} else if !strings.Contains(err.Error(), "bash artifact was replaced or removed after write") {
				t.Errorf("err = %v, want after-write replacement", err)
			}
			if got, err := os.ReadFile(decoyFile); err != nil || string(got) != "decoy" {
				t.Fatalf("decoy = %q, %v", got, err)
			}
			assertTreeEmpty(t, decoyDir)
			_, err := os.Lstat(swapped)
			if tt.wantKept && err != nil {
				t.Errorf("substituted entry was deleted: %v", err)
			}
			if !tt.wantKept && !os.IsNotExist(err) {
				t.Errorf("entry should be gone: %v", err)
			}
		})
	}
}

func TestBashArtifactWindowsConcurrentUnique(t *testing.T) {
	dir := t.TempDir()
	const n = 32
	paths := make([]string, n)
	errs := make([]error, n)
	var wg sync.WaitGroup
	for i := range n {
		wg.Add(1)
		go func() {
			defer wg.Done()
			paths[i], errs[i] = saveBashArtifact(dir, []byte{byte(i)})
		}()
	}
	wg.Wait()
	seen := map[string]bool{}
	for i := range n {
		if errs[i] != nil {
			t.Fatalf("save %d: %v", i, errs[i])
		}
		if seen[paths[i]] {
			t.Fatalf("duplicate path %q", paths[i])
		}
		seen[paths[i]] = true
		got, err := os.ReadFile(filepath.Join(dir, filepath.FromSlash(paths[i])))
		if err != nil || len(got) != 1 || got[0] != byte(i) {
			t.Fatalf("path %q content = %v, %v", paths[i], got, err)
		}
	}
}

func TestBashArtifactWindowsMissingWorkDir(t *testing.T) {
	if _, err := saveBashArtifact(filepath.Join(t.TempDir(), "missing"), []byte("x")); err == nil {
		t.Fatal("expected error for missing workDir")
	}
}

// TestBashArtifactWindowsStatFailureLeavesEntry checks that cleanup never
// removes an entry whose identity could not be established.
func TestBashArtifactWindowsStatFailureLeavesEntry(t *testing.T) {
	dir := t.TempDir()
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close() //nolint:errcheck // read-only handle
	leaf, leafInfo, err := openArtifactLeaf(root, true)
	if err != nil {
		t.Fatalf("open leaf: %v", err)
	}
	defer leaf.Close() //nolint:errcheck // read-only handle
	name := strings.Repeat("cd", 16) + ".log"
	f, err := leaf.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	_, err = (&bashArtifactStore{workDir: dir}).finishArtifact(leaf, leafInfo, f, name, []byte("secret"))
	if err == nil || !strings.Contains(err.Error(), "stat bash artifact") {
		t.Fatalf("err = %v, want stat failure", err)
	}
	fi, err := leaf.Lstat(name)
	if err != nil || fi.Size() != 0 {
		t.Fatalf("entry = %v, %v; want untouched empty file", fi, err)
	}
}

// fakeFileInfo lets the reparse-attribute check be tested without creating a
// non-surrogate reparse point, which needs a filter driver or privileged API.
type fakeFileInfo struct {
	mode fs.FileMode
	sys  any
}

func (f fakeFileInfo) Name() string       { return "fake" }
func (f fakeFileInfo) Size() int64        { return 0 }
func (f fakeFileInfo) Mode() fs.FileMode  { return f.mode }
func (f fakeFileInfo) ModTime() time.Time { return time.Time{} }
func (f fakeFileInfo) IsDir() bool        { return f.mode.IsDir() }
func (f fakeFileInfo) Sys() any           { return f.sys }

func TestBashArtifactWindowsIsPlainDirectory(t *testing.T) {
	attrs := func(a uint32) any { return &syscall.Win32FileAttributeData{FileAttributes: a} }
	tests := []struct {
		name string
		info fs.FileInfo
		want bool
	}{
		{"plain directory", fakeFileInfo{mode: fs.ModeDir, sys: attrs(0)}, true},
		// Junctions and symlinks report these modes under default Go settings.
		{"junction default mode", fakeFileInfo{mode: fs.ModeIrregular, sys: attrs(syscall.FILE_ATTRIBUTE_REPARSE_POINT)}, false},
		{"symlink winsymlink=0 mode", fakeFileInfo{mode: fs.ModeSymlink | fs.ModeDir, sys: attrs(syscall.FILE_ATTRIBUTE_REPARSE_POINT)}, false},
		// A non-surrogate reparse point reports as a plain directory under
		// GODEBUG=winsymlink=0, so only the attribute bit rejects it.
		{"non-surrogate reparse winsymlink=0", fakeFileInfo{mode: fs.ModeDir, sys: attrs(syscall.FILE_ATTRIBUTE_REPARSE_POINT)}, false},
		{"plain file", fakeFileInfo{mode: 0, sys: attrs(0)}, false},
		{"unknown FileInfo", fakeFileInfo{mode: fs.ModeDir, sys: nil}, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := isPlainDirectory(tt.info); got != tt.want {
				t.Errorf("isPlainDirectory(%s) = %v, want %v", tt.name, got, tt.want)
			}
		})
	}
}
