package sandbox

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/luispabon/steiner/internal/config"
)

func TestBuildScopedArgs_AllowlistedBinds(t *testing.T) {
	requireLinuxSandbox(t)
	root, scope := scopedFixture(t)
	tmp := filepath.Join(root, ".steiner", "tmp", "session")
	if err := EnsureDirectoryPath(root, tmp); err != nil {
		t.Fatal(err)
	}
	home := filepath.Join(root, ".steiner", "home")
	if err := EnsureDirectoryPath(root, home); err != nil {
		t.Fatal(err)
	}
	if err := EnsureDirectoryPath(scope.CommonDir, filepath.Join(scope.CommonDir, "logs")); err != nil {
		t.Fatal(err)
	}
	args, err := buildScopedArgs(scopedArgsInput{
		Root:               root,
		WriteRoot:          scope.WorkTree,
		WorkDir:            scope.WorkTree,
		SandboxHome:        home,
		UserHome:           "",
		HostMounts:         nil,
		OverlayArgs:        nil,
		TmpDir:             tmp,
		ReadOnlyProject:    false,
		Perms:              config.PermissionsConfig{Docker: true},
		BindHostCache:      false,
		Scope:              scope,
		ExtraWritableRoots: nil,
	})
	if err != nil {
		t.Fatal(err)
	}
	if !containsSeq(args, "--bind", tmp, "/tmp") {
		t.Errorf("missing validated session tmp bind: %v", args)
	}
	if countSeq(args, "--bind", tmp, "/tmp") != 1 {
		t.Errorf("want exactly one /tmp bind: %v", args)
	}
	if !containsSeq(args, "--bind", home, home) {
		t.Errorf("missing private sandbox home bind: %v", args)
	}
	cacheSource := privateCacheDir(home)
	if err := EnsureDirectoryPath(root, cacheSource); err != nil {
		t.Fatal(err)
	}
	cacheBase, err := filepath.Abs(".")
	if err != nil {
		t.Fatal(err)
	}
	userHome, err := os.MkdirTemp(cacheBase, ".sandbox-cache-test-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(userHome) })
	userHome, err = filepath.Abs(userHome)
	if err != nil {
		t.Fatal(err)
	}
	userHome = filepath.Join(userHome, "..", filepath.Base(userHome))
	cacheDestination := filepath.Join(userHome, ".cache")
	if err := os.Mkdir(cacheDestination, 0o755); err != nil {
		t.Fatal(err)
	}
	cacheArgs, err := buildScopedArgs(scopedArgsInput{
		Root:               root,
		WriteRoot:          scope.WorkTree,
		WorkDir:            scope.WorkTree,
		SandboxHome:        home,
		UserHome:           userHome,
		HostMounts:         nil,
		OverlayArgs:        nil,
		TmpDir:             tmp,
		ReadOnlyProject:    false,
		Perms:              config.PermissionsConfig{Docker: true},
		BindHostCache:      false,
		Scope:              scope,
		ExtraWritableRoots: nil,
	})
	if err != nil {
		t.Fatal(err)
	}
	if !containsSeq(cacheArgs, "--bind", cacheSource, cacheDestination) {
		t.Errorf("missing private cache bind: %v", cacheArgs)
	}
	if !containsSeq(args, "--bind", scope.WorkTree, scope.WorkTree) {
		t.Fatalf("missing write root bind: %v", args)
	}
	if containsSeq(args, "--bind", root, root) {
		t.Fatalf("main checkout writable: %v", args)
	}
	if err := EnsureDirectoryPath(scope.CommonDir, filepath.Join(scope.CommonDir, "logs")); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"objects", "refs", "logs", "worktrees"} {
		path := filepath.Join(scope.CommonDir, name)
		if !containsSeq(args, "--bind", path, path) {
			t.Errorf("missing %s bind: %v", name, args)
		}
	}
	if !containsSeq(args, "--ro-bind", filepath.Join(scope.WorkTree, ".git"), filepath.Join(scope.WorkTree, ".git")) {
		t.Errorf("missing protected git pointer overlay: %v", args)
	}
	if !containsSeq(args, "--ro-bind", filepath.Join(scope.GitDir, "commondir"), filepath.Join(scope.GitDir, "commondir")) {
		t.Errorf("missing protected commondir overlay: %v", args)
	}
	if !containsSeq(args, "--chdir", scope.WorkTree) {
		t.Errorf("wrong chdir: %v", args)
	}
	if containsSeq(args, "--bind", filepath.Join(scope.CommonDir, "config"), filepath.Join(scope.CommonDir, "config")) {
		t.Errorf("common config writable: %v", args)
	}
}

func countSeq(args []string, seq ...string) int {
	count := 0
	for i := 0; i+len(seq) <= len(args); i++ {
		match := true
		for j := range seq {
			if args[i+j] != seq[j] {
				match = false
				break
			}
		}
		if match {
			count++
		}
	}
	return count
}

