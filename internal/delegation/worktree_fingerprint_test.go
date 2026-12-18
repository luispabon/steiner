package delegation

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"maps"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
)

func fingerprintTestHash(prefix, data string) string {
	sum := sha256.Sum256([]byte(data))
	return prefix + hex.EncodeToString(sum[:])
}

func writeFingerprintTestFile(t *testing.T, repo, relPath, content string) {
	t.Helper()
	path := filepath.Join(repo, filepath.FromSlash(relPath))
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("create parent for %q: %v", relPath, err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatalf("write %q: %v", relPath, err)
	}
}

func excludeFingerprintTestPath(t *testing.T, repo, pattern string) {
	t.Helper()
	path := filepath.Join(repo, ".git", "info", "exclude")
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("create git info dir: %v", err)
	}
	file, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		t.Fatalf("open git exclude: %v", err)
	}
	if _, err := file.WriteString(pattern + "\n"); err != nil {
		// The exclusion is only test setup, so the write error is the one to report.
		_ = file.Close()
		t.Fatalf("append git exclude: %v", err)
	}
	if err := file.Close(); err != nil {
		t.Fatalf("close git exclude: %v", err)
	}
}

func TestWorktreeFingerprintCleanAndIgnored(t *testing.T) {
	repo := setupTestRepo(t)
	ctx := context.Background()
	options := HostGitOptions{Env: testGitEnv()}
	excludeFingerprintTestPath(t, repo, "ignored.txt")

	clean, err := captureWorktreeFingerprintHost(ctx, repo, options)
	if err != nil {
		t.Fatalf("capture clean fingerprint: %v", err)
	}
	wantHead := strings.TrimSpace(runCmdOutput(t, repo, "git", "rev-parse", "HEAD"))
	if clean.Head != wantHead {
		t.Fatalf("clean head = %q, want %q", clean.Head, wantHead)
	}
	if len(clean.Files) != 0 {
		t.Fatalf("clean files = %v, want empty", clean.Files)
	}
	if headMoved, changed := diffWorktreeFingerprints(clean, clean); headMoved || len(changed) != 0 {
		t.Fatalf("clean diff = (%t, %v), want no change", headMoved, changed)
	}

	writeFingerprintTestFile(t, repo, "ignored.txt", "ignored")
	ignored, err := captureWorktreeFingerprintHost(ctx, repo, options)
	if err != nil {
		t.Fatalf("capture ignored fingerprint: %v", err)
	}
	if len(ignored.Files) != 0 {
		t.Fatalf("ignored files = %v, want empty", ignored.Files)
	}
}

func TestWorktreeFingerprintDirtyContentsAndReadOnly(t *testing.T) {
	repo := setupTestRepo(t)
	ctx := context.Background()
	options := HostGitOptions{Env: testGitEnv()}
	excludeFingerprintTestPath(t, repo, "ignored.txt")

	writeFingerprintTestFile(t, repo, "initial.txt", "dirty")
	writeFingerprintTestFile(t, repo, "new.txt", "fresh")
	writeFingerprintTestFile(t, repo, "ignored.txt", "ignored")

	indexPath := filepath.Join(repo, ".git", "index")
	beforeBytes, err := os.ReadFile(indexPath)
	if err != nil {
		t.Fatalf("read git index: %v", err)
	}
	beforeInfo, err := os.Stat(indexPath)
	if err != nil {
		t.Fatalf("stat git index: %v", err)
	}

	start, err := captureWorktreeFingerprintHost(ctx, repo, options)
	if err != nil {
		t.Fatalf("capture dirty fingerprint: %v", err)
	}
	want := map[string]string{
		"initial.txt": fingerprintTestHash("sha256:", "dirty"),
		"new.txt":     fingerprintTestHash("sha256:", "fresh"),
	}
	if !maps.Equal(start.Files, want) {
		t.Fatalf("dirty files = %v, want %v", start.Files, want)
	}

	afterBytes, err := os.ReadFile(indexPath)
	if err != nil {
		t.Fatalf("reread git index: %v", err)
	}
	afterInfo, err := os.Stat(indexPath)
	if err != nil {
		t.Fatalf("restat git index: %v", err)
	}
	if !bytes.Equal(beforeBytes, afterBytes) || !beforeInfo.ModTime().Equal(afterInfo.ModTime()) {
		t.Fatal("capture wrote the git index")
	}

	unchanged, err := captureWorktreeFingerprintHost(ctx, repo, options)
	if err != nil {
		t.Fatalf("recapture dirty fingerprint: %v", err)
	}
	if headMoved, changed := diffWorktreeFingerprints(start, unchanged); headMoved || len(changed) != 0 {
		t.Fatalf("unchanged dirty diff = (%t, %v), want no change", headMoved, changed)
	}

	writeFingerprintTestFile(t, repo, "initial.txt", "dirty again")
	writeFingerprintTestFile(t, repo, "aaa.txt", "added")
	end, err := captureWorktreeFingerprintHost(ctx, repo, options)
	if err != nil {
		t.Fatalf("capture edited fingerprint: %v", err)
	}
	headMoved, changed := diffWorktreeFingerprints(start, end)
	if headMoved {
		t.Fatal("head moved without a commit")
	}
	if wantChanged := []string{"aaa.txt", "initial.txt"}; !slices.Equal(changed, wantChanged) {
		t.Fatalf("changed = %v, want %v", changed, wantChanged)
	}
}

