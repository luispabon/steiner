package delegation

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/luispabon/steiner/internal/filelock"
)

// sweepOldTime is older than worktreeSweepMaxAge; sweepRecentTime is newer.
func sweepOldTime() time.Time    { return time.Now().Add(-worktreeSweepMaxAge - time.Hour) }
func sweepRecentTime() time.Time { return time.Now().Add(-time.Hour) }

func sweepWriteFile(t *testing.T, path string) {
	t.Helper()
	if err := os.WriteFile(path, []byte("keep"), 0o644); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
}

// sweepAgePath sets path's mtime, so a sweep's max-age check sees the wanted
// age without sleeping.
func sweepAgePath(t *testing.T, path string, when time.Time) {
	t.Helper()
	if err := os.Chtimes(path, when, when); err != nil {
		t.Fatalf("set times on %s: %v", path, err)
	}
}

func sweepExists(t *testing.T, path string) bool {
	t.Helper()
	if _, err := os.Stat(path); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return false
		}
		t.Fatalf("stat %s: %v", path, err)
	}
	return true
}

func sweepMkdirAll(t *testing.T, paths ...string) {
	t.Helper()
	for _, path := range paths {
		if err := os.MkdirAll(path, 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", path, err)
		}
	}
}

func TestSweepStaleWorktreeDirs(t *testing.T) {
	old := sweepOldTime()
	cases := []struct {
		name   string
		cancel bool
		setup  func(t *testing.T, repo, base string) func(t *testing.T, got SweepResult)
	}{
		{
			name: "empty old skeleton removed",
			setup: func(t *testing.T, _, base string) func(*testing.T, SweepResult) {
				skeleton := filepath.Join(base, "oldhash", "oldbranch")
				sweepMkdirAll(t, skeleton)
				sweepAgePath(t, skeleton, old)
				sweepAgePath(t, filepath.Join(base, "oldhash"), old)
				return func(t *testing.T, got SweepResult) {
					if sweepExists(t, skeleton) || sweepExists(t, filepath.Join(base, "oldhash")) {
						t.Error("old empty skeleton directories remain after sweep")
					}
					if !sweepExists(t, base) {
						t.Error("worktree base was removed by sweep")
					}
					if got.RemovedDirs != 2 {
						t.Errorf("RemovedDirs = %d, want 2", got.RemovedDirs)
					}
				}
			},
		},
		{
			name: "recent skeleton kept",
			setup: func(t *testing.T, _, base string) func(*testing.T, SweepResult) {
				skeleton := filepath.Join(base, "recent", "empty")
				sweepMkdirAll(t, skeleton)
				sweepAgePath(t, filepath.Join(base, "recent"), sweepRecentTime())
				return func(t *testing.T, got SweepResult) {
					if !sweepExists(t, skeleton) {
						t.Error("recent skeleton directory was removed")
					}
					if got.RemovedDirs != 0 {
						t.Errorf("RemovedDirs = %d, want 0", got.RemovedDirs)
					}
					if got.Skipped == 0 {
						t.Error("Skipped = 0, want the recent skeleton counted")
					}
				}
			},
		},
		{
			name: "non-empty unregistered dir kept",
			setup: func(t *testing.T, _, base string) func(*testing.T, SweepResult) {
				dir := filepath.Join(base, "oldhash", "nonempty")
				sweepMkdirAll(t, dir)
				file := filepath.Join(dir, "keep.txt")
				sweepWriteFile(t, file)
				sweepAgePath(t, file, old)
				sweepAgePath(t, dir, old)
				sweepAgePath(t, filepath.Join(base, "oldhash"), old)
				return func(t *testing.T, got SweepResult) {
					if !sweepExists(t, file) {
						t.Error("non-empty unregistered directory lost its file")
					}
					if got.RemovedDirs != 0 {
						t.Errorf("RemovedDirs = %d, want 0", got.RemovedDirs)
					}
					if got.Skipped == 0 {
						t.Error("Skipped = 0, want the non-empty directory counted")
					}
				}
			},
		},
		{
			name: "registered worktree and its parents kept",
			setup: func(t *testing.T, repo, base string) func(*testing.T, SweepResult) {
				wt := plantWorktree(t, repo, "keep")
				parent := filepath.Dir(wt.Path)
				grandparent := filepath.Dir(parent)
				sweepAgePath(t, parent, old)
				sweepAgePath(t, grandparent, old)
				return func(t *testing.T, got SweepResult) {
					for _, path := range []string{wt.Path, parent, grandparent, base} {
						if !sweepExists(t, path) {
							t.Errorf("registered worktree path %s was removed", path)
						}
					}
					if got.RemovedDirs != 0 || got.RemovedLocks != 0 {
						t.Errorf("sweep removed protected paths: %+v", got)
					}
				}
			},
		},
		{
			name: "orphan old unheld lock removed",
			setup: func(t *testing.T, _, base string) func(*testing.T, SweepResult) {
				dir := filepath.Join(base, "oldhash", "oldbranch")
				sweepMkdirAll(t, dir)
				lock := filepath.Join(dir, "agent-wt-1.lock")
				sweepWriteFile(t, lock)
				sweepAgePath(t, lock, old)
				sweepAgePath(t, dir, old)
				sweepAgePath(t, filepath.Join(base, "oldhash"), old)
				return func(t *testing.T, got SweepResult) {
					if sweepExists(t, lock) {
						t.Error("orphaned old lock file remains after sweep")
					}
					if sweepExists(t, dir) {
						t.Error("directory emptied by lock removal remains after sweep")
					}
					if got.RemovedLocks != 1 {
						t.Errorf("RemovedLocks = %d, want 1", got.RemovedLocks)
					}
					if got.RemovedDirs != 2 {
						t.Errorf("RemovedDirs = %d, want 2", got.RemovedDirs)
					}
				}
			},
		},
		{
			name: "held lock kept",
			setup: func(t *testing.T, _, base string) func(*testing.T, SweepResult) {
				dir := filepath.Join(base, "oldhash", "oldbranch")
				sweepMkdirAll(t, dir)
				lock := filepath.Join(dir, "agent-wt-1.lock")
				sweepWriteFile(t, lock)
				sweepAgePath(t, lock, old)
				sweepAgePath(t, dir, old)
				sweepAgePath(t, filepath.Join(base, "oldhash"), old)
				held, err := filelock.AcquireShared(context.Background(), lock)
				if err != nil {
					t.Fatalf("hold shared lock: %v", err)
				}
				t.Cleanup(func() { _ = held.Release() })
				return func(t *testing.T, got SweepResult) {
					if !sweepExists(t, lock) {
						t.Error("held lock file was removed")
					}
					if got.RemovedLocks != 0 {
						t.Errorf("RemovedLocks = %d, want 0", got.RemovedLocks)
					}
				}
			},
		},
		{
			name: "lock whose target exists kept",
			setup: func(t *testing.T, _, base string) func(*testing.T, SweepResult) {
				dir := filepath.Join(base, "oldhash", "oldbranch")
				target := filepath.Join(dir, "agent-wt-1")
				sweepMkdirAll(t, target)
				file := filepath.Join(target, "keep.txt")
				sweepWriteFile(t, file)
				lock := target + ".lock"
				sweepWriteFile(t, lock)
				for _, path := range []string{file, target, lock, dir, filepath.Join(base, "oldhash")} {
					sweepAgePath(t, path, old)
				}
				return func(t *testing.T, got SweepResult) {
					if !sweepExists(t, lock) {
						t.Error("lock file whose worktree exists was removed")
					}
					if !sweepExists(t, target) {
						t.Error("worktree directory named by the lock was removed")
					}
					if got.RemovedLocks != 0 {
						t.Errorf("RemovedLocks = %d, want 0", got.RemovedLocks)
					}
				}
			},
		},
		{
			name: "base never removed",
			setup: func(t *testing.T, _, base string) func(*testing.T, SweepResult) {
				sweepMkdirAll(t, base)
				sweepAgePath(t, base, old)
				return func(t *testing.T, got SweepResult) {
					if !sweepExists(t, base) {
						t.Fatal("delegation worktree base was removed")
					}
					if got.RemovedDirs != 0 {
						t.Errorf("RemovedDirs = %d, want 0", got.RemovedDirs)
					}
				}
			},
		},
		{
			name: "user worktree directory untouched",
			setup: func(t *testing.T, repo, base string) func(*testing.T, SweepResult) {
				sweepMkdirAll(t, base)
				sweepAgePath(t, base, old)
				userWT := filepath.Join(repo, ".steiner", "wt", "old-empty")
				sweepMkdirAll(t, userWT)
				sweepAgePath(t, userWT, old)
				return func(t *testing.T, got SweepResult) {
					if !sweepExists(t, userWT) {
						t.Fatal(".steiner/wt directory was removed by sweep")
					}
					if got.RemovedDirs != 0 {
						t.Errorf("RemovedDirs = %d, want 0", got.RemovedDirs)
					}
				}
			},
		},
		{
			name:   "cancelled context stops early",
			cancel: true,
			setup: func(t *testing.T, _, base string) func(*testing.T, SweepResult) {
				skeleton := filepath.Join(base, "oldhash", "oldbranch")
				sweepMkdirAll(t, skeleton)
				sweepAgePath(t, skeleton, old)
				sweepAgePath(t, filepath.Join(base, "oldhash"), old)
				return func(t *testing.T, got SweepResult) {
					if !sweepExists(t, skeleton) {
						t.Error("sweep removed a skeleton after cancellation")
					}
					if got.RemovedDirs != 0 || got.RemovedLocks != 0 {
						t.Errorf("cancelled sweep = %+v, want zero removals", got)
					}
				}
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			repo := setupTestRepo(t)
			base := delegationBaseForTest(t, repo)
			verify := tc.setup(t, repo, base)

			ctx := context.Background()
			if tc.cancel {
				cancelled, cancel := context.WithCancel(ctx)
				cancel()
				ctx = cancelled
			}
			result, err := SweepStaleWorktreeDirs(ctx, repo, time.Now())
			if tc.cancel {
				if !errors.Is(err, context.Canceled) {
					t.Fatalf("sweep error = %v, want context.Canceled", err)
				}
			} else if err != nil {
				t.Fatalf("SweepStaleWorktreeDirs: %v", err)
			}
			verify(t, result)
		})
	}
}
