package sandbox

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/luispabon/steiner/internal/config"
)

func scopedFixture(t *testing.T) (string, WriteScope) {
	t.Helper()
	root := t.TempDir()
	runGitTest(t, root, "init", "-b", "main")
	wt := filepath.Join(root, ".steiner", "worktrees", "oneshot-x")
	if err := os.MkdirAll(filepath.Dir(wt), 0o755); err != nil {
		t.Fatal(err)
	}
	runGitTest(t, root, "worktree", "add", "-b", "oneshot/x", wt)
	gitDir := strings.TrimSpace(runGitTest(t, wt, "rev-parse", "--path-format=absolute", "--git-dir"))
	commonDir := strings.TrimSpace(runGitTest(t, wt, "rev-parse", "--path-format=absolute", "--git-common-dir"))
	return root, WriteScope{WorkTree: wt, GitDir: gitDir, CommonDir: commonDir}
}

func runGitTest(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), "git", append([]string{"-C", dir}, args...)...)
	cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=Test", "GIT_AUTHOR_EMAIL=test@example.com", "GIT_COMMITTER_NAME=Test", "GIT_COMMITTER_EMAIL=test@example.com")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v: %s", args, err, out)
	}
	return string(out)
}

func TestScopeWritesTo_ValidatesIdentityAndWritableMounts(t *testing.T) {
	root, scope := scopedFixture(t)
	s := New(config.SandboxConfig{Enabled: true}, config.PermissionsConfig{}, root, root, "", "")
	if err := s.ScopeWritesTo(scope); err != nil {
		t.Fatalf("scope valid worktree: %v", err)
	}
	wantWriteRoot := mustEvalSymlinks(t, scope.WorkTree)
	if s.writeRoot != wantWriteRoot {
		t.Fatalf("write root = %q, want %q", s.writeRoot, wantWriteRoot)
	}
	for _, mountPath := range []string{root, scope.CommonDir, filepath.Join(scope.CommonDir, "refs")} {
		cfg := config.SandboxConfig{Enabled: true, HostMounts: []config.HostMount{{Path: mountPath, Mode: "rw"}}}
		bad := New(cfg, config.PermissionsConfig{}, root, root, "", "")
		if err := bad.ScopeWritesTo(scope); err == nil {
			t.Errorf("accepted overlapping writable mount %q", mountPath)
		}
	}
}

func TestScopeWritesTo_RejectsTamperedIdentity(t *testing.T) {
	t.Parallel()
	for _, change := range []string{"pointer", "commondir", "symlink"} {
		t.Run(change, func(t *testing.T) {
			t.Parallel()
			root, scope := scopedFixture(t)
			switch change {
			case "pointer":
				if err := os.WriteFile(filepath.Join(scope.WorkTree, ".git"), []byte("gitdir: /tmp/not-the-gitdir\n"), 0o600); err != nil {
					t.Fatal(err)
				}
			case "commondir":
				if err := os.WriteFile(filepath.Join(scope.GitDir, "commondir"), []byte("/tmp\n"), 0o600); err != nil {
					t.Fatal(err)
				}
			case "symlink":
				path := scope.WorkTree + "-link"
				mustSymlink(t, scope.WorkTree, path)
				scope.WorkTree = path
			}
			s := New(config.SandboxConfig{Enabled: true}, config.PermissionsConfig{}, root, root, "", "")
			err := s.ScopeWritesTo(scope)
			if err == nil {
				t.Fatal("accepted invalid scope")
			}
			want := map[string]string{"pointer": "pointer does not match", "commondir": "commondir does not match", "symlink": "symlink"}[change]
			if !strings.Contains(strings.ToLower(err.Error()), want) {
				t.Fatalf("error %q does not identify %s mismatch", err, change)
			}
		})
	}
}

