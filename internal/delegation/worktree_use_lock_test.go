package delegation

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/luispabon/steiner/internal/filelock"
	"github.com/luispabon/steiner/internal/tool"
)

// plantUseLockWorktree plants a delegation worktree and returns it with its
// prune-relative ID under .steiner/worktrees.
func plantUseLockWorktree(t *testing.T, repo, agentID string) (CodeWorktree, string) {
	t.Helper()
	wt := plantWorktree(t, repo, agentID)
	relID, err := filepath.Rel(delegationBaseForTest(t, repo), wt.Path)
	if err != nil {
		t.Fatalf("extract relID: %v", err)
	}
	return wt, relID
}

// holdSharedUseLock takes a shared worktree-use lock on wt the way a live
// steiner child would, and returns its release.
func holdSharedUseLock(t *testing.T, wt string) func() {
	t.Helper()
	lock, err := filelock.AcquireShared(context.Background(), worktreeUseLockPath(wt))
	if err != nil {
		t.Fatalf("acquire shared use lock on %q: %v", wt, err)
	}
	return func() { _ = lock.Release() }
}

func TestPruneCodeWorktree_SkipsInUseWorktree(t *testing.T) {
	ctx := context.Background()
	repo := setupTestRepo(t)
	wt, relID := plantUseLockWorktree(t, repo, "in-use")
	release := holdSharedUseLock(t, wt.Path)
	defer release()

	result, err := PruneCodeWorktree(ctx, repo, relID)
	if !errors.Is(err, ErrWorktreeInUse) {
		t.Fatalf("prune error = %v, want ErrWorktreeInUse", err)
	}
	if result.Removed {
		t.Error("prune reported removed=true for an in-use worktree")
	}
	if _, err := os.Stat(wt.Path); err != nil {
		t.Errorf("in-use worktree was removed: %v", err)
	}
}

func TestPruneAllCodeWorktrees_SkipsInUseWorktree(t *testing.T) {
	ctx := context.Background()
	repo := setupTestRepo(t)
	locked, lockedRelID := plantUseLockWorktree(t, repo, "locked-1")
	free, _ := plantUseLockWorktree(t, repo, "free-1")
	release := holdSharedUseLock(t, locked.Path)
	defer release()

	result, err := PruneAllCodeWorktrees(ctx, repo)
	if err != nil {
		t.Fatalf("PruneAllCodeWorktrees: %v", err)
	}
	if result.Removed != 1 {
		t.Errorf("removed = %d, want 1", result.Removed)
	}
	if len(result.InUse) != 1 || result.InUse[0] != lockedRelID {
		t.Errorf("InUse = %v, want [%s]", result.InUse, lockedRelID)
	}
	if len(result.Unverified) != 0 {
		t.Errorf("Unverified = %v, want empty", result.Unverified)
	}
	if _, err := os.Stat(locked.Path); err != nil {
		t.Errorf("in-use worktree was removed: %v", err)
	}
	if _, err := os.Stat(free.Path); !os.IsNotExist(err) {
		t.Errorf("free worktree remains after prune-all: stat error = %v", err)
	}
}

// TestPruneCodeWorktree_UnverifiedLockSkipsWorktree puts a directory at the
// worktree's lock-file path, so opening the lock fails with a real error rather
// than contention or an unsupported filesystem. Prune must skip the worktree
// and report the check failure.
func TestPruneCodeWorktree_UnverifiedLockSkipsWorktree(t *testing.T) {
	ctx := context.Background()
	repo := setupTestRepo(t)
	wt, relID := plantUseLockWorktree(t, repo, "unverified")
	if err := os.Mkdir(worktreeUseLockPath(wt.Path), 0o755); err != nil {
		t.Fatalf("create lock-path directory: %v", err)
	}

	result, err := PruneCodeWorktree(ctx, repo, relID)
	if !errors.Is(err, ErrWorktreeLockCheck) {
		t.Fatalf("prune error = %v, want ErrWorktreeLockCheck", err)
	}
	if result.Removed {
		t.Error("prune reported removed=true when the lock check failed")
	}
	if _, err := os.Stat(wt.Path); err != nil {
		t.Errorf("unverified worktree was removed: %v", err)
	}

	all, err := PruneAllCodeWorktrees(ctx, repo)
	if err != nil {
		t.Fatalf("PruneAllCodeWorktrees: %v", err)
	}
	if all.Removed != 0 || len(all.InUse) != 0 {
		t.Errorf("prune-all result = %+v, want no removals or in-use skips", all)
	}
	if len(all.Unverified) != 1 || all.Unverified[0] != relID {
		t.Errorf("Unverified = %v, want [%s]", all.Unverified, relID)
	}
}