func TestWorktreeFingerprintDeletion(t *testing.T) {
	repo := setupTestRepo(t)
	ctx := context.Background()
	options := HostGitOptions{Env: testGitEnv()}

	start, err := captureWorktreeFingerprintHost(ctx, repo, options)
	if err != nil {
		t.Fatalf("capture clean fingerprint: %v", err)
	}
	if err := os.Remove(filepath.Join(repo, "initial.txt")); err != nil {
		t.Fatalf("remove tracked file: %v", err)
	}
	end, err := captureWorktreeFingerprintHost(ctx, repo, options)
	if err != nil {
		t.Fatalf("capture deleted fingerprint: %v", err)
	}
	if got := end.Files["initial.txt"]; got != worktreeFingerprintAbsent {
		t.Fatalf("deleted file fingerprint = %q, want %q", got, worktreeFingerprintAbsent)
	}
	headMoved, changed := diffWorktreeFingerprints(start, end)
	if headMoved || !slices.Equal(changed, []string{"initial.txt"}) {
		t.Fatalf("delete diff = (%t, %v), want (false, [initial.txt])", headMoved, changed)
	}
}

func TestWorktreeFingerprintRename(t *testing.T) {
	repo := setupTestRepo(t)
	ctx := context.Background()
	options := HostGitOptions{Env: testGitEnv()}

	start, err := captureWorktreeFingerprintHost(ctx, repo, options)
	if err != nil {
		t.Fatalf("capture clean fingerprint: %v", err)
	}
	runCmd(t, repo, "git", "mv", "initial.txt", "renamed.txt")
	end, err := captureWorktreeFingerprintHost(ctx, repo, options)
	if err != nil {
		t.Fatalf("capture renamed fingerprint: %v", err)
	}
	want := map[string]string{
		"renamed.txt": fingerprintTestHash("sha256:", "initial"),
		"initial.txt": worktreeFingerprintAbsent,
	}
	if !maps.Equal(end.Files, want) {
		t.Fatalf("rename files = %v, want %v", end.Files, want)
	}
	headMoved, changed := diffWorktreeFingerprints(start, end)
	if headMoved || !slices.Equal(changed, []string{"initial.txt", "renamed.txt"}) {
		t.Fatalf("rename diff = (%t, %v), want both paths sorted", headMoved, changed)
	}
}

func TestWorktreeFingerprintRetainsWeirdPaths(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("newline and non-UTF-8 bytes are not valid Windows filenames")
	}
	repo := setupTestRepo(t)
	ctx := context.Background()
	options := HostGitOptions{Env: testGitEnv()}

	paths := []string{"odd\nname\t.txt", string([]byte("nonutf8-\xff.txt"))}
	want := make(map[string]string, len(paths))
	for _, relPath := range paths {
		content := "content-" + relPath
		writeFingerprintTestFile(t, repo, relPath, content)
		want[relPath] = fingerprintTestHash("sha256:", content)
	}
	fingerprint, err := captureWorktreeFingerprintHost(ctx, repo, options)
	if err != nil {
		t.Fatalf("capture weird paths: %v", err)
	}
	if !maps.Equal(fingerprint.Files, want) {
		t.Fatalf("weird files = %q, want %q", fingerprint.Files, want)
	}
}

