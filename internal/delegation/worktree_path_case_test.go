package delegation

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// TestIsProtectedWorktree_CaseSemantics pins protected-path matching: exact on
// Unix, case-folded on Windows where both spellings name one directory.
func TestIsProtectedWorktree_CaseSemantics(t *testing.T) {
	base := filepath.Join("repo", ".steiner", "worktrees", "hash", "branch", "agent")
	mixed := strings.ToUpper(base)
	if mixed == base {
		t.Fatal("test invariant: mixed-case path equals base")
	}

	cases := []struct {
		name      string
		path      string
		protected []string
		want      bool
	}{
		{"exact", base, []string{base}, true},
		{"unclean exact", base + string(filepath.Separator) + ".", []string{base}, true},
		{"mixed case", mixed, []string{base}, runtime.GOOS == "windows"},
		{"different path", filepath.Join("repo", ".steiner", "worktrees", "other"), []string{base}, false},
		{"no protected paths", base, nil, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := isProtectedWorktree(tc.path, tc.protected); got != tc.want {
				t.Errorf("isProtectedWorktree(%q, %v) = %v, want %v", tc.path, tc.protected, got, tc.want)
			}
		})
	}
}

// TestIsProtectedWorktree_FailsClosedOnUnresolvablePath proves an unresolvable
// protected entry or candidate counts as protected: it may still name the kept
// worktree, and skipping a prune is recoverable while removing kept work is not.
func TestIsProtectedWorktree_FailsClosedOnUnresolvablePath(t *testing.T) {
	path := filepath.Join(t.TempDir(), "agent")
	unresolvable := "bad\x00path"
	if _, err := worktreeRoot(unresolvable); err == nil {
		t.Fatalf("test invariant: %q resolves on this host", unresolvable)
	}
	if !isProtectedWorktree(path, []string{unresolvable}) {
		t.Error("unresolvable protected entry must count as protected")
	}
	if !isProtectedWorktree(unresolvable, []string{path}) {
		t.Error("unresolvable candidate path must count as protected")
	}
}

// TestHasPathPrefix_CaseSemantics pins prefix matching: exact on Unix,
// case-folded on Windows exactly like samePath. Folding walks runes, so a fold
// that changes byte length (U+212A folds to "k") still matches the prefix.
func TestHasPathPrefix_CaseSemantics(t *testing.T) {
	sep := string(filepath.Separator)
	prefix := filepath.Join("repo", ".steiner", "worktrees") + sep
	cases := []struct {
		name   string
		path   string
		prefix string
		want   bool
	}{
		{"exact", prefix + "hash" + sep + "branch", prefix, true},
		{"case variant", strings.ToUpper(prefix) + "hash", prefix, runtime.GOOS == "windows"},
		{"sibling directory", filepath.Join("repo", ".steiner", "worktrees-other") + sep, prefix, false},
		{"path without the separator", strings.TrimSuffix(prefix, sep), prefix, false},
		{"empty prefix", prefix + "hash", "", true},
		{"fold of another byte length", "k" + sep + "hash", "\u212a" + sep, runtime.GOOS == "windows"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := hasPathPrefix(tc.path, tc.prefix); got != tc.want {
				t.Errorf("hasPathPrefix(%q, %q) = %v, want %v", tc.path, tc.prefix, got, tc.want)
			}
		})
	}
}

// TestFindWorktreeEntry_PrefersExactSpelling pins the lookup preference: with
// two entries that differ only by case, an exact spelling wins so a query for
// one cannot select the other. Only Windows folds case.
func TestFindWorktreeEntry_PrefersExactSpelling(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("case folding requires a case-insensitive filesystem")
	}
	dir := filepath.Join("repo", ".steiner", "worktrees", "hash")
	entries := []worktreeEntry{
		{CodeWorktree: CodeWorktree{Path: filepath.Join(dir, "Agent"), Branch: "delegate/upper"}},
		{CodeWorktree: CodeWorktree{Path: filepath.Join(dir, "agent"), Branch: "delegate/lower"}},
	}
	cases := []struct {
		name  string
		query string
		want  string
	}{
		{"lower", filepath.Join(dir, "agent"), "delegate/lower"},
		{"upper", filepath.Join(dir, "Agent"), "delegate/upper"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := findWorktreeEntry(entries, tc.query)
			if got == nil {
				t.Fatalf("findWorktreeEntry(%q) = nil", tc.query)
			}
			if got.Branch != tc.want {
				t.Errorf("findWorktreeEntry(%q) branch = %q, want %q", tc.query, got.Branch, tc.want)
			}
		})
	}
}

