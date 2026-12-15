package sandbox

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/luispabon/steiner/internal/config"
)

func TestProspectiveScopeCommonDirsMatchesPreparedGrants(t *testing.T) {
	_, scope := scopedFixture(t)
	logs := filepath.Join(scope.CommonDir, "logs")
	if err := os.RemoveAll(logs); err != nil {
		t.Fatalf("remove fixture git logs: %v", err)
	}
	objects := filepath.Join(scope.CommonDir, "objects")
	refs := filepath.Join(scope.CommonDir, "refs")

	projected, err := prospectiveScopeCommonDirs(scope)
	if err != nil {
		t.Fatalf("prospective scope common dirs: %v", err)
	}
	if want := []string{objects, refs, logs}; !slices.Equal(projected, want) {
		t.Fatalf("projected common dirs = %v, want %v", projected, want)
	}
	actual, err := mxcScopeCommonDirs(scope)
	if err != nil {
		t.Fatalf("scope common dirs before preparation: %v", err)
	}
	if want := []string{objects, refs}; !slices.Equal(actual, want) {
		t.Fatalf("common dirs before preparation = %v, want %v", actual, want)
	}

	if err := EnsureDirectoryPath(scope.CommonDir, logs); err != nil {
		t.Fatalf("prepare git logs: %v", err)
	}
	actual, err = mxcScopeCommonDirs(scope)
	if err != nil {
		t.Fatalf("scope common dirs after preparation: %v", err)
	}
	if !slices.Equal(projected, actual) {
		t.Fatalf("projected common dirs = %v, want the prepared grants %v", projected, actual)
	}

	reftable := filepath.Join(scope.CommonDir, "reftable")
	if err := os.Mkdir(reftable, 0o750); err != nil {
		t.Fatalf("seed reftable: %v", err)
	}
	projected, err = prospectiveScopeCommonDirs(scope)
	if err != nil {
		t.Fatalf("prospective scope common dirs with reftable: %v", err)
	}
	actual, err = mxcScopeCommonDirs(scope)
	if err != nil {
		t.Fatalf("scope common dirs with reftable: %v", err)
	}
	if !slices.Equal(projected, actual) {
		t.Fatalf("projected common dirs = %v, want %v", projected, actual)
	}
	if !slices.Contains(actual, reftable) {
		t.Fatalf("common dirs = %v, want the existing reftable", actual)
	}

	if err := os.RemoveAll(logs); err != nil {
		t.Fatalf("remove git logs: %v", err)
	}
	mustSymlink(t, t.TempDir(), logs)
	if _, err := prospectiveScopeCommonDirs(scope); err == nil || !strings.Contains(err.Error(), "not a real directory") {
		t.Fatalf("prospective scope common dirs with a symlinked logs = %v, want a rejection", err)
	}
}

func TestProspectivePlanModeWritableBindsMatchesPreparation(t *testing.T) {
	t.Parallel()
	planPaths := func(root string, names ...string) []string {
		paths := make([]string, len(names))
		for i, name := range names {
			paths[i] = filepath.Join(root, filepath.FromSlash(name))
		}
		return paths
	}
	tests := []struct {
		name  string
		setup func(t *testing.T, root string)
		want  []string
	}{
		{
			name:  "fresh project",
			setup: func(*testing.T, string) {},
			want:  config.PlanModeWritableDirs(),
		},
		{
			name: "existing .steiner with one prepared leaf",
			setup: func(t *testing.T, root string) {
				if err := os.MkdirAll(filepath.Join(root, ".steiner", "plans"), 0o750); err != nil {
					t.Fatalf("seed plans: %v", err)
				}
			},
			want: config.PlanModeWritableDirs(),
		},
		{
			name: "symlinked .steiner",
			setup: func(t *testing.T, root string) {
				mustSymlink(t, t.TempDir(), filepath.Join(root, ".steiner"))
			},
			want: nil,
		},
		{
			name: "symlinked plans",
			setup: func(t *testing.T, root string) {
				if err := os.MkdirAll(filepath.Join(root, ".steiner"), 0o750); err != nil {
					t.Fatalf("seed .steiner: %v", err)
				}
				mustSymlink(t, t.TempDir(), filepath.Join(root, ".steiner", "plans"))
			},
			want: []string{".steiner/security"},
		},
		{
			name: "plans is a regular file",
			setup: func(t *testing.T, root string) {
				if err := os.MkdirAll(filepath.Join(root, ".steiner"), 0o750); err != nil {
					t.Fatalf("seed .steiner: %v", err)
				}
				if err := os.WriteFile(filepath.Join(root, ".steiner", "plans"), []byte("x"), 0o600); err != nil {
					t.Fatalf("seed plans file: %v", err)
				}
			},
			want: []string{".steiner/security"},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			root := t.TempDir()
			tc.setup(t, root)
			before := availabilityPolicyEntries(t, root)
			projected := prospectivePlanModeWritableBinds(root)
			if after := availabilityPolicyEntries(t, root); !slices.Equal(before, after) {
				t.Fatalf("projection changed the project entries: before %v, after %v", before, after)
			}
			want := planPaths(root, tc.want...)
			if tc.want == nil {
				want = nil
			}
			if !slices.Equal(projected, want) {
				t.Fatalf("projected plan dirs = %v, want %v", projected, want)
			}
			ensurePlanModeDirs(root)
			if actual := planModeWritableBinds(root); !slices.Equal(projected, actual) {
				t.Fatalf("projected plan dirs = %v, want the prepared grants %v", projected, actual)
			}
		})
	}
}

