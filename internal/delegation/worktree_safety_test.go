package delegation

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func setupSpacedRepo(t *testing.T) string {
	t.Helper()
	root := filepath.Join(t.TempDir(), "Parent Dir")
	if err := os.MkdirAll(root, 0o755); err != nil {
		t.Fatalf("create spaced project root: %v", err)
	}
	return setupTestRepoIn(t, root)
}

// TestSpacedProjectRoot_ListAndProtectedPrune proves porcelain parsing keeps
// paths containing spaces, so listing finds them and the protected-path check
// keeps a dirty worktree while its sibling is pruned.
func TestSpacedProjectRoot_ListAndProtectedPrune(t *testing.T) {
	ctx := context.Background()
	repo := setupSpacedRepo(t)
	t.Cleanup(resetProcessHashForTesting)

	kept, err := ProvisionCodeWorktree(ctx, repo, "spaced-kept")
	if err != nil {
		t.Fatalf("provision protected worktree: %v", err)
	}
	removed, err := ProvisionCodeWorktree(ctx, repo, "spaced-removed")
	if err != nil {
		t.Fatalf("provision removable worktree: %v", err)
	}
	dirty := filepath.Join(kept.Path, "dirty.txt")
	if err := os.WriteFile(dirty, []byte("keep me"), 0o644); err != nil {
		t.Fatalf("write dirty file: %v", err)
	}
	options := HostGitOptions{Env: os.Environ()}

	list, err := ListCodeWorktreesWithHostGit(ctx, repo, options)
	if err != nil {
		t.Fatalf("list worktrees under spaced root: %v", err)
	}
	if len(list) != 2 {
		t.Fatalf("list returned %d worktrees under spaced root, want 2: %+v", len(list), list)
	}
	for _, worktree := range list {
		if !samePath(worktree.Path, kept.Path) && !samePath(worktree.Path, removed.Path) {
			t.Errorf("listed path %q does not match a provisioned worktree", worktree.Path)
		}
	}

	count, err := PruneProcessCodeWorktreesWithHostGit(ctx, repo, options, kept.Path)
	if err != nil {
		t.Fatalf("prune process worktrees: %v", err)
	}
	if count != 1 {
		t.Fatalf("removed count = %d, want 1", count)
	}
	if got, err := os.ReadFile(dirty); err != nil || string(got) != "keep me" {
		t.Fatalf("protected worktree data lost: got %q, error %v", got, err)
	}
	if _, err := os.Stat(removed.Path); !os.IsNotExist(err) {
		t.Errorf("unprotected worktree remains after prune: stat error = %v", err)
	}
}

// TestSpacedProjectRoot_ProvisionRefusesRegisteredWorktree proves the
// registered-worktree guard sees the full spaced path and refuses before
// removing the checkout's uncommitted work.
func TestSpacedProjectRoot_ProvisionRefusesRegisteredWorktree(t *testing.T) {
	ctx := context.Background()
	repo := setupSpacedRepo(t)
	t.Cleanup(resetProcessHashForTesting)

	first, err := ProvisionCodeWorktree(ctx, repo, "spaced-dup")
	if err != nil {
		t.Fatalf("first provision: %v", err)
	}
	dirty := filepath.Join(first.Path, "dirty.txt")
	if err := os.WriteFile(dirty, []byte("keep me"), 0o644); err != nil {
		t.Fatalf("write dirty file: %v", err)
	}

	_, err = ProvisionCodeWorktree(ctx, repo, "spaced-dup")
	if !errors.Is(err, ErrWorktreeProvisioning) {
		t.Fatalf("second provision error = %v, want ErrWorktreeProvisioning", err)
	}
	if !strings.Contains(err.Error(), "refusing to overwrite") {
		t.Errorf("second provision error = %v, want registered-worktree refusal", err)
	}
	if got, rerr := os.ReadFile(dirty); rerr != nil || string(got) != "keep me" {
		t.Fatalf("registered worktree data lost: got %q, error %v", got, rerr)
	}
}

