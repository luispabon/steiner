package delegation

import (
	"context"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/luispabon/steiner/internal/tool"
)

func TestProvisionCodeWorktree_UsesHostGitEnvironment(t *testing.T) {
	repo := setupTestRepo(t)
	env := append(os.Environ(), "GIT_CONFIG_COUNT=1", "GIT_CONFIG_KEY_0=core.logAllRefUpdates", "GIT_CONFIG_VALUE_0=false")
	wt, err := provisionCodeWorktreeHost(context.Background(), repo, "host-env", HostGitOptions{Env: env})
	if err != nil {
		t.Fatalf("provisionCodeWorktreeEnv: %v", err)
	}
	branchLog := filepath.Join(repo, ".git", "logs", "refs", "heads", filepath.FromSlash(wt.Branch))
	if _, err := os.Stat(branchLog); !os.IsNotExist(err) {
		t.Fatalf("branch reflog stat error = %v, want no reflog due to host Git environment", err)
	}
}

func TestInteractiveHostGitDisablesHooksAndOverridesConfigParameters(t *testing.T) {
	repo := setupTestRepo(t)
	hookDir := t.TempDir()
	hookPath := filepath.Join(hookDir, "post-checkout")
	marker := filepath.Join(t.TempDir(), "hook-ran")
	// The hook runs under sh, which reads a Windows path's backslashes as
	// escapes, so the script gets a forward-slash path.
	if err := os.WriteFile(hookPath, []byte("#!/bin/sh\nprintf ran > '"+filepath.ToSlash(marker)+"'\n"), 0o700); err != nil {
		t.Fatalf("write post-checkout hook: %v", err)
	}
	if err := runHostGit(context.Background(), repo, HostGitOptions{}, "config", "core.hooksPath", hookDir); err != nil {
		t.Fatalf("configure hook path: %v", err)
	}
	if _, err := provisionCodeWorktreeHost(context.Background(), repo, "hook-control", HostGitOptions{Env: os.Environ()}); err != nil {
		t.Fatalf("positive-control provisioning: %v", err)
	}
	if _, err := os.Stat(marker); err != nil {
		t.Fatalf("positive-control hook did not run: %v", err)
	}
	if err := os.Remove(marker); err != nil {
		t.Fatalf("remove hook marker: %v", err)
	}

	commonDir := filepath.Join(repo, ".git")
	env := append(os.Environ(), "GIT_CONFIG_PARAMETERS='core.hooksPath="+hookDir+"' 'core.fsmonitor=true'", "GIT_CONFIG_COUNT=1", "GIT_CONFIG_KEY_0=core.logAllRefUpdates", "GIT_CONFIG_VALUE_0=false", "GIT_COMMON_DIR="+commonDir)
	gotCommonDir, err := gitOutputHost(context.Background(), repo, HostGitOptions{Env: env, DisableHooksAndFSMonitor: true}, "rev-parse", "--git-common-dir")
	if err != nil {
		t.Fatalf("read common dir with hardened options: %v", err)
	}
	if filepath.Clean(filepath.FromSlash(strings.TrimSpace(gotCommonDir))) != commonDir {
		t.Fatalf("GIT_COMMON_DIR = %q, want %q", strings.TrimSpace(gotCommonDir), commonDir)
	}
	effectiveFSMonitor, err := gitOutputHost(context.Background(), repo, HostGitOptions{Env: env, DisableHooksAndFSMonitor: true}, "config", "--get", "core.fsmonitor")
	if err != nil {
		t.Fatalf("read effective fsmonitor setting: %v", err)
	}
	if strings.TrimSpace(effectiveFSMonitor) != "false" {
		t.Fatalf("effective core.fsmonitor = %q, want false", strings.TrimSpace(effectiveFSMonitor))
	}
	wt, err := provisionCodeWorktreeHost(context.Background(), repo, "hardened", HostGitOptions{Env: env, DisableHooksAndFSMonitor: true})
	if err != nil {
		t.Fatalf("hardened provisioning: %v", err)
	}
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatalf("post-checkout hook ran under interactive policy: stat error = %v", err)
	}
	branchLog := filepath.Join(repo, ".git", "logs", "refs", "heads", filepath.FromSlash(wt.Branch))
	if _, err := os.Stat(branchLog); !os.IsNotExist(err) {
		t.Fatalf("unrelated GIT_CONFIG_COUNT setting was lost: reflog stat error = %v", err)
	}
}

func TestPruneProcessCodeWorktreesWithHostGitDisablesHooksAndPreservesOwnership(t *testing.T) {
	ctx := context.Background()
	repo := setupTestRepo(t)
	t.Cleanup(resetProcessHashForTesting)
	kept := plantWorktree(t, repo, "interactive-kept")
	removed := plantWorktree(t, repo, "interactive-removed")
	foreignPath := filepath.Join(repo, "foreign-worktree")
	runCmd(t, repo, "git", "worktree", "add", "-b", "foreign", foreignPath)
	hookDir := t.TempDir()
	marker := filepath.Join(t.TempDir(), "prune-hook")
	if err := os.WriteFile(filepath.Join(hookDir, "post-checkout"), []byte("#!/bin/sh\nprintf ran > "+marker+"\n"), 0o700); err != nil {
		t.Fatalf("write hostile post-checkout hook: %v", err)
	}
	env := append(os.Environ(), "GIT_CONFIG_PARAMETERS='core.hooksPath="+hookDir+"' 'core.fsmonitor=true'")
	count, err := PruneProcessCodeWorktreesWithHostGit(ctx, repo, HostGitOptions{Env: env, DisableHooksAndFSMonitor: true}, kept.Path)
	if err != nil {
		t.Fatalf("interactive prune: %v", err)
	}
	if count != 1 {
		t.Fatalf("removed count = %d, want 1", count)
	}
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatalf("hostile post-checkout hook ran during cleanup: stat error = %v", err)
	}
	for path, wantPresent := range map[string]bool{kept.Path: true, removed.Path: false, foreignPath: true} {
		_, err := os.Stat(path)
		if wantPresent && err != nil {
			t.Errorf("expected retained worktree %q: %v", path, err)
		}
		if !wantPresent && !os.IsNotExist(err) {
			t.Errorf("expected removed worktree %q, stat error = %v", path, err)
		}
	}
}

func TestProvisionCodeWorktree_UnbornHeadRequiresCommit(t *testing.T) {
	repo := t.TempDir()
	runCmd(t, repo, "git", "init")

	_, err := ProvisionCodeWorktree(context.Background(), repo, "unborn-agent")
	if !errors.Is(err, ErrCodeWorktreeRequiresCommit) {
		t.Fatalf("error = %v, want ErrCodeWorktreeRequiresCommit", err)
	}
	if !errors.Is(err, ErrWorktreeProvisioning) {
		t.Fatalf("error = %v, want ErrWorktreeProvisioning", err)
	}
}

func TestProvisionCodeWorktree_BranchesFromCurrentHead(t *testing.T) {
	ctx := context.Background()
	repo := setupTestRepo(t)

	// Commit a marker file on a non-default branch.
	runCmd(t, repo, "git", "checkout", "-b", "feature-branch")
	markerFile := filepath.Join(repo, "marker.txt")
	if err := os.WriteFile(markerFile, []byte("marker"), 0o644); err != nil {
		t.Fatalf("write marker file: %v", err)
	}
	runCmd(t, repo, "git", "add", "marker.txt")
	runCmd(t, repo, "git", "commit", "-m", "add marker")

	// Get the current HEAD commit hash for comparison.
	headCommit := runCmdOutput(t, repo, "git", "rev-parse", "HEAD")
	headCommit = strings.TrimSpace(headCommit)

	// Provision a worktree; it should branch from feature-branch's current HEAD.
	wt, err := ProvisionCodeWorktree(ctx, repo, "test-agent-1")
	if err != nil {
		t.Fatalf("ProvisionCodeWorktree failed: %v", err)
	}

	// Verify the worktree contains the marker file (proof it branched from feature-branch).
	markerInWT := filepath.Join(wt.Path, "marker.txt")
	if _, err := os.Stat(markerInWT); err != nil {
		t.Errorf("marker.txt not found in worktree: %v", err)
	}

	// Verify the worktree is on the correct branch.
	currentBranch := runCmdOutput(t, wt.Path, "git", "branch", "--show-current")
	if got := strings.TrimSpace(currentBranch); got != wt.Branch {
		t.Errorf("worktree branch mismatch: got %q, want %q", got, wt.Branch)
	}
	// Branch should start with delegate/ and contain test-agent-1.
	if got := wt.Branch; !strings.HasPrefix(got, "delegate/") || !strings.Contains(got, "test-agent-1") {
		t.Errorf("CodeWorktree.Branch format wrong: got %q, should start with 'delegate/' and contain 'test-agent-1'", got)
	}

	// Verify the worktree's HEAD is the same as the parent's.
	wtCommit := runCmdOutput(t, wt.Path, "git", "rev-parse", "HEAD")
	wtCommit = strings.TrimSpace(wtCommit)
	if wtCommit != headCommit {
		t.Errorf("worktree HEAD commit %q does not match parent %q", wtCommit, headCommit)
	}
}