func TestScopeWritesTo_RejectsRwAliases(t *testing.T) {
	root, scope := scopedFixture(t)
	alias := filepath.Join(t.TempDir(), "alias")
	mustSymlink(t, scope.CommonDir, alias)
	for _, path := range []string{scope.CommonDir, filepath.Join(scope.CommonDir, "refs"), alias} {
		s := New(config.SandboxConfig{Enabled: true, HostMounts: []config.HostMount{{Path: path, Mode: "rw"}}}, config.PermissionsConfig{}, root, root, "", "")
		if err := s.ScopeWritesTo(scope); err == nil {
			t.Errorf("accepted overlapping rw mount %q", path)
		}
	}
}

func TestScopeWritesTo_WrapRevalidatesPointer(t *testing.T) {
	restore := stubSandboxHooks(t, func(string) (string, error) { return "/usr/bin/bwrap", nil }, func(string, int) (*sshOverlay, error) { return nil, nil })
	defer restore()
	root, scope := scopedFixture(t)
	s := New(config.SandboxConfig{Enabled: true}, config.PermissionsConfig{}, root, scope.WorkTree, "", "")
	if err := s.ScopeWritesTo(scope); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(scope.WorkTree, ".git"), []byte("gitdir: /tmp/elsewhere\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := s.WrapCommand(nil); err == nil || !strings.Contains(err.Error(), "pointer does not match") {
		t.Fatalf("wrap revalidation error = %v, want pointer mismatch", err)
	}
}

func TestBuildScopedArgs_ExtraRoots(t *testing.T) {
	requireLinuxSandbox(t)
	root, scope := scopedFixture(t)
	tmp := filepath.Join(root, ".steiner", "tmp", "session")
	if err := EnsureDirectoryPath(root, tmp); err != nil {
		t.Fatal(err)
	}
	home := filepath.Join(root, ".steiner", "home")
	if err := EnsureDirectoryPath(root, home); err != nil {
		t.Fatal(err)
	}
	if err := EnsureDirectoryPath(scope.CommonDir, filepath.Join(scope.CommonDir, "logs")); err != nil {
		t.Fatal(err)
	}
	extra := mkdirExtraTest(t, filepath.Join(t.TempDir(), "extra"))
	wantExtra := mustEvalSymlinks(t, extra)
	hostMounts := []config.HostMount{{Path: "/host/ro", Mode: "ro"}}
	for _, readOnly := range []bool{false, true} {
		name := "build"
		flag := "--bind"
		if readOnly {
			name = "plan"
			flag = "--ro-bind"
		}
		t.Run(name, func(t *testing.T) {
			args, err := buildScopedArgs(scopedArgsInput{
				Root:               root,
				WriteRoot:          scope.WorkTree,
				WorkDir:            scope.WorkTree,
				SandboxHome:        home,
				UserHome:           "",
				HostMounts:         hostMounts,
				OverlayArgs:        nil,
				TmpDir:             tmp,
				ReadOnlyProject:    readOnly,
				Perms:              config.PermissionsConfig{Docker: true},
				BindHostCache:      false,
				Scope:              scope,
				ExtraWritableRoots: []string{extra},
			})
			if err != nil {
				t.Fatal(err)
			}
			idx := indexOfSeq(args, flag, wantExtra, wantExtra)
			hostIdx := indexOfSeq(args, "--ro-bind", "/host/ro", "/host/ro")
			if idx < 0 {
				t.Errorf("missing %s %s %s in args: %v", flag, wantExtra, wantExtra, args)
			}
			if hostIdx < 0 || idx >= hostIdx {
				t.Errorf("extra root must be bound before host mounts: %v", args)
			}
			if readOnly && containsSeq(args, "--bind", wantExtra, wantExtra) {
				t.Errorf("plan mode bound extra root writable: %v", args)
			}
		})
	}
	base, err := buildScopedArgs(scopedArgsInput{
		Root:               root,
		WriteRoot:          scope.WorkTree,
		WorkDir:            scope.WorkTree,
		SandboxHome:        home,
		UserHome:           "",
		HostMounts:         nil,
		OverlayArgs:        nil,
		TmpDir:             tmp,
		ReadOnlyProject:    false,
		Perms:              config.PermissionsConfig{Docker: true},
		BindHostCache:      false,
		Scope:              scope,
		ExtraWritableRoots: nil,
	})
	if err != nil {
		t.Fatal(err)
	}
	empty, err := buildScopedArgs(scopedArgsInput{
		Root:               root,
		WriteRoot:          scope.WorkTree,
		WorkDir:            scope.WorkTree,
		SandboxHome:        home,
		UserHome:           "",
		HostMounts:         nil,
		OverlayArgs:        nil,
		TmpDir:             tmp,
		ReadOnlyProject:    false,
		Perms:              config.PermissionsConfig{Docker: true},
		BindHostCache:      false,
		Scope:              scope,
		ExtraWritableRoots: []string{},
	})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(base, "\x00") != strings.Join(empty, "\x00") {
		t.Fatalf("empty extra roots changed scoped args:\nbase  %v\nempty %v", base, empty)
	}
}
