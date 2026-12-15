package sandbox

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/luispabon/steiner/internal/config"
)

func mkdirExtraTest(t *testing.T, path string) string {
	t.Helper()
	if err := os.MkdirAll(path, 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", path, err)
	}
	return path
}

func TestSetExtraWritableRoots_CanonicalizesDedupsAndCopies(t *testing.T) {
	base := t.TempDir()
	project := mkdirExtraTest(t, filepath.Join(base, "project"))
	extra := mkdirExtraTest(t, filepath.Join(base, "extra"))
	alias := filepath.Join(base, "alias")
	mustSymlink(t, extra, alias)
	sibling := mkdirExtraTest(t, filepath.Join(base, "project-extra"))
	s := New(config.SandboxConfig{Enabled: true}, config.PermissionsConfig{}, project, project, "", "")
	roots := []string{extra, alias, extra, sibling}
	if err := s.SetExtraWritableRoots(roots, nil); err != nil {
		t.Fatalf("set extra roots: %v", err)
	}
	want := []string{mustEvalSymlinks(t, extra), mustEvalSymlinks(t, sibling)}
	if !slices.Equal(s.extraWritableRoots, want) {
		t.Fatalf("extra roots = %v, want %v", s.extraWritableRoots, want)
	}
	roots[0] = filepath.Join(base, "mutated")
	if !slices.Equal(s.extraWritableRoots, want) {
		t.Fatalf("extra roots changed after caller mutation: %v, want %v", s.extraWritableRoots, want)
	}
	if err := s.SetExtraWritableRoots(nil, nil); err != nil {
		t.Fatalf("clear extra roots: %v", err)
	}
	if s.extraWritableRoots != nil {
		t.Fatalf("extra roots = %v after nil set, want nil", s.extraWritableRoots)
	}
}

func TestSetExtraWritableRoots_RejectsInvalidPaths(t *testing.T) {
	base := t.TempDir()
	project := mkdirExtraTest(t, filepath.Join(base, "project"))
	file := filepath.Join(base, "file")
	if err := os.WriteFile(file, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	tests := []struct {
		name string
		root string
		want string
	}{
		{name: "empty", root: "", want: "path is empty"},
		{name: "relative", root: "relative/root", want: "path is not absolute"},
		{name: "missing", root: filepath.Join(base, "missing"), want: "resolve path"},
		{name: "file", root: file, want: "path is not a directory"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := New(config.SandboxConfig{Enabled: true}, config.PermissionsConfig{}, project, project, "", "")
			err := s.SetExtraWritableRoots([]string{tt.root}, nil)
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("SetExtraWritableRoots(%q) = %v, want error containing %q", tt.root, err, tt.want)
			}
			if s.extraWritableRoots != nil {
				t.Fatalf("extra roots = %v after failed validation, want nil", s.extraWritableRoots)
			}
		})
	}
}

func TestSetExtraWritableRoots_FailurePreservesRecordedRoots(t *testing.T) {
	base := t.TempDir()
	project := mkdirExtraTest(t, filepath.Join(base, "project"))
	extra := mkdirExtraTest(t, filepath.Join(base, "extra"))
	other := mkdirExtraTest(t, filepath.Join(base, "other"))
	s := New(config.SandboxConfig{Enabled: true}, config.PermissionsConfig{}, project, project, "", "")
	if err := s.SetExtraWritableRoots([]string{extra}, nil); err != nil {
		t.Fatalf("set valid extra root: %v", err)
	}
	want := []string{mustEvalSymlinks(t, extra)}
	if err := s.SetExtraWritableRoots([]string{other, filepath.Join(base, "missing")}, nil); err == nil {
		t.Fatal("accepted batch with invalid root")
	}
	if !slices.Equal(s.extraWritableRoots, want) {
		t.Fatalf("extra roots = %v after failed batch, want previous %v", s.extraWritableRoots, want)
	}
}

