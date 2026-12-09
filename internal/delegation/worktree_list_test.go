package delegation

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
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

const (
	porcelainTestHEAD   = "1111111111111111111111111111111111111111"
	porcelainTestHEAD64 = "1111111111111111111111111111111111111111111111111111111111111111"
)

// gitExit129Error obtains the same wrapped exit status older Git returns for
// the unsupported -z option by running this test binary as a helper process.
func gitExit129Error(ctx context.Context, t *testing.T) error {
	t.Helper()
	cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=TestExit129HelperProcess")
	cmd.Env = append(os.Environ(), "STEINER_TEST_EXIT_CODE=129")
	err := cmd.Run()
	var exitErr *exec.ExitError
	if !errors.As(err, &exitErr) || exitErr.ExitCode() != 129 {
		t.Fatalf("setup: helper process error = %v, want exit code 129", err)
	}
	return fmt.Errorf("git worktree list --porcelain -z: %w: unknown switch `z'", err)
}

// TestExit129HelperProcess exits with STEINER_TEST_EXIT_CODE when set by
// gitExit129Error.
func TestExit129HelperProcess(t *testing.T) {
	value := os.Getenv("STEINER_TEST_EXIT_CODE")
	if value == "" {
		t.Skip("helper process only")
	}
	code, err := strconv.Atoi(value)
	if err != nil {
		os.Exit(2)
	}
	os.Exit(code)
}

// TestGitOutputHostPreservesExit129 verifies the real host Git wrapper keeps
// the exec.ExitError reachable so the -z fallback can detect the usage status.
func TestGitOutputHostPreservesExit129(t *testing.T) {
	repo := setupTestRepo(t)
	_, err := gitOutputHost(context.Background(), repo, HostGitOptions{Env: os.Environ()}, "worktree", "list", "--unsupported-option")
	if err == nil {
		t.Fatal("gitOutputHost accepted an unsupported worktree option")
	}
	if !isUnsupportedWorktreeListZ(err) {
		t.Fatalf("gitOutputHost error = %v, want an exit-129 usage error", err)
	}
}

// TestParseWorktreeListPorcelainNewline_Spaces checks the pre-2.36 fallback
// parser keeps full paths with spaces and requires the final blank line real
// Git emits.
func TestParseWorktreeListPorcelainNewline_Spaces(t *testing.T) {
	const pathRaw = "/repo/Parent Dir/.steiner/worktrees/h/b/agent with space"
	out := "worktree " + pathRaw + "\nHEAD " + porcelainTestHEAD + "\nbranch refs/heads/delegate/space\n\n"
	entries, err := parseWorktreeListPorcelainNewline(out)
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
}

// TestParseWorktreeListPorcelainNewline_StrictAttributes accepts only the
// attributes older Git emits and rejects everything else.
func TestParseWorktreeListPorcelainNewline_StrictAttributes(t *testing.T) {
	valid := []string{
		"worktree /p/a\nHEAD " + porcelainTestHEAD + "\n\n",
		"worktree /p/a\nHEAD " + porcelainTestHEAD64 + "\n\n",
		"worktree /p/a\nHEAD " + porcelainTestHEAD + "\nbranch refs/heads/delegate/a\n\n",
		"worktree /p/a\nHEAD " + porcelainTestHEAD + "\ndetached\n\n",
		"worktree /p/a\nHEAD " + porcelainTestHEAD + "\nbare\n\n",
		"worktree /p/a\nHEAD " + porcelainTestHEAD + "\nlocked\n\n",
		"worktree /p/a\nHEAD " + porcelainTestHEAD + "\nlocked in use\n\n",
		"worktree /p/a\nHEAD " + porcelainTestHEAD + "\nprunable\n\n",
		"worktree /p/a\nHEAD " + porcelainTestHEAD + "\nprunable stale\n\n",
	}
	for i, out := range valid {
		entries, err := parseWorktreeListPorcelainNewline(out)
		if err != nil {
			t.Errorf("valid output %d rejected: %v", i, err)
			continue
		}
		if len(entries) != 1 {
			t.Errorf("valid output %d parsed %d entries, want 1", i, len(entries))
		}
	}

	invalid := []string{
		"worktree /p/a\nHEAD 1\n\n",
		"worktree /p/a\nHEAD " + porcelainTestHEAD[1:] + "\n\n",
		"worktree /p/a\nHEAD 111111111111111111111111111111111111111g\n\n",
		"worktree /p/a\nHEAD " + porcelainTestHEAD + "\nbranch main\n\n",
		"worktree /p/a\nHEAD " + porcelainTestHEAD + "\nunknown attribute\n\n",
	}
	for i, out := range invalid {
		if _, err := parseWorktreeListPorcelainNewline(out); err == nil {
			t.Errorf("invalid output %d accepted: %q", i, out)
		}
	}
}

