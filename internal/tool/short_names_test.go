package tool

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestExpandShortNamesIdentityWithoutShortNames(t *testing.T) {
	// The temp directory itself may be spelled with a short name on Windows, so
	// expand it first: a path with no short-name component must stay unchanged.
	base := expandShortNames(t.TempDir())
	if strings.Contains(base, "~") {
		t.Skipf("temp directory has no long spelling: %s", base)
	}
	tests := []struct {
		name string
		path string
	}{
		{name: "absolute path", path: filepath.Join(base, "plain", "file.txt")},
		{name: "empty path", path: ""},
		{name: "relative path", path: filepath.Join("relative", "file.txt")},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := expandShortNames(tt.path); got != tt.path {
				t.Errorf("expandShortNames(%q) = %q, want unchanged", tt.path, got)
			}
		})
	}
}

func TestExpandShortNamesIdentityOutsideWindows(t *testing.T) {
	skipOnWindows(t, "8.3 short names only exist on windows volumes")
	tests := []struct {
		name string
		path string
	}{
		{name: "short name component", path: filepath.Join(string(filepath.Separator), "Users", "RUNNER~1", "file.txt")},
		{name: "tilde in file name", path: "relative/name~1.txt"},
		{name: "home shorthand", path: "~/file.txt"},
		{name: "empty path", path: ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := expandShortNames(tt.path); got != tt.path {
				t.Errorf("expandShortNames(%q) = %q, want unchanged", tt.path, got)
			}
			got, err := expandShortNamesErr(tt.path)
			if err != nil || got != tt.path {
				t.Errorf("expandShortNamesErr(%q) = %q, %v; want unchanged and nil", tt.path, got, err)
			}
		})
	}
}

// TestExpandShortNamesDoesNotFollowSymlinks proves the alias expansion only
// rewrites 8.3 names: a symlink stays part of the path instead of being
// replaced by its target.
func TestExpandShortNamesDoesNotFollowSymlinks(t *testing.T) {
	base := t.TempDir()
	root := filepath.Join(base, "root")
	outside := filepath.Join(base, "outside")
	for _, dir := range []string{root, outside} {
		if err := os.Mkdir(dir, 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", dir, err)
		}
	}
	link := filepath.Join(root, "link")
	mustSymlink(t, outside, link)

	tests := []struct {
		name string
		path string
	}{
		{name: "link itself", path: link},
		{name: "path below link", path: filepath.Join(link, "child", "file.txt")},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			expanded := expandShortNames(tt.path)
			if !PathWithinRoot(root, expanded) {
				t.Errorf("PathWithinRoot(%q, %q) = false; expansion must not resolve the link", root, expanded)
			}
			if PathWithinRoot(outside, expanded) {
				t.Errorf("PathWithinRoot(%q, %q) = true; expansion resolved the link", outside, expanded)
			}
		})
	}
}

// TestPathWithinRootKeepsSymlinkRootLexical proves alias expansion does not
// relax the lexical root check: a target spelled through the link is not
// treated as inside the link's lexical root.
func TestPathWithinRootKeepsSymlinkRootLexical(t *testing.T) {
	base := t.TempDir()
	realRoot := filepath.Join(base, "real")
	if err := os.Mkdir(realRoot, 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", realRoot, err)
	}
	linkedRoot := filepath.Join(base, "rootlink")
	mustSymlink(t, realRoot, linkedRoot)

	if !PathWithinRoot(linkedRoot, filepath.Join(linkedRoot, "doc.md")) {
		t.Errorf("PathWithinRoot(%q, %q) = false, want true", linkedRoot, filepath.Join(linkedRoot, "doc.md"))
	}
	if PathWithinRoot(linkedRoot, filepath.Join(realRoot, "doc.md")) {
		t.Errorf("PathWithinRoot(%q, %q) = true; a symlinked root must stay lexical", linkedRoot, filepath.Join(realRoot, "doc.md"))
	}
}

// TestResolvePathWithMissingResolvesAncestorAndKeepsSuffix proves the exported
// resolver resolves the nearest existing ancestor and re-appends the missing
// suffix.
func TestResolvePathWithMissingResolvesAncestorAndKeepsSuffix(t *testing.T) {
	base := t.TempDir()
	realRoot := filepath.Join(base, "real")
	if err := os.Mkdir(realRoot, 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", realRoot, err)
	}
	linkedRoot := filepath.Join(base, "rootlink")
	mustSymlink(t, realRoot, linkedRoot)
	resolvedReal, err := filepath.EvalSymlinks(realRoot)
	if err != nil {
		t.Fatalf("eval symlinks %s: %v", realRoot, err)
	}

	got, err := ResolvePathWithMissing(filepath.Join(linkedRoot, "missing", "doc.md"))
	if err != nil {
		t.Fatalf("ResolvePathWithMissing error = %v, want nil", err)
	}
	want := filepath.Join(resolvedReal, "missing", "doc.md")
	if got != want {
		t.Errorf("ResolvePathWithMissing = %q, want %q", got, want)
	}
}