func TestSetExtraWritableRoots_RejectsProtectedOverlaps(t *testing.T) {
	tests := []struct {
		name  string
		setup func(t *testing.T, base string) (project, workDir, extra, tmpDir, userHome string, cfg config.SandboxConfig, blocked []string)
	}{
		{
			name: "project root",
			setup: func(t *testing.T, base string) (string, string, string, string, string, config.SandboxConfig, []string) {
				project := mkdirExtraTest(t, filepath.Join(base, "project"))
				return project, project, project, "", "", config.SandboxConfig{}, nil
			},
		},
		{
			name: "inside project",
			setup: func(t *testing.T, base string) (string, string, string, string, string, config.SandboxConfig, []string) {
				project := mkdirExtraTest(t, filepath.Join(base, "project"))
				extra := mkdirExtraTest(t, filepath.Join(project, "sub"))
				return project, project, extra, "", "", config.SandboxConfig{}, nil
			},
		},
		{
			name: "contains project",
			setup: func(t *testing.T, base string) (string, string, string, string, string, config.SandboxConfig, []string) {
				project := mkdirExtraTest(t, filepath.Join(base, "project"))
				return project, project, base, "", "", config.SandboxConfig{}, nil
			},
		},
		{
			name: "work directory",
			setup: func(t *testing.T, base string) (string, string, string, string, string, config.SandboxConfig, []string) {
				project := mkdirExtraTest(t, filepath.Join(base, "project"))
				workDir := mkdirExtraTest(t, filepath.Join(base, "work"))
				return project, workDir, mkdirExtraTest(t, filepath.Join(workDir, "child")), "", "", config.SandboxConfig{}, nil
			},
		},
		{
			name: "sandbox temp directory",
			setup: func(t *testing.T, base string) (string, string, string, string, string, config.SandboxConfig, []string) {
				project := mkdirExtraTest(t, filepath.Join(base, "project"))
				tmpDir := mkdirExtraTest(t, filepath.Join(base, "session-tmp"))
				extra := mkdirExtraTest(t, filepath.Join(tmpDir, "child"))
				return project, project, extra, tmpDir, "", config.SandboxConfig{}, nil
			},
		},
		{
			name: "sandbox cache",
			setup: func(t *testing.T, base string) (string, string, string, string, string, config.SandboxConfig, []string) {
				project := mkdirExtraTest(t, filepath.Join(base, "project"))
				userHome := mkdirExtraTest(t, filepath.Join(base, "home"))
				cache := mkdirExtraTest(t, filepath.Join(userHome, ".cache"))
				return project, project, cache, "", userHome, config.SandboxConfig{}, nil
			},
		},
		{
			name: "host mount",
			setup: func(t *testing.T, base string) (string, string, string, string, string, config.SandboxConfig, []string) {
				project := mkdirExtraTest(t, filepath.Join(base, "project"))
				mount := mkdirExtraTest(t, filepath.Join(base, "host-mount"))
				extra := mkdirExtraTest(t, filepath.Join(mount, "child"))
				return project, project, extra, "", "", config.SandboxConfig{HostMounts: []config.HostMount{{Path: mount, Mode: "ro"}}}, nil
			},
		},
		{
			name: "contains host mount",
			setup: func(t *testing.T, base string) (string, string, string, string, string, config.SandboxConfig, []string) {
				project := mkdirExtraTest(t, filepath.Join(base, "project"))
				container := mkdirExtraTest(t, filepath.Join(base, "container"))
				mount := mkdirExtraTest(t, filepath.Join(container, "mount"))
				return project, project, container, "", "", config.SandboxConfig{HostMounts: []config.HostMount{{Path: mount, Mode: "rw"}}}, nil
			},
		},
		{
			name: "relative blocked path",
			setup: func(t *testing.T, base string) (string, string, string, string, string, config.SandboxConfig, []string) {
				project := mkdirExtraTest(t, filepath.Join(base, "project"))
				blocked := mkdirExtraTest(t, filepath.Join(base, "blocked"))
				return project, project, blocked, "", "", config.SandboxConfig{}, []string{"../blocked"}
			},
		},
		{
			name: "blocked path ancestor",
			setup: func(t *testing.T, base string) (string, string, string, string, string, config.SandboxConfig, []string) {
				project := mkdirExtraTest(t, filepath.Join(base, "project"))
				container := mkdirExtraTest(t, filepath.Join(base, "container"))
				blocked := mkdirExtraTest(t, filepath.Join(container, "blocked"))
				return project, project, container, "", "", config.SandboxConfig{}, []string{blocked}
			},
		},
		{
			name: "blocked path descendant",
			setup: func(t *testing.T, base string) (string, string, string, string, string, config.SandboxConfig, []string) {
				project := mkdirExtraTest(t, filepath.Join(base, "project"))
				blocked := mkdirExtraTest(t, filepath.Join(base, "blocked"))
				extra := mkdirExtraTest(t, filepath.Join(blocked, "child"))
				return project, project, extra, "", "", config.SandboxConfig{}, []string{blocked}
			},
		},
		{
			name: "symlinked blocked path",
			setup: func(t *testing.T, base string) (string, string, string, string, string, config.SandboxConfig, []string) {
				project := mkdirExtraTest(t, filepath.Join(base, "project"))
				real := mkdirExtraTest(t, filepath.Join(base, "real-blocked"))
				link := filepath.Join(base, "blocked-link")
				mustSymlink(t, real, link)
				return project, project, real, "", "", config.SandboxConfig{}, []string{link}
			},
		},
		{
			name: "symlink to project",
			setup: func(t *testing.T, base string) (string, string, string, string, string, config.SandboxConfig, []string) {
				project := mkdirExtraTest(t, filepath.Join(base, "project"))
				link := filepath.Join(base, "project-link")
				mustSymlink(t, project, link)
				return project, project, link, "", "", config.SandboxConfig{}, nil
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			base := t.TempDir()
			project, workDir, extra, tmpDir, userHome, cfg, blocked := tt.setup(t, base)
			cfg.Enabled = true
			s := New(cfg, config.PermissionsConfig{}, project, workDir, userHome, tmpDir)
			if err := s.SetExtraWritableRoots([]string{extra}, blocked); err == nil {
				t.Fatalf("accepted overlapping extra root %q", extra)
			}
			if s.extraWritableRoots != nil {
				t.Fatalf("extra roots = %v after rejected root, want nil", s.extraWritableRoots)
			}
		})
	}
}

