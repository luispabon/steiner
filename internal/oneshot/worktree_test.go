package oneshot

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestProvisionWorktree(t *testing.T) {
	projectRoot := setupGitRepo(t)
	identity := RunIdentity{ID: "abc123", Slug: "build-parser"}

	worktree, err := ProvisionWorktree(context.Background(), projectRoot, identity)
	if err != nil {
		t.Fatalf("ProvisionWorktree failed: %v", err)
	}

	if got, want := worktree.Path, identity.WorktreePath(projectRoot); got != want {
		t.Fatalf("worktree path = %q, want %q", got, want)
	}
	if got, want := worktree.BranchName, identity.BranchName(); got != want {
		t.Fatalf("branch name = %q, want %q", got, want)
	}

	if stat, err := os.Stat(worktree.Path); err != nil {
		t.Fatalf("worktree path missing: %v", err)
	} else if !stat.IsDir() {
		t.Fatalf("worktree path is not a dir: %s", worktree.Path)
	}

	out := mustGitOutput(t, worktree.Path, "branch", "--show-current")
	if got := strings.TrimSpace(out); got != identity.BranchName() {
		t.Fatalf("branch = %q, want %q", got, identity.BranchName())
	}
	originMain := strings.TrimSpace(mustGitOutput(t, projectRoot, "rev-parse", "origin/main"))
	if got := worktree.StartPoint; got != originMain {
		t.Fatalf("worktree start point = %q, want origin/main %q", got, originMain)
	}

	if _, err := os.Stat(filepath.Join(worktree.Path, ".steiner", ".gitignore")); err != nil {
		t.Fatalf(".steiner scaffolding missing: %v", err)
	}

	assertBranchExists(t, projectRoot, identity.BranchName())
}

func TestProvisionWorktreeReprovisionsExistingCheckout(t *testing.T) {
	projectRoot := setupGitRepo(t)
	identity := RunIdentity{ID: "abc999", Slug: "reprovision"}

	first, err := ProvisionWorktree(context.Background(), projectRoot, identity)
	if err != nil {
		t.Fatalf("first ProvisionWorktree failed: %v", err)
	}
	marker := filepath.Join(first.Path, "stale.txt")
	if err := os.WriteFile(marker, []byte("stale"), 0o644); err != nil {
		t.Fatalf("seed stale checkout file: %v", err)
	}

	second, err := ProvisionWorktree(context.Background(), projectRoot, identity)
	if err != nil {
		t.Fatalf("re-provision failed: %v", err)
	}
	if second.Path != first.Path {
		t.Fatalf("re-provisioned path = %q, want %q", second.Path, first.Path)
	}
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatalf("stale checkout file survived re-provision: %v", err)
	}
	if got := strings.TrimSpace(mustGitOutput(t, second.Path, "branch", "--show-current")); got != identity.BranchName() {
		t.Fatalf("re-provisioned branch = %q, want %q", got, identity.BranchName())
	}
	assertBranchExists(t, projectRoot, identity.BranchName())
}

func TestProvisionWorktreeRejectsSymlinkedSteinerDir(t *testing.T) {
	projectRoot := setupGitRepo(t)
	outside := t.TempDir()
	if err := os.Symlink(outside, filepath.Join(projectRoot, ".steiner")); err != nil {
		t.Skipf("create symlink: %v", err)
	}

	identity := RunIdentity{ID: "abc456", Slug: "symlinked-steiner"}
	if _, err := ProvisionWorktree(context.Background(), projectRoot, identity); err == nil {
		t.Fatal("ProvisionWorktree succeeded with a symlinked .steiner directory")
	}

	if _, err := os.Stat(filepath.Join(outside, ".gitignore")); !os.IsNotExist(err) {
		t.Fatalf(".gitignore created outside the project: %v", err)
	}
	assertBranchAbsent(t, projectRoot, identity.BranchName())
}

func assertBranchExists(t *testing.T, projectRoot, branchName string) {
	t.Helper()

	out := strings.TrimSpace(mustGitOutput(t, projectRoot, "branch", "--list", branchName))
	if out == "" {
		t.Fatalf("branch %q missing", branchName)
	}
}

func assertBranchAbsent(t *testing.T, projectRoot, branchName string) {
	t.Helper()

	out := strings.TrimSpace(mustGitOutput(t, projectRoot, "branch", "--list", branchName))
	if out != "" {
		t.Fatalf("branch %q still exists: %q", branchName, out)
	}
}

func TestProvisionWorktreeUsesLocalHeadWithoutRemote(t *testing.T) {
	projectRoot := setupLocalGitRepo(t)
	identity := RunIdentity{ID: "local123", Slug: "local-only"}

	worktree, err := ProvisionWorktree(context.Background(), projectRoot, identity)
	if err != nil {
		t.Fatalf("ProvisionWorktree failed: %v", err)
	}

	projectHead := strings.TrimSpace(mustGitOutput(t, projectRoot, "rev-parse", "HEAD"))
	if got := worktree.StartPoint; got != projectHead {
		t.Fatalf("worktree start point = %q, want project HEAD %q", got, projectHead)
	}
	if got := strings.TrimSpace(mustGitOutput(t, worktree.Path, "rev-parse", "HEAD")); got != projectHead {
		t.Fatalf("worktree HEAD = %q, want project HEAD %q", got, projectHead)
	}
}