func TestPruneCodeWorktree_RemovesUseLockFile(t *testing.T) {
	ctx := context.Background()
	repo := setupTestRepo(t)
	wt, relID := plantUseLockWorktree(t, repo, "lock-file-removed")

	result, err := PruneCodeWorktree(ctx, repo, relID)
	if err != nil || !result.Removed {
		t.Fatalf("prune = %+v, %v; want removed", result, err)
	}
	if _, err := os.Stat(worktreeUseLockPath(wt.Path)); !os.IsNotExist(err) {
		t.Errorf("use lock file remains after prune: stat error = %v", err)
	}
}

func TestPruneCodeWorktree_KeepsUseLockFileWhenRemovalFails(t *testing.T) {
	ctx := context.Background()
	repo := setupTestRepo(t)
	wt, relID := plantUseLockWorktree(t, repo, "lock-file-kept")
	runCmd(t, repo, "git", "worktree", "lock", wt.Path)

	result, err := PruneCodeWorktree(ctx, repo, relID)
	if err == nil {
		t.Fatal("prune removed a git-locked worktree")
	}
	if result.Removed {
		t.Error("prune reported removed=true after a failed git removal")
	}
	if _, err := os.Stat(worktreeUseLockPath(wt.Path)); err != nil {
		t.Errorf("use lock file missing after a failed removal: %v", err)
	}
}

func TestPruneCodeWorktree_NoSuchWorktreeCreatesNoLockFile(t *testing.T) {
	ctx := context.Background()
	repo := setupTestRepo(t)
	_, relID := plantUseLockWorktree(t, repo, "present")
	missingRelID := filepath.Join(filepath.Dir(relID), "missing-leaf")

	result, err := PruneCodeWorktree(ctx, repo, missingRelID)
	if err != nil || result.Removed {
		t.Fatalf("prune of missing worktree = %+v, %v; want no-op", result, err)
	}
	missingPath := filepath.Join(delegationBaseForTest(t, repo), missingRelID)
	if _, err := os.Stat(worktreeUseLockPath(missingPath)); !os.IsNotExist(err) {
		t.Errorf("missing worktree created a lock file: stat error = %v", err)
	}
}

func TestWorktreeUseLockPathMatchesCanonicalWorktree(t *testing.T) {
	repo := setupTestRepo(t)
	wt, relID := plantUseLockWorktree(t, repo, "lock-form")
	parent := filepath.Dir(repo)
	alias := filepath.Join(parent, "alias-repo")
	if err := os.Symlink(repo, alias); err != nil {
		t.Skipf("symlink unsupported: %v", err)
	}
	root, err := worktreeRoot(repo)
	if err != nil {
		t.Fatalf("resolve worktree root: %v", err)
	}
	prunePath := filepath.Join(canonicalDelegationWorktreeBase(root), relID)
	borrowPath := filepath.Join(alias, ".steiner", "worktrees", relID)

	want := worktreeUseLockPath(wt.Path)
	for name, path := range map[string]string{"prune": prunePath, "borrow": borrowPath, "unclean": wt.Path + string(filepath.Separator) + "."} {
		if got := worktreeUseLockPath(path); got != want {
			t.Errorf("worktreeUseLockPath(%s %q) = %q, want %q", name, path, got, want)
		}
	}
}

// TestSupervisorHoldsWorktreeUseLockWhileRunning proves an owned job holds the
// shared worktree-use lock while its Execute runs and releases it on exit.
func TestSupervisorHoldsWorktreeUseLockWhileRunning(t *testing.T) {
	t.Parallel()
	wt := testWorktreeDir("supervisor-owner")
	started := make(chan struct{})
	release := make(chan struct{})
	s, _ := newTestSupervisor(1, 0)
	job := ChildJob{
		AgentID: "owner", AgentType: AgentTypeCode, ParentCallID: "call-owner",
		Worktree: CodeWorktree{Path: wt, Branch: "delegate/owner"},
		Execute: func(context.Context) (tool.ExecutionResult, error) {
			close(started)
			<-release
			return tool.ExecutionResult{}, nil
		},
	}
	res := spawn(context.Background(), s, job)
	<-started

	probe, err := filelock.TryAcquire(worktreeUseLockPath(wt))
	if !errors.Is(err, filelock.ErrLocked) {
		if probe != nil {
			_ = probe.Release()
		}
		t.Fatalf("TryAcquire while job runs: err = %v, want ErrLocked", err)
	}
	close(release)
	if got := recv(t, res, "owner result"); got.err != nil {
		t.Fatalf("owner job error = %v", got.err)
	}
	after, err := filelock.TryAcquire(worktreeUseLockPath(wt))
	if err != nil {
		t.Fatalf("TryAcquire after job exit: %v", err)
	}
	_ = after.Release()
}