// installNewlineFallbackListing simulates Git older than 2.36, whose -z
// attempt exits 129, and serves newlineOut for the retry.
func installNewlineFallbackListing(t *testing.T, newlineOut string) {
	t.Helper()
	original := worktreeListGitOutput
	t.Cleanup(func() { worktreeListGitOutput = original })
	worktreeListGitOutput = func(ctx context.Context, _ string, _ HostGitOptions, args ...string) (string, error) {
		if slices.Contains(args, "-z") {
			return "", gitExit129Error(ctx, t)
		}
		return newlineOut, nil
	}
}

// newlineWorktreeRecord builds one newline-porcelain record whose HEAD is
// valid but unverified by prune; only path and branch are checked.
func newlineWorktreeRecord(head, worktreePath, branch string) string {
	return "worktree " + filepath.ToSlash(worktreePath) + "\nHEAD " + head +
		"\nbranch refs/heads/" + branch + "\n\n"
}

// TestPruneCodeWorktree_NewlineFallbackRemovesRealWorktree proves a normal
// worktree listed through the legacy newline fallback is still pruned after
// path and branch verification.
func TestPruneCodeWorktree_NewlineFallbackRemovesRealWorktree(t *testing.T) {
	ctx := context.Background()
	repo := setupTestRepo(t)
	t.Cleanup(resetProcessHashForTesting)

	wt, err := ProvisionCodeWorktree(ctx, repo, "fallback-real")
	if err != nil {
		t.Fatalf("provision worktree: %v", err)
	}
	options := HostGitOptions{Env: os.Environ()}
	newlineOut, err := gitOutputHost(ctx, repo, options, "worktree", "list", "--porcelain")
	if err != nil {
		t.Fatalf("read newline porcelain: %v", err)
	}
	installNewlineFallbackListing(t, newlineOut)

	relID, err := filepath.Rel(filepath.Join(repo, ".steiner", "worktrees"), wt.Path)
	if err != nil {
		t.Fatalf("extract relID: %v", err)
	}
	removed, err := PruneCodeWorktreeWithHostGit(ctx, repo, relID, options)
	if err != nil {
		t.Fatalf("prune through newline fallback: %v", err)
	}
	if !removed {
		t.Fatal("prune through newline fallback reported removed=false")
	}
	if _, err := os.Stat(wt.Path); !os.IsNotExist(err) {
		t.Errorf("worktree path still exists after fallback prune: stat error = %v", err)
	}
	if _, err := gitOutputHost(ctx, repo, options, "rev-parse", "--verify", "refs/heads/"+wt.Branch); err == nil {
		t.Errorf("branch %q survived fallback prune", wt.Branch)
	}
}

// TestPruneCodeWorktree_NewlineFallbackBranchMismatchFailsClosed makes the
// fallback listing claim a delegate branch the worktree does not have. Prune
// must verify the branch, fail, and leave the worktree, its uncommitted work,
// and both branches untouched.
func TestPruneCodeWorktree_NewlineFallbackBranchMismatchFailsClosed(t *testing.T) {
	ctx := context.Background()
	repo := setupTestRepo(t)
	t.Cleanup(resetProcessHashForTesting)

	wt, err := ProvisionCodeWorktree(ctx, repo, "fallback-mismatch")
	if err != nil {
		t.Fatalf("provision worktree: %v", err)
	}
	dirty := filepath.Join(wt.Path, "dirty.txt")
	if err := os.WriteFile(dirty, []byte("keep me"), 0o644); err != nil {
		t.Fatalf("write dirty file: %v", err)
	}
	const claimedBranch = "delegate/phantom/wrong"
	runCmd(t, repo, "git", "branch", claimedBranch, "HEAD")
	head := strings.TrimSpace(runCmdOutput(t, repo, "git", "rev-parse", "HEAD"))
	installNewlineFallbackListing(t, newlineWorktreeRecord(head, wt.Path, claimedBranch))

	options := HostGitOptions{Env: os.Environ()}
	relID, err := filepath.Rel(filepath.Join(repo, ".steiner", "worktrees"), wt.Path)
	if err != nil {
		t.Fatalf("extract relID: %v", err)
	}
	removed, err := PruneCodeWorktreeWithHostGit(ctx, repo, relID, options)
	if err == nil {
		t.Fatal("prune accepted a fallback entry whose branch does not match")
	}
	if !strings.Contains(err.Error(), "verify legacy porcelain branch") {
		t.Errorf("prune error = %v, want branch verification failure", err)
	}
	if removed {
		t.Error("prune reported removed=true after failed verification")
	}
	if got, rerr := os.ReadFile(dirty); rerr != nil || string(got) != "keep me" {
		t.Fatalf("uncommitted work lost after failed verification: got %q, error %v", got, rerr)
	}
	for _, branch := range []string{wt.Branch, claimedBranch} {
		if out := runCmdOutput(t, repo, "git", "branch", "--list", branch); !strings.Contains(out, branch) {
			t.Errorf("branch %q was deleted after failed verification; git branch output %q", branch, out)
		}
	}
	if out, lerr := gitOutputHost(ctx, repo, options, "worktree", "list", "--porcelain"); lerr != nil || !strings.Contains(out, filepath.ToSlash(wt.Path)) {
		t.Errorf("worktree no longer registered after failed verification: output %q, error %v", out, lerr)
	}
}

