//go:build windows

package sandbox

import (
	"os"
	"path/filepath"
	"testing"
)

// TestExpandMXCWindowsLongPath proves the production expander folds a real 8.3
// spelling of an existing directory onto the long spelling the resolver reports,
// which is what keeps a short-spelled grant and protected directory comparable.
func TestExpandMXCWindowsLongPath(t *testing.T) {
	root := t.TempDir()
	target := filepath.Join(root, "protected-dir")
	if err := os.Mkdir(target, 0o700); err != nil {
		t.Fatalf("mkdir %q: %v", target, err)
	}
	long, err := resolveMXCWindowsPath(target)
	if err != nil {
		t.Fatalf("resolve %q: %v", target, err)
	}
	short := windowsShortPath(t, target)

	got, err := mxcExpandLongPath(short)
	if err != nil {
		t.Fatalf("mxcExpandLongPath(%q): %v", short, err)
	}
	if windowsPathKey(got) != windowsPathKey(long) {
		t.Errorf("expanded %q to %q, want %q", short, got, long)
	}

	// A missing tail keeps the expanded prefix and its literal component.
	missing := filepath.Join(short, "gone")
	got, err = mxcExpandLongPath(missing)
	if err != nil {
		t.Fatalf("mxcExpandLongPath(%q): %v", missing, err)
	}
	if want := long + `\gone`; windowsPathKey(got) != windowsPathKey(want) {
		t.Errorf("expanded %q to %q, want %q", missing, got, want)
	}
}

// TestExpandMXCWindowsLongPathLeavesLongSpelling covers the fast path: a path
// without a generated short name is returned unchanged.
func TestExpandMXCWindowsLongPathLeavesLongSpelling(t *testing.T) {
	path := `C:\Users\runneradmin\AppData\Local\steiner\mxc`
	got, err := mxcExpandLongPath(path)
	if err != nil {
		t.Fatalf("mxcExpandLongPath(%q): %v", path, err)
	}
	if got != path {
		t.Errorf("mxcExpandLongPath(%q) = %q, want it unchanged", path, got)
	}
}