func addScopedWorktree(t *testing.T, root, name string) WriteScope {
	t.Helper()
	wt := filepath.Join(root, ".steiner", "worktrees", name)
	if err := os.MkdirAll(filepath.Dir(wt), 0o755); err != nil {
		t.Fatal(err)
	}
	runGitTest(t, root, "worktree", "add", "-b", "oneshot/"+name, wt)
	gitDir := strings.TrimSpace(runGitTest(t, wt, "rev-parse", "--path-format=absolute", "--git-dir"))
	commonDir := strings.TrimSpace(runGitTest(t, wt, "rev-parse", "--path-format=absolute", "--git-common-dir"))
	return WriteScope{WorkTree: wt, GitDir: gitDir, CommonDir: commonDir}
}

func TestScopeWritesTo_PreservesScopeWhenLogsPreparationFails(t *testing.T) {
	t.Parallel()
	for _, existing := range []bool{false, true} {
		name := "initially unscoped"
		if existing {
			name = "already scoped"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			root, first := scopedFixture(t)
			second := addScopedWorktree(t, root, "second")
			s := New(config.SandboxConfig{Enabled: true}, config.PermissionsConfig{}, root, root, "", "")
			if existing {
				if err := s.ScopeWritesTo(first); err != nil {
					t.Fatalf("scope first worktree: %v", err)
				}
			}
			prevScope, prevWriteRoot := s.scope, s.writeRoot
			if !existing && (prevScope != nil || prevWriteRoot != root) {
				t.Fatalf("new sandbox scope = %v, write root = %q; want nil and %q", prevScope, prevWriteRoot, root)
			}
			logs := filepath.Join(first.CommonDir, "logs")
			if err := os.RemoveAll(logs); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(logs, []byte("not a directory"), 0o600); err != nil {
				t.Fatal(err)
			}
			err := s.ScopeWritesTo(second)
			if err == nil || !strings.Contains(err.Error(), "create git logs directory") {
				t.Fatalf("scope with regular file at logs path: %v", err)
			}
			if s.scope != prevScope {
				t.Fatalf("scope = %+v after preparation failure, want previous %+v", s.scope, prevScope)
			}
			if s.writeRoot != prevWriteRoot {
				t.Fatalf("write root = %q after preparation failure, want %q", s.writeRoot, prevWriteRoot)
			}
			if prevScope != nil && *s.scope != *prevScope {
				t.Fatalf("scope = %+v after preparation failure, want %+v", *s.scope, *prevScope)
			}
		})
	}
}

