package sandbox

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/luispabon/steiner/internal/config"
)

// availabilityPolicyDeps builds the portable grant inputs for the unscoped
// availability policy tests; the resolver stays the injected fake so no
// Windows path is resolved on the host.
func availabilityPolicyDeps() *mxcTestDeps {
	d := newMXCTestDeps()
	d.planDirs = []string{mxcWrapTestPlans, mxcWrapTestSecurity}
	d.gitWritable = []string{mxcWrapTestGitFile}
	return d
}

func availabilityPolicyRun(s *Sandbox, d *mxcTestDeps, protectedDir, gitRoot string) error {
	return s.validateWindowsPolicies(protectedDir, gitRoot, func(readOnly bool, protectedDir, gitRoot string) (mxcGrants, error) {
		return s.mxcGrantsForWith(readOnly, protectedDir, gitRoot, d.deps)
	})
}

func TestValidateWindowsPoliciesBuildsBothModes(t *testing.T) {
	s := mxcTestSandbox()
	d := availabilityPolicyDeps()
	var modes []bool
	err := s.validateWindowsPolicies(mxcWrapTestProtectedDir, mxcWrapTestGitRoot, func(readOnly bool, protectedDir, gitRoot string) (mxcGrants, error) {
		modes = append(modes, readOnly)
		return s.mxcGrantsForWith(readOnly, protectedDir, gitRoot, d.deps)
	})
	if err != nil {
		t.Fatalf("validate policies: %v", err)
	}
	if want := []bool{false, true}; !slices.Equal(modes, want) {
		t.Fatalf("validated modes = %v, want %v", modes, want)
	}
	for _, tc := range []struct {
		name     string
		readOnly bool
	}{
		{name: "readwrite"},
		{name: "readonly", readOnly: true},
	} {
		grants, err := s.mxcGrantsForWith(tc.readOnly, mxcWrapTestProtectedDir, mxcWrapTestGitRoot, d.deps)
		if err != nil {
			t.Fatalf("%s grants: %v", tc.name, err)
		}
		policy, err := buildMXCPolicy(mxcPolicyInput{
			Cwd:       s.workDir,
			Env:       s.mxcPolicyEnv(nil, nil),
			ReadWrite: grants.RW,
			ReadOnly:  grants.RO,
		})
		if err != nil {
			t.Fatalf("%s policy build: %v", tc.name, err)
		}
		if len(policy) == 0 {
			t.Fatalf("%s policy is empty", tc.name)
		}
	}
}

func TestValidateWindowsPoliciesReadOnlyConflictSurfaces(t *testing.T) {
	s := mxcTestSandbox()
	d := availabilityPolicyDeps()
	// Read-write mode never grants plan directories, so only the read-only
	// grants can conflict with the protected launch directory here.
	d.planDirs = []string{mxcWrapTestProtectedDir}
	var modes []bool
	err := s.validateWindowsPolicies(mxcWrapTestProtectedDir, mxcWrapTestGitRoot, func(readOnly bool, protectedDir, gitRoot string) (mxcGrants, error) {
		modes = append(modes, readOnly)
		return s.mxcGrantsForWith(readOnly, protectedDir, gitRoot, d.deps)
	})
	if err == nil {
		t.Fatal("validate policies = nil, want read-only conflict")
	}
	if !errors.Is(err, ErrSandboxConfigConflict) {
		t.Fatalf("error = %v, want ErrSandboxConfigConflict", err)
	}
	for _, want := range []string{"readonly policy grants", "equals or contains the protected directory"} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("error = %v, want it to contain %q", err, want)
		}
	}
	if want := []bool{false, true}; !slices.Equal(modes, want) {
		t.Fatalf("validated modes = %v, want %v", modes, want)
	}
}

func TestValidateWindowsPoliciesProtectedOverlap(t *testing.T) {
	tests := []struct {
		name      string
		protected string
		want      string
	}{
		{
			name:      "write grant contains protected",
			protected: mxcWrapTestRoot + `\.steiner\protected`,
			want:      "readwrite path",
		},
		{
			name:      "protected contains write grant",
			protected: `C:\work`,
			want:      "protected directory contains readwrite path",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := mxcTestSandbox()
			err := availabilityPolicyRun(s, availabilityPolicyDeps(), tt.protected, mxcWrapTestGitRoot)
			if err == nil {
				t.Fatal("validate policies = nil, want protected overlap")
			}
			if !errors.Is(err, ErrSandboxConfigConflict) {
				t.Fatalf("error = %v, want ErrSandboxConfigConflict", err)
			}
			for _, want := range []string{"readwrite policy grants", tt.want} {
				if !strings.Contains(err.Error(), want) {
					t.Fatalf("error = %v, want it to contain %q", err, want)
				}
			}
		})
	}
}