func TestSetExtraWritableRoots_RejectsLinkedProjectGitMetadata(t *testing.T) {
	base := t.TempDir()
	mainRepo := mkdirExtraTest(t, filepath.Join(base, "main"))
	runGitTest(t, mainRepo, "init", "-b", "main")
	wt := filepath.Join(base, "wt")
	runGitTest(t, mainRepo, "worktree", "add", "-b", "feature", wt)
	gitDir := strings.TrimSpace(runGitTest(t, wt, "rev-parse", "--path-format=absolute", "--git-dir"))
	commonDir := strings.TrimSpace(runGitTest(t, wt, "rev-parse", "--path-format=absolute", "--git-common-dir"))
	for _, root := range []string{gitDir, commonDir} {
		s := New(config.SandboxConfig{Enabled: true}, config.PermissionsConfig{}, wt, wt, "", "")
		if err := s.SetExtraWritableRoots([]string{root}, nil); err == nil {
			t.Errorf("accepted linked project git metadata root %q", root)
		}
	}
}

func TestScopeWritesTo_RejectsExtraRootOverlap(t *testing.T) {
	base := t.TempDir()
	mainRepo := mkdirExtraTest(t, filepath.Join(base, "main"))
	runGitTest(t, mainRepo, "init", "-b", "main")
	project := mkdirExtraTest(t, filepath.Join(base, "project"))
	wt := filepath.Join(project, "wt")
	runGitTest(t, mainRepo, "worktree", "add", "-b", "oneshot/x", wt)
	gitDir := strings.TrimSpace(runGitTest(t, wt, "rev-parse", "--path-format=absolute", "--git-dir"))
	commonDir := strings.TrimSpace(runGitTest(t, wt, "rev-parse", "--path-format=absolute", "--git-common-dir"))
	scope := WriteScope{WorkTree: wt, GitDir: gitDir, CommonDir: commonDir}
	for _, root := range []string{gitDir, commonDir} {
		s := New(config.SandboxConfig{Enabled: true}, config.PermissionsConfig{}, project, project, "", "")
		if err := s.SetExtraWritableRoots([]string{root}, nil); err != nil {
			t.Fatalf("set external extra root %q: %v", root, err)
		}
		if err := s.ScopeWritesTo(scope); err == nil {
			t.Fatalf("accepted scope overlapping extra root %q", root)
		}
		if s.scope != nil || s.writeRoot != project {
			t.Fatalf("scope changed after rejection: scope=%v writeRoot=%q", s.scope, s.writeRoot)
		}
		scoped := New(config.SandboxConfig{Enabled: true}, config.PermissionsConfig{}, project, project, "", "")
		if err := scoped.ScopeWritesTo(scope); err != nil {
			t.Fatalf("scope before extra root: %v", err)
		}
		if err := scoped.SetExtraWritableRoots([]string{root}, nil); err == nil {
			t.Fatalf("accepted extra root %q overlapping existing scope", root)
		}
	}
}

