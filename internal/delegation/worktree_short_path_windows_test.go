//go:build windows

package delegation

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/sys/windows"
)

// shortPathName spells path with 8.3 short names.
func shortPathName(t *testing.T, path string) string {
	t.Helper()
	ptr, err := windows.UTF16PtrFromString(path)
	if err != nil {
		t.Fatalf("utf16 %q: %v", path, err)
	}
	buf := make([]uint16, 64)
	for {
		n, err := windows.GetShortPathName(ptr, &buf[0], uint32(len(buf)))
		if err != nil {
			t.Fatalf("get short path name %q: %v", path, err)
		}
		if n == 0 {
			t.Fatalf("get short path name %q: empty result", path)
		}
		if int(n) < len(buf) {
			return windows.UTF16ToString(buf[:n])
		}
		buf = make([]uint16, n)
	}
}

// shortRootTestRepo creates a repository under a long directory name and
// returns its long and 8.3 short spellings. It skips when the volume has 8.3
// names disabled, because then the two spellings would be identical.
func shortRootTestRepo(t *testing.T) (longRoot, shortRoot string) {
	t.Helper()
	longRoot = filepath.Join(t.TempDir(), "longdirectoryname-8dot3")
	if err := os.Mkdir(longRoot, 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", longRoot, err)
	}
	setupTestRepoIn(t, longRoot)
	shortRoot = shortPathName(t, longRoot)
	if strings.EqualFold(shortRoot, longRoot) {
		t.Skip("8.3 names disabled on windows volume")
	}
	return longRoot, shortRoot
}

// worktreeRelID derives the .steiner/worktrees-relative ID of a provisioned
// worktree from the long-form root, which is what Git reports.
func worktreeRelID(t *testing.T, longRoot, worktreePath string) string {
	t.Helper()
	relID, err := filepath.Rel(delegationBaseForTest(t, longRoot), worktreePath)
	if err != nil {
		t.Fatalf("filepath.Rel under %q: %v", longRoot, err)
	}
	return relID
}

// TestWorktreeShortPathRoot_ProvisionAndList provisions through an 8.3 short
// project root, as the CI runner's TEMP provides, and lists through both
// spellings. Git reports real paths, so the raw short root matches nothing.
func TestWorktreeShortPathRoot_ProvisionAndList(t *testing.T) {
	ctx := context.Background()
	longRoot, shortRoot := shortRootTestRepo(t)
	t.Cleanup(resetProcessHashForTesting)

	provisioned, err := ProvisionCodeWorktree(ctx, shortRoot, "short-root")
	if err != nil {
		t.Fatalf("provision worktree under short root: %v", err)
	}
	root, err := worktreeRoot(longRoot)
	if err != nil {
		t.Fatalf("resolve worktree root: %v", err)
	}
	if !strings.HasPrefix(provisioned.Path, root+string(filepath.Separator)) {
		t.Fatalf("provisioned path %q is not under canonical root %q", provisioned.Path, root)
	}

	options := HostGitOptions{Env: os.Environ()}
	for _, spell := range []string{"short", "long"} {
		projectRoot := shortRoot
		if spell == "long" {
			projectRoot = longRoot
		}
		list, err := ListCodeWorktreesWithHostGit(ctx, projectRoot, options)
		if err != nil {
			t.Fatalf("list worktrees via %s root: %v", spell, err)
		}
		if len(list) != 1 {
			t.Fatalf("list via %s root returned %d worktrees, want 1: %+v", spell, len(list), list)
		}
		if !samePath(list[0].Path, provisioned.Path) {
			t.Errorf("list via %s root path = %q, want %q", spell, list[0].Path, provisioned.Path)
		}
	}
}

