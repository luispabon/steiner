package sandbox

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/luispabon/steiner/internal/config"
)

const (
	mxcTestProtected    = `C:\Users\me\AppData\Local\steiner\mxc`
	mxcTestProject      = `C:\work\proj`
	mxcTestWorktree     = mxcTestProject + `\.steiner\worktrees\wt`
	mxcTestGitDir       = mxcTestProject + `\.git\worktrees\wt`
	mxcTestCommonDir    = mxcTestProject + `\.git`
	mxcTestGitRoot      = `C:\Program Files\Git`
	mxcTestFinalProject = `\\?\D:\dev\proj`
)

// mxcTestResolver simulates the Windows final-path resolver without touching
// the filesystem: the project tree resolves through a junction to
// \\?\D:\dev\proj, every other path keeps its cleaned spelling, and anything
// under X:\missing fails. It exercises alias folding, not real resolution.
func mxcTestResolver() func(string) (string, error) {
	return func(path string) (string, error) {
		cleaned := cleanWindowsPath(path)
		lower := strings.ToLower(cleaned)
		if lower == `x:\missing` || strings.HasPrefix(lower, `x:\missing\`) {
			return "", fmt.Errorf("path %q does not exist", path)
		}
		plain := plainWindowsPath(cleaned)
		if len(plain) >= len(mxcTestProject) && strings.EqualFold(plain[:len(mxcTestProject)], mxcTestProject) {
			tail := plain[len(mxcTestProject):]
			if tail == "" || strings.HasPrefix(tail, `\`) {
				return mxcTestFinalProject + tail, nil
			}
		}
		return cleaned, nil
	}
}

func mxcTestScopeProtected() []string {
	return []string{mxcTestProject, mxcTestWorktree, mxcTestGitDir, mxcTestCommonDir}
}

func TestValidateCanonicalGrantsAllowed(t *testing.T) {
	tests := []struct {
		name           string
		grants         mxcGrants
		scoped         bool
		scopeProtected []string
		wantRW, wantRO []string
	}{
		{
			name: "named plan dir inside readonly project",
			grants: mxcGrants{
				RW:          []string{mxcTestProject + `\.steiner\plans`},
				RO:          []string{mxcTestProject},
				NamedRWInRO: []string{mxcTestProject + `\.steiner\plans`},
				ROProject:   mxcTestProject,
			},
			wantRW: []string{mxcTestFinalProject + `\.steiner\plans`},
			wantRO: []string{mxcTestFinalProject},
		},
		{
			name: "tool state dirs inside readonly project",
			grants: mxcGrants{
				RW: []string{
					mxcTestProject + `\.steiner\tmp\sandbox-tmp`,
					mxcTestProject + `\.steiner\home`,
					mxcTestProject + `\.steiner\home\cache`,
				},
				RO: []string{mxcTestProject},
				NamedRWInRO: []string{
					mxcTestProject + `\.steiner\tmp\sandbox-tmp`,
					mxcTestProject + `\.steiner\home`,
					mxcTestProject + `\.steiner\home\cache`,
				},
				ROProject: mxcTestProject,
			},
			wantRW: []string{
				mxcTestFinalProject + `\.steiner\home`,
				mxcTestFinalProject + `\.steiner\home\cache`,
				mxcTestFinalProject + `\.steiner\tmp\sandbox-tmp`,
			},
			wantRO: []string{mxcTestFinalProject},
		},
		{
			name: "named plan dir inside readonly worktree",
			grants: mxcGrants{
				RW:          []string{mxcTestWorktree + `\.steiner\plans`},
				RO:          []string{mxcTestWorktree},
				NamedRWInRO: []string{mxcTestWorktree + `\.steiner\plans`},
				ROWorktree:  mxcTestWorktree,
			},
			scoped:         true,
			scopeProtected: mxcTestScopeProtected(),
			wantRW:         []string{mxcTestFinalProject + `\.steiner\worktrees\wt\.steiner\plans`},
			wantRO:         []string{mxcTestFinalProject + `\.steiner\worktrees\wt`},
		},
		{
			name: "unscoped rw host mount inside readonly project",
			grants: mxcGrants{
				RW:           []string{mxcTestProject + `\vendor`},
				RO:           []string{mxcTestProject},
				NamedRWInRO:  []string{mxcTestProject + `\vendor`},
				RWHostMounts: []string{mxcTestProject + `\vendor`},
				ROProject:    mxcTestProject,
			},
			wantRW: []string{mxcTestFinalProject + `\vendor`},
			wantRO: []string{mxcTestFinalProject},
		},
		{
			name: "git pointer inside rw worktree",
			grants: mxcGrants{
				RW:          []string{mxcTestWorktree},
				RO:          []string{mxcTestWorktree + `\.git`},
				NamedROInRW: []string{mxcTestWorktree + `\.git`},
			},
			scoped:         true,
			scopeProtected: mxcTestScopeProtected(),
			wantRW:         []string{mxcTestFinalProject + `\.steiner\worktrees\wt`},
			wantRO:         []string{mxcTestFinalProject + `\.steiner\worktrees\wt\.git`},
		},
		{
			name: "ro host mount inside rw project",
			grants: mxcGrants{
				RW:           []string{mxcTestProject},
				RO:           []string{mxcTestProject + `\vendor`},
				NamedROInRW:  []string{mxcTestProject + `\vendor`},
				ROHostMounts: []string{mxcTestProject + `\vendor`},
			},
			wantRW: []string{mxcTestFinalProject},
			wantRO: []string{mxcTestFinalProject + `\vendor`},
		},
		{
			name: "drive volume root is not a nesting parent",
			grants: mxcGrants{
				RW:          []string{mxcTestProject},
				RO:          []string{`C:\`},
				VolumeRoots: []string{`C:\`},
			},
			wantRW: []string{mxcTestFinalProject},
			wantRO: []string{`C:\`},
		},
		{
			name: "unc volume root is not a nesting parent",
			grants: mxcGrants{
				RW:          []string{`\\server\share\proj`},
				RO:          []string{`\\server\share\`},
				VolumeRoots: []string{`\\server\share\`},
			},
			wantRW: []string{`\\server\share\proj`},
			wantRO: []string{`\\server\share\`},
		},
		{
			name: "sibling sharing a name prefix is not nested",
			grants: mxcGrants{
				RW:        []string{`C:\work\proj2`},
				RO:        []string{mxcTestProject},
				ROProject: mxcTestProject,
			},
			wantRW: []string{`C:\work\proj2`},
			wantRO: []string{mxcTestFinalProject},
		},
		{
			name: "unscoped readwrite with rw host mount below the project",
			grants: mxcGrants{
				RW:           []string{mxcTestProject, mxcTestProject + `\tools`},
				NamedRWInRO:  []string{mxcTestProject + `\tools`},
				RWHostMounts: []string{mxcTestProject + `\tools`},
			},
			wantRW: []string{mxcTestFinalProject, mxcTestFinalProject + `\tools`},
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			got, err := validateCanonicalGrants(test.grants, mxcTestProtected, test.scoped, test.scopeProtected, mxcTestResolver())
			if err != nil {
				t.Fatalf("validateCanonicalGrants: %v", err)
			}
			if !slices.Equal(got.RW, test.wantRW) {
				t.Errorf("RW = %#v, want %#v", got.RW, test.wantRW)
			}
			if !slices.Equal(got.RO, test.wantRO) {
				t.Errorf("RO = %#v, want %#v", got.RO, test.wantRO)
			}
		})
	}
}

func TestValidateCanonicalGrantsRejected(t *testing.T) {
	tests := []struct {
		name           string
		grants         mxcGrants
		scoped         bool
		scopeProtected []string
		protected      string
		want           []string
	}{
		{
			name: "same final path in both lists through an alias",
			grants: mxcGrants{
				RW: []string{mxcTestProject},
				RO: []string{mxcTestFinalProject},
			},
			want: []string{"is both readwrite and readonly"},
		},
		{
			name: "volume root granted both ways is the D7 conflict",
			grants: mxcGrants{
				RW:          []string{`C:\`},
				RO:          []string{`C:\`},
				VolumeRoots: []string{`C:\`},
			},
			want: []string{"is both readwrite and readonly"},
		},
		{
			name: "rw host mount in both lists names the setting",
			grants: mxcGrants{
				RW:           []string{`C:\tools`},
				RO:           []string{`C:\tools`},
				RWHostMounts: []string{`C:\tools`},
			},
			want: []string{"is both readwrite and readonly", "sandbox.host_mounts"},
		},
		{
			name: "rw path inside the git root",
			grants: mxcGrants{
				RW:      []string{mxcTestGitRoot + `\tmp`},
				RO:      []string{`C:\`, mxcTestGitRoot},
				GitRoot: mxcTestGitRoot,
			},
			want: []string{"is inside the Git root"},
		},
		{
			name: "rw path inside a ro host mount",
			grants: mxcGrants{
				RW:           []string{`C:\shared\proj`},
				RO:           []string{`C:\`, `C:\shared`},
				ROHostMounts: []string{`C:\shared`},
			},
			want: []string{"is inside readonly host mount", "sandbox.host_mounts"},
		},
		{
			name: "rw path inside a ro host mount that is also a volume root",
			grants: mxcGrants{
				RW:           []string{`C:\Users\me\project`},
				RO:           []string{`C:\`},
				ROHostMounts: []string{`C:\`},
				VolumeRoots:  []string{`C:\`},
			},
			want: []string{"is inside readonly host mount", "sandbox.host_mounts"},
		},
		{
			name: "named rw path inside a ro host mount is still barred",
			grants: mxcGrants{
				RW:           []string{`C:\shared\proj`},
				RO:           []string{`C:\shared`},
				NamedRWInRO:  []string{`C:\shared\proj`},
				ROHostMounts: []string{`C:\shared`},
				ROProject:    `C:\shared`,
			},
			want: []string{"is inside readonly host mount"},
		},
		{
			name: "unnamed rw path inside the readonly project",
			grants: mxcGrants{
				RW:        []string{mxcTestProject + `\.steiner\plans`},
				RO:        []string{mxcTestProject},
				ROProject: mxcTestProject,
			},
			want: []string{"is inside readonly path"},
		},
		{
			name: "named rw path inside a foreign readonly parent",
			grants: mxcGrants{
				RW:          []string{`C:\shared\tmp`},
				RO:          []string{`C:\`, `C:\shared`},
				NamedRWInRO: []string{`C:\shared\tmp`},
				VolumeRoots: []string{`C:\`},
			},
			want: []string{"is inside readonly path", `"C:\\shared"`},
		},
		{
			name: "scoped rw host mount inside the readonly worktree",
			grants: mxcGrants{
				RW:           []string{mxcTestWorktree + `\tools`},
				RO:           []string{mxcTestWorktree},
				NamedRWInRO:  []string{mxcTestWorktree + `\tools`},
				RWHostMounts: []string{mxcTestWorktree + `\tools`},
				ROWorktree:   mxcTestWorktree,
			},
			scoped:         true,
			scopeProtected: mxcTestScopeProtected(),
			want:           []string{"is inside readonly path", "sandbox.host_mounts"},
		},
		{
			name: "unnamed ro path inside an rw path",
			grants: mxcGrants{
				RW: []string{mxcTestProject},
				RO: []string{mxcTestProject + `\vendor`},
			},
			want: []string{"is inside readwrite path"},
		},
		{
			name: "unnamed ro host mount inside an rw path names the setting",
			grants: mxcGrants{
				RW:           []string{`C:\work`},
				RO:           []string{`C:\work\ro`},
				ROHostMounts: []string{`C:\work\ro`},
			},
			want: []string{"is inside readwrite path", "sandbox.host_mounts"},
		},
		{
			name:   "rw path equal to the protected directory",
			grants: mxcGrants{RW: []string{mxcTestProtected}},
			want:   []string{"equals or contains the protected directory"},
		},
		{
			name:   "rw path containing the protected directory",
			grants: mxcGrants{RW: []string{`C:\Users\me\AppData\Local\steiner`}},
			want:   []string{"equals or contains the protected directory"},
		},
		{
			name:   "protected directory containing an rw path",
			grants: mxcGrants{RW: []string{mxcTestProtected + `\run`}},
			want:   []string{"protected directory contains readwrite path"},
		},
		{
			name: "scoped rw host mount equal to the worktree",
			grants: mxcGrants{
				RW:           []string{mxcTestWorktree},
				RWHostMounts: []string{mxcTestWorktree},
			},
			scoped:         true,
			scopeProtected: []string{mxcTestWorktree},
			want:           []string{"overlaps sandbox scope path", "sandbox.host_mounts"},
		},
		{
			name: "scoped rw host mount containing a scope path",
			grants: mxcGrants{
				RW:           []string{`C:\work`},
				RWHostMounts: []string{`C:\work`},
			},
			scoped:         true,
			scopeProtected: []string{`C:\work\elsewhere\.git`},
			want:           []string{"overlaps sandbox scope path", "sandbox.host_mounts"},
		},
		{
			name: "scoped rw host mount inside another worktree admin dir",
			grants: mxcGrants{
				RW:           []string{mxcTestCommonDir + `\worktrees\elsewhere`},
				RWHostMounts: []string{mxcTestCommonDir + `\worktrees\elsewhere`},
			},
			scoped:         true,
			scopeProtected: []string{mxcTestCommonDir + `\worktrees`},
			want:           []string{"overlaps sandbox scope path", "sandbox.host_mounts"},
		},
		{
			name:   "unresolvable readwrite path",
			grants: mxcGrants{RW: []string{`X:\missing\a`}},
			want:   []string{"readwrite", "resolve"},
		},
		{
			name:   "unresolvable readonly path",
			grants: mxcGrants{RO: []string{`X:\missing\b`}},
			want:   []string{"readonly", "resolve"},
		},
		{
			name:   "unresolvable grant metadata",
			grants: mxcGrants{ROWorktree: `X:\missing\wt`},
			want:   []string{"readonly worktree", "resolve"},
		},
		{
			name:      "unresolvable protected directory",
			grants:    mxcGrants{RW: []string{mxcTestProject}},
			protected: `X:\missing\mxc`,
			want:      []string{"protected directory", "resolve"},
		},
		{
			name:           "unresolvable scope path",
			grants:         mxcGrants{RW: []string{mxcTestProject}},
			scoped:         true,
			scopeProtected: []string{`X:\missing\scope`},
			want:           []string{"scope protected", "resolve"},
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			protected := test.protected
			if protected == "" {
				protected = mxcTestProtected
			}
			_, err := validateCanonicalGrants(test.grants, protected, test.scoped, test.scopeProtected, mxcTestResolver())
			if err == nil {
				t.Fatalf("expected an error")
			}
			for _, want := range test.want {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("error %q does not contain %q", err, want)
				}
			}
		})
	}
}

func TestValidateCanonicalGrantsRequiresResolverAndProtectedDir(t *testing.T) {
	if _, err := validateCanonicalGrants(mxcGrants{}, mxcTestProtected, false, nil, nil); err == nil {
		t.Fatal("expected an error for a nil resolver")
	} else if !strings.Contains(err.Error(), "no final-path resolver") {
		t.Errorf("error = %v, want a missing-resolver error", err)
	}
	if _, err := validateCanonicalGrants(mxcGrants{}, "", false, nil, mxcTestResolver()); err == nil {
		t.Fatal("expected an error for an empty protected directory")
	} else if !strings.Contains(err.Error(), "protected directory is empty") {
		t.Errorf("error = %v, want an empty-protected-directory error", err)
	}
}

func TestValidateCanonicalGrantsCollapsesAliases(t *testing.T) {
	grants := mxcGrants{
		RW: []string{`c:/work/proj`, `\\?\D:\dev\proj\`, `C:\WORK\PROJ`},
		RO: []string{`C:\`},
		// Extended and plain spellings of one host mount keep a single entry.
		ROHostMounts: []string{`\\?\C:\shared\`, `C:\SHARED`},
		NamedROInRW:  []string{`\\?\C:\shared\`},
		VolumeRoots:  []string{`C:\`, `c:/`},
		GitRoot:      `\\?\C:\Program Files\Git`,
	}
	got, err := validateCanonicalGrants(grants, mxcTestProtected, false, nil, mxcTestResolver())
	if err != nil {
		t.Fatalf("validateCanonicalGrants: %v", err)
	}
	if want := []string{mxcTestFinalProject}; !slices.Equal(got.RW, want) {
		t.Errorf("RW = %#v, want %#v", got.RW, want)
	}
	if want := []string{`C:\`}; !slices.Equal(got.RO, want) {
		t.Errorf("RO = %#v, want %#v", got.RO, want)
	}
	if want := []string{`\\?\C:\shared`}; !slices.Equal(got.ROHostMounts, want) {
		t.Errorf("ROHostMounts = %#v, want %#v", got.ROHostMounts, want)
	}
	if want := []string{`\\?\C:\shared`}; !slices.Equal(got.NamedROInRW, want) {
		t.Errorf("NamedROInRW = %#v, want %#v", got.NamedROInRW, want)
	}
	if want := []string{`C:\`}; !slices.Equal(got.VolumeRoots, want) {
		t.Errorf("VolumeRoots = %#v, want %#v", got.VolumeRoots, want)
	}
	if want := `\\?\C:\Program Files\Git`; got.GitRoot != want {
		t.Errorf("GitRoot = %q, want %q", got.GitRoot, want)
	}
	if got.ROProject != "" || got.ROWorktree != "" {
		t.Errorf("readonly provenance = %q/%q, want empty", got.ROProject, got.ROWorktree)
	}
}

func TestValidateCanonicalGrantsCanonicalizesComputedGrants(t *testing.T) {
	in := mxcGrantTestInput()
	in.ReadOnlyProject = true
	in.HostMounts = []config.HostMount{{Path: `\\?\C:\shared`, Mode: "ro"}}
	grants, err := computeMXCGrants(in)
	if err != nil {
		t.Fatalf("computeMXCGrants: %v", err)
	}
	got, err := validateCanonicalGrants(grants, mxcTestProtected, true, mxcTestScopeProtected(), mxcTestResolver())
	if err != nil {
		t.Fatalf("validateCanonicalGrants: %v", err)
	}
	finalWorktree := mxcTestFinalProject + `\.steiner\worktrees\wt`
	finalCommon := mxcTestFinalProject + `\.git`
	wantRW := []string{
		finalCommon + `\logs`,
		finalCommon + `\objects`,
		finalCommon + `\refs`,
		finalCommon + `\worktrees\wt`,
		mxcTestFinalProject + `\.steiner\home`,
		mxcTestFinalProject + `\.steiner\home\cache`,
		mxcTestFinalProject + `\.steiner\plans`,
		mxcTestFinalProject + `\.steiner\security`,
		mxcTestFinalProject + `\.steiner\tmp\sandbox-tmp`,
	}
	if !slices.Equal(got.RW, wantRW) {
		t.Errorf("RW = %#v, want %#v", got.RW, wantRW)
	}
	wantRO := []string{
		`C:\`,
		mxcTestGitRoot,
		`\\?\C:\shared`,
		finalCommon + `\worktrees\wt\commondir`,
		finalWorktree,
		finalWorktree + `\.git`,
	}
	if !slices.Equal(got.RO, wantRO) {
		t.Errorf("RO = %#v, want %#v", got.RO, wantRO)
	}
	if !slices.Equal(got.NamedRWInRO, wantRW) {
		t.Errorf("NamedRWInRO = %#v, want %#v", got.NamedRWInRO, wantRW)
	}
	wantNamedRO := []string{
		`C:\`,
		mxcTestGitRoot,
		`\\?\C:\shared`,
		finalCommon + `\worktrees\wt\commondir`,
		finalWorktree + `\.git`,
	}
	if !slices.Equal(got.NamedROInRW, wantNamedRO) {
		t.Errorf("NamedROInRW = %#v, want %#v", got.NamedROInRW, wantNamedRO)
	}
	if want := []string{`\\?\C:\shared`}; !slices.Equal(got.ROHostMounts, want) {
		t.Errorf("ROHostMounts = %#v, want %#v", got.ROHostMounts, want)
	}
	if len(got.RWHostMounts) != 0 {
		t.Errorf("RWHostMounts = %#v, want none", got.RWHostMounts)
	}
	if want := []string{`C:\`}; !slices.Equal(got.VolumeRoots, want) {
		t.Errorf("VolumeRoots = %#v, want %#v", got.VolumeRoots, want)
	}
	if got.ROWorktree != finalWorktree {
		t.Errorf("ROWorktree = %q, want %q", got.ROWorktree, finalWorktree)
	}
	if got.ROProject != "" {
		t.Errorf("ROProject = %q, want empty for a scoped session", got.ROProject)
	}
	if got.GitRoot != mxcTestGitRoot {
		t.Errorf("GitRoot = %q, want %q", got.GitRoot, mxcTestGitRoot)
	}
}

func TestWindowsKeyNesting(t *testing.T) {
	tests := []struct {
		child, parent string
		within, under bool
	}{
		{`c:\work\proj`, `c:\work`, true, true},
		{`c:\work\proj`, `c:\work\proj`, true, false},
		{`c:\work\`, `c:\work`, true, false},
		{`c:\work\proj2`, `c:\work\proj`, false, false},
		{`c:\work`, `c:\work\proj`, false, false},
		{`c:\`, `c:\`, true, false},
		{`c:\work`, `c:\`, true, true},
		{`\\server\share\x`, `\\server\share`, true, true},
		{`\\server\share\`, `\\server\share`, true, false},
		{`\\server\sharex`, `\\server\share`, false, false},
		{`c:\work`, ``, false, false},
	}
	for _, test := range tests {
		if got := windowsKeyWithin(test.child, test.parent); got != test.within {
			t.Errorf("windowsKeyWithin(%q, %q) = %v, want %v", test.child, test.parent, got, test.within)
		}
		if got := windowsKeyUnder(test.child, test.parent); got != test.under {
			t.Errorf("windowsKeyUnder(%q, %q) = %v, want %v", test.child, test.parent, got, test.under)
		}
	}
	// One target spelled as an extended alias, with forward slashes and mixed
	// case, still nests under its plain parent.
	child := windowsPathKey(`\\?\C:\Work\Proj\x`)
	parent := windowsPathKey(`c:/work/proj/`)
	if !windowsKeyUnder(child, parent) {
		t.Errorf("windowsKeyUnder(%q, %q) = false, want true", child, parent)
	}
}