func TestProvisionCodeWorktree_ConcurrentProvisioning(t *testing.T) {
	ctx := context.Background()
	repo := setupTestRepo(t)

	const n = 10
	results := make([]CodeWorktree, n)
	errs := make([]error, n)
	var wg sync.WaitGroup

	wg.Add(n)
	for i := 0; i < n; i++ {
		i := i
		go func() {
			defer wg.Done()
			agentID := fmt.Sprintf("concurrent-agent-%d", i)
			wt, err := ProvisionCodeWorktree(ctx, repo, agentID)
			results[i] = wt
			errs[i] = err
		}()
	}
	wg.Wait()

	// Verify all succeeded.
	for i, err := range errs {
		if err != nil {
			t.Errorf("concurrent provisioning %d failed: %v", i, err)
		}
	}

	// Verify each worktree has a unique path and correct branch.
	seen := make(map[string]struct{})
	for i, wt := range results {
		if wt.Path == "" {
			t.Errorf("result %d has empty Path", i)
			continue
		}
		if _, dup := seen[wt.Path]; dup {
			t.Errorf("duplicate worktree path: %s", wt.Path)
		}
		seen[wt.Path] = struct{}{}

		agentID := fmt.Sprintf("concurrent-agent-%d", i)
		if !strings.HasPrefix(wt.Branch, "delegate/") || !strings.Contains(wt.Branch, agentID) {
			t.Errorf("result %d branch format wrong: got %q, should start with 'delegate/' and contain %q", i, wt.Branch, agentID)
		}

		// Verify the worktree directory exists.
		if stat, err := os.Stat(wt.Path); err != nil {
			t.Errorf("result %d path stat failed: %v", i, err)
		} else if !stat.IsDir() {
			t.Errorf("result %d path is not a directory", i)
		}
	}

	// Verify git worktree list shows all N worktrees.
	list, err := ListCodeWorktrees(context.Background(), repo)
	if err != nil {
		t.Fatalf("ListCodeWorktrees failed: %v", err)
	}
	if len(list) != n {
		t.Errorf("ListCodeWorktrees returned %d worktrees, want %d", len(list), n)
	}
}

func TestProvisionCodeWorktree_FailureCleanup(t *testing.T) {
	ctx := context.Background()
	repo := setupTestRepo(t)
	t.Cleanup(resetProcessHashForTesting)
	resetProcessHashForTesting()

	// First provisioning succeeds and registers a branch checked out at
	// worktreePath.
	first, err := ProvisionCodeWorktree(ctx, repo, "test-agent")
	if err != nil {
		t.Fatalf("first ProvisionCodeWorktree failed: %v", err)
	}

	// Drop the worktree registration but keep its branch.
	runCmd(t, repo, "git", "worktree", "remove", "--force", first.Path)

	// Pre-create the branch the next provisioning will use, so
	// `worktree add -b <branch>` fails because the branch already exists: a
	// real failure at the add step exercising the failure-cleanup path.
	var nextBranch string
	func() {
		worktreeMu.Lock()
		defer worktreeMu.Unlock()
		_, nextBranch = nextProvisionTarget(t, repo, "test-agent")
		runCmd(t, repo, "git", "branch", nextBranch)
	}()
	wt, err := ProvisionCodeWorktree(ctx, repo, "test-agent")
	if err == nil {
		t.Fatalf("ProvisionCodeWorktree should have failed for an existing branch, got worktree: %v", wt)
	}

	// Verify the error wraps ErrWorktreeProvisioning.
	if !errors.Is(err, ErrWorktreeProvisioning) {
		t.Errorf("error does not wrap ErrWorktreeProvisioning: %v", err)
	}

	// Verify the failed attempt's cleanup left no half-created directory behind.
	if _, statErr := os.Stat(first.Path); statErr == nil {
		t.Errorf("half-created worktree directory still exists after failure cleanup: %s", first.Path)
	} else if !os.IsNotExist(statErr) {
		t.Fatalf("stat worktree path after cleanup: %v", statErr)
	}

	// Verify no half-created worktree is left in git's own metadata.
	list, err := ListCodeWorktrees(context.Background(), repo)
	if err != nil {
		t.Fatalf("ListCodeWorktrees failed: %v", err)
	}
	for _, wt := range list {
		if strings.Contains(wt.Path, "test-agent") {
			t.Errorf("half-created worktree found in list after failure: %s", wt.Path)
		}
	}
}

func TestDirtyPaths_CleanRepo(t *testing.T) {
	ctx := context.Background()
	repo := setupTestRepo(t)

	paths, err := DirtyPaths(ctx, repo)
	if err != nil {
		t.Fatalf("DirtyPaths failed: %v", err)
	}
	if len(paths) != 0 {
		t.Errorf("DirtyPaths returned %d paths for clean repo, want 0: %v", len(paths), paths)
	}
}

func TestDirtyPaths_ModifiedAndUntracked(t *testing.T) {
	ctx := context.Background()
	repo := setupTestRepo(t)

	// Create a modified file (modify the initial commit).
	initialFile := filepath.Join(repo, "initial.txt")
	if err := os.WriteFile(initialFile, []byte("modified"), 0o644); err != nil {
		t.Fatalf("write modified file: %v", err)
	}

	// Create an untracked file.
	untrackedFile := filepath.Join(repo, "untracked.txt")
	if err := os.WriteFile(untrackedFile, []byte("untracked"), 0o644); err != nil {
		t.Fatalf("write untracked file: %v", err)
	}

	paths, err := DirtyPaths(ctx, repo)
	if err != nil {
		t.Fatalf("DirtyPaths failed: %v", err)
	}

	// Should have both files in the paths.
	pathSet := make(map[string]struct{})
	for _, p := range paths {
		pathSet[p] = struct{}{}
	}

	if _, ok := pathSet["initial.txt"]; !ok {
		t.Errorf("initial.txt not found in dirty paths")
	}
	if _, ok := pathSet["untracked.txt"]; !ok {
		t.Errorf("untracked.txt not found in dirty paths")
	}

	if len(paths) != 2 {
		t.Errorf("DirtyPaths returned %d paths, want 2: %v", len(paths), paths)
	}
}

func TestVerifyCodeWorktreeHostChecksToplevel(t *testing.T) {
	ctx := context.Background()
	repo := setupTestRepo(t)
	runCmd(t, repo, "git", "checkout", "-b", "delegate/nested")

	nested := filepath.Join(repo, "nested")
	if err := os.Mkdir(nested, 0o755); err != nil {
		t.Fatalf("create nested directory: %v", err)
	}
	err := verifyCodeWorktreeHost(ctx, nested, "delegate/nested", HostGitOptions{})
	if err == nil {
		t.Fatal("verifyCodeWorktreeHost accepted a plain directory nested in the main checkout")
	}
	if !strings.Contains(err.Error(), "verify worktree toplevel") {
		t.Fatalf("nested directory error = %v, want a toplevel mismatch", err)
	}

	wt := plantWorktree(t, repo, "child-wt")
	if err := verifyCodeWorktreeHost(ctx, wt.Path, wt.Branch, HostGitOptions{}); err != nil {
		t.Fatalf("verifyCodeWorktreeHost(planted worktree) error = %v", err)
	}
}

