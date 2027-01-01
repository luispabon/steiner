package filesearch

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/luispabon/steiner/internal/tool"
)

func writeIndexFile(t *testing.T, root, rel, content string) {
	t.Helper()
	full := filepath.Join(root, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", rel, err)
	}
	if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
		t.Fatalf("write %s: %v", rel, err)
	}
}

// writeIndexTree creates each slash-separated rel path as a file under root.
func writeIndexTree(t *testing.T, root string, rels ...string) {
	t.Helper()
	for _, rel := range rels {
		writeIndexFile(t, root, rel, rel)
	}
}

func requireGit(t *testing.T) {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not available")
	}
}

// gitRun runs git with an identity and no system config so tests never depend
// on the developer's git settings.
func gitRun(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), "git", append([]string{"-C", dir}, args...)...)
	cmd.Env = append(os.Environ(),
		"GIT_AUTHOR_NAME=filesearch",
		"GIT_AUTHOR_EMAIL=filesearch@example.com",
		"GIT_COMMITTER_NAME=filesearch",
		"GIT_COMMITTER_EMAIL=filesearch@example.com",
		"GIT_CONFIG_NOSYSTEM=1",
	)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
}

func newGitRepo(t *testing.T) string {
	t.Helper()
	requireGit(t)
	root := t.TempDir()
	gitRun(t, root, "init", "-q")
	return root
}

// indexPathSet indexes root, waits for the first completed snapshot, and
// returns its paths.
func indexPathSet(t *testing.T, root string) ([]string, Snapshot) {
	t.Helper()
	idx := NewIndex(root)
	t.Cleanup(idx.Close)
	idx.Refresh()
	snap := waitForIndex(t, idx)
	return pathsOf(snap), snap
}

func pathsOf(snap Snapshot) []string {
	paths := make([]string, len(snap.Items))
	for i, item := range snap.Items {
		paths[i] = item.Path
	}
	return paths
}

func waitForIndex(t *testing.T, idx *Index) Snapshot {
	t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	for {
		snap := idx.Snapshot()
		if !snap.Scanning && snap.Gen > 0 {
			if snap.Err != nil {
				t.Fatalf("index scan failed: %v", snap.Err)
			}
			return snap
		}
		if time.Now().After(deadline) {
			t.Fatalf("index did not complete: %+v", idx.Snapshot())
		}
		select {
		case <-idx.Updates():
		case <-time.After(20 * time.Millisecond):
		}
	}
}

func requireContains(t *testing.T, paths []string, want ...string) {
	t.Helper()
	for _, wantPath := range want {
		if !slices.Contains(paths, wantPath) {
			t.Errorf("index missing %q; got %v", wantPath, paths)
		}
	}
}

func requireAbsent(t *testing.T, paths []string, unwanted ...string) {
	t.Helper()
	for _, unwantedPath := range unwanted {
		if slices.Contains(paths, unwantedPath) {
			t.Errorf("index contains %q; got %v", unwantedPath, paths)
		}
	}
}

// requireNoPrefix fails when any path is the prefix directory itself or lies
// below it.
func requireNoPrefix(t *testing.T, paths []string, prefixes ...string) {
	t.Helper()
	for _, prefix := range prefixes {
		prefix = strings.TrimSuffix(prefix, "/")
		for _, path := range paths {
			if path == prefix || path == prefix+"/" || strings.HasPrefix(path, prefix+"/") {
				t.Errorf("index contains %q under excluded prefix %q; got %v", path, prefix, paths)
			}
		}
	}
}

