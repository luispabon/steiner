package main

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/luispabon/steiner/internal/delegation"
	"github.com/luispabon/steiner/internal/filelock"
)

func TestWorktreesCommandHelpCoversDocumentorWorktrees(t *testing.T) {
	cmd := newWorktreesCommand(&cliFlags{})

	if want := "List or prune code and documentor delegation worktrees"; cmd.Short != want {
		t.Errorf("Short = %q, want %q", cmd.Short, want)
	}
	if !strings.Contains(cmd.Long, "code and documentor sub-agent delegation") {
		t.Errorf("Long = %q, want it to name the code and documentor sub-agent delegation", cmd.Long)
	}
}

func TestWorktreesListEmpty(t *testing.T) {
	repo, cleanup := setupTestRepo(t)
	defer cleanup()

	cwd, err := os.Getwd()
	if err != nil {
		t.Fatalf("get current directory: %v", err)
	}
	defer func() { _ = os.Chdir(cwd) }()

	if err := os.Chdir(repo); err != nil {
		t.Fatalf("chdir to repo: %v", err)
	}

	cmd := newWorktreesCommand(&cliFlags{})
	cmd.SetArgs([]string{"--list"})

	var out bytes.Buffer
	cmd.SetOut(&out)

	err = cmd.Execute()
	if err != nil {
		t.Fatalf("command execution failed: %v", err)
	}

	output := out.String()
	if !strings.Contains(output, "no worktrees provisioned") {
		t.Errorf("expected 'no worktrees provisioned' in output, got: %q", output)
	}
}

func TestWorktreesListWithProvisioned(t *testing.T) {
	repo, cleanup := setupTestRepo(t)
	defer cleanup()

	// Plant two worktrees; listing is the behaviour under test.
	wt1 := plantWorktree(t, repo, filepath.Join(plantedBranchSegment, "test-agent-1"))
	wt2 := plantWorktree(t, repo, filepath.Join(plantedBranchSegment, "test-agent-2"))

	cwd, err := os.Getwd()
	if err != nil {
		t.Fatalf("get current directory: %v", err)
	}
	defer func() { _ = os.Chdir(cwd) }()

	if err := os.Chdir(repo); err != nil {
		t.Fatalf("chdir to repo: %v", err)
	}

	cmd := newWorktreesCommand(&cliFlags{})
	cmd.SetArgs([]string{"--list"})

	var out bytes.Buffer
	cmd.SetOut(&out)

	err = cmd.Execute()
	if err != nil {
		t.Fatalf("command execution failed: %v", err)
	}

	output := out.String()

	// Verify both agent IDs appear in the output.
	if !strings.Contains(output, "test-agent-1") {
		t.Errorf("expected 'test-agent-1' in output, got: %q", output)
	}
	if !strings.Contains(output, "test-agent-2") {
		t.Errorf("expected 'test-agent-2' in output, got: %q", output)
	}

	// Verify branches appear (should start with "delegate/" and contain agent IDs).
	if !strings.Contains(output, "delegate/") || !strings.Contains(output, "test-agent-1") {
		t.Errorf("expected branch with 'delegate/' and 'test-agent-1' in output, got: %q", output)
	}
	if !strings.Contains(output, "delegate/") || !strings.Contains(output, "test-agent-2") {
		t.Errorf("expected branch with 'delegate/' and 'test-agent-2' in output, got: %q", output)
	}

	// Verify paths appear.
	if !strings.Contains(output, wt1.Path) {
		t.Errorf("expected path %q in output, got: %q", wt1.Path, output)
	}
	if !strings.Contains(output, wt2.Path) {
		t.Errorf("expected path %q in output, got: %q", wt2.Path, output)
	}
}