func TestListCodeWorktrees_Empty(t *testing.T) {
	repo := setupTestRepo(t)

	worktrees, err := ListCodeWorktrees(context.Background(), repo)
	if err != nil {
		t.Fatalf("ListCodeWorktrees failed: %v", err)
	}
	if len(worktrees) != 0 {
		t.Errorf("ListCodeWorktrees returned %d worktrees, want 0", len(worktrees))
	}
}

func TestListCodeWorktrees_FiltersDelegationPathAndBranch(t *testing.T) {
	repo := setupTestRepo(t)

	// Register two delegation worktrees; listing, not provisioning, is the subject.
	plantWorktree(t, repo, "agent-1")
	plantWorktree(t, repo, "agent-2")

	// Create a worktree outside the delegation path for comparison.
	otherPath := filepath.Join(repo, "other-worktree")
	if err := os.MkdirAll(otherPath, 0o755); err != nil {
		t.Fatalf("create other worktree dir: %v", err)
	}
	runCmd(t, repo, "git", "worktree", "add", "-b", "other-branch", otherPath, "HEAD")

	// Create a non-delegation worktree under .steiner/worktrees (e.g., oneshot-style).
	foreignPath := filepath.Join(repo, ".steiner", "worktrees", "foreign-oneshot-run")
	if err := os.MkdirAll(foreignPath, 0o755); err != nil {
		t.Fatalf("create foreign worktree dir: %v", err)
	}
	runCmd(t, repo, "git", "worktree", "add", "-b", "oneshot-run-1", foreignPath, "HEAD")

	// Create a worktree at a sibling-prefixed path (.steiner/worktrees-other/foo),
	// not actually under .steiner/worktrees, but sharing its string prefix. A raw
	// strings.HasPrefix check on the path (without a trailing separator) would
	// wrongly treat this as inside the delegation directory.
	siblingPath := filepath.Join(repo, ".steiner", "worktrees-other", "foo")
	if err := os.MkdirAll(siblingPath, 0o755); err != nil {
		t.Fatalf("create sibling worktree dir: %v", err)
	}
	runCmd(t, repo, "git", "worktree", "add", "-b", "delegate/sibling-not-owned", siblingPath, "HEAD")

	// ListCodeWorktrees should only return the two delegation worktrees.
	worktrees, err := ListCodeWorktrees(context.Background(), repo)
	if err != nil {
		t.Fatalf("ListCodeWorktrees failed: %v", err)
	}
	if len(worktrees) != 2 {
		t.Errorf("ListCodeWorktrees returned %d worktrees, want 2 (excluding foreign)", len(worktrees))
	}

	// Verify both returned worktrees are delegation-owned and the sibling-prefixed
	// path was excluded despite sharing a string prefix with the delegation dir.
	for _, wt := range worktrees {
		if !strings.HasPrefix(wt.Branch, "delegate/") {
			t.Errorf("worktree branch does not start with 'delegate/': %s", wt.Branch)
		}
		if wt.Path == siblingPath {
			t.Errorf("ListCodeWorktrees included sibling-prefixed path %s outside .steiner/worktrees", siblingPath)
		}
	}
}

func TestListProcessCodeWorktrees_FiltersForeignProcess(t *testing.T) {
	ctx := context.Background()
	repo := setupTestRepo(t)
	t.Cleanup(resetProcessHashForTesting)

	foreign := plantWorktree(t, repo, "foreign-agent")
	resetProcessHashForTesting()
	current := plantWorktree(t, repo, "current-agent")

	worktrees, err := ListProcessCodeWorktrees(ctx, repo)
	if err != nil {
		t.Fatalf("ListProcessCodeWorktrees failed: %v", err)
	}
	if len(worktrees) != 1 {
		t.Fatalf("ListProcessCodeWorktrees returned %d worktrees, want 1", len(worktrees))
	}
	if worktrees[0] != current {
		t.Errorf("ListProcessCodeWorktrees returned %+v, want %+v", worktrees[0], current)
	}
	if worktrees[0] == foreign {
		t.Errorf("ListProcessCodeWorktrees returned foreign worktree %+v", worktrees[0])
	}
}

func TestProvisionCodeWorktree_ProcessHashEntropyFailure(t *testing.T) {
	ctx := context.Background()
	repo := setupTestRepo(t)
	t.Cleanup(resetProcessHashForTesting)

	resetProcessHashForTesting()
	origRandRead := randRead
	randRead = func([]byte) (int, error) {
		return 0, errors.New("entropy source unavailable")
	}
	t.Cleanup(func() { randRead = origRandRead })

	_, err := ProvisionCodeWorktree(ctx, repo, "agent")
	if err == nil {
		t.Fatal("ProvisionCodeWorktree returned nil error, want entropy failure surfaced")
	}
	if !strings.Contains(err.Error(), "get process hash") {
		t.Errorf("ProvisionCodeWorktree error = %v, want get process hash context", err)
	}
}

func TestPruneProcessCodeWorktrees_LeavesForeignProcess(t *testing.T) {
	ctx := context.Background()
	repo := setupTestRepo(t)
	t.Cleanup(resetProcessHashForTesting)

	foreign := plantWorktree(t, repo, "foreign-agent")
	resetProcessHashForTesting()
	currentOne := plantWorktree(t, repo, "current-agent-1")
	currentTwo := plantWorktree(t, repo, "current-agent-2")

	removedCount, err := PruneProcessCodeWorktrees(ctx, repo)
	if err != nil {
		t.Fatalf("PruneProcessCodeWorktrees failed: %v", err)
	}
	if removedCount != 2 {
		t.Fatalf("PruneProcessCodeWorktrees returned %d, want 2", removedCount)
	}

	worktrees, err := ListCodeWorktrees(context.Background(), repo)
	if err != nil {
		t.Fatalf("ListCodeWorktrees after prune failed: %v", err)
	}
	if len(worktrees) != 1 {
		t.Fatalf("ListCodeWorktrees after prune returned %d worktrees, want 1", len(worktrees))
	}
	if worktrees[0] != foreign {
		t.Errorf("remaining worktree is %+v, want foreign %+v", worktrees[0], foreign)
	}

	processWorktrees, err := ListProcessCodeWorktrees(ctx, repo)
	if err != nil {
		t.Fatalf("ListProcessCodeWorktrees after prune failed: %v", err)
	}
	if len(processWorktrees) != 0 {
		t.Errorf("ListProcessCodeWorktrees after prune returned %d worktrees, want 0", len(processWorktrees))
	}

	removedCount, err = PruneProcessCodeWorktrees(ctx, repo)
	if err != nil {
		t.Fatalf("PruneProcessCodeWorktrees empty failed: %v", err)
	}
	if removedCount != 0 {
		t.Errorf("PruneProcessCodeWorktrees empty returned %d, want 0", removedCount)
	}

	for _, current := range []CodeWorktree{currentOne, currentTwo} {
		if _, err := os.Stat(current.Path); !os.IsNotExist(err) {
			t.Errorf("pruned worktree path %q still exists", current.Path)
		}
	}
}

func TestPruneProcessCodeWorktrees_SkipsProtected(t *testing.T) {
	ctx := context.Background()
	repo := setupTestRepo(t)
	t.Cleanup(resetProcessHashForTesting)

	kept := plantWorktree(t, repo, "kept-agent")
	pruned := plantWorktree(t, repo, "pruned-agent")

	removedCount, err := PruneProcessCodeWorktrees(ctx, repo, kept.Path)
	if err != nil {
		t.Fatalf("PruneProcessCodeWorktrees failed: %v", err)
	}
	if removedCount != 1 {
		t.Fatalf("PruneProcessCodeWorktrees returned %d, want 1", removedCount)
	}
	if _, err := os.Stat(kept.Path); err != nil {
		t.Errorf("protected worktree %q was removed: %v", kept.Path, err)
	}
	if _, err := os.Stat(pruned.Path); !os.IsNotExist(err) {
		t.Errorf("unprotected worktree %q still exists", pruned.Path)
	}
}

