package delegation

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

func pruneRelID(t *testing.T, repo, worktreePath string) string {
	t.Helper()
	relID, err := filepath.Rel(delegationBaseForTest(t, repo), worktreePath)
	if err != nil {
		t.Fatalf("extract relID: %v", err)
	}
	return relID
}

// TestPruneCodeWorktree_RemovesEmptyParentsOnly proves a prune removes the
// worktree's empty parent chain up to the delegation base, but stops at the
// first parent a sibling worktree still occupies.
func TestPruneCodeWorktree_RemovesEmptyParentsOnly(t *testing.T) {
	ctx := context.Background()
	repo := setupTestRepo(t)
	base := delegationBaseForTest(t, repo)
	first := plantWorktree(t, repo, "parent-a")
	second := plantWorktree(t, repo, "parent-b")
	parent := filepath.Dir(first.Path)
	grandparent := filepath.Dir(parent)

	if _, err := PruneCodeWorktree(ctx, repo, pruneRelID(t, repo, first.Path)); err != nil {
		t.Fatalf("prune first worktree: %v", err)
	}
	for _, path := range []string{parent, grandparent, second.Path} {
		if _, err := os.Stat(path); err != nil {
			t.Errorf("path %s lost while a sibling worktree remained: %v", path, err)
		}
	}

	if _, err := PruneCodeWorktree(ctx, repo, pruneRelID(t, repo, second.Path)); err != nil {
		t.Fatalf("prune second worktree: %v", err)
	}
	for _, path := range []string{parent, grandparent} {
		if _, err := os.Stat(path); !os.IsNotExist(err) {
			t.Errorf("empty parent %s remains after the last worktree was pruned: %v", path, err)
		}
	}
	if _, err := os.Stat(base); err != nil {
		t.Errorf("delegation base lost after prune: %v", err)
	}
}

func TestPruneProcessCodeWorktrees_RemovesEmptyParents(t *testing.T) {
	ctx := context.Background()
	repo := setupTestRepo(t)
	base := delegationBaseForTest(t, repo)
	wt := plantWorktree(t, repo, "process-parent")
	parent := filepath.Dir(wt.Path)
	grandparent := filepath.Dir(parent)

	removed, err := PruneProcessCodeWorktrees(ctx, repo)
	if err != nil {
		t.Fatalf("PruneProcessCodeWorktrees: %v", err)
	}
	if removed != 1 {
		t.Errorf("removed = %d, want 1", removed)
	}
	for _, path := range []string{wt.Path, parent, grandparent} {
		if _, err := os.Stat(path); !os.IsNotExist(err) {
			t.Errorf("path %s remains after process prune: %v", path, err)
		}
	}
	if _, err := os.Stat(base); err != nil {
		t.Errorf("delegation base lost after process prune: %v", err)
	}
}

func TestPruneAllCodeWorktrees_RemovesEmptyParents(t *testing.T) {
	ctx := context.Background()
	repo := setupTestRepo(t)
	base := delegationBaseForTest(t, repo)
	wt := plantWorktree(t, repo, "all-parent")
	parent := filepath.Dir(wt.Path)
	grandparent := filepath.Dir(parent)

	if _, err := PruneAllCodeWorktrees(ctx, repo); err != nil {
		t.Fatalf("PruneAllCodeWorktrees: %v", err)
	}
	for _, path := range []string{wt.Path, parent, grandparent} {
		if _, err := os.Stat(path); !os.IsNotExist(err) {
			t.Errorf("path %s remains after prune-all: %v", path, err)
		}
	}
	if _, err := os.Stat(base); err != nil {
		t.Errorf("delegation base lost after prune-all: %v", err)
	}
}
