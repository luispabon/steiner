package delegation

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"sync/atomic"
	"time"

	"github.com/luispabon/steiner/internal/evt"
	"github.com/luispabon/steiner/internal/filelock"
)

// errWorktreeBeingRemoved reports that a job could not take its shared
// worktree-use lock within worktreeUseLockWait because another process holds
// the lock exclusively, which only a prune in progress does.
var errWorktreeBeingRemoved = errors.New("worktree is being removed by another steiner process")

// worktreeUseLockWait bounds how long a job waits for its shared worktree-use
// lock while a prune holds the exclusive lock. A prune only holds it for the
// duration of one git removal, so a wait this long means genuine contention.
var worktreeUseLockWait = 30 * time.Second

// worktreeUseLockWarned bounds the degraded-lock warning to one per process:
// every worktree job would otherwise repeat it on a filesystem without locking.
var worktreeUseLockWarned atomic.Bool

// worktreeUseLock is the part of a filelock lock owner accounting uses. It
// lets tests substitute degraded and failing locks on platforms that lock.
type worktreeUseLock interface {
	Unsupported() bool
	Warning() string
	Release() error
}

// acquireWorktreeSharedLock takes the shared lock. Only tests replace it.
var acquireWorktreeSharedLock = func(ctx context.Context, path string) (worktreeUseLock, error) {
	lock, err := filelock.AcquireShared(ctx, path)
	if lock == nil {
		return nil, err
	}
	return lock, nil
}

// worktreeUseLockPath returns the sibling lock file whose shared lock marks
// worktreePath in use. Owners, borrowers, and the pruner all derive it from the
// canonical worktree path, so they open the same lock file.
func worktreeUseLockPath(worktreePath string) string {
	return canonicalWorktreePath(worktreePath) + ".lock"
}

// acquireWorktreeUse takes a shared worktree-use lock on worktreePath, so a
// CLI prune finds the worktree in use while this process runs a child in it.
//
// Success returns the release function. A platform or filesystem without
// advisory locking returns a no-op release plus the degraded-lock warning, and
// any other lock failure also runs the job unlocked with a warning, because a
// missing lock costs protection but failing the run loses the work. A wait
// that expires while ctx is alive returns errWorktreeBeingRemoved, and a
// cancelled ctx returns its error.
func acquireWorktreeUse(ctx context.Context, worktreePath string) (release func(), warning string, err error) {
	lockCtx, cancel := context.WithTimeout(ctx, worktreeUseLockWait)
	defer cancel()
	lock, err := acquireWorktreeSharedLock(lockCtx, worktreeUseLockPath(worktreePath))
	if err != nil {
		if ctx.Err() != nil {
			return nil, "", ctx.Err()
		}
		if errors.Is(err, context.DeadlineExceeded) {
			return nil, "", errWorktreeBeingRemoved
		}
		return func() {}, fmt.Sprintf("worktree %s: cannot hold use lock (%v); running without cross-process protection", worktreePath, err), nil
	}
	if lock.Unsupported() {
		return func() {}, lock.Warning(), nil
	}
	return func() { _ = lock.Release() }, "", nil
}

// removeWorktreeUseLockFile deletes the worktree's use lock file after the
// worktree itself was removed. It is best-effort: on Windows an open handle on
// the lock file makes the unlink fail with a sharing violation, leaving a stale
// lock file that no longer names a worktree; the caller releases its own lock
// first so a live owner is the only remaining case.
func removeWorktreeUseLockFile(worktreePath string) {
	_ = os.Remove(worktreeUseLockPath(worktreePath))
}

// checkWorktreeUseDir confirms the worktree directory still exists once the
// shared lock is held. A prune removes it only while holding the exclusive
// lock, so a missing directory here means the worktree went away between
// provisioning and this run starting.
func checkWorktreeUseDir(worktreePath string) error {
	info, err := os.Stat(worktreePath)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return fmt.Errorf("worktree %s no longer exists; another steiner process removed it: %w", worktreePath, fs.ErrNotExist)
		}
		return fmt.Errorf("stat worktree %s: %w", worktreePath, err)
	}
	if !info.IsDir() {
		return fmt.Errorf("worktree %s is not a directory", worktreePath)
	}
	return nil
}

// worktreeUsePath returns the path of the worktree this job owns or borrows,
// or "" when the job uses none.
func (s *Supervisor) worktreeUsePath(state *jobState) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if state.worktree.Path != "" {
		return state.worktree.Path
	}
	if state.job.Borrowed != nil {
		return state.job.Borrowed.Path
	}
	return ""
}

// holdWorktreeUse takes the job's shared worktree-use lock and records its
// release on state, then checks the worktree directory still exists. It is a
// no-op for a job without a worktree, including a failed existence check that
// released the lock again.
func (s *Supervisor) holdWorktreeUse(state *jobState) error {
	path := s.worktreeUsePath(state)
	if path == "" {
		return nil
	}
	release, warning, err := acquireWorktreeUse(state.childCtx, path)
	if err != nil {
		return err
	}
	s.setWorktreeUseRelease(state, release)
	if warning != "" {
		s.warnWorktreeUseLock(state, warning)
	}
	if err := checkWorktreeUseDir(path); err != nil {
		s.releaseJobWorktreeUse(state)
		return err
	}
	return nil
}

// warnWorktreeUseLock emits the degraded-lock warning once per process through
// the job's event sink, the channel delegation already uses for warnings.
func (s *Supervisor) warnWorktreeUseLock(state *jobState, warning string) {
	if state.job.Events == nil || !worktreeUseLockWarned.CompareAndSwap(false, true) {
		return
	}
	state.job.Events.Emit(evt.NewConfigWarningEvent(warning))
}

func (s *Supervisor) setWorktreeUseRelease(state *jobState, release func()) {
	s.mu.Lock()
	state.releaseWorktreeUse = release
	s.mu.Unlock()
}

// releaseJobWorktreeUse calls and clears state's held use-lock release, if any.
// A second call is a no-op, so the cancellation finalizer and the job's exit
// path both release without coordinating.
func (s *Supervisor) releaseJobWorktreeUse(state *jobState) {
	s.mu.Lock()
	release := state.releaseWorktreeUse
	state.releaseWorktreeUse = nil
	s.mu.Unlock()
	if release != nil {
		release()
	}
}

// releaseWorktreeUse drops the worktree-use lock of the running job with
// agentID, if it holds one. A cancellation finalizer calls it before pruning the
// worktree so the job's own shared lock cannot block that prune.
func (s *Supervisor) releaseWorktreeUse(agentID string) {
	if s == nil {
		return
	}
	s.mu.Lock()
	state, ok := s.jobs[agentID]
	s.mu.Unlock()
	if !ok {
		return
	}
	s.releaseJobWorktreeUse(state)
}
