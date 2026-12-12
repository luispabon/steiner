//go:build windows

package sandbox

import (
	"os"
	"path/filepath"
	"strings"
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

// TestValidateCanonicalGrantsWindowsShortSpelling runs the production grant
// validator with the native resolver and long-name expander on a temp fixture,
// so an 8.3 spelling of the protected directory is refused as the same object
// both when it exists and when only its parent exists.
func TestValidateCanonicalGrantsWindowsShortSpelling(t *testing.T) {
	root := t.TempDir()
	target := filepath.Join(root, "protected-directory-with-a-long-name")
	if err := os.Mkdir(target, 0o700); err != nil {
		t.Fatalf("mkdir %q: %v", target, err)
	}
	long, err := resolveMXCWindowsPath(target)
	if err != nil {
		t.Fatalf("resolve %q: %v", target, err)
	}
	short := windowsShortPath(t, target)
	t.Logf("long spelling %q, short spelling %q", long, short)

	const pending = `pending-directory`
	tests := []struct {
		name, want string
		grants     mxcGrants
		protected  string
	}{
		{
			name:      "existing target, short grant",
			grants:    mxcGrants{RW: []string{short}},
			protected: long,
			want:      "equals or contains the protected directory",
		},
		{
			name:      "existing target, short protected directory",
			grants:    mxcGrants{RW: []string{long}},
			protected: short,
			want:      "equals or contains the protected directory",
		},
		{
			name:      "missing tail below the short spelling",
			grants:    mxcGrants{RW: []string{filepath.Join(short, pending)}},
			protected: long,
			want:      "protected directory contains readwrite path",
		},
		{
			name:      "missing tail on both spellings",
			grants:    mxcGrants{RW: []string{filepath.Join(long, pending)}},
			protected: filepath.Join(short, pending),
			want:      "equals or contains the protected directory",
		},
		{
			// The tilde makes the real expander walk prefixes and keep the
			// literal missing name instead of folding it away.
			name:      "missing tail with a tilde component",
			grants:    mxcGrants{RW: []string{filepath.Join(short, "pending~1")}},
			protected: long,
			want:      "protected directory contains readwrite path",
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			_, err := validateCanonicalGrants(test.grants, test.protected, false, nil, resolveMXCWindowsPath)
			if err == nil {
				t.Fatalf("grant %q against %q was accepted, want a conflict", test.grants.RW, test.protected)
			}
			if !strings.Contains(err.Error(), test.want) {
				t.Errorf("error %q does not contain %q", err, test.want)
			}
			// A conflict refusal is the validator's verdict; a resolution or
			// expansion failure would name the grant role after "mxc grants".
			if !strings.Contains(err.Error(), "mxc grants: ") {
				t.Errorf("error %q is not a validator conflict refusal", err)
			}
		})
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