func TestIndexGitExclusions(t *testing.T) {
	t.Parallel()
	root := newGitRepo(t)
	writeIndexFile(t, root, ".gitignore", "*.log\n")
	writeIndexTree(t, root,
		"keep.go",
		"app.log",
		"src/main.go",
		"node_modules/pkg/index.js",
		"vendor/lib/x.go",
		"build/out.txt",
	)
	gitRun(t, root, "add", ".gitignore", "keep.go", "src/main.go")
	gitRun(t, root, "add", "-f", "node_modules/pkg/index.js", "vendor/lib/x.go", "build/out.txt")

	paths, snap := indexPathSet(t, root)
	requireContains(t, paths, ".gitignore", "keep.go", "src/", "src/main.go")
	requireAbsent(t, paths, "app.log")
	requireNoPrefix(t, paths, "node_modules", "vendor", "build")
	for _, path := range paths {
		if filepath.IsAbs(path) || strings.Contains(path, "\\") {
			t.Errorf("path %q is not root-relative slash path", path)
		}
	}
	if !slices.IsSorted(paths) {
		t.Fatalf("completed snapshot is not sorted: %v", paths)
	}
	if snap.Gen < initialIndexGen+1 {
		t.Fatalf("completed Gen = %d, want at least %d", snap.Gen, initialIndexGen+1)
	}
	if snap.Truncated {
		t.Fatal("small tree reported truncated")
	}
}

func TestIndexGitNestedGitignore(t *testing.T) {
	t.Parallel()
	root := newGitRepo(t)
	writeIndexFile(t, root, ".gitignore", "*.log\n")
	writeIndexFile(t, root, "docs/.gitignore", "secret.md\n")
	writeIndexTree(t, root, "docs/keep.md", "docs/secret.md", "app.log", "notes.log")

	paths, _ := indexPathSet(t, root)
	requireContains(t, paths, ".gitignore", "docs/", "docs/.gitignore", "docs/keep.md")
	requireAbsent(t, paths, "docs/secret.md", "app.log", "notes.log")
}

func TestIndexGitSteinerIncluded(t *testing.T) {
	t.Parallel()
	root := newGitRepo(t)
	writeIndexFile(t, root, ".gitignore", ".steiner/\n")
	writeIndexTree(t, root,
		".steiner/config.yaml",
		".steiner/plans/p.md",
		".steiner/tmp/scratch.txt",
		".steiner/worktrees/wt/a.go",
		".steiner/home/go-build/trim.txt",
		".steiner/wt/src/b.go",
		".steiner/oneshot/run-1/run.json",
		".steiner/traces/sess-1/agent-1.jsonl",
		".steiner/sessions/sess-1/history.md",
		"src/main.go",
	)
	// Tracking one .steiner file makes git list it too, so the walk has to skip
	// the duplicate.
	gitRun(t, root, "add", "-f", ".steiner/config.yaml")

	paths, _ := indexPathSet(t, root)
	want := []string{
		".gitignore",
		".steiner/",
		".steiner/config.yaml",
		".steiner/plans/",
		".steiner/plans/p.md",
		"src/",
		"src/main.go",
	}
	if !slices.Equal(paths, want) {
		t.Fatalf("steiner index = %v, want %v", paths, want)
	}
	requireNoPrefix(t, paths, tool.FilePickerExcludePaths...)
}

func TestIndexGitSubdirectoryRoot(t *testing.T) {
	t.Parallel()
	root := newGitRepo(t)
	writeIndexTree(t, root, "top.go", "sub/a.go", "sub/nested/b.go")
	gitRun(t, root, "add", "-A")

	paths, _ := indexPathSet(t, filepath.Join(root, "sub"))
	want := []string{"a.go", "nested/", "nested/b.go"}
	if !slices.Equal(paths, want) {
		t.Fatalf("subdirectory paths = %v, want %v", paths, want)
	}
}

func TestIndexNonGitWalker(t *testing.T) {
	root := t.TempDir()
	// Keep git from discovering a repository above the temporary directory.
	t.Setenv("GIT_CEILING_DIRECTORIES", filepath.Dir(root))
	writeIndexTree(t, root,
		"README.md",
		"src/main.go",
		"node_modules/pkg/index.js",
		"vendor/lib/x.go",
		"build/out.txt",
		".steiner/config.yaml",
		".steiner/plans/p.md",
		".steiner/tmp/scratch.txt",
		".steiner/worktrees/wt/a.go",
		".steiner/home/go-build/trim.txt",
		".steiner/wt/src/b.go",
		".steiner/oneshot/run-1/run.json",
		".steiner/traces/sess-1/agent-1.jsonl",
		".steiner/sessions/sess-1/history.md",
	)

	paths, _ := indexPathSet(t, root)
	requireContains(t, paths, "README.md", "src/", "src/main.go", ".steiner/", ".steiner/config.yaml", ".steiner/plans/", ".steiner/plans/p.md")
	requireNoPrefix(t, paths, "node_modules", "vendor", "build")
	requireNoPrefix(t, paths, tool.FilePickerExcludePaths...)
}