func TestWorktreesPruneSingle(t *testing.T) {
	repo, cleanup := setupTestRepo(t)
	defer cleanup()

	// Plant two worktrees; pruning a listed worktree is the behaviour under test.
	plantWorktree(t, repo, filepath.Join(plantedBranchSegment, "test-agent-1"))
	plantWorktree(t, repo, filepath.Join(plantedBranchSegment, "test-agent-2"))

	cwd, err := os.Getwd()
	if err != nil {
		t.Fatalf("get current directory: %v", err)
	}
	defer func() { _ = os.Chdir(cwd) }()

	if err := os.Chdir(repo); err != nil {
		t.Fatalf("chdir to repo: %v", err)
	}

	// Get the worktrees to extract the relID for pruning.
	worktrees, err := delegation.ListCodeWorktrees(context.Background(), repo)
	if err != nil {
		t.Fatalf("list worktrees before prune: %v", err)
	}
	if len(worktrees) < 2 {
		t.Fatalf("expected at least 2 worktrees, got %d", len(worktrees))
	}

	// Find the relID for test-agent-1.
	delegationBase, err := delegation.WorktreeBase(repo)
	if err != nil {
		t.Fatalf("resolve worktree base: %v", err)
	}
	var relID1 string
	for _, wt := range worktrees {
		if strings.Contains(wt.Path, "test-agent-1") {
			relID1, _ = filepath.Rel(delegationBase, wt.Path)
			break
		}
	}
	if relID1 == "" {
		t.Fatalf("could not find test-agent-1 in worktrees")
	}

	// Prune the first worktree using its relID.
	cmd := newWorktreesCommand(&cliFlags{})
	cmd.SetArgs([]string{"--prune", relID1})

	var out bytes.Buffer
	cmd.SetOut(&out)

	err = cmd.Execute()
	if err != nil {
		t.Fatalf("command execution failed: %v", err)
	}

	output := out.String()
	if !strings.Contains(output, "removed worktree:") || !strings.Contains(output, relID1) {
		t.Errorf("expected success message with 'removed worktree:' and relID, got: %q", output)
	}

	// Verify only test-agent-2 remains.
	remainingWorktrees, err := delegation.ListCodeWorktrees(context.Background(), repo)
	if err != nil {
		t.Fatalf("list worktrees after prune: %v", err)
	}

	if len(remainingWorktrees) != 1 {
		t.Errorf("expected 1 worktree remaining, got %d", len(remainingWorktrees))
	}

	if len(remainingWorktrees) > 0 && !strings.Contains(remainingWorktrees[0].Path, "test-agent-2") {
		t.Errorf("expected test-agent-2 to remain, got: %s", remainingWorktrees[0].Path)
	}
}

func TestWorktreesPruneSkipsInUseWorktree(t *testing.T) {
	repo, cleanup := setupTestRepo(t)
	defer cleanup()
	wt := plantWorktree(t, repo, filepath.Join(plantedBranchSegment, "busy-agent"))
	base, err := delegation.WorktreeBase(repo)
	if err != nil {
		t.Fatalf("resolve worktree base: %v", err)
	}
	relID, err := filepath.Rel(base, wt.Path)
	if err != nil {
		t.Fatalf("extract relID: %v", err)
	}
	lock, err := filelock.AcquireShared(context.Background(), wt.Path+".lock")
	if err != nil {
		t.Fatalf("hold shared use lock: %v", err)
	}
	defer func() { _ = lock.Release() }()

	cwd, err := os.Getwd()
	if err != nil {
		t.Fatalf("get current directory: %v", err)
	}
	defer func() { _ = os.Chdir(cwd) }()
	if err := os.Chdir(repo); err != nil {
		t.Fatalf("chdir to repo: %v", err)
	}

	cmd := newWorktreesCommand(&cliFlags{})
	cmd.SetArgs([]string{"--prune", relID})
	var out, errOut bytes.Buffer
	cmd.SetOut(&out)
	cmd.SetErr(&errOut)
	if err := cmd.Execute(); err == nil {
		t.Fatal("prune of an in-use worktree succeeded, want non-zero error")
	}
	wantErr := fmt.Sprintf("skipped worktree %s: in use by a running steiner session", relID)
	if !strings.Contains(errOut.String(), wantErr) {
		t.Errorf("stderr = %q, want %q", errOut.String(), wantErr)
	}
	if out.Len() != 0 {
		t.Errorf("stdout = %q, want empty", out.String())
	}
	if _, err := os.Stat(wt.Path); err != nil {
		t.Errorf("in-use worktree was removed: %v", err)
	}
}