func TestWorktreeFingerprintHeadMove(t *testing.T) {
	repo := setupTestRepo(t)
	ctx := context.Background()
	options := HostGitOptions{Env: testGitEnv()}

	start, err := captureWorktreeFingerprintHost(ctx, repo, options)
	if err != nil {
		t.Fatalf("capture start fingerprint: %v", err)
	}
	writeFingerprintTestFile(t, repo, "committed.txt", "committed")
	runCmd(t, repo, "git", "add", "committed.txt")
	runCmd(t, repo, "git", "commit", "-m", "advance head")
	end, err := captureWorktreeFingerprintHost(ctx, repo, options)
	if err != nil {
		t.Fatalf("capture end fingerprint: %v", err)
	}
	if end.Head == start.Head {
		t.Fatalf("head = %q, want a different commit", end.Head)
	}
	headMoved, changed := diffWorktreeFingerprints(start, end)
	if !headMoved || len(changed) != 0 {
		t.Fatalf("head move diff = (%t, %v), want (true, empty)", headMoved, changed)
	}
}

func TestWorktreeFingerprintPathCap(t *testing.T) {
	repo := setupTestRepo(t)
	ctx := context.Background()
	options := HostGitOptions{Env: testGitEnv()}

	for _, name := range []string{"c.txt", "a.txt", "e.txt", "b.txt", "d.txt"} {
		writeFingerprintTestFile(t, repo, name, "content-"+name)
	}
	start, err := captureWorktreeFingerprintHostWithLimit(ctx, repo, options, 2)
	if err != nil {
		t.Fatalf("capture capped fingerprint: %v", err)
	}
	want := map[string]string{
		"a.txt": fingerprintTestHash("sha256:", "content-a.txt"),
		"b.txt": fingerprintTestHash("sha256:", "content-b.txt"),
		"c.txt": worktreeFingerprintUnhashed,
		"d.txt": worktreeFingerprintUnhashed,
		"e.txt": worktreeFingerprintUnhashed,
	}
	if !maps.Equal(start.Files, want) {
		t.Fatalf("capped files = %v, want %v", start.Files, want)
	}

	writeFingerprintTestFile(t, repo, "c.txt", "content changed past cap")
	beyondCap, err := captureWorktreeFingerprintHostWithLimit(ctx, repo, options, 2)
	if err != nil {
		t.Fatalf("recapture capped fingerprint: %v", err)
	}
	if headMoved, changed := diffWorktreeFingerprints(start, beyondCap); headMoved || len(changed) != 0 {
		t.Fatalf("beyond-cap diff = (%t, %v), want no change", headMoved, changed)
	}

	writeFingerprintTestFile(t, repo, "z.txt", "late addition")
	added, err := captureWorktreeFingerprintHostWithLimit(ctx, repo, options, 2)
	if err != nil {
		t.Fatalf("capture added fingerprint: %v", err)
	}
	if headMoved, changed := diffWorktreeFingerprints(start, added); headMoved || !slices.Equal(changed, []string{"z.txt"}) {
		t.Fatalf("added diff = (%t, %v), want (false, [z.txt])", headMoved, changed)
	}
}

