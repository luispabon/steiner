package delegation

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"testing"
)

// mustWorktreeSymlink creates link pointing at target. Windows only grants
// symlink creation with developer mode or elevation (ERROR_PRIVILEGE_NOT_HELD
// is 1314), so a privilege refusal skips the calling test there; every other
// error fails it.
func mustWorktreeSymlink(t *testing.T, target, link string) {
	t.Helper()
	if err := os.Symlink(target, link); err != nil {
		if runtime.GOOS == "windows" && errors.Is(err, syscall.Errno(1314)) {
			t.Skipf("symlinks need developer mode or elevation on windows: %v", err)
		}
		t.Fatalf("symlink %s: %v", link, err)
	}
}

// aliasWorktreePath returns worktreePath spelled through a symlink alias of the
// project root, which no string comparison can match to Git's real path.
func aliasWorktreePath(t *testing.T, repo, worktreePath string) string {
	t.Helper()
	alias := filepath.Join(t.TempDir(), "repo-alias")
	mustWorktreeSymlink(t, repo, alias)
	root, err := worktreeRoot(repo)
	if err != nil {
		t.Fatalf("resolve worktree root: %v", err)
	}
	relID, err := filepath.Rel(root, worktreePath)
	if err != nil {
		t.Fatalf("filepath.Rel(%q, %q): %v", root, worktreePath, err)
	}
	aliased := filepath.Join(alias, relID)
	if samePath(aliased, worktreePath) {
		t.Fatalf("test invariant: alias spelling %q equals registered path %q", aliased, worktreePath)
	}
	return aliased
}

// installZWorktreeList serves one NUL-porcelain record spelling path, the way
// Git reports a worktree reached through an alias.
func installZWorktreeList(t *testing.T, path, branch string) {
	t.Helper()
	out := "worktree " + filepath.ToSlash(path) + "\x00HEAD " + porcelainTestHEAD +
		"\x00branch refs/heads/" + branch + "\x00\x00"
	original := worktreeListGitOutput
	t.Cleanup(func() { worktreeListGitOutput = original })
	worktreeListGitOutput = func(context.Context, string, HostGitOptions, ...string) (string, error) {
		return out, nil
	}
}

// TestSameWorktreeFile pins the identity comparison behind the
// registered-worktree refusal.
func TestSameWorktreeFile(t *testing.T) {
	dir := t.TempDir()
	alias := filepath.Join(t.TempDir(), "alias")
	mustWorktreeSymlink(t, dir, alias)
	other := t.TempDir()
	missing := filepath.Join(dir, "missing")

	cases := []struct {
		name string
		a    string
		b    string
		want bool
	}{
		{"symlink alias of one directory", alias, dir, true},
		{"distinct directories", dir, other, false},
		{"missing first path", missing, dir, false},
		{"missing second path", dir, missing, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := sameWorktreeFile(tc.a, tc.b)
			if err != nil {
				t.Fatalf("sameWorktreeFile(%q, %q) error: %v", tc.a, tc.b, err)
			}
			if got != tc.want {
				t.Errorf("sameWorktreeFile(%q, %q) = %v, want %v", tc.a, tc.b, got, tc.want)
			}
		})
	}
}

// TestSameWorktreeFile_StatErrorIsReturned proves only a missing path is a
// definite non-match. Any other stat error must reach the caller so the
// registered-worktree refusal fails closed instead of removing a checkout.
func TestSameWorktreeFile_StatErrorIsReturned(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "file")
	if err := os.WriteFile(file, []byte("not a directory"), 0o644); err != nil {
		t.Fatalf("write file: %v", err)
	}
	// A path under a regular file fails with ENOTDIR on Unix; hosts that map
	// it to a missing path cannot produce this case and skip.
	bad := filepath.Join(file, "child")
	if _, err := os.Stat(bad); err == nil || errors.Is(err, fs.ErrNotExist) {
		t.Skipf("os.Stat(%q) is not a non-missing error on this host: %v", bad, err)
	}

	for _, tc := range []struct {
		name string
		a    string
		b    string
	}{
		{"stat error first path", bad, dir},
		{"stat error second path", dir, bad},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := sameWorktreeFile(tc.a, tc.b)
			if err == nil {
				t.Fatalf("sameWorktreeFile(%q, %q) = %v, nil; want a stat error", tc.a, tc.b, got)
			}
			if !strings.Contains(err.Error(), "stat worktree path") {
				t.Errorf("sameWorktreeFile error = %v, want a stat worktree path error", err)
			}
		})
	}
}

// TestProvisionCodeWorktree_RefusesRegisteredViaSameFileOnly serves the
// registered path in a form canonicalWorktreeEntries leaves raw: a relative
// path is skipped by its absolute-path rule, so the string comparison cannot
// match and only the SameFile identity check can refuse the clobbering
// RemoveAll.
func TestProvisionCodeWorktree_RefusesRegisteredViaSameFileOnly(t *testing.T) {
	ctx := context.Background()
	repo := setupTestRepo(t)
	t.Cleanup(resetProcessHashForTesting)

	first, err := ProvisionCodeWorktree(ctx, repo, "samefile-only-dup")
	if err != nil {
		t.Fatalf("first provision: %v", err)
	}
	keep := filepath.Join(first.Path, "keep.txt")
	if err := os.WriteFile(keep, []byte("keep me"), 0o644); err != nil {
		t.Fatalf("write keep.txt: %v", err)
	}
	wd, err := os.Getwd()
	if err != nil {
		t.Fatalf("get working directory: %v", err)
	}
	rawPath, err := filepath.Rel(wd, first.Path)
	if err != nil || filepath.IsAbs(rawPath) {
		t.Skipf("cannot spell %q relative to %q: %v", first.Path, wd, err)
	}
	if samePath(rawPath, first.Path) {
		t.Fatalf("test invariant: raw path %q equals registered path %q", rawPath, first.Path)
	}

	installZWorktreeList(t, rawPath, first.Branch)

	_, err = ProvisionCodeWorktree(ctx, repo, "samefile-only-dup")
	if !errors.Is(err, ErrWorktreeProvisioning) {
		t.Fatalf("second provision error = %v, want ErrWorktreeProvisioning", err)
	}
	if !strings.Contains(err.Error(), "refusing to overwrite") {
		t.Errorf("second provision error = %v, want registered-worktree refusal", err)
	}
	if got, rerr := os.ReadFile(keep); rerr != nil || string(got) != "keep me" {
		t.Fatalf("registered worktree data lost: got %q, error %v", got, rerr)
	}
}