// TestPruneCodeWorktree_NewlineFallbackPhantomPathFailsClosed injects
// fallback records whose paths do not name a verifiable worktree root. Prune
// must fail before removing anything, even when the record claims a delegate
// branch.
func TestPruneCodeWorktree_NewlineFallbackPhantomPathFailsClosed(t *testing.T) {
	ctx := context.Background()
	repo := setupTestRepo(t)
	t.Cleanup(resetProcessHashForTesting)

	bystander, err := ProvisionCodeWorktree(ctx, repo, "fallback-bystander")
	if err != nil {
		t.Fatalf("provision bystander worktree: %v", err)
	}
	dirty := filepath.Join(bystander.Path, "dirty.txt")
	if err := os.WriteFile(dirty, []byte("keep me"), 0o644); err != nil {
		t.Fatalf("write dirty file: %v", err)
	}
	delegationBase := filepath.Join(repo, ".steiner", "worktrees")
	plainDir := filepath.Join(delegationBase, "plain", "not-a-worktree")
	if err := os.MkdirAll(plainDir, 0o755); err != nil {
		t.Fatalf("create plain directory: %v", err)
	}
	plainSentinel := filepath.Join(plainDir, "sentinel.txt")
	if err := os.WriteFile(plainSentinel, []byte("keep me"), 0o644); err != nil {
		t.Fatalf("write plain sentinel: %v", err)
	}
	subDir := filepath.Join(bystander.Path, "not-the-root")
	if err := os.MkdirAll(subDir, 0o755); err != nil {
		t.Fatalf("create subdirectory: %v", err)
	}
	head := strings.TrimSpace(runCmdOutput(t, repo, "git", "rev-parse", "HEAD"))

	cases := []struct {
		name string
		path string
		want string
	}{
		{"missing directory", filepath.Join(delegationBase, "ghost", "missing"), "verify legacy porcelain path"},
		{"plain directory", plainDir, "Git reports top level"},
		{"subdirectory of a worktree", subDir, "Git reports top level"},
	}
	options := HostGitOptions{Env: os.Environ()}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			installNewlineFallbackListing(t, newlineWorktreeRecord(head, tc.path, "delegate/phantom/agent"))
			relID, err := filepath.Rel(delegationBase, tc.path)
			if err != nil {
				t.Fatalf("extract relID: %v", err)
			}
			removed, err := PruneCodeWorktreeWithHostGit(ctx, repo, relID, options)
			if err == nil {
				t.Fatalf("prune accepted phantom fallback path %q", tc.path)
			}
			if !strings.Contains(err.Error(), tc.want) {
				t.Errorf("prune error = %v, want %q", err, tc.want)
			}
			if removed {
				t.Error("prune reported removed=true for a phantom path")
			}
		})
	}

	if _, err := os.Stat(plainSentinel); err != nil {
		t.Errorf("plain directory was deleted by phantom prune: %v", err)
	}
	if _, err := os.Stat(subDir); err != nil {
		t.Errorf("subdirectory was deleted by phantom prune: %v", err)
	}
	if got, err := os.ReadFile(dirty); err != nil || string(got) != "keep me" {
		t.Fatalf("bystander worktree data lost: got %q, error %v", got, err)
	}
	if _, err := gitOutputHost(ctx, repo, options, "rev-parse", "--verify", "refs/heads/"+bystander.Branch); err != nil {
		t.Errorf("bystander branch %q lost after phantom prune: %v", bystander.Branch, err)
	}
}

