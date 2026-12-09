package oneshot

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

func TestDeleteMergedDelegatedBranch(t *testing.T) {
	root := setupLocalGitRepo(t)
	branches := []string{
		"delegate/test/merged",
		"delegate/test/unmerged",
		"delegate/test/attached",
		"delegate/test/unrecorded",
	}
	for _, branch := range branches {
		runGitTest(t, root, "branch", branch, "main")
	}
	runGitTest(t, root, "checkout", "-b", "unmerged")
	if err := os.WriteFile(filepath.Join(root, "unmerged.txt"), []byte("unmerged\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	runGitTest(t, root, "add", "unmerged.txt")
	runGitTest(t, root, "commit", "-m", "unmerged")
	runGitTest(t, root, "branch", "-f", "delegate/test/unmerged", "unmerged")
	runGitTest(t, root, "checkout", "main")
	attachedPath := filepath.Join(t.TempDir(), "attached")
	runGitTest(t, root, "worktree", "add", attachedPath, "delegate/test/attached")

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

func TestDeleteMergedDelegatedBranchGuardsTargetAndMissingRefs(t *testing.T) {
	root := setupLocalGitRepo(t)
	runGitTest(t, root, "branch", "delegate/test/merged", "main")
	targetOID, err := resolveGitRef(context.Background(), root, "refs/heads/main")
	if err != nil {
		t.Fatal(err)
	}
	delegateOID, err := resolveGitRef(context.Background(), root, "refs/heads/delegate/test/merged")
	if err != nil {
		t.Fatal(err)
	}
	runGitTest(t, root, "checkout", "-b", "advanced")
	if err := os.WriteFile(filepath.Join(root, "advanced.txt"), []byte("advanced\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	runGitTest(t, root, "add", "advanced.txt")
	runGitTest(t, root, "commit", "-m", "advance target")
	runGitTest(t, root, "branch", "-f", "main", "HEAD")
	runGitTest(t, root, "checkout", "main")
	if err := deleteRefIfUnchanged(context.Background(), root, "refs/heads/main", targetOID, "refs/heads/delegate/test/merged", delegateOID); err == nil {
		t.Fatal("transaction deleted ref after target changed")
	}
	if _, err := resolveGitRef(context.Background(), root, "refs/heads/delegate/test/merged"); err != nil {
		t.Fatalf("delegate ref deleted after target changed: %v", err)
	}
	if err := deleteMergedDelegatedBranch(context.Background(), root, "main", "delegate/test/missing"); err != nil {
		t.Fatalf("missing delegate ref should be quiet: %v", err)
	}
}

func TestDeleteMergedDelegatedBranchRejectsSymbolicRefs(t *testing.T) {
	root := setupLocalGitRepo(t)
	runGitTest(t, root, "branch", "delegate/test/merged", "main")
	runGitTest(t, root, "symbolic-ref", "refs/heads/target-alias", "refs/heads/main")
	if _, err := resolveGitRef(context.Background(), root, "refs/heads/target-alias"); err == nil {
		t.Fatal("symbolic target ref accepted")
	}
	if err := deleteMergedDelegatedBranch(context.Background(), root, "target-alias", "delegate/test/merged"); err == nil {
		t.Fatal("cleanup accepted symbolic target ref")
	}
	runGitTest(t, root, "symbolic-ref", "refs/heads/delegate/test/alias", "refs/heads/main")
	if _, err := resolveGitRef(context.Background(), root, "refs/heads/delegate/test/alias"); err == nil {
		t.Fatal("symbolic delegate ref accepted")
	}
	mainBefore, err := resolveGitRef(context.Background(), root, "refs/heads/main")
	if err != nil {
		t.Fatal(err)
	}
	if err := deleteRefIfUnchanged(context.Background(), root, "refs/heads/main", mainBefore, "refs/heads/delegate/test/alias", mainBefore); err == nil {
		t.Fatal("no-deref transaction accepted symbolic delegate")
	}
	mainAfter, err := resolveGitRef(context.Background(), root, "refs/heads/main")
	if err != nil || mainAfter != mainBefore {
		t.Fatalf("transaction changed branch behind alias: before=%s after=%s err=%v", mainBefore, mainAfter, err)
	}
	runGitTest(t, root, "symbolic-ref", "refs/heads/delegate/test/alias", "refs/heads/main")
	if err := deleteMergedDelegatedBranch(context.Background(), root, "target-alias", "delegate/test/merged"); err == nil {
		t.Fatal("cleanup accepted symbolic target")
	}
	if _, err := resolveGitRef(context.Background(), root, "refs/heads/delegate/test/merged"); err != nil {
		t.Fatalf("delegate ref was removed through target alias: %v", err)
	}
}

func TestDeleteMergedDelegatedBranchPausedAttachedWorktree(t *testing.T) {
	root := setupLocalGitRepo(t)
	runGitTest(t, root, "branch", "delegate/test/merged", "main")
	runGitTest(t, root, "branch", "other", "main")
	worktree := filepath.Join(t.TempDir(), "attached")
	runGitTest(t, root, "worktree", "add", worktree, "other")
	runGitTest(t, worktree, "bisect", "start")
	if safe, err := worktreesSafeForRefCleanup(context.Background(), root, "refs/heads/delegate/test/merged"); err != nil || safe {
		t.Fatalf("paused attached worktree safe=%t err=%v, want unsafe", safe, err)
	}
	if err := deleteMergedDelegatedBranch(context.Background(), root, "main", "delegate/test/merged"); err != nil {
		t.Fatal(err)
	}
	if _, err := resolveGitRef(context.Background(), root, "refs/heads/delegate/test/merged"); err != nil {
		t.Fatalf("paused attached worktree ref was removed: %v", err)
	}
}

func TestDeleteMergedDelegatedBranchPausedDetachedWorktree(t *testing.T) {
	root := setupLocalGitRepo(t)
	runGitTest(t, root, "branch", "delegate/test/merged", "main")
	worktree := filepath.Join(t.TempDir(), "detached")
	runGitTest(t, root, "worktree", "add", "--detach", worktree, "main")
	runGitTest(t, worktree, "bisect", "start")
	if safe, err := worktreesSafeForRefCleanup(context.Background(), root, "refs/heads/delegate/test/merged"); err != nil || safe {
		t.Fatalf("paused detached worktree safe=%t err=%v, want unsafe", safe, err)
	}
	if err := deleteMergedDelegatedBranch(context.Background(), root, "main", "delegate/test/merged"); err != nil {
		t.Fatal(err)
	}
	if _, err := resolveGitRef(context.Background(), root, "refs/heads/delegate/test/merged"); err != nil {
		t.Fatalf("paused checkout ref was removed: %v", err)
	}
}

func TestDelegatedBranchCleanupScopeGuard(t *testing.T) {
	root := setupLocalGitRepo(t)
	runGitTest(t, root, "branch", "delegate/test/merged", "main")
	collector := newDelegatedBranchCollector()
	collector.record("delegate/test/merged")
	o := &Orchestrator{deps: Dependencies{SandboxStatus: "bypassed"}}
	o.cleanupMergedDelegatedBranches(context.Background(), collector, root, "main")
	if _, err := resolveGitRef(context.Background(), root, "refs/heads/delegate/test/merged"); err != nil {
		t.Fatalf("bypassed cleanup removed ref: %v", err)
	}
	if err := deleteMergedDelegatedBranch(context.Background(), root, "main", "user/merged"); err == nil {
		t.Fatal("non-delegate namespace accepted")
	}
}
