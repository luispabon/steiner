//go:build windows

package tool

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/sys/windows"

	"github.com/luispabon/steiner/internal/config"
)

// shortPathName returns path spelled with 8.3 short names.
func shortPathName(t *testing.T, path string) string {
	t.Helper()
	ptr, err := windows.UTF16PtrFromString(path)
	if err != nil {
		t.Fatalf("utf16 %q: %v", path, err)
	}
	buf := make([]uint16, 64)
	for {
		n, err := windows.GetShortPathName(ptr, &buf[0], uint32(len(buf)))
		if err != nil {
			t.Fatalf("get short path name %q: %v", path, err)
		}
		if n == 0 {
			t.Fatalf("get short path name %q: empty result", path)
		}
		if int(n) < len(buf) {
			return windows.UTF16ToString(buf[:n])
		}
		buf = make([]uint16, n)
	}
}

// shortNameFixture creates <temp>/longdirectoryname-8dot3 and returns its long
// and 8.3 short spellings. It skips when the volume has 8.3 names disabled.
func shortNameFixture(t *testing.T) (longDir, shortDir string) {
	t.Helper()
	longDir = filepath.Join(t.TempDir(), "longdirectoryname-8dot3")
	if err := os.Mkdir(longDir, 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", longDir, err)
	}
	shortDir = shortPathName(t, longDir)
	if strings.EqualFold(shortDir, longDir) {
		t.Skip("8.3 names disabled on windows volume")
	}
	return longDir, shortDir
}

func TestExpandShortNamesWindows(t *testing.T) {
	longDir, shortDir := shortNameFixture(t)
	// The long spelling can still inherit short names from TEMP, so compare
	// against its fully expanded form.
	canonical := expandShortNames(longDir)

	if got := expandShortNames(shortDir); !strings.EqualFold(got, canonical) {
		t.Errorf("expandShortNames(%q) = %q, want %q", shortDir, got, canonical)
	}
	missing := filepath.Join(shortDir, "missing", "deeper.txt")
	wantMissing := filepath.Join(canonical, "missing", "deeper.txt")
	if got := expandShortNames(missing); !strings.EqualFold(got, wantMissing) {
		t.Errorf("expandShortNames(%q) = %q, want %q", missing, got, wantMissing)
	}
	plain := filepath.Join(canonical, "no-tilde.txt")
	if got := expandShortNames(plain); got != plain {
		t.Errorf("expandShortNames(%q) = %q, want unchanged", plain, got)
	}
	unresolved := `C:\no-such-~dir\file.txt`
	if got := expandShortNames(unresolved); got != unresolved {
		t.Errorf("expandShortNames(%q) = %q, want unchanged on lookup failure", unresolved, got)
	}
}

// TestResolvePathWithMissingSurfacesExpansionError proves a failed 8.3 lookup
// reaches the caller instead of yielding an unexpanded path and a nil error.
func TestResolvePathWithMissingSurfacesExpansionError(t *testing.T) {
	path := filepath.Join(expandShortNames(t.TempDir()), "missing~1", "file.txt")
	lookupErr := errors.New("get long path name: access denied")
	original := longPathNameFn
	longPathNameFn = func(string) (string, error) { return "", lookupErr }
	t.Cleanup(func() { longPathNameFn = original })

	if _, err := ResolvePathWithMissing(path); !errors.Is(err, lookupErr) {
		t.Fatalf("ResolvePathWithMissing(%q) error = %v, want %v", path, err, lookupErr)
	}
	if got := expandShortNames(path); got != path {
		t.Errorf("expandShortNames(%q) = %q, want unchanged on lookup failure", path, got)
	}
}

func TestPathWithinRootShortNameAlias(t *testing.T) {
	longDir, shortDir := shortNameFixture(t)
	sibling := filepath.Join(filepath.Dir(longDir), "longdirectoryname-8dot3-other")
	if err := os.Mkdir(sibling, 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", sibling, err)
	}

	tests := []struct {
		name string
		root string
		path string
		want bool
	}{
		{name: "short root long child", root: shortDir, path: filepath.Join(longDir, "child.txt"), want: true},
		{name: "long root short child", root: longDir, path: filepath.Join(shortDir, "child.txt"), want: true},
		{name: "short root is its own long form", root: shortDir, path: longDir, want: true},
		{name: "short root missing suffix", root: shortDir, path: filepath.Join(shortDir, "missing", "deeper.txt"), want: true},
		{name: "sibling outside short root", root: shortDir, path: filepath.Join(sibling, "child.txt"), want: false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := PathWithinRoot(tt.root, tt.path); got != tt.want {
				t.Errorf("PathWithinRoot(%q, %q) = %t, want %t", tt.root, tt.path, got, tt.want)
			}
		})
	}
}