// TestPruneCodeWorktree_NewlineFallbackUnregisteredRepoFailsClosed covers a
// phantom entry whose truncated path is a separate repository on the listed
// delegate branch. Verification sees the right top level and branch, but Git
// reports the path is not a working tree of the project; prune must stop
// before RemoveAll and branch deletion.
func TestPruneCodeWorktree_NewlineFallbackUnregisteredRepoFailsClosed(t *testing.T) {
	ctx := context.Background()
	repo := setupTestRepo(t)
	t.Cleanup(resetProcessHashForTesting)

	delegationBase := filepath.Join(repo, ".steiner", "worktrees")
	phantomPath := filepath.Join(delegationBase, "phantom", "agent")
	if err := os.MkdirAll(phantomPath, 0o755); err != nil {
		t.Fatalf("create phantom repository: %v", err)
	}
	runCmd(t, phantomPath, "git", "init")
	runCmd(t, phantomPath, "git", "config", "user.email", "test@example.com")
	runCmd(t, phantomPath, "git", "config", "user.name", "Test User")
	if err := os.WriteFile(filepath.Join(phantomPath, "base.txt"), []byte("base"), 0o644); err != nil {
		t.Fatalf("write phantom base file: %v", err)
	}
	runCmd(t, phantomPath, "git", "add", "base.txt")
	runCmd(t, phantomPath, "git", "commit", "-m", "phantom base")
	const branch = "delegate/phantom/agent"
	runCmd(t, phantomPath, "git", "checkout", "-b", branch)
	sentinel := filepath.Join(phantomPath, "sentinel.txt")
	if err := os.WriteFile(sentinel, []byte("keep me"), 0o644); err != nil {
		t.Fatalf("write phantom sentinel: %v", err)
	}
	runCmd(t, repo, "git", "branch", branch, "HEAD")

	head := strings.TrimSpace(runCmdOutput(t, repo, "git", "rev-parse", "HEAD"))
	installNewlineFallbackListing(t, newlineWorktreeRecord(head, phantomPath, branch))

	options := HostGitOptions{Env: os.Environ()}
	relID, err := filepath.Rel(delegationBase, phantomPath)
	if err != nil {
		t.Fatalf("extract relID: %v", err)
	}
	removed, err := PruneCodeWorktreeWithHostGit(ctx, repo, relID, options)
	if err == nil {
		t.Fatal("prune accepted a fallback entry Git did not register as a worktree")
	}
	if !strings.Contains(err.Error(), "not a working tree") {
		t.Errorf("prune error = %v, want git worktree remove failure", err)
	}
	if removed {
		t.Error("prune reported removed=true after a failed git worktree remove")
	}
	if got, rerr := os.ReadFile(sentinel); rerr != nil || string(got) != "keep me" {
		t.Fatalf("phantom repository data lost: got %q, error %v", got, rerr)
	}
	if out := runCmdOutput(t, repo, "git", "branch", "--list", branch); !strings.Contains(out, branch) {
		t.Errorf("branch %q was deleted after a failed git worktree remove; git branch output %q", branch, out)
	}
}