func TestWorktreeFingerprintDiffUnhashedValues(t *testing.T) {
	hashedB := fingerprintTestHash("sha256:", "b")
	hashedBChanged := fingerprintTestHash("sha256:", "b changed")
	tests := []struct {
		name        string
		start       map[string]string
		end         map[string]string
		wantChanged []string
		wantCount   int
	}{
		{
			name:      "unchanged unhashed content",
			start:     map[string]string{"x.txt": worktreeFingerprintUnhashed},
			end:       map[string]string{"x.txt": worktreeFingerprintUnhashed},
			wantCount: 1,
		},
		{
			name:      "hashed becomes unhashed",
			start:     map[string]string{"x.txt": hashedB},
			end:       map[string]string{"x.txt": worktreeFingerprintUnhashed},
			wantCount: 1,
		},
		{
			name:      "unhashed becomes hashed",
			start:     map[string]string{"x.txt": worktreeFingerprintUnhashed},
			end:       map[string]string{"x.txt": hashedB},
			wantCount: 1,
		},
		{
			name:        "hashed content changed",
			start:       map[string]string{"x.txt": hashedB},
			end:         map[string]string{"x.txt": hashedBChanged},
			wantChanged: []string{"x.txt"},
		},
		{
			name:        "unhashed path added",
			start:       map[string]string{},
			end:         map[string]string{"x.txt": worktreeFingerprintUnhashed},
			wantChanged: []string{"x.txt"},
		},
		{
			name:        "unhashed path removed",
			start:       map[string]string{"x.txt": worktreeFingerprintUnhashed},
			end:         map[string]string{},
			wantChanged: []string{"x.txt"},
		},
		{
			name: "shared unhashed paths counted once each",
			start: map[string]string{
				"a.txt": fingerprintTestHash("sha256:", "a"),
				"b.txt": hashedB,
				"c.txt": worktreeFingerprintUnhashed,
				"d.txt": hashedB,
			},
			end: map[string]string{
				"a.txt": fingerprintTestHash("sha256:", "a"),
				"b.txt": worktreeFingerprintUnhashed,
				"c.txt": worktreeFingerprintUnhashed,
				"d.txt": hashedBChanged,
				"e.txt": worktreeFingerprintUnhashed,
			},
			wantChanged: []string{"d.txt", "e.txt"},
			wantCount:   2,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			start := worktreeFingerprint{Head: "head", Files: tt.start}
			end := worktreeFingerprint{Head: "head", Files: tt.end}
			headMoved, changed := diffWorktreeFingerprints(start, end)
			if headMoved {
				t.Error("head moved without a commit")
			}
			if !slices.Equal(changed, tt.wantChanged) {
				t.Errorf("changed = %v, want %v", changed, tt.wantChanged)
			}
			if got := unhashedWorktreePathCount(start, end); got != tt.wantCount {
				t.Errorf("unhashed path count = %d, want %d", got, tt.wantCount)
			}
		})
	}
}

func TestWorktreeFingerprintCapBoundaryInsertion(t *testing.T) {
	repo := setupTestRepo(t)
	ctx := context.Background()
	options := HostGitOptions{Env: testGitEnv()}

	for _, name := range []string{"b.txt", "c.txt", "d.txt", "e.txt"} {
		writeFingerprintTestFile(t, repo, name, "content-"+name)
	}
	start, err := captureWorktreeFingerprintHostWithLimit(ctx, repo, options, 3)
	if err != nil {
		t.Fatalf("capture start capped fingerprint: %v", err)
	}
	wantStart := map[string]string{
		"b.txt": fingerprintTestHash("sha256:", "content-b.txt"),
		"c.txt": fingerprintTestHash("sha256:", "content-c.txt"),
		"d.txt": fingerprintTestHash("sha256:", "content-d.txt"),
		"e.txt": worktreeFingerprintUnhashed,
	}
	if !maps.Equal(start.Files, wantStart) {
		t.Fatalf("start files = %v, want %v", start.Files, wantStart)
	}

	writeFingerprintTestFile(t, repo, "a.txt", "content-a.txt")
	shifted, err := captureWorktreeFingerprintHostWithLimit(ctx, repo, options, 3)
	if err != nil {
		t.Fatalf("capture shifted capped fingerprint: %v", err)
	}
	wantShifted := map[string]string{
		"a.txt": fingerprintTestHash("sha256:", "content-a.txt"),
		"b.txt": fingerprintTestHash("sha256:", "content-b.txt"),
		"c.txt": fingerprintTestHash("sha256:", "content-c.txt"),
		"d.txt": worktreeFingerprintUnhashed,
		"e.txt": worktreeFingerprintUnhashed,
	}
	if !maps.Equal(shifted.Files, wantShifted) {
		t.Fatalf("shifted files = %v, want %v", shifted.Files, wantShifted)
	}
	if headMoved, changed := diffWorktreeFingerprints(start, shifted); headMoved || !slices.Equal(changed, []string{"a.txt"}) {
		t.Fatalf("shifted diff = (%t, %v), want (false, [a.txt])", headMoved, changed)
	}
	if got := unhashedWorktreePathCount(start, shifted); got != 2 {
		t.Fatalf("shifted unhashed path count = %d, want 2", got)
	}

	if err := os.Remove(filepath.Join(repo, "e.txt")); err != nil {
		t.Fatalf("remove past-cap file: %v", err)
	}
	removed, err := captureWorktreeFingerprintHostWithLimit(ctx, repo, options, 3)
	if err != nil {
		t.Fatalf("capture removed capped fingerprint: %v", err)
	}
	if headMoved, changed := diffWorktreeFingerprints(shifted, removed); headMoved || !slices.Equal(changed, []string{"e.txt"}) {
		t.Fatalf("removed diff = (%t, %v), want (false, [e.txt])", headMoved, changed)
	}
	if got := unhashedWorktreePathCount(shifted, removed); got != 1 {
		t.Fatalf("removed unhashed path count = %d, want 1", got)
	}
}

