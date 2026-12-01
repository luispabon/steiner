package sandbox

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/luispabon/steiner/internal/config"
)

func TestBuildScopedArgs_AllowlistedBinds(t *testing.T) {
	root, scope := scopedFixture(t)
	home := filepath.Join(root, ".steiner", "home")
	if err := EnsureDirectoryPath(root, home); err != nil {
		t.Fatal(err)
	}
	if err := EnsureDirectoryPath(scope.CommonDir, filepath.Join(scope.CommonDir, "logs")); err != nil {
		t.Fatal(err)
	}
	args, err := buildScopedArgs(root, scope.WorkTree, scope.WorkTree, home, "", nil, nil, "", false, config.PermissionsConfig{Docker: true}, false, scope)
	if err != nil {
		t.Fatal(err)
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
	if !containsSeq(args, "--chdir", scope.WorkTree) {
		t.Errorf("wrong chdir: %v", args)
	}
	if containsSeq(args, "--bind", filepath.Join(scope.CommonDir, "config"), filepath.Join(scope.CommonDir, "config")) {
		t.Errorf("common config writable: %v", args)
	}
}

func TestScopeWritesTo_RejectsRwAliases(t *testing.T) {
	root, scope := scopedFixture(t)
	alias := filepath.Join(t.TempDir(), "alias")
	if err := os.Symlink(scope.CommonDir, alias); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{scope.CommonDir, filepath.Join(scope.CommonDir, "refs"), alias} {
		s := New(config.SandboxConfig{Enabled: true, HostMounts: []config.HostMount{{Path: path, Mode: "rw"}}}, config.PermissionsConfig{}, root, root, "", "")
		if err := s.ScopeWritesTo(scope); err == nil {
			t.Errorf("accepted overlapping rw mount %q", path)
		}
	}
}

func TestScopeWritesTo_WrapRevalidatesPointer(t *testing.T) {
	root, scope := scopedFixture(t)
	s := New(config.SandboxConfig{Enabled: true}, config.PermissionsConfig{}, root, scope.WorkTree, "", "")
	if err := s.ScopeWritesTo(scope); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(scope.WorkTree, ".git"), []byte("gitdir: /tmp/elsewhere\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := validateWriteScope(s.root, *s.scope); err == nil {
		t.Fatal("revalidation accepted changed git pointer")
	}
}