func TestWorktreesPruneAllReportsSkippedInUseWorktree(t *testing.T) {
	repo, cleanup := setupTestRepo(t)
	defer cleanup()
	locked := plantWorktree(t, repo, filepath.Join(plantedBranchSegment, "locked-agent"))
	plantWorktree(t, repo, filepath.Join(plantedBranchSegment, "free-agent"))
	base, err := delegation.WorktreeBase(repo)
	if err != nil {
		t.Fatalf("resolve worktree base: %v", err)
	}
	lockedRelID, err := filepath.Rel(base, locked.Path)
	if err != nil {
		t.Fatalf("extract relID: %v", err)
	}
	lock, err := filelock.AcquireShared(context.Background(), locked.Path+".lock")
	if err != nil {
		t.Fatalf("hold shared use lock: %v", err)
	}
	defer func() { _ = lock.Release() }()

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
		t.Fatalf("prune-all with skips failed: %v", err)
	}
	if !strings.Contains(out.String(), "removed 1 worktree(s)") {
		t.Errorf("stdout = %q, want 'removed 1 worktree(s)'", out.String())
	}
	wantErr := fmt.Sprintf("skipped %s: in use by a running steiner session", lockedRelID)
	if !strings.Contains(errOut.String(), wantErr) {
		t.Errorf("stderr = %q, want %q", errOut.String(), wantErr)
	}
	if _, err := os.Stat(locked.Path); err != nil {
		t.Errorf("in-use worktree was removed: %v", err)
	}
}

