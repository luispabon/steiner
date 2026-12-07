package delegation

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// TestParseWorktreeListPorcelain_NormalizesAndFiltersPaths feeds NUL-delimited
// porcelain (the form Git for Windows uses for forward-slash paths) and checks
// verbatim path parsing, native normalization, sibling exclusion, the delegate/
// branch filter, and case-folded Windows matching. Unix keeps exact comparison.
func TestParseWorktreeListPorcelain_NormalizesAndFiltersPaths(t *testing.T) {
	const delegationBaseRaw = "C:/work/repo/.steiner/worktrees"
	out := strings.Join([]string{
		"worktree C:/work/repo/.steiner/worktrees//./hash/branch/agent/",
		"HEAD 1111111111111111111111111111111111111111",
		"branch refs/heads/delegate/hash/branch/agent",
		"",
		"worktree C:/work/repo/.steiner/worktrees/hash/branch/agent with space",
		"HEAD 1111111111111111111111111111111111111111",
		"branch refs/heads/delegate/space",
		"",
		"worktree C:/work/repo/.steiner/worktrees/hash/branch/line\nbreak",
		"HEAD 1111111111111111111111111111111111111111",
		"branch refs/heads/delegate/newline",
		"",
		"worktree C:/work/repo/.steiner/worktrees-other/foo",
		"HEAD 1111111111111111111111111111111111111111",
		"branch refs/heads/delegate/sibling",
		"",
		"worktree C:/work/repo/.steiner/worktrees/foreign",
		"HEAD 1111111111111111111111111111111111111111",
		"branch refs/heads/oneshot-run-1",
		"",
		"worktree C:/work/repo/.steiner/worktreesX/foo",
		"HEAD 1111111111111111111111111111111111111111",
		"branch refs/heads/delegate/prefix-twin",
		"",
		"worktree C:/work/repo/.steiner/worktrees/caps",
		"HEAD 1111111111111111111111111111111111111111",
		"branch refs/heads/Delegate/caps",
		"",
		"worktree C:/work/repo/.STEINER/Worktrees/mixed",
		"HEAD 1111111111111111111111111111111111111111",
		"branch refs/heads/delegate/mixed",
		"",
	}, "\x00")

	entries := parseWorktreeListPorcelain(out)
	if len(entries) != 8 {
		t.Fatalf("parseWorktreeListPorcelain returned %d entries, want 8", len(entries))
	}
	for _, entry := range entries {
		if want := filepath.Clean(filepath.FromSlash(entry.Path)); entry.Path != want {
			t.Errorf("entry path %q is not normalized, want %q", entry.Path, want)
		}
		if runtime.GOOS == "windows" && strings.Contains(entry.Path, "/") {
			t.Errorf("entry path %q still uses forward slashes on Windows", entry.Path)
		}
	}
	if entries[0].Branch != "delegate/hash/branch/agent" {
		t.Errorf("first entry branch = %q, want delegate/hash/branch/agent", entries[0].Branch)
	}
	if !strings.HasSuffix(entries[1].Path, "agent with space") || entries[1].Branch != "delegate/space" {
		t.Errorf("spaced path entry = %+v, want full path ending in \"agent with space\"", entries[1])
	}
	if !strings.HasSuffix(entries[2].Path, "line\nbreak") || entries[2].Branch != "delegate/newline" {
		t.Errorf("newline path entry = %+v, want full path ending in a newline", entries[2])
	}

	delegationBase := filepath.Clean(filepath.FromSlash(delegationBaseRaw))
	got := delegationWorktrees(entries, delegationBase)
	wantCount := 3
	if runtime.GOOS == "windows" {
		// Mixed-case base matches only where the filesystem ignores case.
		wantCount = 4
	}
	if len(got) != wantCount {
		t.Fatalf("delegationWorktrees returned %d worktrees, want %d: %+v", len(got), wantCount, got)
	}
	for _, worktree := range got {
		if strings.Contains(worktree.Path, "worktrees-other") || strings.Contains(worktree.Path, "worktreesX") {
			t.Errorf("delegationWorktrees included sibling path %q", worktree.Path)
		}
		if strings.Contains(worktree.Path, "foreign") {
			t.Errorf("delegationWorktrees included non-delegate branch %q", worktree.Path)
		}
	}
}

// TestDelegationWorktrees_ExactCaseOnUnix pins case-sensitive matching on Unix
// so Windows case folding does not leak into other hosts.
func TestDelegationWorktrees_ExactCaseOnUnix(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows matches path case-insensitively by design")
	}
	base := filepath.Join("repo", ".steiner", "worktrees")
	mixed := filepath.Join(strings.ToUpper(base), "mixed")
	got := delegationWorktrees([]CodeWorktree{{Path: mixed, Branch: "delegate/mixed"}}, base)
	if len(got) != 0 {
		t.Fatalf("delegationWorktrees matched mixed-case path %q on Unix: %+v", mixed, got)
	}
}

