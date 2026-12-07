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