func TestIndexGitTrackedModifiedFileListedOnce(t *testing.T) {
	requireGit(t)
	root := newGitRepo(t)
	writeIndexTree(t, root, "a.go", "src/main.go")
	gitRun(t, root, "add", "a.go", "src/main.go")
	gitRun(t, root, "commit", "-m", "init")
	writeIndexFile(t, root, "a.go", "changed\n")

	paths, _ := indexPathSet(t, root)
	count := 0
	for _, path := range paths {
		if path == "a.go" {
			count++
		}
	}
	if count != 1 {
		t.Fatalf("a.go listed %d times in %v, want once", count, paths)
	}
}

func TestIndexEmptyRoot(t *testing.T) {
	root := t.TempDir()
	t.Setenv("GIT_CEILING_DIRECTORIES", filepath.Dir(root))

	paths, snap := indexPathSet(t, root)
	if len(paths) != 0 {
		t.Fatalf("empty root indexed %v", paths)
	}
	if snap.Truncated || snap.Err != nil {
		t.Fatalf("empty root snapshot = %+v", snap)
	}
}

func TestIndexSymlinkedRoot(t *testing.T) {
	realRoot, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatalf("resolve real root: %v", err)
	}
	// Keep git from discovering a repository above the temporary directories.
	t.Setenv("GIT_CEILING_DIRECTORIES", filepath.Dir(realRoot))
	writeIndexTree(t, realRoot, "README.md", "src/main.go")

	outside := t.TempDir()
	writeIndexTree(t, outside, "secret.txt")
	mustSymlink(t, outside, filepath.Join(realRoot, "linked"))
	linkRoot := filepath.Join(t.TempDir(), "root-link")
	mustSymlink(t, realRoot, linkRoot)

	idx := NewIndex(linkRoot)
	t.Cleanup(idx.Close)
	if got := idx.Root(); got != realRoot {
		t.Fatalf("Root() = %q, want resolved %q", got, realRoot)
	}
	idx.Refresh()
	paths := pathsOf(waitForIndex(t, idx))

	requireContains(t, paths, "README.md", "src/", "src/main.go", "linked")
	requireAbsent(t, paths, "linked/", "linked/secret.txt")
}

func TestIndexTruncation(t *testing.T) {
	root := t.TempDir()
	t.Setenv("GIT_CEILING_DIRECTORIES", filepath.Dir(root))
	rels := make([]string, 10)
	for i := range rels {
		rels[i] = fmt.Sprintf("file%02d.go", i)
	}
	writeIndexTree(t, root, rels...)

	idx := NewIndex(root)
	t.Cleanup(idx.Close)
	idx.maxEntries = 3
	idx.Refresh()
	snap := waitForIndex(t, idx)
	if len(snap.Items) != 3 {
		t.Fatalf("capped snapshot has %d items, want 3", len(snap.Items))
	}
	if !snap.Truncated {
		t.Fatal("capped snapshot did not report truncation")
	}
}

func TestIndexDeletedTrackedFileDropped(t *testing.T) {
	t.Parallel()
	root := newGitRepo(t)
	writeIndexTree(t, root, "a.go", "b.go")
	gitRun(t, root, "add", "a.go", "b.go")

	idx := NewIndex(root)
	t.Cleanup(idx.Close)
	idx.Refresh()
	requireContains(t, pathsOf(waitForIndex(t, idx)), "a.go", "b.go")

	if err := os.Remove(filepath.Join(root, "b.go")); err != nil {
		t.Fatalf("remove b.go: %v", err)
	}
	idx.Refresh()
	paths := pathsOf(waitForIndex(t, idx))
	requireContains(t, paths, "a.go")
	requireAbsent(t, paths, "b.go")
}
