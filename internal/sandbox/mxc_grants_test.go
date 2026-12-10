package sandbox

import (
	"reflect"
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