func TestPruneProcessCodeWorktrees_ContinuesAfterPruneError(t *testing.T) {
	ctx := context.Background()
	repo := setupTestRepo(t)
	t.Cleanup(resetProcessHashForTesting)

	first := plantWorktree(t, repo, "first")

	// Put a second worktree on the first worktree's branch. Pruning the first
	// removes it, but branch deletion fails while the second worktree uses it.
	processHash, err := getProcessHash()
	if err != nil {
		t.Fatalf("getProcessHash failed: %v", err)
	}
	secondPath := filepath.Join(repo, ".steiner", "worktrees", processHash, "main", "second")
	if err := os.MkdirAll(filepath.Dir(secondPath), 0o755); err != nil {
		t.Fatalf("create second worktree parent: %v", err)
	}
	runCmd(t, repo, "git", "worktree", "add", "--force", secondPath, first.Branch)

	removedCount, err := PruneProcessCodeWorktrees(ctx, repo)
	if err == nil {
		t.Fatal("PruneProcessCodeWorktrees returned nil error after a prune failure")
	}
	if !strings.Contains(err.Error(), "prune process worktrees") {
		t.Fatalf("PruneProcessCodeWorktrees error = %v, want process-prune context", err)
	}
	// Both git removals succeed, so both count as removed even though the
	// first worktree's branch deletion failed while the second still used it.
	if removedCount != 2 {
		t.Fatalf("PruneProcessCodeWorktrees returned %d, want 2 successful prunes", removedCount)
	}

	worktrees, err := ListCodeWorktrees(context.Background(), repo)
	if err != nil {
		t.Fatalf("ListCodeWorktrees after prune failed: %v", err)
	}
	if len(worktrees) != 0 {
		t.Fatalf("ListCodeWorktrees after prune returned %d worktrees, want 0", len(worktrees))
	}
	for _, path := range []string{first.Path, secondPath} {
		if _, err := os.Stat(path); !os.IsNotExist(err) {
			t.Errorf("pruned worktree path %q still exists", path)
		}
	}
}

func TestPruneCodeWorktree_RemovesWorktree(t *testing.T) {
	ctx := context.Background()
	repo := setupTestRepo(t)

	// Register a worktree; pruning, not provisioning, is the subject.
	wt := plantWorktree(t, repo, "prune-test")

	// Verify it's in the list.
	list, err := ListCodeWorktrees(context.Background(), repo)
	if err != nil {
		t.Fatalf("ListCodeWorktrees failed: %v", err)
	}
	if len(list) != 1 {
		t.Errorf("before prune: ListCodeWorktrees returned %d, want 1", len(list))
	}

	// Extract the relID from the worktree path for pruning.
	delegationBase := filepath.Join(repo, ".steiner", "worktrees")
	relID, err := filepath.Rel(delegationBase, wt.Path)
	if err != nil {
		t.Fatalf("extract relID: %v", err)
	}

	// Prune it.
	result, err := PruneCodeWorktree(ctx, repo, relID)
	if err != nil {
		t.Fatalf("PruneCodeWorktree failed: %v", err)
	}
	if !result.Removed {
		t.Errorf("PruneCodeWorktree should report removed=true for existing worktree")
	}

	// Verify it's gone from the list.
	list, err = ListCodeWorktrees(context.Background(), repo)
	if err != nil {
		t.Fatalf("ListCodeWorktrees failed: %v", err)
	}
	if len(list) != 0 {
		t.Errorf("after prune: ListCodeWorktrees returned %d, want 0", len(list))
	}

	// Verify the path no longer exists.
	if _, err := os.Stat(wt.Path); !os.IsNotExist(err) {
		t.Errorf("worktree path still exists after prune")
	}
}

func TestPruneCodeWorktree_ToleratesMissing(t *testing.T) {
	ctx := context.Background()
	repo := setupTestRepo(t)

	// Attempt to prune a non-existent worktree (should not error).
	// Use a relID path structure (hash/branch/agentid).
	result, err := PruneCodeWorktree(ctx, repo, "abcd1234/main/nonexistent")
	if err != nil {
		t.Errorf("PruneCodeWorktree should tolerate missing worktree, got error: %v", err)
	}
	if result.Removed {
		t.Errorf("PruneCodeWorktree should report removed=false for non-existent worktree")
	}
}

func TestPruneCodeWorktree_RefusesForeignWorktree(t *testing.T) {
	ctx := context.Background()
	repo := setupTestRepo(t)

	// Create a foreign (non-delegation) worktree under .steiner/worktrees.
	foreignPath := filepath.Join(repo, ".steiner", "worktrees", "foreign-run")
	if err := os.MkdirAll(foreignPath, 0o755); err != nil {
		t.Fatalf("create foreign worktree dir: %v", err)
	}
	runCmd(t, repo, "git", "worktree", "add", "-b", "oneshot-run-1", foreignPath, "HEAD")

	// Attempt to prune it by directory name should fail.
	result, err := PruneCodeWorktree(ctx, repo, "foreign-run")
	if err == nil {
		t.Fatalf("PruneCodeWorktree should refuse foreign worktree, got nil error")
	}
	if !errors.Is(err, ErrWorktreeNotDelegation) {
		t.Errorf("expected ErrWorktreeNotDelegation, got: %v", err)
	}
	if result.Removed {
		t.Errorf("PruneCodeWorktree should report removed=false when refusing foreign worktree")
	}

	// Verify the foreign worktree's directory still exists.
	if _, err := os.Stat(foreignPath); err != nil {
		t.Errorf("foreign worktree directory should still exist after refused prune: %v", err)
	}

	// Verify it's still in git worktree list (not in delegation list).
	list, err := ListCodeWorktrees(context.Background(), repo)
	if err != nil {
		t.Fatalf("ListCodeWorktrees failed: %v", err)
	}
	// Should not appear in delegation list.
	for _, wt := range list {
		if strings.Contains(wt.Path, "foreign-run") {
			t.Errorf("foreign worktree should not appear in ListCodeWorktrees")
		}
	}
}

func TestPruneAllCodeWorktrees_RemovesAll(t *testing.T) {
	ctx := context.Background()
	repo := setupTestRepo(t)

	// Register three worktrees; prune-all, not provisioning, is the subject.
	const n = 3
	for i := 0; i < n; i++ {
		plantWorktree(t, repo, fmt.Sprintf("prune-all-agent-%d", i))
	}

	// Verify they all exist.
	list, err := ListCodeWorktrees(context.Background(), repo)
	if err != nil {
		t.Fatalf("ListCodeWorktrees failed: %v", err)
	}
	if len(list) != n {
		t.Errorf("before prune-all: got %d worktrees, want %d", len(list), n)
	}

	// Prune all.
	result, err := PruneAllCodeWorktrees(ctx, repo)
	if err != nil {
		t.Fatalf("PruneAllCodeWorktrees failed: %v", err)
	}
	if result.Removed != n {
		t.Errorf("PruneAllCodeWorktrees returned removedCount=%d, want %d", result.Removed, n)
	}

	// Verify all are gone.
	list, err = ListCodeWorktrees(context.Background(), repo)
	if err != nil {
		t.Fatalf("ListCodeWorktrees failed: %v", err)
	}
	if len(list) != 0 {
		t.Errorf("after prune-all: got %d worktrees, want 0", len(list))
	}

	// Verify git worktree list in the source repo is clean: exactly one
	// remaining entry, and it is the main worktree at repo.
	allWorktrees := runCmdOutput(t, repo, "git", "worktree", "list")
	var remainingPaths []string
	for _, line := range strings.Split(allWorktrees, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		fields := strings.Fields(line)
		remainingPaths = append(remainingPaths, fields[0])
	}
	if len(remainingPaths) != 1 {
		t.Fatalf("remaining worktree paths = %v, want exactly [%s]", remainingPaths, repo)
	}
	// git reports worktree paths with forward slashes on every platform.
	root, err := worktreeRoot(repo)
	if err != nil {
		t.Fatalf("resolve worktree root: %v", err)
	}
	if filepath.FromSlash(remainingPaths[0]) != root {
		t.Errorf("remaining worktree path = %q, want %q", remainingPaths[0], root)
	}
}