// TestWorktreeShortPathRoot_RefusesRegistered proves the registered-worktree
// refusal still finds the entry when the root is spelled short, so the kept
// checkout's uncommitted work survives.
func TestWorktreeShortPathRoot_RefusesRegistered(t *testing.T) {
	ctx := context.Background()
	longRoot, shortRoot := shortRootTestRepo(t)
	t.Cleanup(resetProcessHashForTesting)

	for _, spell := range []string{"short", "long"} {
		projectRoot := shortRoot
		if spell == "long" {
			projectRoot = longRoot
		}
		// Plant the worktree provisioning would target next, so the registered
		// path guard is what refuses instead of a distinct leaf.
		first := plantProvisionTarget(t, projectRoot, "short-dup")
		keep := filepath.Join(first.Path, "keep.txt")
		if err := os.WriteFile(keep, []byte("keep me"), 0o644); err != nil {
			t.Fatalf("write keep.txt via %s root: %v", spell, err)
		}

		_, err := ProvisionCodeWorktree(ctx, projectRoot, "short-dup")
		if !errors.Is(err, ErrWorktreeProvisioning) {
			t.Fatalf("second provision via %s root error = %v, want ErrWorktreeProvisioning", spell, err)
		}
		if !strings.Contains(err.Error(), "refusing to overwrite") {
			t.Errorf("second provision via %s root error = %v, want registered-worktree refusal", spell, err)
		}
		if got, rerr := os.ReadFile(keep); rerr != nil || string(got) != "keep me" {
			t.Fatalf("registered worktree clobbered via %s root: got %q, error %v", spell, got, rerr)
		}
	}
}

// TestWorktreeShortPathRoot_Prune removes a worktree addressed through the
// short root's relative ID.
func TestWorktreeShortPathRoot_Prune(t *testing.T) {
	ctx := context.Background()
	longRoot, shortRoot := shortRootTestRepo(t)
	t.Cleanup(resetProcessHashForTesting)

	provisioned, err := ProvisionCodeWorktree(ctx, shortRoot, "short-prune")
	if err != nil {
		t.Fatalf("provision worktree under short root: %v", err)
	}
	result, err := PruneCodeWorktree(ctx, shortRoot, worktreeRelID(t, longRoot, provisioned.Path))
	if err != nil {
		t.Fatalf("prune worktree via short root: %v", err)
	}
	if !result.Removed {
		t.Fatal("prune via short root reported removed=false")
	}
	if _, err := os.Stat(provisioned.Path); !os.IsNotExist(err) {
		t.Errorf("worktree path remains after prune: stat error = %v", err)
	}
	list, err := ListCodeWorktreesWithHostGit(ctx, longRoot, HostGitOptions{Env: os.Environ()})
	if err != nil {
		t.Fatalf("list worktrees after prune: %v", err)
	}
	if len(list) != 0 {
		t.Errorf("list after prune returned %d worktrees, want 0: %+v", len(list), list)
	}
}

// TestWorktreeShortPathRoot_PruneProcess removes this process's worktrees
// through the short root.
func TestWorktreeShortPathRoot_PruneProcess(t *testing.T) {
	ctx := context.Background()
	longRoot, shortRoot := shortRootTestRepo(t)
	t.Cleanup(resetProcessHashForTesting)

	first, err := ProvisionCodeWorktree(ctx, shortRoot, "short-process-1")
	if err != nil {
		t.Fatalf("provision first worktree under short root: %v", err)
	}
	second, err := ProvisionCodeWorktree(ctx, shortRoot, "short-process-2")
	if err != nil {
		t.Fatalf("provision second worktree under short root: %v", err)
	}
	count, err := PruneProcessCodeWorktreesWithHostGit(ctx, shortRoot, HostGitOptions{Env: os.Environ()})
	if err != nil {
		t.Fatalf("prune process worktrees via short root: %v", err)
	}
	if count != 2 {
		t.Errorf("prune process removed %d worktrees, want 2", count)
	}
	for _, path := range []string{first.Path, second.Path} {
		if _, err := os.Stat(path); !os.IsNotExist(err) {
			t.Errorf("worktree path %q remains after prune: stat error = %v", path, err)
		}
	}
	list, err := ListCodeWorktreesWithHostGit(ctx, longRoot, HostGitOptions{Env: os.Environ()})
	if err != nil {
		t.Fatalf("list worktrees after prune: %v", err)
	}
	if len(list) != 0 {
		t.Errorf("list after prune returned %d worktrees, want 0: %+v", len(list), list)
	}
}