func TestWorktreeFingerprintSymlinksStayInRoot(t *testing.T) {
	repo := setupTestRepo(t)
	ctx := context.Background()
	options := HostGitOptions{Env: testGitEnv()}

	outside := t.TempDir()
	outsideFile := filepath.Join(outside, "secret.txt")
	if err := os.WriteFile(outsideFile, []byte("outside-secret"), 0o644); err != nil {
		t.Fatalf("write outside file: %v", err)
	}
	linkPath := filepath.Join(repo, "link.txt")
	if err := os.Symlink(outsideFile, linkPath); err != nil {
		t.Skipf("create symlink: %v", err)
	}

	start, err := captureWorktreeFingerprintHost(ctx, repo, options)
	if err != nil {
		t.Fatalf("capture symlink fingerprint: %v", err)
	}
	want := fingerprintTestHash("symlink:", outsideFile)
	if got := start.Files["link.txt"]; got != want {
		t.Fatalf("symlink fingerprint = %q, want %q", got, want)
	}

	if err := os.WriteFile(outsideFile, []byte("outside-changed"), 0o644); err != nil {
		t.Fatalf("rewrite outside file: %v", err)
	}
	targetChanged, err := captureWorktreeFingerprintHost(ctx, repo, options)
	if err != nil {
		t.Fatalf("recapture symlink fingerprint: %v", err)
	}
	if headMoved, changed := diffWorktreeFingerprints(start, targetChanged); headMoved || len(changed) != 0 {
		t.Fatalf("symlink target change diff = (%t, %v), want no change", headMoved, changed)
	}

	if err := os.Remove(linkPath); err != nil {
		t.Fatalf("remove symlink: %v", err)
	}
	if err := os.Symlink("elsewhere.txt", linkPath); err != nil {
		t.Fatalf("replace symlink: %v", err)
	}
	linkMoved, err := captureWorktreeFingerprintHost(ctx, repo, options)
	if err != nil {
		t.Fatalf("capture moved symlink fingerprint: %v", err)
	}
	if headMoved, changed := diffWorktreeFingerprints(start, linkMoved); headMoved || !slices.Equal(changed, []string{"link.txt"}) {
		t.Fatalf("symlink text change diff = (%t, %v), want (false, [link.txt])", headMoved, changed)
	}

	dirLink := filepath.Join(repo, "linkdir")
	if err := os.Symlink(outside, dirLink); err != nil {
		t.Fatalf("create directory symlink: %v", err)
	}
	got, err := fingerprintWorktreePath(repo, "linkdir/secret.txt", nil)
	if err != nil {
		t.Fatalf("fingerprint path through directory symlink: %v", err)
	}
	if got != worktreeFingerprintUnsafe {
		t.Fatalf("path through directory symlink = %q, want %q", got, worktreeFingerprintUnsafe)
	}
}