func TestProspectivePlanDirsKeepsScopedWorktreeExistingOnly(t *testing.T) {
	root, scope := scopedFixture(t)
	scoped := &Sandbox{scope: &scope, writeRoot: scope.WorkTree}
	if got := scoped.prospectivePlanDirs(scope.WorkTree); len(got) != 0 {
		t.Fatalf("projected scoped plan dirs = %v, want none", got)
	}
	ensurePlanModeDirs(root)
	if got := planModeWritableBinds(scope.WorkTree); len(got) != 0 {
		t.Fatalf("plan directories appeared under the scoped worktree: %v", got)
	}
	if !realDirectory(filepath.Join(root, ".steiner", "plans")) {
		t.Fatal("ensurePlanModeDirs did not prepare the project root plan dirs")
	}

	for _, dir := range config.PlanModeWritableDirs() {
		if err := os.MkdirAll(filepath.Join(scope.WorkTree, filepath.FromSlash(dir)), 0o750); err != nil {
			t.Fatalf("seed worktree plan dir: %v", err)
		}
	}
	projected := scoped.prospectivePlanDirs(scope.WorkTree)
	if actual := planModeWritableBinds(scope.WorkTree); !slices.Equal(projected, actual) {
		t.Fatalf("projected plan dirs = %v, want the existing grants %v", projected, actual)
	}
	if len(projected) != len(config.PlanModeWritableDirs()) {
		t.Fatalf("projected plan dirs = %v, want the prepared worktree leaves", projected)
	}
}

func TestExtraWritableRootsProspectiveAndLaunchGrantsMatch(t *testing.T) {
	const extra = `C:\work\extra`
	tests := []struct {
		name       string
		readOnly   bool
		scoped     bool
		commonDirs []string
		wantRW     bool
	}{
		{name: "unscoped build", wantRW: true},
		{name: "unscoped plan", readOnly: true},
		{
			name:       "scoped build",
			scoped:     true,
			commonDirs: []string{mxcWrapTestCommonDir + `\logs`},
			wantRW:     true,
		},
		{
			name:       "scoped plan",
			readOnly:   true,
			scoped:     true,
			commonDirs: []string{mxcWrapTestCommonDir + `\logs`},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			s := mxcTestModeSandbox(t, mxcModeCase{readOnly: tc.readOnly, scoped: tc.scoped})
			s.extraWritableRoots = []string{extra}
			d := mxcTestModeDeps(mxcModeCase{})
			// The fake Windows project has no host mirror, so the prospective
			// plan and common-dir projections resolve to no plan dirs and only
			// the prepared logs directory. Feed the launch projection the same
			// inputs.
			d.commonDirs = tc.commonDirs
			prospective, err := s.prospectiveMXCGrantsWith(tc.readOnly, mxcWrapTestProtectedDir, mxcWrapTestGitRoot, d.deps)
			if err != nil {
				t.Fatalf("prospective grants: %v", err)
			}
			launch, err := s.mxcGrantsForWith(tc.readOnly, mxcWrapTestProtectedDir, mxcWrapTestGitRoot, d.deps)
			if err != nil {
				t.Fatalf("launch grants: %v", err)
			}
			if !reflect.DeepEqual(prospective, launch) {
				t.Errorf("prospective grants = %#v, want launch grants %#v", prospective, launch)
			}
			if got := slices.Contains(launch.RW, extra); got != tc.wantRW {
				t.Errorf("RW = %v, contains extra root = %v, want %v", launch.RW, got, tc.wantRW)
			}
			if got := slices.Contains(launch.RO, extra); got == tc.wantRW {
				t.Errorf("RO = %v, contains extra root = %v, want %v", launch.RO, got, !tc.wantRW)
			}
			if slices.Contains(launch.NamedRWInRO, extra) || slices.Contains(launch.NamedROInRW, extra) {
				t.Errorf("extra root granted as named nesting grant: namedRWInRO = %v, namedROInRW = %v", launch.NamedRWInRO, launch.NamedROInRW)
			}
		})
	}
}

func TestProspectiveScopedLogsGrantConflictSurfaces(t *testing.T) {
	s := mxcTestSandbox()
	scope := mxcTestScope()
	s.scope = &scope
	s.writeRoot = scope.WorkTree
	d := availabilityPolicyDeps()
	projected, err := s.prospectiveMXCGrantsWith(false, mxcWrapTestProtectedDir, mxcWrapTestGitRoot, d.deps)
	if err != nil {
		t.Fatalf("prospective scoped grants: %v", err)
	}
	logs := mxcWrapTestCommonDir + `\logs`
	if !slices.Contains(projected.RW, logs) {
		t.Fatalf("projected readwrite grants = %v, want the prepared logs grant %s", projected.RW, logs)
	}
	if slices.Contains(projected.RW, mxcWrapTestCommonDir+`\worktrees`) {
		t.Fatalf("projected readwrite grants = %v, must not grant worktrees", projected.RW)
	}

	err = s.validateWindowsPolicies(logs, mxcWrapTestGitRoot, func(readOnly bool, protectedDir, gitRoot string) (mxcGrants, error) {
		return s.prospectiveMXCGrantsWith(readOnly, protectedDir, gitRoot, d.deps)
	})
	if err == nil || !errors.Is(err, ErrSandboxConfigConflict) || !strings.Contains(err.Error(), "protected directory") {
		t.Fatalf("validate policies with a protected logs grant = %v, want ErrSandboxConfigConflict", err)
	}
}
