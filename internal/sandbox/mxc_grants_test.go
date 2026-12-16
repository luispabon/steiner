package sandbox

import (
	"encoding/json"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/luispabon/steiner/internal/config"
)

const (
	grantProj      = `C:\work\proj`
	grantWorkTree  = `C:\work\proj\.steiner\worktrees\wt`
	grantGitDir    = `C:\work\proj\.git\worktrees\wt`
	grantCommonDir = `C:\work\proj\.git`
	grantTmpDir    = `C:\work\proj\.steiner\tmp\sandbox-tmp`
	grantHomeDir   = `C:\work\proj\.steiner\home`
	grantCacheDir  = `C:\work\proj\.steiner\home\cache`
	grantGitRoot   = `C:\Program Files\Git`
	grantPlans     = `C:\work\proj\.steiner\plans`
	grantSecurity  = `C:\work\proj\.steiner\security`
	grantVolume    = `C:\`
)

func mxcGrantTestScope() *WriteScope {
	return &WriteScope{WorkTree: grantWorkTree, GitDir: grantGitDir, CommonDir: grantCommonDir}
}

func mxcGrantTestInput() mxcGrantInput {
	return mxcGrantInput{
		Root:            grantProj,
		WriteRoot:       grantWorkTree,
		Scope:           mxcGrantTestScope(),
		TmpDir:          grantTmpDir,
		HomeDir:         grantHomeDir,
		PrivateCacheDir: grantCacheDir,
		GitRoot:         grantGitRoot,
		PlanDirs:        []string{grantPlans, grantSecurity},
		GitWritable:     []string{grantCommonDir},
		ScopeCommonDirs: []string{grantCommonDir + `\objects`, grantCommonDir + `\refs`, grantCommonDir + `\logs`},
	}
}

func TestComputeMXCGrantsModes(t *testing.T) {
	worktreeRW := []string{
		grantCommonDir + `\logs`,
		grantCommonDir + `\objects`,
		grantCommonDir + `\refs`,
		grantGitDir,
		grantHomeDir,
		grantCacheDir,
		grantTmpDir,
		grantWorkTree,
	}
	tests := []struct {
		name   string
		mutate func(*mxcGrantInput)
		want   mxcGrants
	}{
		{
			name: "unscoped readwrite",
			mutate: func(in *mxcGrantInput) {
				in.Scope = nil
			},
			want: mxcGrants{
				RW:          []string{grantProj, grantHomeDir, grantCacheDir, grantTmpDir},
				RO:          []string{grantVolume, grantGitRoot},
				NamedRWInRO: []string{grantHomeDir, grantCacheDir, grantTmpDir},
				NamedROInRW: []string{grantVolume, grantGitRoot},
				GitRoot:     grantGitRoot,
				VolumeRoots: []string{grantVolume},
			},
		},
		{
			name: "unscoped readonly",
			mutate: func(in *mxcGrantInput) {
				in.Scope = nil
				in.ReadOnlyProject = true
			},
			want: mxcGrants{
				RW: []string{
					grantCommonDir,
					grantHomeDir,
					grantCacheDir,
					grantPlans,
					grantSecurity,
					grantTmpDir,
				},
				RO:          []string{grantVolume, grantGitRoot, grantProj},
				NamedRWInRO: []string{grantCommonDir, grantHomeDir, grantCacheDir, grantPlans, grantSecurity, grantTmpDir},
				NamedROInRW: []string{grantVolume, grantGitRoot},
				ROProject:   grantProj,
				GitRoot:     grantGitRoot,
				VolumeRoots: []string{grantVolume},
			},
		},
		{
			name: "scoped readwrite",
			want: mxcGrants{
				RW: worktreeRW,
				RO: []string{
					grantVolume,
					grantGitRoot,
					grantGitDir + `\commondir`,
					grantWorkTree + `\.git`,
				},
				NamedRWInRO: []string{grantHomeDir, grantCacheDir, grantTmpDir},
				NamedROInRW: []string{
					grantVolume,
					grantGitRoot,
					grantGitDir + `\commondir`,
					grantWorkTree + `\.git`,
				},
				GitRoot:     grantGitRoot,
				VolumeRoots: []string{grantVolume},
			},
		},
		{
			name: "scoped readonly",
			mutate: func(in *mxcGrantInput) {
				in.ReadOnlyProject = true
			},
			want: mxcGrants{
				RW: []string{
					grantCommonDir + `\logs`,
					grantCommonDir + `\objects`,
					grantCommonDir + `\refs`,
					grantGitDir,
					grantHomeDir,
					grantCacheDir,
					grantPlans,
					grantSecurity,
					grantTmpDir,
				},
				RO: []string{
					grantVolume,
					grantGitRoot,
					grantGitDir + `\commondir`,
					grantWorkTree,
					grantWorkTree + `\.git`,
				},
				NamedRWInRO: []string{
					grantCommonDir + `\logs`,
					grantCommonDir + `\objects`,
					grantCommonDir + `\refs`,
					grantGitDir,
					grantHomeDir,
					grantCacheDir,
					grantPlans,
					grantSecurity,
					grantTmpDir,
				},
				NamedROInRW: []string{
					grantVolume,
					grantGitRoot,
					grantGitDir + `\commondir`,
					grantWorkTree + `\.git`,
				},
				ROWorktree:  grantWorkTree,
				GitRoot:     grantGitRoot,
				VolumeRoots: []string{grantVolume},
			},
		},
		{
			name: "scoped readwrite keeps non-overlapping rw host mount",
			mutate: func(in *mxcGrantInput) {
				in.HostMounts = []config.HostMount{{Path: `D:\tools`, Mode: "rw"}, {Path: `C:\shared`, Mode: ""}}
			},
			want: mxcGrants{
				RW: append(append([]string{}, worktreeRW...), `D:\tools`),
				RO: []string{
					grantVolume,
					grantGitRoot,
					`C:\shared`,
					grantGitDir + `\commondir`,
					grantWorkTree + `\.git`,
					`D:\`,
				},
				NamedRWInRO: []string{grantHomeDir, grantCacheDir, grantTmpDir, `D:\tools`},
				NamedROInRW: []string{
					grantVolume,
					grantGitRoot,
					`C:\shared`,
					grantGitDir + `\commondir`,
					grantWorkTree + `\.git`,
					`D:\`,
				},
				GitRoot:      grantGitRoot,
				RWHostMounts: []string{`D:\tools`},
				ROHostMounts: []string{`C:\shared`},
				VolumeRoots:  []string{grantVolume, `D:\`},
			},
		},
		{
			name: "bind host cache replaces private cache",
			mutate: func(in *mxcGrantInput) {
				in.Scope = nil
				in.BindHostCache = true
				in.HostCacheDirs = []string{`C:\Users\me\.cache`, `C:\Users\me\AppData\Local\go-build`}
			},
			want: mxcGrants{
				RW: []string{
					`C:\Users\me\.cache`,
					`C:\Users\me\AppData\Local\go-build`,
					grantProj,
					grantHomeDir,
					grantTmpDir,
				},
				RO: []string{grantVolume, grantGitRoot},
				NamedRWInRO: []string{
					`C:\Users\me\.cache`,
					`C:\Users\me\AppData\Local\go-build`,
					grantHomeDir,
					grantTmpDir,
				},
				NamedROInRW: []string{grantVolume, grantGitRoot},
				GitRoot:     grantGitRoot,
				VolumeRoots: []string{grantVolume},
			},
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			in := mxcGrantTestInput()
			if test.mutate != nil {
				test.mutate(&in)
			}
			got, err := computeMXCGrants(in)
			if err != nil {
				t.Fatalf("computeMXCGrants: %v", err)
			}
			if !reflect.DeepEqual(got, test.want) {
				t.Errorf("grants mismatch\n got: %#v\nwant: %#v", got, test.want)
			}
		})
	}
}

func TestComputeMXCGrantsExtraWritableRootsModes(t *testing.T) {
	const extra = `C:\work\extra`
	tests := []struct {
		name     string
		scoped   bool
		readOnly bool
		wantRW   bool
	}{
		{name: "unscoped readwrite", wantRW: true},
		{name: "unscoped readonly", readOnly: true},
		{name: "scoped readwrite", scoped: true, wantRW: true},
		{name: "scoped readonly", scoped: true, readOnly: true},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			in := mxcGrantTestInput()
			if !test.scoped {
				in.Scope = nil
			}
			in.ReadOnlyProject = test.readOnly
			in.ExtraWritableRoots = []string{extra}
			grants, err := computeMXCGrants(in)
			if err != nil {
				t.Fatalf("computeMXCGrants: %v", err)
			}
			if got := slices.Contains(grants.RW, extra); got != test.wantRW {
				t.Errorf("RW = %v, contains extra root = %v, want %v", grants.RW, got, test.wantRW)
			}
			if got := slices.Contains(grants.RO, extra); got == test.wantRW {
				t.Errorf("RO = %v, contains extra root = %v, want %v", grants.RO, got, !test.wantRW)
			}
			if slices.Contains(grants.NamedRWInRO, extra) || slices.Contains(grants.NamedROInRW, extra) {
				t.Errorf("extra root granted as named nesting grant: namedRWInRO = %v, namedROInRW = %v", grants.NamedRWInRO, grants.NamedROInRW)
			}
			if _, err := buildMXCPolicy(mxcPolicyInput{Cwd: in.Root, ReadWrite: grants.RW, ReadOnly: grants.RO}); err != nil {
				t.Fatalf("buildMXCPolicy: %v", err)
			}
		})
	}
}

func TestComputeMXCGrantsExtraWritableRootsDedupe(t *testing.T) {
	grants, err := computeMXCGrants(mxcGrantInput{
		Root:               grantProj,
		ExtraWritableRoots: []string{`C:\work\extra`, `c:/work/EXTRA/`},
	})
	if err != nil {
		t.Fatalf("computeMXCGrants: %v", err)
	}
	if want := []string{`C:\work\extra`, grantProj}; !slices.Equal(grants.RW, want) {
		t.Errorf("RW = %#v, want %#v", grants.RW, want)
	}
}

func TestComputeMXCGrantsExtraWritableRootsEmptyMatchesDefault(t *testing.T) {
	base, err := computeMXCGrants(mxcGrantInput{Root: grantProj})
	if err != nil {
		t.Fatalf("computeMXCGrants baseline: %v", err)
	}
	empty, err := computeMXCGrants(mxcGrantInput{Root: grantProj, ExtraWritableRoots: []string{}})
	if err != nil {
		t.Fatalf("computeMXCGrants empty extras: %v", err)
	}
	if !reflect.DeepEqual(base, empty) {
		t.Errorf("empty extras changed grants\n got: %#v\nwant: %#v", empty, base)
	}
}

func TestComputeMXCGrantsDedupesCaseInsensitively(t *testing.T) {
	got, err := computeMXCGrants(mxcGrantInput{
		Root:            `c:\work\proj`,
		TmpDir:          `C:/work/proj/.steiner/tmp/sandbox-tmp/`,
		HomeDir:         `C:\work\proj\.steiner\home\`,
		PrivateCacheDir: `C:\work\proj\.steiner\home\cache`,
		HostMounts:      []config.HostMount{{Path: `C:\WORK\proj\`, Mode: "rw"}},
	})
	if err != nil {
		t.Fatalf("computeMXCGrants: %v", err)
	}
	want := mxcGrants{
		RW:           []string{`c:\work\proj`, grantHomeDir, grantCacheDir, grantTmpDir},
		RO:           []string{`c:\`},
		NamedRWInRO:  []string{`C:\WORK\proj`, grantHomeDir, grantCacheDir, grantTmpDir},
		NamedROInRW:  []string{`c:\`},
		RWHostMounts: []string{`C:\WORK\proj`},
		VolumeRoots:  []string{`c:\`},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("grants mismatch\n got: %#v\nwant: %#v", got, want)
	}
}

func TestComputeMXCGrantsErrors(t *testing.T) {
	tests := []struct {
		name  string
		input mxcGrantInput
		want  string
	}{
		{"empty root", mxcGrantInput{}, "project root is empty"},
		{"relative root", mxcGrantInput{Root: `proj`}, "project root: path \"proj\" is not an absolute drive or UNC path"},
		{"scoped without write root", mxcGrantInput{Root: grantProj, Scope: mxcGrantTestScope()}, "require a write root"},
		{"relative tmp dir", mxcGrantInput{Root: grantProj, TmpDir: `tmp`}, "mxc grants sandbox tmp dir"},
		{"relative plan dir", mxcGrantInput{Root: grantProj, ReadOnlyProject: true, PlanDirs: []string{`plans`}}, "mxc grants plan writable dir"},
		{"relative scope common dir", mxcGrantInput{Root: grantProj, WriteRoot: grantWorkTree, Scope: mxcGrantTestScope(), ScopeCommonDirs: []string{`objects`}}, "mxc grants git common dir"},
		{"relative host mount", mxcGrantInput{Root: grantProj, HostMounts: []config.HostMount{{Path: `tools`, Mode: "ro"}}}, "mxc grants ro host mount"},
		{"relative git root", mxcGrantInput{Root: grantProj, GitRoot: `git`}, "mxc grants git root"},
		{"relative extra writable root", mxcGrantInput{Root: grantProj, ExtraWritableRoots: []string{`extra`}}, "mxc grants extra writable root"},
		{"dot dot extra writable root", mxcGrantInput{Root: grantProj, ExtraWritableRoots: []string{`C:\work\..\extra`}}, "mxc grants extra writable root"},
		{"dot dot root", mxcGrantInput{Root: `C:\work\..\proj`}, `has a ".." path component`},
		{"empty host mount path", mxcGrantInput{Root: grantProj, HostMounts: []config.HostMount{{Path: "", Mode: "rw"}}}, "sandbox.host_mounts"},
		{"relative extended host mount", mxcGrantInput{Root: grantProj, HostMounts: []config.HostMount{{Path: `\\?\proj`, Mode: "rw"}}}, "mxc grants rw host mount"},
		{"dot dot host mount", mxcGrantInput{Root: grantProj, HostMounts: []config.HostMount{{Path: `C:\shared\..\etc`, Mode: "ro"}}}, "mxc grants ro host mount"},
		{"device namespace host mount", mxcGrantInput{Root: grantProj, HostMounts: []config.HostMount{{Path: `\\.\pipe\x`, Mode: "ro"}}}, "mxc grants ro host mount"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			_, err := computeMXCGrants(test.input)
			if err == nil {
				t.Fatalf("expected an error")
			}
			if !strings.Contains(err.Error(), test.want) {
				t.Errorf("error %q does not contain %q", err, test.want)
			}
		})
	}
}

func TestComputeMXCGrantsEmptyOptionalInputs(t *testing.T) {
	grants, err := computeMXCGrants(mxcGrantInput{Root: grantProj})
	if err != nil {
		t.Fatalf("computeMXCGrants: %v", err)
	}
	if want := []string{grantProj}; !slices.Equal(grants.RW, want) {
		t.Errorf("RW = %#v, want %#v", grants.RW, want)
	}
	if want := []string{grantVolume}; !slices.Equal(grants.RO, want) {
		t.Errorf("RO = %#v, want %#v", grants.RO, want)
	}
	if len(grants.RWHostMounts) != 0 || len(grants.ROHostMounts) != 0 {
		t.Errorf("host mount provenance = %#v/%#v, want none", grants.RWHostMounts, grants.ROHostMounts)
	}
}

func TestComputeMXCGrantsHostMountAliasesAndPolicy(t *testing.T) {
	in := mxcGrantTestInput()
	in.HostMounts = []config.HostMount{
		{Path: `\\?\C:\shared`, Mode: "ro"},
		{Path: `C:\tools`, Mode: "rw"},
	}
	grants, err := computeMXCGrants(in)
	if err != nil {
		t.Fatalf("computeMXCGrants: %v", err)
	}
	// Provenance keeps the configured spelling and names only granted paths.
	if want := []string{`C:\tools`}; !slices.Equal(grants.RWHostMounts, want) {
		t.Errorf("RWHostMounts = %#v, want %#v", grants.RWHostMounts, want)
	}
	if want := []string{`\\?\C:\shared`}; !slices.Equal(grants.ROHostMounts, want) {
		t.Errorf("ROHostMounts = %#v, want %#v", grants.ROHostMounts, want)
	}
	policy, err := buildMXCPolicy(mxcPolicyInput{Cwd: in.Root, ReadWrite: grants.RW, ReadOnly: grants.RO})
	if err != nil {
		t.Fatalf("buildMXCPolicy: %v", err)
	}
	var decoded mxcPolicy
	if err := json.Unmarshal(policy, &decoded); err != nil {
		t.Fatalf("decode policy: %v", err)
	}
	for _, test := range []struct {
		name  string
		paths []string
		path  string
		want  bool
	}{
		{"rw mount is writable", decoded.Filesystem.ReadWrite, `C:\tools`, true},
		{"rw mount is not read-only", decoded.Filesystem.ReadOnly, `C:\tools`, false},
		{"extended ro mount is read-only", decoded.Filesystem.ReadOnly, `\\?\C:\shared`, true},
		{"extended ro mount is not writable", decoded.Filesystem.ReadWrite, `\\?\C:\shared`, false},
	} {
		if got := containsWindowsPath(test.paths, test.path); got != test.want {
			t.Errorf("%s: contains %q = %v, want %v", test.name, test.path, got, test.want)
		}
	}
}

func TestComputeMXCGrantsHostMountAliasConflictReachesPolicy(t *testing.T) {
	in := mxcGrantTestInput()
	in.Scope = nil
	in.HostMounts = []config.HostMount{
		{Path: `C:\shared`, Mode: "rw"},
		{Path: `\\?\C:\shared`, Mode: "ro"},
	}
	grants, err := computeMXCGrants(in)
	if err != nil {
		t.Fatalf("computeMXCGrants: %v", err)
	}
	_, err = buildMXCPolicy(mxcPolicyInput{Cwd: in.Root, ReadWrite: grants.RW, ReadOnly: grants.RO})
	if err == nil || !strings.Contains(err.Error(), "is both readwrite and readonly") {
		t.Fatalf("policy error = %v, want an explicit both-lists rejection", err)
	}
}

func TestComputeMXCGrantsVolumeRootRootFailsPolicyExplicitly(t *testing.T) {
	grants, err := computeMXCGrants(mxcGrantInput{Root: `C:\`})
	if err != nil {
		t.Fatalf("computeMXCGrants: %v", err)
	}
	// D7/D16 keep the read-only volume root entry, so a writable grant of the
	// same volume root is a contradiction that the policy build must reject.
	if want := []string{grantVolume}; !slices.Equal(grants.RW, want) {
		t.Fatalf("RW = %#v, want %#v", grants.RW, want)
	}
	if want := []string{grantVolume}; !slices.Equal(grants.RO, want) {
		t.Fatalf("RO = %#v, want %#v", grants.RO, want)
	}
	_, err = buildMXCPolicy(mxcPolicyInput{Cwd: grantVolume, ReadWrite: grants.RW, ReadOnly: grants.RO})
	if err == nil || !strings.Contains(err.Error(), "is both readwrite and readonly") {
		t.Fatalf("policy error = %v, want an explicit both-lists rejection", err)
	}
}

func TestMXCGrantsBuildPolicy(t *testing.T) {
	tests := []struct {
		name   string
		mutate func(*mxcGrantInput)
	}{
		{"scoped readwrite", nil},
		{"scoped readonly", func(in *mxcGrantInput) { in.ReadOnlyProject = true }},
		{"unscoped readwrite", func(in *mxcGrantInput) { in.Scope = nil }},
		{"unscoped readonly", func(in *mxcGrantInput) {
			in.Scope = nil
			in.ReadOnlyProject = true
		}},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			in := mxcGrantTestInput()
			if test.mutate != nil {
				test.mutate(&in)
			}
			grants, err := computeMXCGrants(in)
			if err != nil {
				t.Fatalf("computeMXCGrants: %v", err)
			}
			if _, err := buildMXCPolicy(mxcPolicyInput{Cwd: in.Root, ReadWrite: grants.RW, ReadOnly: grants.RO}); err != nil {
				t.Fatalf("buildMXCPolicy: %v", err)
			}
		})
	}
}

func containsWindowsPath(paths []string, want string) bool {
	key := windowsPathKey(want)
	for _, path := range paths {
		if windowsPathKey(path) == key {
			return true
		}
	}
	return false
}