// TestListCodeWorktreesWithHostGit_NormalizedPathsPrune uses the host git seam
// with an explicitly replaced environment, then prunes through the cancellation
// helper that derives its relID from the listed native path.
func TestListCodeWorktreesWithHostGit_NormalizedPathsPrune(t *testing.T) {
	ctx := context.Background()
	repo := setupTestRepo(t)
	t.Cleanup(resetProcessHashForTesting)

	provisioned, err := ProvisionCodeWorktree(ctx, repo, "list-normalize")
	if err != nil {
		t.Fatalf("provision worktree: %v", err)
	}
	options := HostGitOptions{Env: os.Environ()}

	list, err := ListCodeWorktreesWithHostGit(ctx, repo, options)
	if err != nil {
		t.Fatalf("ListCodeWorktreesWithHostGit: %v", err)
	}
	if len(list) != 1 {
		t.Fatalf("ListCodeWorktreesWithHostGit returned %d worktrees, want 1", len(list))
	}
	listed := list[0]
	if listed.Path != filepath.Clean(filepath.FromSlash(listed.Path)) {
		t.Errorf("listed path %q is not native-normalized", listed.Path)
	}
	if listed.Branch != provisioned.Branch {
		t.Errorf("listed branch = %q, want %q", listed.Branch, provisioned.Branch)
	}
	if runtime.GOOS == "windows" && strings.Contains(listed.Path, "/") {
		t.Errorf("listed path %q still uses forward slashes on Windows", listed.Path)
	}

	delegationBase := filepath.Join(repo, ".steiner", "worktrees")
	relID, err := filepath.Rel(delegationBase, listed.Path)
	if err != nil {
		t.Fatalf("filepath.Rel(%q, %q): %v", delegationBase, listed.Path, err)
	}
	if relID == ".." || strings.HasPrefix(relID, ".."+string(filepath.Separator)) {
		t.Fatalf("relID %q escapes the delegation base", relID)
	}
	if filepath.Base(relID) != "list-normalize" {
		t.Errorf("relID = %q, want suffix list-normalize", relID)
	}

	removed, err := pruneCodeWorktreeWithHostGit(repo, listed, options)
	if err != nil {
		t.Fatalf("prune cancellation worktree: %v", err)
	}
	if !removed {
		t.Fatal("prune cancellation worktree reported removed=false")
	}
	if _, err := os.Stat(listed.Path); !os.IsNotExist(err) {
		t.Errorf("worktree path still exists after prune: stat error = %v", err)
	}
	list, err = ListCodeWorktreesWithHostGit(ctx, repo, options)
	if err != nil {
		t.Fatalf("ListCodeWorktreesWithHostGit after prune: %v", err)
	}
	if len(list) != 0 {
		t.Errorf("ListCodeWorktreesWithHostGit after prune returned %d worktrees, want 0", len(list))
	}
}

// TestListCodeWorktreesWithHostGit_WindowsMixedCaseProjectRoot lists through a
// projectRoot whose case differs from the path Git recorded for the worktree.
// Only a case-insensitive host can resolve both spellings to one directory.
func TestListCodeWorktreesWithHostGit_WindowsMixedCaseProjectRoot(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("mixed-case path equivalence requires a case-insensitive filesystem")
	}
	ctx := context.Background()
	repo := setupTestRepo(t)
	t.Cleanup(resetProcessHashForTesting)

	provisioned, err := ProvisionCodeWorktree(ctx, repo, "mixed-case")
	if err != nil {
		t.Fatalf("provision worktree: %v", err)
	}
	altRoot := strings.ToUpper(repo)
	if altRoot == repo {
		t.Fatalf("test invariant: upper-cased project root %q equals original", repo)
	}
	options := HostGitOptions{Env: os.Environ()}

	list, err := ListCodeWorktreesWithHostGit(ctx, altRoot, options)
	if err != nil {
		t.Fatalf("ListCodeWorktreesWithHostGit with mixed-case root: %v", err)
	}
	if len(list) != 1 {
		t.Fatalf("ListCodeWorktreesWithHostGit with mixed-case root returned %d worktrees, want 1: %+v", len(list), list)
	}
	if !strings.EqualFold(list[0].Path, provisioned.Path) {
		t.Errorf("listed path = %q, want case-insensitive match for %q", list[0].Path, provisioned.Path)
	}

	relID, err := filepath.Rel(filepath.Join(altRoot, ".steiner", "worktrees"), list[0].Path)
	if err != nil {
		t.Fatalf("filepath.Rel with mixed-case base: %v", err)
	}
	wantRelID, err := filepath.Rel(filepath.Join(repo, ".steiner", "worktrees"), provisioned.Path)
	if err != nil {
		t.Fatalf("filepath.Rel with recorded base: %v", err)
	}
	if !strings.EqualFold(relID, wantRelID) {
		t.Errorf("relID = %q, want case-insensitive match for %q", relID, wantRelID)
	}
}