func TestPathPolicyResolvePathShortNameRoot(t *testing.T) {
	longDir, shortDir := shortNameFixture(t)
	docLong := filepath.Join(longDir, "doc.txt")
	if err := os.WriteFile(docLong, []byte("doc\n"), 0o600); err != nil {
		t.Fatalf("write %s: %v", docLong, err)
	}
	policy := NewPathPolicy(shortDir, config.PathsConfig{ProjectRootOnly: true})

	if _, err := policy.ResolvePath(docLong, true); err != nil {
		t.Fatalf("ResolvePath(%q) error = %v, want nil", docLong, err)
	}
	docShort := filepath.Join(shortDir, "doc.txt")
	got, err := policy.ResolvePath(docShort, true)
	if err != nil {
		t.Fatalf("ResolvePath(%q) error = %v, want nil", docShort, err)
	}
	if got != docShort {
		t.Errorf("ResolvePath(%q) = %q, want the caller's spelling", docShort, got)
	}
	outside := filepath.Join(filepath.Dir(longDir), "longdirectoryname-8dot3-other", "doc.txt")
	if _, err := policy.ResolvePath(outside, true); err == nil {
		t.Errorf("ResolvePath(%q) = nil, want an outside-root denial", outside)
	}
}

func TestWriteScopeAcceptsShortNameAlias(t *testing.T) {
	longDir, shortDir := shortNameFixture(t)
	docLong := filepath.Join(longDir, "doc.md")
	if err := os.WriteFile(docLong, []byte("doc\n"), 0o600); err != nil {
		t.Fatalf("write %s: %v", docLong, err)
	}
	docShort := filepath.Join(shortDir, "doc.md")

	t.Run("long root short target", func(t *testing.T) {
		policy := NewPathPolicy(longDir, config.PathsConfig{}).WithWriteScope(testDocScope())
		if _, err := policy.ResolvePath(docShort, true); err != nil {
			t.Fatalf("ResolvePath(%q) error = %v, want nil", docShort, err)
		}
		goShort := filepath.Join(shortDir, "code.go")
		_, err := policy.ResolvePath(goShort, true)
		if err == nil {
			t.Fatalf("ResolvePath(%q) = nil, want a scope denial", goShort)
		}
		assertScopeDenial(t, err, goShort, testDocScope().Reason)
	})

	t.Run("symlinked short root short target", func(t *testing.T) {
		linkedRoot := filepath.Join(t.TempDir(), "rootlink")
		mustSymlink(t, shortDir, linkedRoot)
		policy := NewPathPolicy(linkedRoot, config.PathsConfig{}).WithWriteScope(testDocScope())
		if _, err := policy.ResolvePath(docShort, true); err != nil {
			t.Fatalf("ResolvePath(%q) error = %v, want nil", docShort, err)
		}
	})
}

func TestWorkspaceExcluderShortNameAlias(t *testing.T) {
	longDir, shortDir := shortNameFixture(t)
	excluded := "excluded"
	if err := os.Mkdir(filepath.Join(longDir, excluded), 0o755); err != nil {
		t.Fatalf("mkdir excluded: %v", err)
	}

	t.Run("short root long entry", func(t *testing.T) {
		ex := NewWorkspaceExcluder(shortDir, nil, []string{excluded + "/**"})
		target := filepath.Join(longDir, excluded, "file.txt")
		if !ex.ExcludeEntry(longDir, target, false) {
			t.Errorf("ExcludeEntry(%q, %q) = false, want the exclusion to apply", longDir, target)
		}
		kept := filepath.Join(longDir, "kept", "file.txt")
		if ex.ExcludeEntry(longDir, kept, false) {
			t.Errorf("ExcludeEntry(%q, %q) = true, want kept", longDir, kept)
		}
	})

	t.Run("long root short entry", func(t *testing.T) {
		ex := NewWorkspaceExcluder(longDir, []string{excluded}, nil)
		target := filepath.Join(shortDir, excluded, "file.txt")
		if !ex.ExcludeEntry(filepath.Join(shortDir, excluded), target, false) {
			t.Errorf("ExcludeEntry(%q) = false, want the exclusion to apply", target)
		}
	})

	t.Run("short root sibling entry", func(t *testing.T) {
		ex := NewWorkspaceExcluder(shortDir, nil, []string{excluded + "/**"})
		sibling := filepath.Join(filepath.Dir(longDir), "longdirectoryname-8dot3-other", excluded, "file.txt")
		if ex.ExcludeEntry(longDir, sibling, false) {
			t.Errorf("ExcludeEntry(%q) = true, want kept", sibling)
		}
	})
}