// TestParseWorktreeListPorcelainNewline_RequiresTerminatorAndRecords rejects
// empty output, a listing with no records, and output missing the final blank
// line.
func TestParseWorktreeListPorcelainNewline_RequiresTerminatorAndRecords(t *testing.T) {
	cases := map[string]string{
		"empty":               "",
		"no records":          "\n\n",
		"missing final blank": "worktree /p\nHEAD " + porcelainTestHEAD + "\n",
		"no trailing newline": "worktree /p\nHEAD " + porcelainTestHEAD,
	}
	for name, out := range cases {
		t.Run(name, func(t *testing.T) {
			if _, err := parseWorktreeListPorcelainNewline(out); err == nil {
				t.Errorf("accepted newline output %q", out)
			}
		})
	}
}

// TestParseWorktreeListPorcelainNewline_RejectsDuplicateAndContinuationPaths
// rejects a repeated path under samePath and a newline inside a path, which
// would otherwise appear as a continuation line and a phantom second record.
func TestParseWorktreeListPorcelainNewline_RejectsDuplicateAndContinuationPaths(t *testing.T) {
	exact := "worktree /p/.steiner/worktrees/h/a\nHEAD " + porcelainTestHEAD + "\nbranch refs/heads/delegate/a\n\n" +
		"worktree /p/.steiner/worktrees/h/a\nHEAD " + porcelainTestHEAD + "\nbranch refs/heads/delegate/b\n\n"
	if _, err := parseWorktreeListPorcelainNewline(exact); err == nil {
		t.Error("duplicate worktree path accepted")
	}

	continuation := "worktree /p/.steiner/worktrees/h/a\nHEAD " + porcelainTestHEAD + "\nbranch refs/heads/delegate/a\n\n" +
		"worktree /p/.steiner/worktrees/h/a\nb\nHEAD " + porcelainTestHEAD + "\nbranch refs/heads/delegate/b\n\n"
	if _, err := parseWorktreeListPorcelainNewline(continuation); err == nil {
		t.Error("newline continuation in a worktree path accepted")
	}

	mixed := "worktree " + strings.ToUpper("/p/.steiner/worktrees/h/a") + "\nHEAD " + porcelainTestHEAD + "\n\n" +
		"worktree /p/.steiner/worktrees/h/a\nHEAD " + porcelainTestHEAD + "\n\n"
	_, err := parseWorktreeListPorcelainNewline(mixed)
	if runtime.GOOS == "windows" && err == nil {
		t.Error("case-variant duplicate accepted on Windows")
	}
	if runtime.GOOS != "windows" && err != nil {
		t.Errorf("case-variant paths rejected on Unix: %v", err)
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
			nlOut: "HEAD " + porcelainTestHEAD + "\nbranch refs/heads/delegate/ghost\n\n",
		},
		{
			name:  "empty path",
			zOut:  "worktree \x00HEAD 1\x00\x00",
			nlOut: "worktree \nHEAD " + porcelainTestHEAD + "\n\n",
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

// TestParseWorktreeListPorcelainZ_RequiresRecordTerminator rejects empty NUL
// output and output that lacks the empty field closing the final record.
func TestParseWorktreeListPorcelainZ_RequiresRecordTerminator(t *testing.T) {
	for _, out := range []string{
		"",
		"worktree /p\x00HEAD 1",
		"worktree /p\x00HEAD 1\x00",
		"worktree /p\x00",
	} {
		if _, err := parseWorktreeListPorcelainZ(out); err == nil {
			t.Errorf("accepted NUL output without a record terminator: %q", out)
		}
	}
}

// TestParseWorktreeListPorcelain_UnknownAttributesAndReset keeps NUL mode
// tolerant of unknown attributes, resets record state between entries, and
// accepts only known newline-mode attributes.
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

	nlOut := "worktree /p/a\nHEAD " + porcelainTestHEAD + "\nlocked reason\nbranch refs/heads/delegate/a\n\n" +
		"worktree /p/b\nHEAD " + porcelainTestHEAD + "\ndetached\n\n"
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

// TestGitWorktreePorcelainNewlineEndsWithBlankLine confirms the real Git
// terminator the fallback parser requires.
func TestGitWorktreePorcelainNewlineEndsWithBlankLine(t *testing.T) {
	ctx := context.Background()
	repo := setupTestRepo(t)
	t.Cleanup(resetProcessHashForTesting)
	if _, err := ProvisionCodeWorktree(ctx, repo, "porcelain-terminator"); err != nil {
		t.Fatalf("provision worktree: %v", err)
	}
	out, err := gitOutputHost(ctx, repo, HostGitOptions{Env: os.Environ()}, "worktree", "list", "--porcelain")
	if err != nil {
		t.Fatalf("git worktree list --porcelain: %v", err)
	}
	if !strings.HasSuffix(out, "\n\n") {
		t.Fatalf("porcelain output does not end with a blank line: %q", out[len(out)-16:])
	}
	entries, err := parseWorktreeListPorcelainNewline(out)
	if err != nil {
		t.Fatalf("parse real Git porcelain: %v", err)
	}
	if len(entries) < 2 {
		t.Fatalf("parsed %d entries, want at least 2", len(entries))
	}
}

// TestListWorktreeEntriesHost_FallsBackToNewlinePorcelain simulates the Git
// usage error (exit 129) for -z and requires the newline retry.
func TestListWorktreeEntriesHost_FallsBackToNewlinePorcelain(t *testing.T) {
	const pathRaw = "/repo/Parent Dir/.steiner/worktrees/h/b/agent with space"
	newlineOut := "worktree " + pathRaw + "\nHEAD " + porcelainTestHEAD + "\nbranch refs/heads/delegate/space\n\n"

	original := worktreeListGitOutput
	t.Cleanup(func() { worktreeListGitOutput = original })
	var argsSeen [][]string
	worktreeListGitOutput = func(ctx context.Context, _ string, _ HostGitOptions, args ...string) (string, error) {
		argsSeen = append(argsSeen, args)
		if slices.Contains(args, "-z") {
			return "", gitExit129Error(ctx, t)
		}
		return newlineOut, nil
	}

	listing, err := listWorktreeListingHost(context.Background(), "/repo", HostGitOptions{})
	if err != nil {
		t.Fatalf("listWorktreeListingHost: %v", err)
	}
	if len(listing.entries) != 1 {
		t.Fatalf("parsed %d entries, want 1", len(listing.entries))
	}
	if want := filepath.Clean(filepath.FromSlash(pathRaw)); listing.entries[0].Path != want {
		t.Errorf("path = %q, want %q", listing.entries[0].Path, want)
	}
	if !listing.newlineFallback {
		t.Error("newline fallback listing was not marked as fallback-derived")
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
}

// TestListWorktreeEntriesHost_ZEntriesAreNotFallback pins the listing-level
// provenance flag: entries from NUL-delimited porcelain are not fallback-derived.
func TestListWorktreeEntriesHost_ZEntriesAreNotFallback(t *testing.T) {
	zOut := "worktree /repo/.steiner/worktrees/h/b/a\x00HEAD " + porcelainTestHEAD +
		"\x00branch refs/heads/delegate/a\x00\x00"
	original := worktreeListGitOutput
	t.Cleanup(func() { worktreeListGitOutput = original })
	worktreeListGitOutput = func(context.Context, string, HostGitOptions, ...string) (string, error) {
		return zOut, nil
	}

	listing, err := listWorktreeListingHost(context.Background(), "/repo", HostGitOptions{})
	if err != nil {
		t.Fatalf("listWorktreeListingHost: %v", err)
	}
	if len(listing.entries) != 1 {
		t.Fatalf("parsed %d entries, want 1", len(listing.entries))
	}
	if listing.newlineFallback {
		t.Error("NUL porcelain listing was marked as fallback-derived")
	}
}

// TestListWorktreeEntriesHost_MalformedZOutputDoesNotFallBack makes a
// successful -z response malformed and requires a hard error without a retry.
func TestListWorktreeEntriesHost_MalformedZOutputDoesNotFallBack(t *testing.T) {
	original := worktreeListGitOutput
	t.Cleanup(func() { worktreeListGitOutput = original })
	calls := 0
	worktreeListGitOutput = func(_ context.Context, _ string, _ HostGitOptions, _ ...string) (string, error) {
		calls++
		return "worktree /repo/truncated", nil
	}

	_, err := listWorktreeEntriesHost(context.Background(), "/repo", HostGitOptions{})
	if err == nil {
		t.Fatal("malformed -z output did not fail the listing")
	}
	if calls != 1 {
		t.Errorf("git invoked %d times, want 1 with no fallback", calls)
	}
}

// TestListWorktreeEntriesHost_NonUsageErrorDoesNotFallBack propagates errors
// other than the exit-129 unsupported-option status.
func TestListWorktreeEntriesHost_NonUsageErrorDoesNotFallBack(t *testing.T) {
	original := worktreeListGitOutput
	t.Cleanup(func() { worktreeListGitOutput = original })
	calls := 0
	worktreeListGitOutput = func(_ context.Context, _ string, _ HostGitOptions, _ ...string) (string, error) {
		calls++
		return "", errors.New("simulated repository failure")
	}

	_, err := listWorktreeEntriesHost(context.Background(), "/repo", HostGitOptions{})
	if err == nil || !strings.Contains(err.Error(), "simulated repository failure") {
		t.Fatalf("listing error = %v, want the simulated failure surfaced", err)
	}
	if calls != 1 {
		t.Errorf("git invoked %d times, want 1 with no fallback", calls)
	}
}

// TestListWorktreeEntriesHost_RejectsNewlineProjectRoot refuses the newline
// fallback when the project root itself contains a newline.
func TestListWorktreeEntriesHost_RejectsNewlineProjectRoot(t *testing.T) {
	original := worktreeListGitOutput
	t.Cleanup(func() { worktreeListGitOutput = original })
	calls := 0
	worktreeListGitOutput = func(ctx context.Context, _ string, _ HostGitOptions, _ ...string) (string, error) {
		calls++
		return "", gitExit129Error(ctx, t)
	}

	_, err := listWorktreeEntriesHost(context.Background(), "/repo\nroot", HostGitOptions{})
	if err == nil || !strings.Contains(err.Error(), "newline") {
		t.Fatalf("listing error = %v, want newline project root rejection", err)
	}
	if calls != 1 {
		t.Errorf("git invoked %d times, want 1 with no fallback", calls)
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

// TestDelegationWorktrees_ExcludesDelegationBase proves an entry registered at
// the base directory itself is never listed: its ID would be ".", and pruning
// that ID would take every sibling worktree with it.
func TestDelegationWorktrees_ExcludesDelegationBase(t *testing.T) {
	base := filepath.Clean(filepath.FromSlash("C:/work/repo/.steiner/worktrees"))
	nested := filepath.Join(base, "hash", "branch", "agent")
	cases := []struct {
		name    string
		entries []CodeWorktree
		want    []string
	}{
		{
			name:    "base entry only",
			entries: []CodeWorktree{{Path: base, Branch: "delegate/base/agent"}},
		},
		{
			name: "base entry alongside nested worktree",
			entries: []CodeWorktree{
				{Path: base, Branch: "delegate/base/agent"},
				{Path: nested, Branch: "delegate/hash/branch/agent"},
			},
			want: []string{nested},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := delegationWorktrees(tc.entries, base)
			paths := make([]string, len(got))
			for i, worktree := range got {
				paths[i] = worktree.Path
			}
			if !slices.Equal(paths, tc.want) {
				t.Errorf("delegationWorktrees paths = %v, want %v", paths, tc.want)
			}
		})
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

	delegationBase := delegationBaseForTest(t, repo)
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
