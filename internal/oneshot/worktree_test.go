package oneshot

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func cleanupWorktreeForTest(ctx context.Context, projectRoot string, identity RunIdentity) error {
	worktreePath := identity.WorktreePath(projectRoot)
	if err := runGit(ctx, projectRoot, "worktree", "prune"); err != nil {
		return err
	}
	if err := runGit(ctx, projectRoot, "worktree", "remove", "--force", worktreePath); err != nil {
		if !isGitWorktreeRemovalMissingPath(err) {
			return err
		}
	}
	if err := os.RemoveAll(worktreePath); err != nil {
		return fmt.Errorf("remove worktree path: %w", err)
	}
	if err := removeWorktreeAdminDir(ctx, projectRoot, identity); err != nil {
		return err
	}

	branchName := identity.BranchName()
	if err := runGit(ctx, projectRoot, "branch", "-D", branchName); err != nil && !isGitBranchNotFound(err) {
		return err
	}
	return nil
}

func TestProvisionWorktreeAndCleanup(t *testing.T) {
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

	if err := cleanupWorktreeForTest(context.Background(), projectRoot, identity); err != nil {
		t.Fatalf("cleanupWorktreeForTest failed: %v", err)
	}

	if _, err := os.Stat(worktree.Path); !os.IsNotExist(err) {
		t.Fatalf("worktree path still exists after cleanup: %v", err)
	}
	assertBranchAbsent(t, projectRoot, identity.BranchName())
}

func TestCleanupWorktreeWithoutBranchIsHarmless(t *testing.T) {
	projectRoot := setupGitRepo(t)
	identity := RunIdentity{ID: "abc999", Slug: "no-branch"}

	// No worktree and no branch were ever provisioned; cleanup must still succeed
	// and stay repeatable.
	for i := 1; i <= 2; i++ {
		if err := cleanupWorktreeForTest(context.Background(), projectRoot, identity); err != nil {
			t.Fatalf("cleanupWorktreeForTest call %d failed: %v", i, err)
		}
	}

	assertBranchAbsent(t, projectRoot, identity.BranchName())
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
	t.Cleanup(func() {
		_ = cleanupWorktreeForTest(context.Background(), projectRoot, identity)
	})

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
	t.Cleanup(func() {
		_ = cleanupWorktreeForTest(context.Background(), projectRoot, identity)
	})

	if _, err := os.Stat(worktree.Path); err != nil {
		t.Fatalf("worktree path missing after reprovision: %v", err)
	}
	if _, err := os.Stat(filepath.Join(adminDir, "dummy")); !os.IsNotExist(err) {
		t.Fatalf("stale admin dir payload still exists after reprovision: %v", err)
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