// setupPruneBaseRepo registers a delegate/ worktree at the delegation base
// directory itself and provisions a nested sibling worktree. Both checkouts
// get an uncommitted file, so a prune that targets the base is detectable.
func setupPruneBaseRepo(t *testing.T) (repo, base, sibling, baseDirty, siblingDirty string) {
	t.Helper()
	repo = setupTestRepo(t)
	base = delegationBaseForTest(t, repo)
	if err := os.MkdirAll(base, 0o755); err != nil {
		t.Fatalf("create delegation base: %v", err)
	}
	runCmd(t, repo, "git", "worktree", "add", "-b", "delegate/base/agent", base, "HEAD")

	siblingWorktree, err := ProvisionCodeWorktree(context.Background(), repo, "prune-base-sibling")
	if err != nil {
		t.Fatalf("provision sibling worktree: %v", err)
	}
	baseDirty = filepath.Join(base, "base-uncommitted.txt")
	siblingDirty = filepath.Join(siblingWorktree.Path, "sibling-uncommitted.txt")
	for _, path := range []string{baseDirty, siblingDirty} {
		if err := os.WriteFile(path, []byte("keep me"), 0o644); err != nil {
			t.Fatalf("write %s: %v", path, err)
		}
	}
	return repo, base, siblingWorktree.Path, baseDirty, siblingDirty
}

// TestPruneBase_RefusesDelegationBase proves an ID that resolves to the
// delegation base itself is refused, whatever spelling produced it, so the
// sibling worktree and its uncommitted file survive.
func TestPruneBase_RefusesDelegationBase(t *testing.T) {
	ctx := context.Background()
	repo, base, sibling, _, siblingDirty := setupPruneBaseRepo(t)
	t.Cleanup(resetProcessHashForTesting)

	cases := []struct {
		name  string
		relID string
		want  string
	}{
		{"dot", ".", "is the delegation base"},
		{"parent worktrees", ".." + string(filepath.Separator) + "worktrees", "is the delegation base"},
		{"escape", ".." + string(filepath.Separator) + "..", "escapes the delegation worktrees directory"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			removed, err := PruneCodeWorktree(ctx, repo, tc.relID)
			if !errors.Is(err, ErrWorktreePathEscape) {
				t.Fatalf("prune %q error = %v, want ErrWorktreePathEscape", tc.relID, err)
			}
			if !strings.Contains(err.Error(), tc.want) {
				t.Errorf("prune %q error = %v, want %q", tc.relID, err, tc.want)
			}
			if removed {
				t.Errorf("prune %q reported removed=true", tc.relID)
			}
			if _, err := os.Stat(base); err != nil {
				t.Errorf("delegation base lost after prune %q: %v", tc.relID, err)
			}
			if _, err := os.Stat(sibling); err != nil {
				t.Errorf("sibling worktree lost after prune %q: %v", tc.relID, err)
			}
			if got, err := os.ReadFile(siblingDirty); err != nil || string(got) != "keep me" {
				t.Errorf("sibling uncommitted file lost after prune %q: got %q, error %v", tc.relID, got, err)
			}
		})
	}

	if out := runCmdOutput(t, repo, "git", "branch", "--list", "delegate/base/agent"); !strings.Contains(out, "delegate/base/agent") {
		t.Errorf("base branch was deleted: git branch output %q", out)
	}
}

// TestPruneBase_PruneAllLeavesDelegationBase proves the prune-all sweep neither
// lists nor removes a worktree registered at the delegation base, while still
// pruning its siblings.
func TestPruneBase_PruneAllLeavesDelegationBase(t *testing.T) {
	ctx := context.Background()
	repo, base, sibling, baseDirty, _ := setupPruneBaseRepo(t)
	t.Cleanup(resetProcessHashForTesting)

	listed, err := ListCodeWorktrees(ctx, repo)
	if err != nil {
		t.Fatalf("list worktrees: %v", err)
	}
	for _, worktree := range listed {
		if samePath(worktree.Path, base) {
			t.Errorf("ListCodeWorktrees listed the delegation base %q", base)
		}
	}

	count, err := PruneAllCodeWorktrees(ctx, repo)
	if err != nil {
		t.Fatalf("prune all worktrees: %v", err)
	}
	if count != 1 {
		t.Errorf("removed count = %d, want 1", count)
	}
	if _, err := os.Stat(sibling); !os.IsNotExist(err) {
		t.Errorf("sibling worktree remains after prune-all: stat error = %v", err)
	}
	if got, err := os.ReadFile(baseDirty); err != nil || string(got) != "keep me" {
		t.Errorf("base worktree uncommitted file lost: got %q, error %v", got, err)
	}
}

