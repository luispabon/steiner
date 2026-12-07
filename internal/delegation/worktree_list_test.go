package delegation

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"slices"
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
		"",
	}, "\x00")

	entries, err := parseWorktreeListPorcelainZ(out)
	if err != nil {
		t.Fatalf("parseWorktreeListPorcelainZ: %v", err)
	}
	if len(entries) != 8 {
		t.Fatalf("parseWorktreeListPorcelainZ returned %d entries, want 8", len(entries))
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

// TestParseWorktreeListPorcelainNewline_SpacesAndMissingFinalBlank checks the
// pre-2.36 fallback parser keeps full paths with spaces and accepts EOF as the
// end of the last record.
func TestParseWorktreeListPorcelainNewline_SpacesAndMissingFinalBlank(t *testing.T) {
	const pathRaw = "/repo/Parent Dir/.steiner/worktrees/h/b/agent with space"
	cases := []struct {
		name string
		out  string
	}{
		{"blank line terminator", "worktree " + pathRaw + "\nHEAD 1\nbranch refs/heads/delegate/space\n\n"},
		{"EOF without trailing newline", "worktree " + pathRaw + "\nHEAD 1\nbranch refs/heads/delegate/space"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			entries, err := parseWorktreeListPorcelainNewline(tc.out)
			if err != nil {
				t.Fatalf("parseWorktreeListPorcelainNewline: %v", err)
			}
			if len(entries) != 1 {
				t.Fatalf("parsed %d entries, want 1", len(entries))
			}
			if want := filepath.Clean(filepath.FromSlash(pathRaw)); entries[0].Path != want {
				t.Errorf("path = %q, want %q", entries[0].Path, want)
			}
			if entries[0].Branch != "delegate/space" {
				t.Errorf("branch = %q, want delegate/space", entries[0].Branch)
			}
		})
	}
}

// TestParseWorktreeListPorcelain_MalformedInputFails pins strict parsing in
// both porcelain modes: attributes before the worktree line, an empty path,
// and duplicate worktree lines are protocol errors, not partial entries.
func TestParseWorktreeListPorcelain_MalformedInputFails(t *testing.T) {
	cases := []struct {
		name  string
		zOut  string
		nlOut string
	}{
		{
			name:  "attribute before worktree",
			zOut:  "HEAD 1\x00branch refs/heads/delegate/ghost\x00\x00",
			nlOut: "HEAD 1\nbranch refs/heads/delegate/ghost\n\n",
		},
		{
			name:  "empty path",
			zOut:  "worktree \x00HEAD 1\x00\x00",
			nlOut: "worktree \nHEAD 1\n\n",
		},
		{
			name:  "duplicate worktree",
			zOut:  "worktree /p/one\x00worktree /p/two\x00\x00",
			nlOut: "worktree /p/one\nworktree /p/two\n\n",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := parseWorktreeListPorcelainZ(tc.zOut); err == nil {
				t.Error("NUL parser accepted malformed output")
			}
			if _, err := parseWorktreeListPorcelainNewline(tc.nlOut); err == nil {
				t.Error("newline parser accepted malformed output")
			}
		})
	}
}

// TestParseWorktreeListPorcelainZ_RequiresRecordTerminator rejects NUL output
// that lacks the empty field closing the final record.
func TestParseWorktreeListPorcelainZ_RequiresRecordTerminator(t *testing.T) {
	for _, out := range []string{
		"worktree /p\x00HEAD 1",
		"worktree /p\x00HEAD 1\x00",
		"worktree /p\x00",
	} {
		if _, err := parseWorktreeListPorcelainZ(out); err == nil {
			t.Errorf("accepted NUL output without a record terminator: %q", out)
		}
	}
}

// TestParseWorktreeListPorcelain_UnknownAttributesAndReset allows unknown
// attributes after the worktree line and clears record state between entries.
func TestParseWorktreeListPorcelain_UnknownAttributesAndReset(t *testing.T) {
	zOut := "worktree /p/.steiner/worktrees/h/a\x00HEAD 1\x00detached\x00locked in use\x00branch refs/heads/delegate/a\x00\x00" +
		"worktree /p/.steiner/worktrees/h/b\x00HEAD 2\x00prunable stale\x00\x00"
	zEntries, err := parseWorktreeListPorcelainZ(zOut)
	if err != nil {
		t.Fatalf("parseWorktreeListPorcelainZ: %v", err)
	}
	if len(zEntries) != 2 {
		t.Fatalf("NUL parser returned %d entries, want 2", len(zEntries))
	}
	if zEntries[0].Branch != "delegate/a" || zEntries[1].Branch != "" {
		t.Errorf("NUL branches = %q, %q; want delegate/a then empty", zEntries[0].Branch, zEntries[1].Branch)
	}

	nlOut := "worktree /p/a\nHEAD 1\nlocked reason\nbranch refs/heads/delegate/a\n\n" +
		"worktree /p/b\nHEAD 2\ndetached\n"
	nlEntries, err := parseWorktreeListPorcelainNewline(nlOut)
	if err != nil {
		t.Fatalf("parseWorktreeListPorcelainNewline: %v", err)
	}
	if len(nlEntries) != 2 {
		t.Fatalf("newline parser returned %d entries, want 2", len(nlEntries))
	}
	if nlEntries[0].Branch != "delegate/a" || nlEntries[1].Branch != "" {
		t.Errorf("newline branches = %q, %q; want delegate/a then empty", nlEntries[0].Branch, nlEntries[1].Branch)
	}
}

// TestListWorktreeEntriesHost_FallsBackToNewlinePorcelain simulates Git older
// than 2.36 and a corrupt -z response; both must retry newline porcelain and
// only use its parsed result.
func TestListWorktreeEntriesHost_FallsBackToNewlinePorcelain(t *testing.T) {
	const pathRaw = "/repo/Parent Dir/.steiner/worktrees/h/b/agent with space"
	newlineOut := "worktree " + pathRaw + "\nHEAD 1\nbranch refs/heads/delegate/space\n\n"
	cases := []struct {
		name    string
		zOutput string
		zErr    error
	}{
		{"git without -z", "", errors.New("unknown switch `z'")},
		{"malformed -z output", "worktree /repo/truncated", nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			original := worktreeListGitOutput
			t.Cleanup(func() { worktreeListGitOutput = original })
			var argsSeen [][]string
			worktreeListGitOutput = func(_ context.Context, _ string, _ HostGitOptions, args ...string) (string, error) {
				argsSeen = append(argsSeen, args)
				if slices.Contains(args, "-z") {
					return tc.zOutput, tc.zErr
				}
				return newlineOut, nil
			}

			entries, err := listWorktreeEntriesHost(context.Background(), "/repo", HostGitOptions{})
			if err != nil {
				t.Fatalf("listWorktreeEntriesHost: %v", err)
			}
			if len(entries) != 1 {
				t.Fatalf("parsed %d entries, want 1", len(entries))
			}
			if want := filepath.Clean(filepath.FromSlash(pathRaw)); entries[0].Path != want {
				t.Errorf("path = %q, want %q", entries[0].Path, want)
			}
			if len(argsSeen) != 2 {
				t.Fatalf("git invoked %d times, want 2: %v", len(argsSeen), argsSeen)
			}
			if !slices.Contains(argsSeen[0], "-z") {
				t.Errorf("first invocation = %v, want -z porcelain", argsSeen[0])
			}
			if slices.Contains(argsSeen[1], "-z") {
				t.Errorf("second invocation = %v, want newline porcelain", argsSeen[1])
			}
		})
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