func TestWrapCommand_ScopedOneshotWorktree(t *testing.T) {
	if testing.Short() {
		t.Skip("live bwrap test")
	}
	if _, err := exec.LookPath("bwrap"); err != nil {
		t.Skip("bwrap not installed")
	}
	if err := PrereqCheck(); err != nil {
		t.Skipf("bwrap unusable in this environment: %v", err)
	}
	home, err := os.UserHomeDir()
	if err != nil {
		t.Fatal(err)
	}
	parent, err := os.MkdirTemp(home, ".sandbox-live-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(parent) })
	root := filepath.Join(parent, "repo")
	if err := os.MkdirAll(root, 0o755); err != nil {
		t.Fatal(err)
	}
	runGitTest(t, root, "init", "-b", "main")
	runGitTest(t, root, "config", "user.name", "Sandbox Test")
	runGitTest(t, root, "config", "user.email", "sandbox@example.invalid")
	if err := os.WriteFile(filepath.Join(root, "base"), []byte("base\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGitTest(t, root, "add", "base")
	runGitTest(t, root, "commit", "-m", "base")
	wt := filepath.Join(root, ".steiner", "worktrees", "oneshot-x")
	if err := os.MkdirAll(filepath.Dir(wt), 0o755); err != nil {
		t.Fatal(err)
	}
	runGitTest(t, root, "worktree", "add", "-b", "oneshot/x", wt)
	gitDir := strings.TrimSpace(runGitTest(t, wt, "rev-parse", "--path-format=absolute", "--git-dir"))
	commonDir := strings.TrimSpace(runGitTest(t, wt, "rev-parse", "--path-format=absolute", "--git-common-dir"))
	s := New(config.SandboxConfig{Enabled: true}, config.PermissionsConfig{}, root, wt, os.Getenv("HOME"), "")
	if err := s.ScopeWritesTo(WriteScope{WorkTree: wt, GitDir: gitDir, CommonDir: commonDir}); err != nil {
		t.Fatal(err)
	}
	inside := func(dir, script string) ([]byte, error) {
		cmd := exec.CommandContext(t.Context(), "sh", "-c", script)
		cmd.Dir = dir
		wrapped, err := s.WrapCommand(cmd)
		if err != nil {
			return nil, err
		}
		return wrapped.CombinedOutput()
	}
	if out, err := inside(wt, "echo scoped > scoped-file && git add scoped-file && git commit -m scoped"); err != nil {
		t.Fatalf("scoped commit: %v: %s", err, out)
	}
	denied := filepath.Join(root, "denied")
	if out, err := inside(wt, "test -r "+filepath.Join(root, "base")+" && echo denied > "+denied); err == nil || (!strings.Contains(strings.ToLower(string(out)), "permission denied") && !strings.Contains(strings.ToLower(string(out)), "read-only file system")) {
		t.Fatalf("main checkout write did not fail for permission denial: %v: %s", err, out)
	}
	if _, err := os.Stat(filepath.Join(root, "denied")); !os.IsNotExist(err) {
		t.Fatalf("main checkout changed: %v", err)
	}
	child := filepath.Join(wt, ".steiner", "worktrees", "child")
	if err := os.MkdirAll(filepath.Dir(child), 0o755); err != nil {
		t.Fatal(err)
	}
	runGitTest(t, wt, "worktree", "add", "-b", "delegate/x", child)
	childFile := filepath.Join(child, "child-file")
	cmd := exec.CommandContext(t.Context(), "sh", "-c", `printf child > "$1" && git -C "$2" add child-file && git -C "$2" commit -m child`, "sh", childFile, child)
	cmd.Dir = wt
	wrapped, err := s.WrapCommand(cmd)
	if err != nil {
		t.Fatal(err)
	}
	if out, err := wrapped.CombinedOutput(); err != nil {
		t.Fatalf("child commit: %v: %s", err, out)
	}
	if got := strings.TrimSpace(runGitTest(t, child, "rev-parse", "--show-toplevel")); got != child {
		t.Fatalf("child worktree top level = %q, want %q", got, child)
	}
	runGitTest(t, wt, "merge", "--no-edit", "delegate/x")
	runGitTest(t, wt, "worktree", "remove", child)
	cmd = exec.CommandContext(t.Context(), "git", "branch", "-D", "delegate/x")
	cmd.Dir = wt
	wrapped, err = s.WrapCommand(cmd)
	if err != nil {
		t.Fatal(err)
	}
	out, branchErr := wrapped.CombinedOutput()
	branchExists := false
	verifyBranch := exec.CommandContext(t.Context(), "git", "-C", wt, "show-ref", "--verify", "--quiet", "refs/heads/delegate/x")
	if err := verifyBranch.Run(); err != nil {
		var exitErr *exec.ExitError
		if !errors.As(err, &exitErr) || exitErr.ExitCode() != 1 {
			t.Fatalf("verify delegate/x branch: %v", err)
		}
	} else {
		branchExists = true
	}
	if branchErr == nil {
		if branchExists {
			t.Fatal("branch deletion succeeded but delegate/x still exists")
		}
		t.Log("branch deletion outcome: success")
		return
	}
	lowerOutput := strings.ToLower(string(out))
	if !strings.Contains(lowerOutput, "packed-refs.lock") || (!strings.Contains(lowerOutput, "read-only file system") && !strings.Contains(lowerOutput, "permission denied")) {
		t.Fatalf("branch deletion failed for unexpected reason: %v: %s", branchErr, out)
	}
	if !branchExists {
		t.Fatalf("branch deletion was denied but delegate/x is absent: %v: %s", branchErr, out)
	}
	t.Log("branch deletion outcome: read-only packed-refs lock")
}
