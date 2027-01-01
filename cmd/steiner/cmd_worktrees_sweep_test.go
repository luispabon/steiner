package main

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/luispabon/steiner/internal/delegation"
)

func TestWorktreesPruneAllSweepsStaleLeftovers(t *testing.T) {
	repo, cleanup := setupTestRepo(t)
	defer cleanup()
	base, err := delegation.WorktreeBase(repo)
	if err != nil {
		t.Fatalf("resolve worktree base: %v", err)
	}

	old := time.Now().Add(-8 * 24 * time.Hour)
	oldBranch := filepath.Join(base, "oldhash", "oldbranch")
	lockDir := filepath.Join(base, "lockhash")
	for _, dir := range []string{oldBranch, lockDir} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatalf("create leftover dir %s: %v", dir, err)
		}
	}
	orphanLock := filepath.Join(lockDir, "agent-wt-1.lock")
	if err := os.WriteFile(orphanLock, []byte("stale"), 0o600); err != nil {
		t.Fatalf("write orphan lock: %v", err)
	}
	// Deepest paths first, so creating a child cannot refresh an aged parent.
	for _, path := range []string{oldBranch, orphanLock, lockDir, filepath.Join(base, "oldhash")} {
		if err := os.Chtimes(path, old, old); err != nil {
			t.Fatalf("age %s: %v", path, err)
		}
	}

	cwd, err := os.Getwd()
	if err != nil {
		t.Fatalf("get current directory: %v", err)
	}
	defer func() { _ = os.Chdir(cwd) }()
	if err := os.Chdir(repo); err != nil {
		t.Fatalf("chdir to repo: %v", err)
	}

	cmd := newWorktreesCommand(&cliFlags{})
	cmd.SetArgs([]string{"--prune-all"})
	var out, errOut bytes.Buffer
	cmd.SetOut(&out)
	cmd.SetErr(&errOut)
	if err := cmd.Execute(); err != nil {
		t.Fatalf("prune-all failed: %v\nstderr: %s", err, errOut.String())
	}
	if errOut.Len() != 0 {
		t.Errorf("stderr = %q, want empty", errOut.String())
	}
	output := out.String()
	for _, want := range []string{"removed 0 worktree(s)", "removed 3 empty leftover dir(s) and 1 stale worktree lock(s)"} {
		if !strings.Contains(output, want) {
			t.Errorf("stdout = %q, want %q", output, want)
		}
	}
	for _, path := range []string{oldBranch, orphanLock, lockDir, filepath.Join(base, "oldhash")} {
		if _, err := os.Stat(path); !os.IsNotExist(err) {
			t.Errorf("stale leftover %s remains after prune-all: %v", path, err)
		}
	}
	if _, err := os.Stat(base); err != nil {
		t.Errorf("delegation worktree base lost after prune-all: %v", err)
	}
}

func TestWorktreesPruneAllSweepFailureReturnsError(t *testing.T) {
	originalPrune := pruneAllCodeWorktrees
	t.Cleanup(func() { pruneAllCodeWorktrees = originalPrune })
	pruneAllCodeWorktrees = func(context.Context, string) (delegation.PruneAllResult, error) {
		return delegation.PruneAllResult{Removed: 2}, nil
	}
	sweepErr := errors.New("git worktree list failed")
	originalSweep := sweepStaleWorktreeDirs
	t.Cleanup(func() { sweepStaleWorktreeDirs = originalSweep })
	sweepStaleWorktreeDirs = func(context.Context, string, time.Time) (delegation.SweepResult, error) {
		return delegation.SweepResult{}, sweepErr
	}

	cmd := newWorktreesCommand(&cliFlags{})
	cmd.SetArgs([]string{"--prune-all"})
	var out, errOut bytes.Buffer
	cmd.SetOut(&out)
	cmd.SetErr(&errOut)
	err := cmd.Execute()
	if !errors.Is(err, sweepErr) {
		t.Fatalf("prune-all error = %v, want wrapped %v", err, sweepErr)
	}
	if !strings.Contains(err.Error(), "sweep stale worktree leftovers") {
		t.Errorf("prune-all error = %q, want it to name the sweep", err.Error())
	}
}