// TestProvisionCodeWorktree_FailsClosedWhenRegisteredListFails simulates Git
// where -z is unsupported and the newline retry fails after git worktree prune
// succeeded. Provisioning must stop before RemoveAll, surface both errors, and
// leave the registered checkout intact.
func TestProvisionCodeWorktree_FailsClosedWhenRegisteredListFails(t *testing.T) {
	ctx := context.Background()
	repo := setupTestRepo(t)
	t.Cleanup(resetProcessHashForTesting)

	first, err := ProvisionCodeWorktree(ctx, repo, "guard-list")
	if err != nil {
		t.Fatalf("first provision: %v", err)
	}
	sentinel := filepath.Join(first.Path, "sentinel.txt")
	if err := os.WriteFile(sentinel, []byte("keep me"), 0o644); err != nil {
		t.Fatalf("write sentinel file: %v", err)
	}

	original := worktreeListGitOutput
	t.Cleanup(func() { worktreeListGitOutput = original })
	worktreeListGitOutput = func(ctx context.Context, _ string, _ HostGitOptions, args ...string) (string, error) {
		if slices.Contains(args, "-z") {
			return "", gitExit129Error(ctx, t)
		}
		return "", errors.New("simulated newline listing failure")
	}

	_, err = ProvisionCodeWorktree(ctx, repo, "guard-list")
	if !errors.Is(err, ErrWorktreeProvisioning) {
		t.Fatalf("provision error = %v, want ErrWorktreeProvisioning", err)
	}
	for _, want := range []string{"list registered worktrees", "unknown switch `z'", "simulated newline listing failure"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("provision error = %v, want %q surfaced", err, want)
		}
	}
	if got, rerr := os.ReadFile(sentinel); rerr != nil || string(got) != "keep me" {
		t.Fatalf("registered worktree data lost after listing failure: got %q, error %v", got, rerr)
	}
}

// TestProvisionCodeWorktree_Exit129FallbackRefusesRegisteredWorktree simulates
// old Git (exit 129 for -z) whose newline listing reports the registered
// worktree. Provisioning must refuse and preserve its uncommitted work.
func TestProvisionCodeWorktree_Exit129FallbackRefusesRegisteredWorktree(t *testing.T) {
	ctx := context.Background()
	repo := setupTestRepo(t)
	t.Cleanup(resetProcessHashForTesting)

	first, err := ProvisionCodeWorktree(ctx, repo, "fallback-dup")
	if err != nil {
		t.Fatalf("first provision: %v", err)
	}
	sentinel := filepath.Join(first.Path, "sentinel.txt")
	if err := os.WriteFile(sentinel, []byte("keep me"), 0o644); err != nil {
		t.Fatalf("write sentinel file: %v", err)
	}
	head := strings.TrimSpace(runCmdOutput(t, repo, "git", "rev-parse", "HEAD"))
	newlineOut := "worktree " + filepath.ToSlash(first.Path) + "\nHEAD " + head +
		"\nbranch refs/heads/" + first.Branch + "\n\n"

	original := worktreeListGitOutput
	t.Cleanup(func() { worktreeListGitOutput = original })
	calls := 0
	worktreeListGitOutput = func(ctx context.Context, _ string, _ HostGitOptions, args ...string) (string, error) {
		calls++
		if slices.Contains(args, "-z") {
			return "", gitExit129Error(ctx, t)
		}
		return newlineOut, nil
	}

	_, err = ProvisionCodeWorktree(ctx, repo, "fallback-dup")
	if !errors.Is(err, ErrWorktreeProvisioning) {
		t.Fatalf("provision error = %v, want ErrWorktreeProvisioning", err)
	}
	if !strings.Contains(err.Error(), "refusing to overwrite") {
		t.Errorf("provision error = %v, want registered-worktree refusal", err)
	}
	if calls != 2 {
		t.Errorf("git listing invoked %d times, want 2 (-z then newline)", calls)
	}
	if got, rerr := os.ReadFile(sentinel); rerr != nil || string(got) != "keep me" {
		t.Fatalf("registered worktree data lost after fallback: got %q, error %v", got, rerr)
	}
}