func TestBuildArgsWithExtraRoots_FlagsAndOrder(t *testing.T) {
	perms := config.PermissionsConfig{Docker: true}
	hostMounts := []config.HostMount{{Path: "/host/ro", Mode: "ro"}}
	extras := []string{"/extra/a", "/extra/b"}
	for _, readOnly := range []bool{false, true} {
		name := "build"
		flag := "--bind"
		if readOnly {
			name = "plan"
			flag = "--ro-bind"
		}
		t.Run(name, func(t *testing.T) {
			args := buildArgsWithExtraRoots("/ws", "/ws", "/ws/.steiner/home", "/home/user", hostMounts, nil, "/tmp/sandbox-tmp", readOnly, perms, false, extras)
			hostIdx := indexOfSeq(args, "--ro-bind", "/host/ro", "/host/ro")
			for _, extra := range extras {
				idx := indexOfSeq(args, flag, extra, extra)
				if idx < 0 {
					t.Errorf("missing %s %s %s in args: %v", flag, extra, extra, args)
				}
				if hostIdx < 0 || idx >= hostIdx {
					t.Errorf("extra root %q must be bound before host mounts: %v", extra, args)
				}
				if readOnly && containsSeq(args, "--bind", extra, extra) {
					t.Errorf("plan mode bound extra root %q writable: %v", extra, args)
				}
			}
		})
	}
}

func TestBuildArgsWithExtraRoots_EmptyMatchesBuildArgs(t *testing.T) {
	perms := config.PermissionsConfig{Docker: true}
	for _, readOnly := range []bool{false, true} {
		want := BuildArgs("/ws", "/ws", "/ws/.steiner/home", "/home/user", nil, nil, "/tmp/sandbox-tmp", readOnly, perms, false)
		for _, extras := range [][]string{nil, {}} {
			got := buildArgsWithExtraRoots("/ws", "/ws", "/ws/.steiner/home", "/home/user", nil, nil, "/tmp/sandbox-tmp", readOnly, perms, false, extras)
			if !slices.Equal(got, want) {
				t.Fatalf("readOnly=%v extras=%v:\n got %v\nwant %v", readOnly, extras, got, want)
			}
		}
	}
}

func TestSandboxCommandArgs_IncludesExtraRoots(t *testing.T) {
	root := t.TempDir()
	extraBase := t.TempDir()
	extra := mkdirExtraTest(t, filepath.Join(extraBase, "extra"))
	want := mustEvalSymlinks(t, extra)
	s := New(config.SandboxConfig{Enabled: true}, config.PermissionsConfig{Docker: true}, root, root, "", "")
	if err := s.SetExtraWritableRoots([]string{extra}, nil); err != nil {
		t.Fatalf("set extra root: %v", err)
	}
	args, err := s.commandArgs("", false, nil)
	if err != nil {
		t.Fatalf("commandArgs build: %v", err)
	}
	if !containsSeq(args, "--bind", want, want) {
		t.Fatalf("missing extra root writable bind %q: %v", want, args)
	}
	args, err = s.commandArgs("", true, nil)
	if err != nil {
		t.Fatalf("commandArgs plan: %v", err)
	}
	if !containsSeq(args, "--ro-bind", want, want) {
		t.Fatalf("missing extra root read-only bind %q: %v", want, args)
	}
}

func TestSandboxCommandArgs_ScopedIncludesExtraRoots(t *testing.T) {
	requireLinuxSandbox(t)
	root, scope := scopedFixture(t)
	extra := mkdirExtraTest(t, filepath.Join(t.TempDir(), "extra"))
	want := mustEvalSymlinks(t, extra)
	s := New(config.SandboxConfig{Enabled: true}, config.PermissionsConfig{Docker: true}, root, scope.WorkTree, "", "")
	if err := s.SetExtraWritableRoots([]string{extra}, nil); err != nil {
		t.Fatalf("set extra root: %v", err)
	}
	if err := s.ScopeWritesTo(scope); err != nil {
		t.Fatalf("scope writes: %v", err)
	}
	args, err := s.commandArgs("", false, nil)
	if err != nil {
		t.Fatalf("commandArgs scoped build: %v", err)
	}
	if !containsSeq(args, "--bind", want, want) {
		t.Fatalf("missing scoped extra root writable bind %q: %v", want, args)
	}
}