func TestValidateWindowsPoliciesScopePaths(t *testing.T) {
	scopedSandbox := func(t *testing.T) *Sandbox {
		t.Helper()
		s := mxcTestSandbox()
		scope := mxcTestScope()
		s.scope = &scope
		s.writeRoot = scope.WorkTree
		return s
	}
	scopedDeps := func() *mxcTestDeps {
		d := availabilityPolicyDeps()
		d.commonDirs = []string{
			mxcWrapTestCommonDir + `\objects`,
			mxcWrapTestCommonDir + `\refs`,
			mxcWrapTestCommonDir + `\logs`,
		}
		return d
	}
	t.Run("valid scope", func(t *testing.T) {
		if err := availabilityPolicyRun(scopedSandbox(t), scopedDeps(), mxcWrapTestProtectedDir, mxcWrapTestGitRoot); err != nil {
			t.Fatalf("validate policies: %v", err)
		}
	})
	t.Run("protected worktree", func(t *testing.T) {
		err := availabilityPolicyRun(scopedSandbox(t), scopedDeps(), mxcWrapTestWorkTree, mxcWrapTestGitRoot)
		if err == nil {
			t.Fatal("validate policies = nil, want protected worktree conflict")
		}
		if !errors.Is(err, ErrSandboxConfigConflict) || !strings.Contains(err.Error(), "protected directory") {
			t.Fatalf("error = %v, want ErrSandboxConfigConflict naming the protected directory", err)
		}
	})
	t.Run("readwrite host mount inside scope", func(t *testing.T) {
		s := scopedSandbox(t)
		s.cfg.HostMounts = []config.HostMount{{Path: mxcWrapTestCommonDir + `\objects`, Mode: "rw"}}
		err := availabilityPolicyRun(s, scopedDeps(), mxcWrapTestProtectedDir, mxcWrapTestGitRoot)
		if err == nil {
			t.Fatal("validate policies = nil, want scoped host mount conflict")
		}
		if !errors.Is(err, ErrSandboxConfigConflict) || !strings.Contains(err.Error(), "overlaps sandbox scope path") {
			t.Fatalf("error = %v, want ErrSandboxConfigConflict naming the overlapping scope path", err)
		}
	})
}

func TestValidateWindowsPoliciesEmptyRequiredPaths(t *testing.T) {
	t.Run("protected directory", func(t *testing.T) {
		s := mxcTestSandbox()
		called := 0
		err := s.validateWindowsPolicies("", mxcWrapTestGitRoot, func(bool, string, string) (mxcGrants, error) {
			called++
			return mxcGrants{}, nil
		})
		if err == nil {
			t.Fatal("validate policies = nil, want empty protected directory error")
		}
		if !errors.Is(err, ErrSandboxConfigConflict) || !strings.Contains(err.Error(), "protected directory is empty") {
			t.Fatalf("error = %v, want ErrSandboxConfigConflict naming the protected directory", err)
		}
		if called != 0 {
			t.Fatalf("grants called %d times before the empty protected directory check", called)
		}
	})
	t.Run("session tmp directory", func(t *testing.T) {
		s := mxcTestSandbox()
		s.tmpDir = ""
		called := 0
		err := s.validateWindowsPolicies(mxcWrapTestProtectedDir, mxcWrapTestGitRoot, func(bool, string, string) (mxcGrants, error) {
			called++
			return mxcGrants{}, nil
		})
		if err == nil {
			t.Fatal("validate policies = nil, want empty session tmp directory error")
		}
		if !errors.Is(err, ErrSandboxConfigConflict) || !strings.Contains(err.Error(), "session tmp directory is empty") {
			t.Fatalf("error = %v, want ErrSandboxConfigConflict naming the session tmp directory", err)
		}
		if called != 0 {
			t.Fatalf("grants called %d times before the empty session tmp check", called)
		}
	})
	t.Run("empty git root still validates", func(t *testing.T) {
		if err := availabilityPolicyRun(mxcTestSandbox(), availabilityPolicyDeps(), mxcWrapTestProtectedDir, ""); err != nil {
			t.Fatalf("validate policies with no discovered git root: %v", err)
		}
	})
}

func TestValidateWindowsPoliciesResolvesMissingTmpDescendant(t *testing.T) {
	s := mxcTestSandbox()
	missingTmp := mxcWrapTestTmpDir + `\not-yet-created`
	s.tmpDir = missingTmp
	d := availabilityPolicyDeps()
	resolved := false
	d.deps.Resolve = func(path string) (string, error) {
		if path == missingTmp {
			resolved = true
		}
		return cleanWindowsPath(path), nil
	}
	if err := availabilityPolicyRun(s, d, mxcWrapTestProtectedDir, mxcWrapTestGitRoot); err != nil {
		t.Fatalf("validate policies: %v", err)
	}
	if !resolved {
		t.Fatalf("resolver was not asked to resolve missing tmp descendant %q", missingTmp)
	}
}