// TestPruneCodeWorktree_CaseVariantPath exercises the prune lookup with a
// relID whose casing differs from the registered path. Windows removes the
// worktree; Unix leaves it because the paths are distinct there.
func TestPruneCodeWorktree_CaseVariantPath(t *testing.T) {
	ctx := context.Background()
	repo := setupTestRepo(t)
	t.Cleanup(resetProcessHashForTesting)

	wt, err := ProvisionCodeWorktree(ctx, repo, "case-prune")
	if err != nil {
		t.Fatalf("provision worktree: %v", err)
	}
	relID, err := filepath.Rel(delegationBaseForTest(t, repo), wt.Path)
	if err != nil {
		t.Fatalf("extract relID: %v", err)
	}
	upperRelID := strings.ToUpper(relID)
	if upperRelID == relID {
		t.Fatalf("test invariant: upper-cased relID %q equals original", relID)
	}

	removed, err := PruneCodeWorktreeWithHostGit(ctx, repo, upperRelID, HostGitOptions{Env: os.Environ()})
	if runtime.GOOS == "windows" {
		if err != nil {
			t.Fatalf("prune with case-variant relID: %v", err)
		}
		if !removed {
			t.Fatal("prune with case-variant relID reported removed=false")
		}
		if _, err := os.Stat(wt.Path); !os.IsNotExist(err) {
			t.Errorf("worktree path still exists after case-variant prune: stat error = %v", err)
		}
		return
	}

	if err != nil {
		t.Fatalf("prune with case-variant relID: %v", err)
	}
	if removed {
		t.Fatal("prune matched a case-variant relID on a case-sensitive host")
	}
	if _, err := os.Stat(wt.Path); err != nil {
		t.Errorf("case-variant relID removed the worktree on Unix: %v", err)
	}
}

// TestWindowsCaseVariantProtectedWorktreeSurvivesPrune passes a protected path
// with different casing than the listed worktree. The protected worktree must
// survive while its sibling is pruned.
func TestWindowsCaseVariantProtectedWorktreeSurvivesPrune(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("case-variant protected paths require a case-insensitive filesystem")
	}
	ctx := context.Background()
	repo := setupTestRepo(t)
	t.Cleanup(resetProcessHashForTesting)

	kept, err := ProvisionCodeWorktree(ctx, repo, "case-kept")
	if err != nil {
		t.Fatalf("provision protected worktree: %v", err)
	}
	removed, err := ProvisionCodeWorktree(ctx, repo, "case-removed")
	if err != nil {
		t.Fatalf("provision removable worktree: %v", err)
	}
	protected := strings.ToUpper(kept.Path)
	if protected == kept.Path {
		t.Fatalf("test invariant: upper-cased protected path equals original %q", kept.Path)
	}

	count, err := PruneProcessCodeWorktreesWithHostGit(ctx, repo, HostGitOptions{Env: os.Environ()}, protected)
	if err != nil {
		t.Fatalf("prune process worktrees: %v", err)
	}
	if count != 1 {
		t.Fatalf("removed count = %d, want 1", count)
	}
	if _, err := os.Stat(kept.Path); err != nil {
		t.Errorf("case-variant protected worktree was removed: %v", err)
	}
	if _, err := os.Stat(removed.Path); !os.IsNotExist(err) {
		t.Errorf("unprotected worktree remains after prune: stat error = %v", err)
	}
}

// TestWindowsCaseVariantProvisionRefusesRegisteredWorktree provisions through
// a projectRoot with different casing than the recorded worktree. Provisioning
// must refuse before removing the registered checkout, losing its uncommitted
// work.
func TestWindowsCaseVariantProvisionRefusesRegisteredWorktree(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("case-variant project roots require a case-insensitive filesystem")
	}
	ctx := context.Background()
	repo := setupTestRepo(t)
	t.Cleanup(resetProcessHashForTesting)

	first, err := ProvisionCodeWorktree(ctx, repo, "case-dup")
	if err != nil {
		t.Fatalf("first provision: %v", err)
	}
	dirty := filepath.Join(first.Path, "keep.txt")
	if err := os.WriteFile(dirty, []byte("keep me"), 0o644); err != nil {
		t.Fatalf("write dirty file: %v", err)
	}
	altRoot := strings.ToUpper(repo)
	if altRoot == repo {
		t.Fatalf("test invariant: upper-cased project root %q equals original", repo)
	}

	_, err = provisionCodeWorktreeHost(ctx, altRoot, "case-dup", HostGitOptions{Env: os.Environ()})
	if !errors.Is(err, ErrWorktreeProvisioning) {
		t.Fatalf("second provision error = %v, want ErrWorktreeProvisioning", err)
	}
	if !strings.Contains(err.Error(), "refusing to overwrite") {
		t.Errorf("second provision error = %v, want registered-worktree refusal", err)
	}
	if got, rerr := os.ReadFile(dirty); rerr != nil || string(got) != "keep me" {
		t.Fatalf("registered worktree was clobbered: got %q, error %v", got, rerr)
	}
}
