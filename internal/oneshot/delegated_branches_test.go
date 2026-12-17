package oneshot

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestBoundedGitError(t *testing.T) {
	tests := []struct {
		name string
		err  error
		want string
	}{
		{
			name: "collapses whitespace",
			err:  errors.New("  fatal:  branch\nnot\tmerged  "),
			want: "fatal: branch not merged",
		},
		{
			name: "caps long errors at 240 bytes",
			err:  errors.New(strings.Repeat("a", 300)),
			want: strings.Repeat("a", 240),
		},
		{
			name: "keeps short errors intact",
			err:  errors.New("git update-ref failed"),
			want: "git update-ref failed",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := boundedGitError(tt.err); got != tt.want {
				t.Errorf("boundedGitError() = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestDeleteMergedDelegatedBranch(t *testing.T) {
	t.Parallel()
	root := setupLocalGitRepo(t)
	// The three same-commit branches are created in one ref transaction; only
	// the unmerged branch needs a commit of its own.
	updateRefsFromStdin(t, root, strings.Join([]string{
		"create refs/heads/delegate/test/merged refs/heads/main",
		"create refs/heads/delegate/test/attached refs/heads/main",
		"create refs/heads/delegate/test/unrecorded refs/heads/main",
	}, "\n")+"\n")
	runGitTest(t, root, "checkout", "-b", "delegate/test/unmerged")
	if err := os.WriteFile(filepath.Join(root, "unmerged.txt"), []byte("unmerged\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	runGitTest(t, root, "add", "unmerged.txt")
	runGitTest(t, root, "commit", "-m", "unmerged")
	runGitTest(t, root, "checkout", "main")
	attachedPath := filepath.Join(t.TempDir(), "attached")
	runGitTest(t, root, "worktree", "add", attachedPath, "delegate/test/attached")

	collector := newDelegatedBranchCollector()
	for _, branch := range []string{"delegate/test/merged", "delegate/test/unmerged", "delegate/test/attached"} {
		collector.record(branch)
	}
	o := &Orchestrator{deps: Dependencies{SandboxStatus: "active"}}
	o.cleanupMergedDelegatedBranches(context.Background(), collector, root, "main")

	// One exact listing proves the merged branch is gone and the other three,
	// including the unrecorded one, survive with no similarly named leftover.
	refs := strings.Fields(mustGitOutput(t, root, "for-each-ref", "--format=%(refname)", "refs/heads/delegate/test/"))
	wantRefs := []string{
		"refs/heads/delegate/test/attached",
		"refs/heads/delegate/test/unmerged",
		"refs/heads/delegate/test/unrecorded",
	}
	if !slices.Equal(refs, wantRefs) {
		t.Errorf("delegate refs after cleanup = %v, want %v", refs, wantRefs)
	}
}

// updateRefsFromStdin applies a ref transaction. execTestGit has no stdin, so
// this runs git directly with the same isolated environment and timeout.
func updateRefsFromStdin(t *testing.T, root, input string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), testGitTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, "git", "update-ref", "--stdin")
	cmd.Dir = root
	cmd.Env = testGitEnv()
	cmd.Stdin = strings.NewReader(input)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git update-ref --stdin failed: %v\n%s", err, out)
	}
}

func TestDeleteMergedDelegatedBranchGuardsTargetAndMissingRefs(t *testing.T) {
	t.Parallel()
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
	t.Parallel()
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
	t.Parallel()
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
	t.Parallel()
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
	t.Parallel()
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