func TestValidateWindowsPoliciesTmpResolutionError(t *testing.T) {
	s := mxcTestSandbox()
	d := availabilityPolicyDeps()
	cause := errors.New("nearest directory is not accessible")
	d.deps.Resolve = func(path string) (string, error) {
		if path == s.tmpDir {
			return "", cause
		}
		return cleanWindowsPath(path), nil
	}
	err := availabilityPolicyRun(s, d, mxcWrapTestProtectedDir, mxcWrapTestGitRoot)
	if err == nil {
		t.Fatal("validate policies = nil, want tmp resolution error")
	}
	if !errors.Is(err, ErrSandboxConfigConflict) || !errors.Is(err, cause) {
		t.Fatalf("error = %v, want ErrSandboxConfigConflict wrapping the resolver cause", err)
	}
	for _, want := range []string{"readwrite policy grants", "resolve " + strconv.Quote(s.tmpDir)} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("error = %v, want it to contain %q", err, want)
		}
	}
}

func TestValidateWindowsPoliciesPolicyBuildError(t *testing.T) {
	s := mxcTestSandbox()
	s.workDir = `relative\work`
	err := availabilityPolicyRun(s, availabilityPolicyDeps(), mxcWrapTestProtectedDir, mxcWrapTestGitRoot)
	if err == nil {
		t.Fatal("validate policies = nil, want policy build error")
	}
	if !errors.Is(err, ErrSandboxConfigConflict) {
		t.Fatalf("error = %v, want ErrSandboxConfigConflict", err)
	}
	for _, want := range []string{"readwrite policy", "mxc policy cwd"} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("error = %v, want it to contain %q", err, want)
		}
	}
}

func TestValidateWindowsPoliciesReadOnlyBuildSurfaces(t *testing.T) {
	s := mxcTestSandbox()
	d := availabilityPolicyDeps()
	// The read-write mode never grants plan directories, so a malformed final
	// spelling for one reaches the read-only policy build only.
	d.deps.Resolve = func(path string) (string, error) {
		if path == mxcWrapTestPlans {
			return `plans`, nil
		}
		return cleanWindowsPath(path), nil
	}
	err := availabilityPolicyRun(s, d, mxcWrapTestProtectedDir, mxcWrapTestGitRoot)
	if err == nil {
		t.Fatal("validate policies = nil, want read-only policy build error")
	}
	if !errors.Is(err, ErrSandboxConfigConflict) {
		t.Fatalf("error = %v, want ErrSandboxConfigConflict", err)
	}
	for _, want := range []string{"readonly policy", "mxc policy readwrite path"} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("error = %v, want it to contain %q", err, want)
		}
	}
}

func TestValidateWindowsPoliciesMalformedGrant(t *testing.T) {
	s := mxcTestSandbox()
	d := availabilityPolicyDeps()
	d.planDirs = []string{`relative\plans`}
	err := availabilityPolicyRun(s, d, mxcWrapTestProtectedDir, mxcWrapTestGitRoot)
	if err == nil {
		t.Fatal("validate policies = nil, want malformed grant error")
	}
	if !errors.Is(err, ErrSandboxConfigConflict) {
		t.Fatalf("error = %v, want ErrSandboxConfigConflict", err)
	}
	for _, want := range []string{"readonly policy grants", "mxc grants plan writable dir"} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("error = %v, want it to contain %q", err, want)
		}
	}
}

func TestValidateWindowsPoliciesDoesNotTouchDisk(t *testing.T) {
	fixture := t.TempDir()
	if err := os.WriteFile(filepath.Join(fixture, "seed.txt"), []byte("keep"), 0o600); err != nil {
		t.Fatalf("seed fixture: %v", err)
	}
	if err := os.Mkdir(filepath.Join(fixture, "keep-dir"), 0o750); err != nil {
		t.Fatalf("seed fixture dir: %v", err)
	}
	before := availabilityPolicyEntries(t, fixture)
	missingTmp := filepath.Join(fixture, "not-yet-created")
	s := mxcTestSandbox()
	d := availabilityPolicyDeps()
	d.deps.Resolve = func(path string) (string, error) {
		if path == s.tmpDir {
			if _, err := os.Stat(missingTmp); err == nil {
				return "", errors.New("session tmp path exists before validation")
			}
		}
		return cleanWindowsPath(path), nil
	}
	if err := availabilityPolicyRun(s, d, mxcWrapTestProtectedDir, mxcWrapTestGitRoot); err != nil {
		t.Fatalf("validate policies: %v", err)
	}
	if _, err := os.Stat(missingTmp); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("session tmp path %s was created: %v", missingTmp, err)
	}
	if after := availabilityPolicyEntries(t, fixture); !slices.Equal(before, after) {
		t.Fatalf("fixture entries changed: before %v, after %v", before, after)
	}
}

func availabilityPolicyEntries(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("read fixture dir: %v", err)
	}
	names := make([]string, len(entries))
	for i, entry := range entries {
		names[i] = entry.Name()
	}
	return names
}