func TestWorktreeFingerprintFileByteCap(t *testing.T) {
	repo := setupTestRepo(t)
	ctx := context.Background()
	options := HostGitOptions{Env: testGitEnv()}

	previous := worktreeFingerprintMaxFileBytes
	worktreeFingerprintMaxFileBytes = 8
	t.Cleanup(func() { worktreeFingerprintMaxFileBytes = previous })

	writeFingerprintTestFile(t, repo, "small.txt", "12345678")
	writeFingerprintTestFile(t, repo, "big.txt", "123456789")

	start, err := captureWorktreeFingerprintHost(ctx, repo, options)
	if err != nil {
		t.Fatalf("capture byte-capped fingerprint: %v", err)
	}
	want := map[string]string{
		"small.txt": fingerprintTestHash("sha256:", "12345678"),
		"big.txt":   worktreeFingerprintUnhashed,
	}
	if !maps.Equal(start.Files, want) {
		t.Fatalf("byte-capped files = %v, want %v", start.Files, want)
	}

	writeFingerprintTestFile(t, repo, "big.txt", "123456789 changed")
	changedBig, err := captureWorktreeFingerprintHost(ctx, repo, options)
	if err != nil {
		t.Fatalf("recapture byte-capped fingerprint: %v", err)
	}
	if headMoved, changed := diffWorktreeFingerprints(start, changedBig); headMoved || len(changed) != 0 {
		t.Fatalf("over-cap diff = (%t, %v), want no change", headMoved, changed)
	}
	if got := unhashedWorktreePathCount(start, changedBig); got != 1 {
		t.Fatalf("over-cap unhashed path count = %d, want 1", got)
	}
}

func TestWorktreeFingerprintAncestorCache(t *testing.T) {
	repo := setupTestRepo(t)
	writeFingerprintTestFile(t, repo, "shared/a.txt", "a")
	writeFingerprintTestFile(t, repo, "shared/b.txt", "b")

	cache := make(map[string]worktreeAncestorCheck)
	for relPath, content := range map[string]string{"shared/a.txt": "a", "shared/b.txt": "b"} {
		got, err := fingerprintWorktreePath(repo, relPath, cache)
		if err != nil {
			t.Fatalf("fingerprint %q: %v", relPath, err)
		}
		if want := fingerprintTestHash("sha256:", content); got != want {
			t.Errorf("fingerprint %q = %q, want %q", relPath, got, want)
		}
	}
	parent := filepath.Join(repo, "shared")
	if check, ok := cache[parent]; !ok || check.marker != "" || check.err != nil {
		t.Fatalf("cached ancestor %q = %+v (cached %t), want a real directory", parent, check, ok)
	}

	outside := t.TempDir()
	if err := os.Symlink(outside, filepath.Join(repo, "linkdir")); err != nil {
		t.Skipf("create directory symlink: %v", err)
	}
	cache = make(map[string]worktreeAncestorCheck)
	for _, relPath := range []string{"linkdir/one.txt", "linkdir/two.txt"} {
		got, err := fingerprintWorktreePath(repo, relPath, cache)
		if err != nil {
			t.Fatalf("fingerprint %q through symlink: %v", relPath, err)
		}
		if got != worktreeFingerprintUnsafe {
			t.Errorf("fingerprint %q through symlink = %q, want %q", relPath, got, worktreeFingerprintUnsafe)
		}
	}
}

func TestWorktreeFingerprintPathMarkers(t *testing.T) {
	repo := setupTestRepo(t)
	if err := os.Mkdir(filepath.Join(repo, "subdir"), 0o755); err != nil {
		t.Fatalf("create subdir: %v", err)
	}
	tests := []struct {
		name    string
		relPath string
		want    string
	}{
		{name: "directory", relPath: "subdir", want: worktreeFingerprintDirectory},
		{name: "missing", relPath: "missing.txt", want: worktreeFingerprintAbsent},
		{name: "missing parent", relPath: "subdir/missing/child.txt", want: worktreeFingerprintAbsent},
		{name: "file as parent", relPath: "initial.txt/child.txt", want: worktreeFingerprintAbsent},
		{name: "parent traversal", relPath: "../escape.txt", want: worktreeFingerprintUnsafe},
		{name: "absolute path", relPath: "/abs.txt", want: worktreeFingerprintUnsafe},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := fingerprintWorktreePath(repo, tt.relPath, nil)
			if err != nil {
				t.Fatalf("fingerprint %q: %v", tt.relPath, err)
			}
			if got != tt.want {
				t.Errorf("fingerprint %q = %q, want %q", tt.relPath, got, tt.want)
			}
		})
	}
}