func TestPruneAllCodeWorktrees_WithForeignWorktreePresent(t *testing.T) {
	ctx := context.Background()
	repo := setupTestRepo(t)

	// Register two delegation worktrees.
	plantWorktree(t, repo, "delegate-1")
	plantWorktree(t, repo, "delegate-2")

	// Create a foreign worktree under .steiner/worktrees.
	foreignPath := filepath.Join(repo, ".steiner", "worktrees", "oneshot-run-foreign")
	if err := os.MkdirAll(foreignPath, 0o755); err != nil {
		t.Fatalf("create foreign worktree dir: %v", err)
	}
	runCmd(t, repo, "git", "worktree", "add", "-b", "oneshot-run-1", foreignPath, "HEAD")

	// Verify initial state: 2 delegation + 1 foreign.
	list, err := ListCodeWorktrees(context.Background(), repo)
	if err != nil {
		t.Fatalf("ListCodeWorktrees failed: %v", err)
	}
	if len(list) != 2 {
		t.Errorf("before prune-all: expected 2 delegation worktrees, got %d", len(list))
	}

	// Prune all delegation worktrees.
	result, err := PruneAllCodeWorktrees(ctx, repo)
	if err != nil {
		t.Fatalf("PruneAllCodeWorktrees failed: %v", err)
	}
	if result.Removed != 2 {
		t.Errorf("PruneAllCodeWorktrees returned removedCount=%d, want 2", result.Removed)
	}

	// Verify delegation worktrees are gone.
	list, err = ListCodeWorktrees(context.Background(), repo)
	if err != nil {
		t.Fatalf("ListCodeWorktrees failed: %v", err)
	}
	if len(list) != 0 {
		t.Errorf("after prune-all: expected 0 delegation worktrees, got %d", len(list))
	}

	// Verify the foreign worktree still exists.
	if _, err := os.Stat(foreignPath); err != nil {
		t.Errorf("foreign worktree directory should survive prune-all: %v", err)
	}
}

func TestPruneAllCodeWorktrees_SkipsForeignWorktreeInDelegationPath(t *testing.T) {
	ctx := context.Background()
	repo := setupTestRepo(t)

	// Register two delegation worktrees.
	plantWorktree(t, repo, "good-agent-1")
	plantWorktree(t, repo, "good-agent-2")

	// Create a foreign (non-delegation) worktree under .steiner/worktrees.
	foreignPath := filepath.Join(repo, ".steiner", "worktrees", "foreign-oneshot")
	if err := os.MkdirAll(foreignPath, 0o755); err != nil {
		t.Fatalf("create foreign worktree dir: %v", err)
	}
	runCmd(t, repo, "git", "worktree", "add", "-b", "oneshot-run-1", foreignPath, "HEAD")

	// Verify we have 2 delegation + 1 foreign in the list initially.
	beforeList, err := listWorktreeEntriesHost(context.Background(), repo, HostGitOptions{})
	if err != nil {
		t.Fatalf("list git worktree entries: %v", err)
	}
	delegationCount := 0
	foreignFound := false
	delegationBase := delegationBaseForTest(t, repo)
	for _, entry := range beforeList {
		if strings.HasPrefix(entry.Path, delegationBase) {
			if strings.HasPrefix(entry.Branch, "delegate/") {
				delegationCount++
			} else if strings.Contains(entry.Path, "foreign-oneshot") {
				foreignFound = true
			}
		}
	}
	if delegationCount != 2 {
		t.Errorf("expected 2 delegation worktrees before prune, got %d", delegationCount)
	}
	if !foreignFound {
		t.Fatalf("foreign worktree not found in git list before prune")
	}

	// Prune all delegation worktrees.
	result, err := PruneAllCodeWorktrees(ctx, repo)
	if err != nil {
		t.Fatalf("PruneAllCodeWorktrees failed: %v", err)
	}
	if result.Removed != 2 {
		t.Errorf("PruneAllCodeWorktrees returned removedCount=%d, want 2", result.Removed)
	}

	// Verify all delegation worktrees are gone.
	afterList, err := ListCodeWorktrees(context.Background(), repo)
	if err != nil {
		t.Fatalf("ListCodeWorktrees failed: %v", err)
	}
	if len(afterList) != 0 {
		t.Errorf("after prune-all: expected 0 delegation worktrees, got %d", len(afterList))
	}

	// Verify the foreign worktree's directory still exists.
	if _, err := os.Stat(foreignPath); err != nil {
		t.Errorf("foreign worktree directory should survive prune-all: %v", err)
	}

	// Verify the foreign worktree is still in git list (albeit not in ListCodeWorktrees).
	stillInGit, err := listWorktreeEntriesHost(context.Background(), repo, HostGitOptions{})
	if err != nil {
		t.Fatalf("list git worktree entries after prune: %v", err)
	}
	foreignStillExists := false
	for _, entry := range stillInGit {
		if strings.Contains(entry.Path, "foreign-oneshot") {
			foreignStillExists = true
			break
		}
	}
	if !foreignStillExists {
		t.Errorf("foreign worktree should still be in git list after prune-all")
	}
}

func TestProvisionCodeWorktree_CollisionFix(t *testing.T) {
	ctx := context.Background()
	repo := setupTestRepo(t)

	// Provision a worktree with agentID "child-1" in the first "process".
	wt1, err := ProvisionCodeWorktree(ctx, repo, "child-1")
	if err != nil {
		t.Fatalf("first ProvisionCodeWorktree failed: %v", err)
	}

	// Verify it's in the list.
	list1, err := ListCodeWorktrees(context.Background(), repo)
	if err != nil {
		t.Fatalf("ListCodeWorktrees after first provision failed: %v", err)
	}
	if len(list1) != 1 {
		t.Fatalf("expected 1 worktree after first provision, got %d", len(list1))
	}
	firstPath := list1[0].Path
	firstBranch := list1[0].Branch

	// Extract relID and prune it.
	delegationBase := filepath.Join(repo, ".steiner", "worktrees")
	relID1, err := filepath.Rel(delegationBase, wt1.Path)
	if err != nil {
		t.Fatalf("extract relID: %v", err)
	}

	result, err := PruneCodeWorktree(ctx, repo, relID1)
	if err != nil {
		t.Fatalf("PruneCodeWorktree failed: %v", err)
	}
	if !result.Removed {
		t.Errorf("PruneCodeWorktree should report removed=true for existing worktree")
	}

	// Verify it's gone.
	list, err := ListCodeWorktrees(context.Background(), repo)
	if err != nil {
		t.Fatalf("ListCodeWorktrees after prune failed: %v", err)
	}
	if len(list) != 0 {
		t.Fatalf("expected 0 worktrees after prune, got %d", len(list))
	}

	// Simulate a new process by resetting the process hash.
	resetProcessHashForTesting()

	// Provision a worktree with the same agentID "child-1" in the "new process".
	// This should succeed without collision because the process hash is different.
	_, err = ProvisionCodeWorktree(ctx, repo, "child-1")
	if err != nil {
		t.Fatalf("second ProvisionCodeWorktree failed (this was the bug): %v", err)
	}

	// Verify it's in the list.
	list2, err := ListCodeWorktrees(context.Background(), repo)
	if err != nil {
		t.Fatalf("ListCodeWorktrees after second provision failed: %v", err)
	}
	if len(list2) != 1 {
		t.Fatalf("expected 1 worktree after second provision, got %d", len(list2))
	}
	secondPath := list2[0].Path
	secondBranch := list2[0].Branch

	// Verify the paths are different (different process hashes mean different paths).
	if firstPath == secondPath {
		t.Errorf("paths should be different due to different process hashes: %s == %s", firstPath, secondPath)
	}

	// Verify the branches are different (different process hashes mean different branches).
	if firstBranch == secondBranch {
		t.Errorf("branches should be different due to different process hashes: %s == %s", firstBranch, secondBranch)
	}

	// Both should start with "delegate/".
	if !strings.HasPrefix(firstBranch, "delegate/") {
		t.Errorf("first branch should start with 'delegate/': %s", firstBranch)
	}
	if !strings.HasPrefix(secondBranch, "delegate/") {
		t.Errorf("second branch should start with 'delegate/': %s", secondBranch)
	}
}