func TestProvisionWorktreeReprovisionsAfterAdminDirPrune(t *testing.T) {
	projectRoot := setupGitRepo(t)
	identity := RunIdentity{ID: "abc123", Slug: "build-parser"}

	adminDir := filepath.Join(projectRoot, ".git", "worktrees", "oneshot-"+identity.ID)
	if err := os.MkdirAll(adminDir, 0o755); err != nil {
		t.Fatalf("make fake admin dir: %v", err)
	}
	if err := os.WriteFile(filepath.Join(adminDir, "dummy"), []byte("stale"), 0o644); err != nil {
		t.Fatalf("seed fake admin dir: %v", err)
	}

	worktree, err := ProvisionWorktree(context.Background(), projectRoot, identity)
	if err != nil {
		t.Fatalf("ProvisionWorktree failed: %v", err)
	}

	if _, err := os.Stat(worktree.Path); err != nil {
		t.Fatalf("worktree path missing after reprovision: %v", err)
	}
	if _, err := os.Stat(filepath.Join(adminDir, "dummy")); !os.IsNotExist(err) {
		t.Fatalf("stale admin dir payload still exists after reprovision: %v", err)
	}
}

func TestRecoverWorktreePath(t *testing.T) {
	projectRoot := setupLocalGitRepo(t)
	identity := RunIdentity{ID: "rec123", Slug: "recover-worktree"}
	startPoint := strings.TrimSpace(mustGitOutput(t, projectRoot, "rev-parse", "HEAD"))
	worktreePath := identity.WorktreePath(projectRoot)
	if err := os.MkdirAll(worktreePath, 0o755); err != nil {
		t.Fatalf("create stale worktree path: %v", err)
	}
	staleMarker := filepath.Join(worktreePath, "stale.txt")
	if err := os.WriteFile(staleMarker, []byte("stale"), 0o644); err != nil {
		t.Fatalf("write stale worktree file: %v", err)
	}
	adminDir := filepath.Join(projectRoot, ".git", "worktrees", "oneshot-"+identity.ID)
	if err := os.MkdirAll(adminDir, 0o755); err != nil {
		t.Fatalf("create stale admin dir: %v", err)
	}
	staleAdmin := filepath.Join(adminDir, "dummy")
	if err := os.WriteFile(staleAdmin, []byte("stale"), 0o644); err != nil {
		t.Fatalf("write stale admin file: %v", err)
	}

	addErr := errors.New("injected worktree add failure")
	if err := recoverWorktreePath(context.Background(), projectRoot, identity, startPoint, addErr); err != nil {
		t.Fatalf("recoverWorktreePath failed: %v", err)
	}
	if _, err := os.Stat(staleMarker); !os.IsNotExist(err) {
		t.Fatalf("stale checkout file survived recovery: %v", err)
	}
	if _, err := os.Stat(staleAdmin); !os.IsNotExist(err) {
		t.Fatalf("stale admin payload survived recovery: %v", err)
	}
	if got, want := strings.TrimSpace(mustGitOutput(t, worktreePath, "branch", "--show-current")), identity.BranchName(); got != want {
		t.Fatalf("recovered worktree branch = %q, want %q", got, want)
	}
}

func TestRecoverWorktreePathReportsFailuresJoinedWithAddError(t *testing.T) {
	tests := []struct {
		name       string
		project    func(*testing.T) string
		startPoint string
		wantDetail string
	}{
		{
			name:       "prune failure",
			project:    func(t *testing.T) string { t.Helper(); return t.TempDir() },
			startPoint: "HEAD",
			wantDetail: "prune worktree metadata after add failure",
		},
		{
			name:       "retry add failure",
			project:    setupLocalGitRepo,
			startPoint: "missing-start-point",
			wantDetail: "add worktree after cleanup",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			projectRoot := tt.project(t)
			identity := RunIdentity{ID: "recfail", Slug: "recover-failure"}
			addErr := errors.New("injected add failure")
			err := recoverWorktreePath(context.Background(), projectRoot, identity, tt.startPoint, addErr)
			if err == nil {
				t.Fatal("recoverWorktreePath succeeded, want error")
			}
			if !errors.Is(err, addErr) {
				t.Errorf("error = %v, want it to wrap the original add error", err)
			}
			if !strings.Contains(err.Error(), tt.wantDetail) {
				t.Errorf("error = %v, want detail %q", err, tt.wantDetail)
			}
		})
	}
}

func setupLocalGitRepo(t *testing.T) string {
	t.Helper()

	projectRoot := t.TempDir()
	copyGitTemplate(t, filepath.Join(gitTemplateBase(t), "local"), projectRoot)
	return projectRoot
}

func setupGitRepo(t *testing.T) string {
	t.Helper()

	base := gitTemplateBase(t)
	projectRoot := t.TempDir()
	copyGitTemplate(t, filepath.Join(base, "remote", "project"), projectRoot)
	bareRemote := filepath.Join(t.TempDir(), "origin.git")
	copyGitTemplate(t, filepath.Join(base, "remote", "origin.git"), bareRemote)
	// The template's origin names the template's bare repo, so point it at this
	// test's copy; the branch.main upstream config and refs/remotes/origin/main
	// come with the copy.
	if err := setOriginURL(projectRoot, filepath.Join(base, "remote", "origin.git"), bareRemote); err != nil {
		t.Fatalf("point fixture origin at its bare copy: %v", err)
	}

	return projectRoot
}

func mustGitOutput(t *testing.T, workDir string, args ...string) string {
	t.Helper()
	stdout, stderr, err := execTestGit(workDir, nil, args...)
	if err != nil {
		t.Fatalf("git %s failed: %v\n%s%s", strings.Join(args, " "), err, stdout, stderr)
	}
	return stdout + stderr
}

func runGitTest(t *testing.T, workDir string, args ...string) {
	t.Helper()
	if err := runGitIn(workDir, nil, args...); err != nil {
		t.Fatal(err)
	}
}