// TestSupervisorBorrowerHoldsWorktreeUseLock proves a borrowed job holds the
// shared lock on the borrowed worktree while it runs.
func TestSupervisorBorrowerHoldsWorktreeUseLock(t *testing.T) {
	t.Parallel()
	wt := testWorktreeDir("supervisor-borrowed")
	started := make(chan struct{})
	release := make(chan struct{})
	s, _ := newTestSupervisor(1, 0)
	job := ChildJob{
		AgentID: "borrower", AgentType: AgentTypeExplore, ParentCallID: "call-borrower",
		Borrowed: &BorrowedWorktree{SourceAgentID: "src", Path: wt, Branch: "delegate/src"},
		Execute: func(context.Context) (tool.ExecutionResult, error) {
			close(started)
			<-release
			return tool.ExecutionResult{}, nil
		},
	}
	res := spawn(context.Background(), s, job)
	<-started

	probe, err := filelock.TryAcquire(worktreeUseLockPath(wt))
	if !errors.Is(err, filelock.ErrLocked) {
		if probe != nil {
			_ = probe.Release()
		}
		t.Fatalf("TryAcquire while borrower runs: err = %v, want ErrLocked", err)
	}
	close(release)
	if got := recv(t, res, "borrower result"); got.err != nil {
		t.Fatalf("borrower job error = %v", got.err)
	}
}

// TestSupervisorFailsJobWhenWorktreeMissing proves a job whose worktree is
// removed between provisioning and the lock check fails clearly and releases
// the lock it took.
func TestSupervisorFailsJobWhenWorktreeMissing(t *testing.T) {
	t.Parallel()
	wt := filepath.Join(t.TempDir(), "gone")
	s, _ := newTestSupervisor(1, 0)
	job := ChildJob{
		AgentID: "gone-owner", AgentType: AgentTypeCode, ParentCallID: "call-gone",
		Prepare: func(context.Context) (CodeWorktree, error) {
			return CodeWorktree{Path: wt, Branch: "delegate/gone"}, nil
		},
		Execute: func(context.Context) (tool.ExecutionResult, error) {
			t.Error("Execute ran for a missing worktree")
			return tool.ExecutionResult{}, nil
		},
	}
	_, err := s.SpawnAndWait(context.Background(), job)
	if err == nil {
		t.Fatal("job with a missing worktree succeeded")
	}
	if !errors.Is(err, fs.ErrNotExist) || !strings.Contains(err.Error(), wt) {
		t.Fatalf("job error = %v, want fs.ErrNotExist naming %s", err, wt)
	}
	probe, err := filelock.TryAcquire(worktreeUseLockPath(wt))
	if err != nil {
		t.Fatalf("TryAcquire after failed job: %v", err)
	}
	_ = probe.Release()
}

// TestSupervisorWaitForWorktreeUseLockExpires proves an owner waiting behind an
// exclusive holder fails with ErrWorktreeBeingRemoved.
func TestSupervisorWaitForWorktreeUseLockExpires(t *testing.T) {
	wt := testWorktreeDir("supervisor-removing")
	original := worktreeUseLockWait
	worktreeUseLockWait = 50 * time.Millisecond
	t.Cleanup(func() { worktreeUseLockWait = original })

	remover, err := filelock.TryAcquire(worktreeUseLockPath(wt))
	if err != nil {
		t.Fatalf("hold exclusive use lock: %v", err)
	}
	defer func() { _ = remover.Release() }()

	s, _ := newTestSupervisor(1, 0)
	job := ChildJob{
		AgentID: "waiting-owner", AgentType: AgentTypeCode, ParentCallID: "call-waiting",
		Worktree: CodeWorktree{Path: wt, Branch: "delegate/waiting"},
		Execute: func(context.Context) (tool.ExecutionResult, error) {
			t.Error("Execute ran while the worktree was being removed")
			return tool.ExecutionResult{}, nil
		},
	}
	_, err = s.SpawnAndWait(context.Background(), job)
	if !errors.Is(err, ErrWorktreeBeingRemoved) {
		t.Fatalf("job error = %v, want ErrWorktreeBeingRemoved", err)
	}
}