// worktreeSequenceFromLeaf parses the provisioning sequence out of a
// provisioned worktree path's leaf, which is <agentID>-wt-<sequence>.
func worktreeSequenceFromLeaf(t *testing.T, worktreePath, agentID string) uint64 {
	t.Helper()
	leaf := filepath.Base(worktreePath)
	digits, ok := strings.CutPrefix(leaf, agentID+"-wt-")
	if !ok {
		t.Fatalf("worktree leaf %q does not carry the %q sequence", leaf, agentID)
	}
	sequence, err := strconv.ParseUint(digits, 10, 64)
	if err != nil || sequence == 0 {
		t.Fatalf("worktree leaf %q sequence %q is not a positive decimal value", leaf, digits)
	}
	return sequence
}

// TestProvisionCodeWorktree_DuplicatePublicIDKeepsDistinctWorktrees proves two
// conversations that mint the same public agent ID in one process get separate
// kept worktrees and branches, while a worktree in the older bare-ID layout
// still lists and survives a prune addressed at the newer one.
func TestProvisionCodeWorktree_DuplicatePublicIDKeepsDistinctWorktrees(t *testing.T) {
	ctx := context.Background()
	repo := setupTestRepo(t)

	// Older layout: the leaf is the bare agent ID.
	old := plantWorktree(t, repo, "child-1")

	first, err := ProvisionCodeWorktree(ctx, repo, "child-1")
	if err != nil {
		t.Fatalf("first provision: %v", err)
	}
	firstDirty := filepath.Join(first.Path, "first.txt")
	if err := os.WriteFile(firstDirty, []byte("first work"), 0o644); err != nil {
		t.Fatalf("write first worktree file: %v", err)
	}

	second, err := ProvisionCodeWorktree(ctx, repo, "child-1")
	if err != nil {
		t.Fatalf("second provision: %v", err)
	}
	secondDirty := filepath.Join(second.Path, "second.txt")
	if err := os.WriteFile(secondDirty, []byte("second work"), 0o644); err != nil {
		t.Fatalf("write second worktree file: %v", err)
	}

	if first.Path == second.Path || first.Branch == second.Branch {
		t.Fatalf("duplicate public ID reused a worktree: %+v vs %+v", first, second)
	}
	firstSeq := worktreeSequenceFromLeaf(t, first.Path, "child-1")
	secondSeq := worktreeSequenceFromLeaf(t, second.Path, "child-1")
	if firstSeq >= secondSeq {
		t.Errorf("worktree sequences %d then %d are not increasing", firstSeq, secondSeq)
	}

	list, err := ListCodeWorktrees(ctx, repo)
	if err != nil {
		t.Fatalf("ListCodeWorktrees failed: %v", err)
	}
	if len(list) != 3 {
		t.Fatalf("list returned %d worktrees, want 3: %+v", len(list), list)
	}

	relFirst, err := filepath.Rel(delegationBaseForTest(t, repo), first.Path)
	if err != nil {
		t.Fatalf("derive first worktree ID: %v", err)
	}
	result, err := PruneCodeWorktree(ctx, repo, relFirst)
	if err != nil {
		t.Fatalf("prune first worktree: %v", err)
	}
	if !result.Removed {
		t.Fatalf("prune of %s reported removed=false", relFirst)
	}

	if _, err := os.Stat(first.Path); !os.IsNotExist(err) {
		t.Errorf("pruned worktree path remains: stat error = %v", err)
	}
	if got, err := os.ReadFile(secondDirty); err != nil || string(got) != "second work" {
		t.Errorf("sibling worktree was clobbered: got %q, error %v", got, err)
	}
	if _, err := os.Stat(old.Path); err != nil {
		t.Errorf("older-layout worktree was removed: %v", err)
	}

	list, err = ListCodeWorktrees(ctx, repo)
	if err != nil {
		t.Fatalf("ListCodeWorktrees after prune failed: %v", err)
	}
	if len(list) != 2 {
		t.Fatalf("list after prune returned %d worktrees, want 2: %+v", len(list), list)
	}
}

// TestProvisionCodeWorktree_SequenceExhaustionFails proves a spent worktree
// sequence fails provisioning instead of wrapping and reissuing a leaf.
func TestProvisionCodeWorktree_SequenceExhaustionFails(t *testing.T) {
	ctx := context.Background()
	repo := setupTestRepo(t)
	original := worktreeSeq.Load()
	worktreeSeq.Store(math.MaxUint64)
	t.Cleanup(func() { worktreeSeq.Store(original) })

	_, err := ProvisionCodeWorktree(ctx, repo, "child-1")
	if !errors.Is(err, ErrWorktreeProvisioning) {
		t.Fatalf("provision error = %v, want ErrWorktreeProvisioning", err)
	}
	if !errors.Is(err, errWorktreeSequenceExhausted) {
		t.Fatalf("provision error = %v, want errWorktreeSequenceExhausted", err)
	}

	list, err := ListCodeWorktrees(ctx, repo)
	if err != nil {
		t.Fatalf("ListCodeWorktrees failed: %v", err)
	}
	if len(list) != 0 {
		t.Errorf("exhausted provisioning created %d worktrees: %+v", len(list), list)
	}
}

func TestProvisionCodeWorktree_SameBranchDifferentAgents(t *testing.T) {
	ctx := context.Background()
	repo := setupTestRepo(t)

	// Provision two worktrees with different agentIDs in the same process (same hash, same branch).
	wt1, err := ProvisionCodeWorktree(ctx, repo, "agent-1")
	if err != nil {
		t.Fatalf("first ProvisionCodeWorktree failed: %v", err)
	}

	wt2, err := ProvisionCodeWorktree(ctx, repo, "agent-2")
	if err != nil {
		t.Fatalf("second ProvisionCodeWorktree failed: %v", err)
	}

	// Verify both are in the list.
	list, err := ListCodeWorktrees(context.Background(), repo)
	if err != nil {
		t.Fatalf("ListCodeWorktrees failed: %v", err)
	}
	if len(list) != 2 {
		t.Fatalf("expected 2 worktrees, got %d", len(list))
	}

	// Verify they have different paths (nested under same hash/branch but different agentID).
	if wt1.Path == wt2.Path {
		t.Errorf("worktree paths should be different: %s == %s", wt1.Path, wt2.Path)
	}

	// Verify they have different branches.
	if wt1.Branch == wt2.Branch {
		t.Errorf("worktree branches should be different: %s == %s", wt1.Branch, wt2.Branch)
	}

	// Both should be under the same hash/branch prefix (same process, same parent branch).
	// Extract the process hash and branch from the paths.
	// wt1.Path is like: <projectRoot>/.steiner/worktrees/<hash>/<branch>/agent-1
	// wt2.Path is like: <projectRoot>/.steiner/worktrees/<hash>/<branch>/agent-2
	rel1, _ := filepath.Rel(filepath.Join(repo, ".steiner", "worktrees"), wt1.Path)
	rel2, _ := filepath.Rel(filepath.Join(repo, ".steiner", "worktrees"), wt2.Path)

	// Both should have the same prefix (hash/branch), differing only in agentID.
	rel1Prefix := filepath.Dir(rel1)
	rel2Prefix := filepath.Dir(rel2)
	if rel1Prefix != rel2Prefix {
		t.Errorf("siblings should share hash/branch prefix: %s != %s", rel1Prefix, rel2Prefix)
	}
}

