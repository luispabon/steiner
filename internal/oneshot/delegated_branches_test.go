package oneshot

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestDeleteMergedDelegatedBranch(t *testing.T) {
	root := initDelegatedBranchRepo(t)
	branches := []string{
		"delegate/test/merged",
		"delegate/test/unmerged",
		"delegate/test/attached",
		"delegate/test/unrecorded",
	}
	for _, branch := range branches {
		gitTest(t, root, "branch", branch, "main")
	}
	gitTest(t, root, "checkout", "-b", "unmerged")
	if err := os.WriteFile(filepath.Join(root, "unmerged.txt"), []byte("unmerged\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	gitTest(t, root, "add", "unmerged.txt")
	gitTest(t, root, "commit", "-m", "unmerged")
	gitTest(t, root, "branch", "-f", "delegate/test/unmerged", "unmerged")
	gitTest(t, root, "checkout", "main")
	attachedPath := filepath.Join(t.TempDir(), "attached")
	gitTest(t, root, "worktree", "add", attachedPath, "delegate/test/attached")

	collector := newDelegatedBranchCollector()
	for _, branch := range []string{"delegate/test/merged", "delegate/test/unmerged", "delegate/test/attached"} {
		collector.record(branch)
	}
	o := &Orchestrator{deps: Dependencies{SandboxStatus: "active"}}
	o.cleanupMergedDelegatedBranches(context.Background(), collector, root, "main")
	for _, branch := range []string{"delegate/test/merged", "delegate/test/unmerged", "delegate/test/attached", "delegate/test/unrecorded"} {
		_, err := runGitOutputEnv(context.Background(), nil, root, "show-ref", "--verify", "--hash", "refs/heads/"+branch)
		wantPresent := branch != "delegate/test/merged"
		if (err == nil) != wantPresent {
			t.Errorf("branch %s present=%t, want %t", branch, err == nil, wantPresent)
		}
	}
}

func TestDelegatedBranchCleanupScopeGuard(t *testing.T) {
	root := initDelegatedBranchRepo(t)
	gitTest(t, root, "branch", "delegate/test/merged", "main")
	collector := newDelegatedBranchCollector()
	collector.record("delegate/test/merged")
	o := &Orchestrator{deps: Dependencies{SandboxStatus: "bypassed"}}
	o.cleanupMergedDelegatedBranches(context.Background(), collector, root, "main")
	if _, err := runGitOutputEnv(context.Background(), nil, root, "show-ref", "--verify", "--hash", "refs/heads/delegate/test/merged"); err != nil {
		t.Fatalf("bypassed cleanup removed ref: %v", err)
	}
	if err := deleteMergedDelegatedBranch(context.Background(), root, "main", "user/merged"); err == nil {
		t.Fatal("non-delegate namespace accepted")
	}
}

func initDelegatedBranchRepo(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	gitTest(t, root, "init", "-b", "main")
	gitTest(t, root, "config", "user.name", "Test")
	gitTest(t, root, "config", "user.email", "test@example.invalid")
	if err := os.WriteFile(filepath.Join(root, "base.txt"), []byte("base\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	gitTest(t, root, "add", "base.txt")
	gitTest(t, root, "commit", "-m", "base")
	return root
}

func gitTest(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.CommandContext(context.Background(), "git", append([]string{"-C", dir}, args...)...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %s: %v: %s", strings.Join(args, " "), err, out)
	}
}