// TestProvisionCodeWorktree_RefusesOnStatError proves a registered path that
// cannot be stat'ed for a reason other than absence fails provisioning closed
// before the RemoveAll that clears a stale checkout.
func TestProvisionCodeWorktree_RefusesOnStatError(t *testing.T) {
	ctx := context.Background()
	repo := setupTestRepo(t)
	t.Cleanup(resetProcessHashForTesting)

	first, err := ProvisionCodeWorktree(ctx, repo, "stat-error-dup")
	if err != nil {
		t.Fatalf("first provision: %v", err)
	}
	keep := filepath.Join(first.Path, "keep.txt")
	if err := os.WriteFile(keep, []byte("keep me"), 0o644); err != nil {
		t.Fatalf("write keep.txt: %v", err)
	}
	// A path under a regular file fails with ENOTDIR on Unix; hosts that map
	// it to a missing path cannot produce this case and skip.
	rawPath := filepath.Join(repo, "initial.txt", "child")
	if _, statErr := os.Stat(rawPath); statErr == nil || errors.Is(statErr, fs.ErrNotExist) {
		t.Skipf("os.Stat(%q) is not a non-missing error on this host: %v", rawPath, statErr)
	}

	installZWorktreeList(t, rawPath, first.Branch)

	_, err = ProvisionCodeWorktree(ctx, repo, "stat-error-dup")
	if !errors.Is(err, ErrWorktreeProvisioning) {
		t.Fatalf("second provision error = %v, want ErrWorktreeProvisioning", err)
	}
	if !strings.Contains(err.Error(), "compare worktree identity") {
		t.Errorf("second provision error = %v, want the stat-error refusal", err)
	}
	if got, rerr := os.ReadFile(keep); rerr != nil || string(got) != "keep me" {
		t.Fatalf("registered worktree data lost: got %q, error %v", got, rerr)
	}
}

// TestProvisionCodeWorktree_RefusesRegisteredViaSameFile proves the
// registered-worktree refusal also compares directory identity, so an entry
// Git reports through an alias spelling still blocks the clobbering RemoveAll.
func TestProvisionCodeWorktree_RefusesRegisteredViaSameFile(t *testing.T) {
	ctx := context.Background()
	repo := setupTestRepo(t)
	t.Cleanup(resetProcessHashForTesting)

	first, err := ProvisionCodeWorktree(ctx, repo, "samefile-dup")
	if err != nil {
		t.Fatalf("first provision: %v", err)
	}
	keep := filepath.Join(first.Path, "keep.txt")
	if err := os.WriteFile(keep, []byte("keep me"), 0o644); err != nil {
		t.Fatalf("write keep.txt: %v", err)
	}

	installZWorktreeList(t, aliasWorktreePath(t, repo, first.Path), first.Branch)

	_, err = ProvisionCodeWorktree(ctx, repo, "samefile-dup")
	if !errors.Is(err, ErrWorktreeProvisioning) {
		t.Fatalf("second provision error = %v, want ErrWorktreeProvisioning", err)
	}
	if !strings.Contains(err.Error(), "refusing to overwrite") {
		t.Errorf("second provision error = %v, want registered-worktree refusal", err)
	}
	if got, rerr := os.ReadFile(keep); rerr != nil || string(got) != "keep me" {
		t.Fatalf("registered worktree data lost: got %q, error %v", got, rerr)
	}
}

// TestProvisionCodeWorktree_RefusesRegisteredViaAliasedRoot proves provisioning
// through a symlinked project root resolves to Git's real path, so the earlier
// registration is found instead of being treated as a stale checkout.
func TestProvisionCodeWorktree_RefusesRegisteredViaAliasedRoot(t *testing.T) {
	ctx := context.Background()
	repo := setupTestRepo(t)
	t.Cleanup(resetProcessHashForTesting)

	first, err := ProvisionCodeWorktree(ctx, repo, "alias-root-dup")
	if err != nil {
		t.Fatalf("first provision: %v", err)
	}
	keep := filepath.Join(first.Path, "keep.txt")
	if err := os.WriteFile(keep, []byte("keep me"), 0o644); err != nil {
		t.Fatalf("write keep.txt: %v", err)
	}
	alias := filepath.Join(t.TempDir(), "repo-alias")
	mustWorktreeSymlink(t, repo, alias)

	_, err = ProvisionCodeWorktree(ctx, alias, "alias-root-dup")
	if !errors.Is(err, ErrWorktreeProvisioning) {
		t.Fatalf("second provision error = %v, want ErrWorktreeProvisioning", err)
	}
	if !strings.Contains(err.Error(), "refusing to overwrite") {
		t.Errorf("second provision error = %v, want registered-worktree refusal", err)
	}
	if got, rerr := os.ReadFile(keep); rerr != nil || string(got) != "keep me" {
		t.Fatalf("registered worktree data lost: got %q, error %v", got, rerr)
	}
}