func TestSanitizeBranchName(t *testing.T) {
	tests := []struct {
		name     string
		input    string
		expected string
	}{
		{
			name:     "normal clean branch name",
			input:    "main",
			expected: "main",
		},
		{
			name:     "branch with spaces",
			input:    "feature branch name",
			expected: "feature_branch_name",
		},
		{
			name:     "branch with problematic characters",
			input:    "feat~issue^1:special?chars",
			expected: "feat_issue_1_special_chars",
		},
		{
			name:     "branch with square brackets",
			input:    "feature[abc]",
			expected: "feature_abc_",
		},
		{
			name:     "branch with asterisk",
			input:    "release*1.0",
			expected: "release_1.0",
		},
		{
			name:     "branch with consecutive slashes",
			input:    "feature//nested//branch",
			expected: "feature/nested/branch",
		},
		{
			name:     "branch with leading slashes",
			input:    "/leading/branch",
			expected: "leading/branch",
		},
		{
			name:     "branch with trailing slashes",
			input:    "trailing/branch/",
			expected: "trailing/branch",
		},
		{
			name:     "branch with double dots",
			input:    "feature..issue",
			expected: "feature_issue",
		},
		{
			name:     "branch with .lock suffix",
			input:    "feature.lock",
			expected: "feature",
		},
		{
			name:     "branch with nested slashes and spaces",
			input:    "feature / nested  branch",
			expected: "feature_/_nested__branch",
		},
		{
			name:     "detached (HEAD literal)",
			input:    "HEAD",
			expected: "HEAD",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := sanitizeBranchName(tt.input)
			if got != tt.expected {
				t.Errorf("sanitizeBranchName(%q) = %q, want %q", tt.input, got, tt.expected)
			}
		})
	}
}

func TestProvisionCodeWorktree_DetachedHead(t *testing.T) {
	ctx := context.Background()
	repo := setupTestRepo(t)

	// Get the current HEAD commit hash to detach to.
	currentHeadCommit := runCmdOutput(t, repo, "git", "rev-parse", "HEAD")
	currentHeadCommit = strings.TrimSpace(currentHeadCommit)

	// Detach HEAD by checking out the commit directly.
	runCmd(t, repo, "git", "checkout", currentHeadCommit)

	// Verify HEAD is detached.
	branchOutput := runCmdOutput(t, repo, "git", "rev-parse", "--abbrev-ref", "HEAD")
	if strings.TrimSpace(branchOutput) != "HEAD" {
		t.Fatalf("HEAD should be detached, got: %s", branchOutput)
	}

	// Provision a worktree with detached HEAD.
	wt, err := ProvisionCodeWorktree(ctx, repo, "detached-agent")
	if err != nil {
		t.Fatalf("ProvisionCodeWorktree with detached HEAD failed: %v", err)
	}

	// Verify the worktree's path contains "detached" as the branch-name segment.
	// Path format: <root>/.steiner/worktrees/<hash>/detached/<agentID>
	rel, err := filepath.Rel(delegationBaseForTest(t, repo), wt.Path)
	if err != nil {
		t.Fatalf("extract relative path: %v", err)
	}

	pathParts := strings.Split(rel, string(filepath.Separator))
	if len(pathParts) < 2 {
		t.Fatalf("path has too few parts: %s", rel)
	}

	// The second part (index 1) should be "detached".
	if pathParts[1] != "detached" {
		t.Errorf("expected 'detached' in path segment 1, got %q in path %s", pathParts[1], rel)
	}

	// Verify the worktree's branch includes "detached".
	if !strings.Contains(wt.Branch, "detached") {
		t.Errorf("worktree branch should contain 'detached', got: %s", wt.Branch)
	}

	// Verify the worktree is usable (can run git commands).
	headInWT := runCmdOutput(t, wt.Path, "git", "rev-parse", "HEAD")
	headInWT = strings.TrimSpace(headInWT)
	if headInWT != currentHeadCommit {
		t.Errorf("worktree HEAD commit %q does not match parent %q", headInWT, currentHeadCommit)
	}

	// Verify it's in the delegation list.
	list, err := ListCodeWorktrees(context.Background(), repo)
	if err != nil {
		t.Fatalf("ListCodeWorktrees failed: %v", err)
	}
	found := false
	for _, wt2 := range list {
		if wt2.Path == wt.Path {
			found = true
			break
		}
	}
	if !found {
		t.Errorf("worktree not found in delegation list")
	}
}

func TestPruneCodeWorktree_RejectsPathTraversal(t *testing.T) {
	ctx := context.Background()
	repo := setupTestRepo(t)

	// Create a canary directory outside the repo for testing.
	tmpDir := t.TempDir()
	canaryPath := filepath.Join(tmpDir, "canary-outside-repo")
	if err := os.MkdirAll(canaryPath, 0o755); err != nil {
		t.Fatalf("create canary dir: %v", err)
	}

	// Create a file in the canary directory to verify it's not deleted.
	canaryFile := filepath.Join(canaryPath, "canary.txt")
	if err := os.WriteFile(canaryFile, []byte("canary"), 0o644); err != nil {
		t.Fatalf("write canary file: %v", err)
	}

	// Construct a relID that contains ".." segments to try to escape.
	// If we join this with .steiner/worktrees, it should try to reach outside the repo.
	relID := "../../../" + strings.TrimPrefix(canaryPath, "/")

	// Attempt to prune with the path-traversal relID.
	result, err := PruneCodeWorktree(ctx, repo, relID)
	if err == nil {
		t.Fatalf("PruneCodeWorktree should reject path traversal, got nil error")
	}

	// Verify it's the path-escape error.
	if !errors.Is(err, ErrWorktreePathEscape) {
		t.Errorf("expected ErrWorktreePathEscape, got: %v", err)
	}
	if result.Removed {
		t.Errorf("PruneCodeWorktree should report removed=false when rejecting path traversal")
	}

	// Verify the canary file still exists (not deleted).
	if _, err := os.Stat(canaryFile); err != nil {
		t.Errorf("canary file was deleted by path traversal: %v", err)
	}
}

func TestPruneCodeWorktree_RejectsRelIDWithDotDot(t *testing.T) {
	ctx := context.Background()
	repo := setupTestRepo(t)

	// Use a relID with .. segments that would escape the delegation directory.
	relID := "../../parent-dir-escape"

	// Attempt to prune with the escaping relID.
	result, err := PruneCodeWorktree(ctx, repo, relID)
	if err == nil {
		t.Fatalf("PruneCodeWorktree should reject relID with .., got nil error")
	}

	// Verify it's the path-escape error.
	if !errors.Is(err, ErrWorktreePathEscape) {
		t.Errorf("expected ErrWorktreePathEscape, got: %v", err)
	}
	if result.Removed {
		t.Errorf("PruneCodeWorktree should report removed=false when rejecting relID with ..")
	}
}

func TestPruneCodeWorktree_DeletesBranch(t *testing.T) {
	ctx := context.Background()
	repo := setupTestRepo(t)

	// Register a worktree; pruning, not provisioning, is the subject.
	wt := plantWorktree(t, repo, "branch-deletion-test")

	// Extract the relID and branch name for verification.
	delegationBase := filepath.Join(repo, ".steiner", "worktrees")
	relID, err := filepath.Rel(delegationBase, wt.Path)
	if err != nil {
		t.Fatalf("extract relID: %v", err)
	}
	branchName := wt.Branch

	// Verify the branch exists before pruning.
	branchListOutput := runCmdOutput(t, repo, "git", "branch", "--list", branchName)
	if !strings.Contains(branchListOutput, branchName) {
		t.Errorf("branch %q should exist before prune, got: %q", branchName, branchListOutput)
	}

	// Prune the worktree.
	result, err := PruneCodeWorktree(ctx, repo, relID)
	if err != nil {
		t.Fatalf("PruneCodeWorktree failed: %v", err)
	}
	if !result.Removed {
		t.Errorf("PruneCodeWorktree should report removed=true for existing worktree")
	}

	// Verify the branch is gone after pruning.
	branchListOutput = runCmdOutput(t, repo, "git", "branch", "--list", branchName)
	if strings.TrimSpace(branchListOutput) != "" {
		t.Errorf("branch %q should not exist after prune, got: %q", branchName, branchListOutput)
	}
}

