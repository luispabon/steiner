package delegation

import (
	"context"
	"errors"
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