func TestWorktreesPruneReportsLockCheckFailure(t *testing.T) {
	repo, cleanup := setupTestRepo(t)
	defer cleanup()
	wt := plantWorktree(t, repo, filepath.Join(plantedBranchSegment, "unverified-agent"))
	base, err := delegation.WorktreeBase(repo)
	if err != nil {
		t.Fatalf("resolve worktree base: %v", err)
	}
	relID, err := filepath.Rel(base, wt.Path)
	if err != nil {
		t.Fatalf("extract relID: %v", err)
	}
	if err := os.Mkdir(wt.Path+".lock", 0o755); err != nil {
		t.Fatalf("create lock-path directory: %v", err)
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
	cmd.SetArgs([]string{"--prune", relID})
	var out, errOut bytes.Buffer
	cmd.SetOut(&out)
	cmd.SetErr(&errOut)
	if err := cmd.Execute(); err == nil {
		t.Fatal("prune whose lock check failed succeeded, want non-zero error")
	}
	wantErr := fmt.Sprintf("skipped worktree %s: could not check whether it is in use: ", relID)
	if !strings.Contains(errOut.String(), wantErr) {
		t.Errorf("stderr = %q, want prefix %q", errOut.String(), wantErr)
	}
	if out.Len() != 0 {
		t.Errorf("stdout = %q, want empty", out.String())
	}
	if _, err := os.Stat(wt.Path); err != nil {
		t.Errorf("unverified worktree was removed: %v", err)
	}
}

func TestWorktreesPruneWarnsWhenProtectionUnavailable(t *testing.T) {
	original := pruneCodeWorktree
	t.Cleanup(func() { pruneCodeWorktree = original })
	pruneCodeWorktree = func(context.Context, string, string) (delegation.PruneResult, error) {
		return delegation.PruneResult{Removed: true, Unprotected: true}, nil
	}

	cmd := newWorktreesCommand(&cliFlags{})
	cmd.SetArgs([]string{"--prune", "unprotected-id"})
	var out, errOut bytes.Buffer
	cmd.SetOut(&out)
	cmd.SetErr(&errOut)
	if err := cmd.Execute(); err != nil {
		t.Fatalf("prune with degraded locking failed: %v", err)
	}
	wantWarn := "warning: in-use protection unavailable on this filesystem; removing anyway"
	if !strings.Contains(errOut.String(), wantWarn) {
		t.Errorf("stderr = %q, want %q", errOut.String(), wantWarn)
	}
	if !strings.Contains(out.String(), "removed worktree: unprotected-id") {
		t.Errorf("stdout = %q, want the removal message", out.String())
	}
}

func TestWorktreesPruneAllReportsUnverifiedWorktree(t *testing.T) {
	originalPrune := pruneAllCodeWorktrees
	t.Cleanup(func() { pruneAllCodeWorktrees = originalPrune })
	pruneAllCodeWorktrees = func(context.Context, string) (delegation.PruneAllResult, error) {
		return delegation.PruneAllResult{
			Removed:    1,
			Unverified: []string{"unverified-id"},
		}, nil
	}
	originalSweep := sweepStaleWorktreeDirs
	t.Cleanup(func() { sweepStaleWorktreeDirs = originalSweep })
	sweepStaleWorktreeDirs = func(context.Context, string, time.Time) (delegation.SweepResult, error) {
		return delegation.SweepResult{}, nil
	}

	cmd := newWorktreesCommand(&cliFlags{})
	cmd.SetArgs([]string{"--prune-all"})
	var out, errOut bytes.Buffer
	cmd.SetOut(&out)
	cmd.SetErr(&errOut)
	if err := cmd.Execute(); err != nil {
		t.Fatalf("prune-all with an unverified skip failed: %v", err)
	}
	if !strings.Contains(out.String(), "removed 1 worktree(s)") {
		t.Errorf("stdout = %q, want 'removed 1 worktree(s)'", out.String())
	}
	if want := "skipped unverified-id: could not check whether it is in use"; !strings.Contains(errOut.String(), want) {
		t.Errorf("stderr = %q, want %q", errOut.String(), want)
	}
}

func TestWorktreesPruneAll(t *testing.T) {
	repo, cleanup := setupTestRepo(t)
	defer cleanup()

	// Plant three worktrees; pruning all is the behaviour under test.
	for i := 1; i <= 3; i++ {
		plantWorktree(t, repo, filepath.Join(plantedBranchSegment, fmt.Sprintf("test-agent-%d", i)))
	}

	cwd, err := os.Getwd()
	if err != nil {
		t.Fatalf("get current directory: %v", err)
	}
	defer func() { _ = os.Chdir(cwd) }()

	if err := os.Chdir(repo); err != nil {
		t.Fatalf("chdir to repo: %v", err)
	}

	// Prune all.
	cmd := newWorktreesCommand(&cliFlags{})
	cmd.SetArgs([]string{"--prune-all"})

	var out bytes.Buffer
	cmd.SetOut(&out)

	err = cmd.Execute()
	if err != nil {
		t.Fatalf("command execution failed: %v", err)
	}

	output := out.String()
	if !strings.Contains(output, "removed 3 worktree(s)") {
		t.Errorf("expected 'removed 3 worktree(s)' in output, got: %q", output)
	}

	// Verify no worktrees remain.
	worktrees, err := delegation.ListCodeWorktrees(context.Background(), repo)
	if err != nil {
		t.Fatalf("list worktrees after prune-all: %v", err)
	}

	if len(worktrees) != 0 {
		t.Errorf("expected 0 worktrees remaining, got %d", len(worktrees))
	}
}

func TestWorktreesFlagValidation_ListAndPrune(t *testing.T) {
	repo, cleanup := setupTestRepo(t)
	defer cleanup()

	cwd, err := os.Getwd()
	if err != nil {
		t.Fatalf("get current directory: %v", err)
	}
	defer func() { _ = os.Chdir(cwd) }()

	if err := os.Chdir(repo); err != nil {
		t.Fatalf("chdir to repo: %v", err)
	}

	cmd := newWorktreesCommand(&cliFlags{})
	cmd.SetArgs([]string{"--list", "--prune", "test-agent"})

	var out bytes.Buffer
	var errOut bytes.Buffer
	cmd.SetOut(&out)
	cmd.SetErr(&errOut)

	err = cmd.Execute()
	if err == nil {
		t.Fatalf("expected error when combining --list and --prune, got nil")
	}

	if !strings.Contains(err.Error(), "exactly one") {
		t.Errorf("expected 'exactly one' error message, got: %v", err)
	}

	// Verify no action was taken (no worktrees exist).
	worktrees, err := delegation.ListCodeWorktrees(context.Background(), repo)
	if err != nil {
		t.Fatalf("list worktrees: %v", err)
	}
	if len(worktrees) != 0 {
		t.Errorf("expected no worktrees after failed command, got %d", len(worktrees))
	}
}

func TestWorktreesFlagValidation_PruneAndPruneAll(t *testing.T) {
	repo, cleanup := setupTestRepo(t)
	defer cleanup()

	cwd, err := os.Getwd()
	if err != nil {
		t.Fatalf("get current directory: %v", err)
	}
	defer func() { _ = os.Chdir(cwd) }()

	if err := os.Chdir(repo); err != nil {
		t.Fatalf("chdir to repo: %v", err)
	}

	cmd := newWorktreesCommand(&cliFlags{})
	cmd.SetArgs([]string{"--prune", "test-agent", "--prune-all"})

	var out bytes.Buffer
	var errOut bytes.Buffer
	cmd.SetOut(&out)
	cmd.SetErr(&errOut)

	err = cmd.Execute()
	if err == nil {
		t.Fatalf("expected error when combining --prune and --prune-all, got nil")
	}

	if !strings.Contains(err.Error(), "exactly one") {
		t.Errorf("expected 'exactly one' error message, got: %v", err)
	}
}

func TestWorktreesFlagValidation_NoFlags(t *testing.T) {
	repo, cleanup := setupTestRepo(t)
	defer cleanup()

	cwd, err := os.Getwd()
	if err != nil {
		t.Fatalf("get current directory: %v", err)
	}
	defer func() { _ = os.Chdir(cwd) }()

	if err := os.Chdir(repo); err != nil {
		t.Fatalf("chdir to repo: %v", err)
	}

	cmd := newWorktreesCommand(&cliFlags{})
	cmd.SetArgs([]string{})

	var out bytes.Buffer
	var errOut bytes.Buffer
	cmd.SetOut(&out)
	cmd.SetErr(&errOut)

	err = cmd.Execute()
	if err == nil {
		t.Fatalf("expected error when no flags provided, got nil")
	}

	if !strings.Contains(err.Error(), "exactly one") {
		t.Errorf("expected 'exactly one' error message, got: %v", err)
	}
}

func TestWorktreesListSingleWorktree(t *testing.T) {
	repo, cleanup := setupTestRepo(t)
	defer cleanup()

	ctx := context.Background()

	// Provision one worktree.
	_, err := delegation.ProvisionCodeWorktree(ctx, repo, "single-agent")
	if err != nil {
		t.Fatalf("provision worktree: %v", err)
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
	cmd.SetArgs([]string{"--list"})

	var out bytes.Buffer
	cmd.SetOut(&out)

	err = cmd.Execute()
	if err != nil {
		t.Fatalf("command execution failed: %v", err)
	}

	output := out.String()

	// Verify the header is printed.
	if !strings.Contains(output, "ID") {
		t.Errorf("expected header 'ID' in output, got: %q", output)
	}

	// Verify the single worktree appears.
	if !strings.Contains(output, "single-agent") {
		t.Errorf("expected 'single-agent' in output, got: %q", output)
	}
}

// TestWorktreeBaseResolvesSymlinkedRoot proves delegation worktree IDs stay
// relative when the project root is reached through a symlink: Git reports
// worktree paths as realpaths, so an unresolved base prints IDs containing "..".
func TestWorktreeBaseResolvesSymlinkedRoot(t *testing.T) {
	parent := t.TempDir()
	repo := filepath.Join(parent, "repo")
	if err := os.Mkdir(repo, 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", repo, err)
	}
	link := filepath.Join(parent, "link")
	if err := os.Symlink(repo, link); err != nil {
		t.Skipf("symlink unsupported: %v", err)
	}
	initRepoAt(t, link)

	if _, err := delegation.ProvisionCodeWorktree(context.Background(), link, "linked-root-agent"); err != nil {
		t.Fatalf("provision worktree: %v", err)
	}

	// The base must match the spelling Git reports for the worktree.
	gitPath := worktreeListingPath(t, link)
	base, err := delegation.WorktreeBase(link)
	if err != nil {
		t.Fatalf("WorktreeBase(%q) error = %v", link, err)
	}
	resolvedBase, err := filepath.EvalSymlinks(base)
	if err != nil {
		t.Fatalf("eval symlinks %s: %v", base, err)
	}
	if resolvedBase != base {
		t.Errorf("WorktreeBase(%q) = %q, want the resolved spelling %q", link, base, resolvedBase)
	}

	id, err := filepath.Rel(base, gitPath)
	if err != nil {
		t.Fatalf("relative ID for %q: %v", gitPath, err)
	}
	if id == ".." || strings.HasPrefix(id, ".."+string(filepath.Separator)) {
		t.Errorf("worktree ID %q for %q is not relative to the project root", id, gitPath)
	}
}

// TestWorktreesSymlinkedRootRoundTrip lists worktrees from a symlinked project
// root, then prunes each printed ID from the alias and the real root.
func TestWorktreesSymlinkedRootRoundTrip(t *testing.T) {
	parent := t.TempDir()
	repo := filepath.Join(parent, "repo")
	if err := os.Mkdir(repo, 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", repo, err)
	}
	alias := filepath.Join(parent, "alias")
	mustSymlink(t, repo, alias)
	initRepoAt(t, repo)

	ctx := context.Background()
	wt1, err := delegation.ProvisionCodeWorktree(ctx, repo, "alias-agent-1")
	if err != nil {
		t.Fatalf("provision first worktree: %v", err)
	}
	wt2, err := delegation.ProvisionCodeWorktree(ctx, repo, "alias-agent-2")
	if err != nil {
		t.Fatalf("provision second worktree: %v", err)
	}

	// IDs printed from the alias must stay relative: Git reports worktree paths
	// as realpaths, so the ID base has to be resolved too.
	ids := listWorktreeIDsFromRoot(t, alias)
	if len(ids) != 2 {
		t.Fatalf("listed %d worktree IDs (%q) from the alias root, want 2", len(ids), ids)
	}
	idByPath := make(map[string]string, len(ids))
	for _, id := range ids {
		if strings.Contains(id, "..") {
			t.Errorf("worktree ID %q is not relative to the project root", id)
		}
		matched := false
		for _, wt := range []delegation.CodeWorktree{wt1, wt2} {
			if strings.HasSuffix(filepath.Clean(wt.Path), id) {
				idByPath[wt.Path] = id
				matched = true
			}
		}
		if !matched {
			t.Errorf("worktree ID %q names neither provisioned worktree", id)
		}
	}
	if len(idByPath) != 2 {
		t.Fatalf("listed IDs %q do not name both provisioned worktrees", ids)
	}

	pruneWorktree(t, alias, wt1.Path, idByPath[wt1.Path])
	pruneWorktree(t, repo, wt2.Path, idByPath[wt2.Path])

	if ids = listWorktreeIDsFromRoot(t, alias); len(ids) != 0 {
		t.Errorf("listed %d worktree IDs (%q) after pruning, want 0", len(ids), ids)
	}
}

// listWorktreeIDsFromRoot runs a worktrees listing with projectRoot as the
// project directory and returns the printed IDs.
func listWorktreeIDsFromRoot(t *testing.T, projectRoot string) []string {
	t.Helper()
	cmd := newWorktreesCommand(&cliFlags{})
	cmd.SetContext(context.Background())
	var out bytes.Buffer
	cmd.SetOut(&out)
	if err := runWorktreesList(cmd, projectRoot); err != nil {
		t.Fatalf("list worktrees from %q: %v", projectRoot, err)
	}
	if strings.Contains(out.String(), "no worktrees provisioned") {
		return nil
	}
	var ids []string
	for _, line := range strings.Split(strings.TrimSpace(out.String()), "\n") {
		fields := strings.Fields(line)
		if len(fields) < 2 {
			t.Fatalf("unexpected worktrees line %q", line)
		}
		if fields[0] == "ID" {
			continue
		}
		ids = append(ids, fields[0])
	}
	return ids
}

// pruneWorktree prunes worktreePath by id from projectRoot and asserts the
// reported removal and the deleted directory.
func pruneWorktree(t *testing.T, projectRoot, worktreePath, id string) {
	t.Helper()
	cmd := newWorktreesCommand(&cliFlags{})
	cmd.SetContext(context.Background())
	var out bytes.Buffer
	cmd.SetOut(&out)
	if err := runWorktreesPrune(cmd, projectRoot, id); err != nil {
		t.Fatalf("prune worktree %q from %q: %v", id, projectRoot, err)
	}
	if want := "removed worktree: " + id; strings.TrimSpace(out.String()) != want {
		t.Errorf("prune output = %q, want %q", out.String(), want)
	}
	if _, err := os.Stat(worktreePath); !os.IsNotExist(err) {
		t.Errorf("worktree path %q still exists after prune (stat error = %v)", worktreePath, err)
	}
}

// worktreeListingPath returns the path Git lists for the single provisioned
// worktree, in Git's own spelling.
func worktreeListingPath(t *testing.T, projectRoot string) string {
	t.Helper()
	out := runCmdOutput(t, projectRoot, "git", "worktree", "list", "--porcelain")
	var paths []string
	for _, line := range strings.Split(out, "\n") {
		if path, ok := strings.CutPrefix(line, "worktree "); ok {
			paths = append(paths, path)
		}
	}
	if len(paths) != 2 {
		t.Fatalf("git lists %d worktrees (%q), want the repository and one delegation worktree", len(paths), paths)
	}
	return paths[1]
}

// Helper functions.

// plantedBranchSegment keeps a planted worktree path delegation-shaped without
// deriving the process identity: listing and pruning only filter on the
// delegate/ branch prefix.
const plantedBranchSegment = "planted"

// plantWorktree registers a delegation worktree at relID, a path relative to
// .steiner/worktrees, with a single git call. Tests whose subject is listing or
// pruning use it instead of ProvisionCodeWorktree, whose identity, prune,
// listing and verification calls belong to the provisioning tests. Git itself
// stays real, so the planted worktree is registered and removable like any
// other.
func plantWorktree(t *testing.T, repo, relID string) delegation.CodeWorktree {
	t.Helper()
	base, err := delegation.WorktreeBase(repo)
	if err != nil {
		t.Fatalf("resolve worktree base: %v", err)
	}
	branch := "delegate/" + filepath.ToSlash(relID)
	path := filepath.Join(base, relID)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("create planted worktree parent: %v", err)
	}
	// Match ProvisionCodeWorktree's host policy: registration must not run a
	// host-configured post-checkout hook or fsmonitor.
	if _, err := runFixtureGit(repo, nil,
		"-c", "core.hooksPath="+os.DevNull, "-c", "core.fsmonitor=false",
		"worktree", "add", "-b", branch, path, "HEAD"); err != nil {
		t.Fatalf("plant worktree %q: %v", relID, err)
	}
	return delegation.CodeWorktree{Path: path, Branch: branch}
}

// setupTestRepo returns a private copy of the shared template repository, so a
// test gets the one-commit fixture without starting git six times.
func setupTestRepo(t *testing.T) (string, func()) {
	t.Helper()
	tmpDir := t.TempDir()
	initRepoAt(t, tmpDir)

	cleanup := func() {
		// Cleanup is automatic with t.TempDir().
	}
	return tmpDir, cleanup
}

// initRepoAt turns dir, which must be empty, into a repository with one commit.
func initRepoAt(t *testing.T, dir string) {
	t.Helper()
	copyFixtureRepo(t, dir)
}

func runCmdOutput(t *testing.T, workDir string, args ...string) string {
	t.Helper()
	cmd := exec.CommandContext(context.Background(), args[0], args[1:]...)
	cmd.Dir = workDir
	var stdout, stderr strings.Builder
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		t.Fatalf("command %v failed: %v\nstderr: %s", args, err, stderr.String())
	}
	return stdout.String()
}