func TestPruneCodeWorktree_DeletesBranchDespiteCleanupFailure(t *testing.T) {
	ctx := context.Background()
	repo := setupTestRepo(t)

	// Register a worktree; pruning, not provisioning, is the subject.
	wt := plantWorktree(t, repo, "cleanup-failure-test")

	// Extract the relID and branch name for verification.
	delegationBase := filepath.Join(repo, ".steiner", "worktrees")
	relID, err := filepath.Rel(delegationBase, wt.Path)
	if err != nil {
		t.Fatalf("extract relID: %v", err)
	}
	branchName := wt.Branch

	// Inject a stale-checkout removal failure to exercise post-removal cleanup.
	originalRemoveAll := removeAll
	t.Cleanup(func() { removeAll = originalRemoveAll })
	removeAll = func(string) error { return errors.New("injected removeAll failure") }

	result, err := PruneCodeWorktree(ctx, repo, relID)
	if !result.Removed {
		t.Errorf("PruneCodeWorktree should report removed=true after successful git worktree removal")
	}
	if err == nil {
		t.Fatalf("PruneCodeWorktree should return the cleanup failure")
	}
	if !strings.Contains(err.Error(), "injected removeAll failure") {
		t.Errorf("cleanup error should surface injected failure, got: %v", err)
	}

	// Branch deletion must still have been attempted despite the cleanup failure.
	branchListOutput := runCmdOutput(t, repo, "git", "branch", "--list", branchName)
	if strings.TrimSpace(branchListOutput) != "" {
		t.Errorf("branch %q should be deleted despite cleanup failure, got: %q", branchName, branchListOutput)
	}
}

// TestWorktreeBaseReportsBareResolutionError pins the contract the worktrees
// CLI relies on: WorktreeBase returns the resolution failure unwrapped, so the
// caller reports it in its own terms instead of nesting a second
// "resolve worktree root" prefix, while worktreeRoot keeps that prefix around
// the same failure.
func TestWorktreeBaseReportsBareResolutionError(t *testing.T) {
	loop := filepath.Join(t.TempDir(), "loop")
	mustWorktreeSymlink(t, loop, loop)

	// Resolve the expected cause independently. Each call wraps a fresh
	// filesystem failure in a new error value, so compare messages rather than
	// error identity.
	_, cause := tool.ResolvePathWithMissing(loop)
	if cause == nil {
		t.Fatal("ResolvePathWithMissing on a symlink loop returned no error")
	}

	base, err := WorktreeBase(loop)
	if err == nil {
		t.Fatal("WorktreeBase on a symlink loop returned no error")
	}
	if base != "" {
		t.Errorf("WorktreeBase base = %q alongside an error, want empty", base)
	}
	if got, want := err.Error(), cause.Error(); got != want {
		t.Errorf("WorktreeBase error = %q, want the bare cause %q", got, want)
	}

	const prefix = "resolve worktree root: "
	root, err := worktreeRoot(loop)
	if err == nil {
		t.Fatal("worktreeRoot on a symlink loop returned no error")
	}
	if root != "" {
		t.Errorf("worktreeRoot = %q alongside an error, want empty", root)
	}
	if got, want := err.Error(), prefix+cause.Error(); got != want {
		t.Errorf("worktreeRoot error = %q, want %q", got, want)
	}
	wrapped := errors.Unwrap(err)
	if wrapped == nil {
		t.Fatal("worktreeRoot error wraps no cause")
	}
	if got, want := wrapped.Error(), cause.Error(); got != want {
		t.Errorf("worktreeRoot wrapped cause = %q, want %q", got, want)
	}
}

// Helper functions.

// delegationBaseForTest returns the canonical .steiner/worktrees directory for
// repo, the spelling Git reports for registered worktrees. Tests that derive a
// worktree ID must use it rather than repo's own spelling, which may be an 8.3
// short or aliased form. It resolves symlinks independently of production
// worktreeRoot so these tests do not compare production code with itself.
func delegationBaseForTest(t *testing.T, repo string) string {
	t.Helper()
	abs, err := filepath.Abs(repo)
	if err != nil {
		t.Fatalf("resolve worktree root: %v", err)
	}
	resolved, err := filepath.EvalSymlinks(abs)
	if err != nil {
		t.Fatalf("resolve worktree root symlinks: %v", err)
	}
	return filepath.Join(resolved, ".steiner", "worktrees")
}

// setupTestRepo returns a fresh copy of the seeded fixture repository, which
// spares every test the git init/config/add/commit process cost.
func setupTestRepo(t *testing.T) string {
	t.Helper()
	tmpDir := t.TempDir()
	copyFixtureRepo(t, tmpDir)
	return tmpDir
}

func runCmd(t *testing.T, workDir string, args ...string) {
	t.Helper()
	if _, stderr, err := runTestCommand(workDir, nil, args...); err != nil {
		t.Fatalf("command %v failed: %v\nstderr: %s", args, err, stderr)
	}
}

func runCmdOutput(t *testing.T, workDir string, args ...string) string {
	t.Helper()
	stdout, stderr, err := runTestCommand(workDir, nil, args...)
	if err != nil {
		t.Fatalf("command %v failed: %v\nstderr: %s", args, err, stderr)
	}
	return stdout
}

func TestProvisionCodeWorktree_SurvivesConversationReset(t *testing.T) {
	ctx := context.Background()
	repo := setupTestRepo(t)

	// Same public ID on both sides: the worktree sequence, not the child ID
	// sequence, keeps the kept checkout out of the next provision's way.
	first, err := ProvisionCodeWorktree(ctx, repo, "child-1")
	if err != nil {
		t.Fatalf("first provision: %v", err)
	}
	dirty := filepath.Join(first.Path, "work.txt")
	if err := os.WriteFile(dirty, []byte("uncommitted"), 0o644); err != nil {
		t.Fatalf("write dirty file: %v", err)
	}

	second, err := ProvisionCodeWorktree(ctx, repo, "child-1")
	if err != nil {
		t.Fatalf("second provision after reset: %v", err)
	}
	if second.Path == first.Path || second.Branch == first.Branch {
		t.Fatalf("second worktree collides with first: %+v vs %+v", second, first)
	}
	if got, err := os.ReadFile(dirty); err != nil || string(got) != "uncommitted" {
		t.Fatalf("first worktree work was clobbered: %q, %v", got, err)
	}
}

func TestProvisionCodeWorktree_RefusesRegisteredExistingWorktree(t *testing.T) {
	ctx := context.Background()
	repo := setupTestRepo(t)

	first := plantProvisionTarget(t, repo, "dup-agent")
	dirty := filepath.Join(first.Path, "work.txt")
	if err := os.WriteFile(dirty, []byte("keep me"), 0o644); err != nil {
		t.Fatalf("write dirty file: %v", err)
	}

	_, err := ProvisionCodeWorktree(ctx, repo, "dup-agent")
	if !errors.Is(err, ErrWorktreeProvisioning) {
		t.Fatalf("provision over a registered worktree error = %v, want ErrWorktreeProvisioning", err)
	}
	if got, rerr := os.ReadFile(dirty); rerr != nil || string(got) != "keep me" {
		t.Fatalf("existing worktree was clobbered: %q, %v", got, rerr)
	}
}

func TestCommittedDetectsRename(t *testing.T) {
	ctx := context.Background()
	repo := setupTestRepo(t)
	committed := codeRemediationConfigHost(CodeWorktree{Path: repo}, HostGitOptions{}).Committed

	pre := strings.TrimSpace(runCmdOutput(t, repo, "git", "rev-parse", "HEAD"))
	runCmd(t, repo, "git", "mv", "initial.txt", "renamed.txt")

	dirty, err := DirtyPaths(ctx, repo)
	if err != nil {
		t.Fatalf("DirtyPaths: %v", err)
	}
	slices.Sort(dirty)
	if want := []string{"initial.txt", "renamed.txt"}; !slices.Equal(dirty, want) {
		t.Fatalf("DirtyPaths = %v, want %v", dirty, want)
	}

	if ok, err := committed(ctx, pre, dirty); err != nil || ok {
		t.Fatalf("Committed before commit = %v, %v; want false, nil", ok, err)
	}
	runCmd(t, repo, "git", "commit", "-m", "rename")
	if ok, err := committed(ctx, pre, dirty); err != nil || !ok {
		t.Fatalf("Committed after rename commit = %v, %v; want true, nil", ok, err)
	}
}
