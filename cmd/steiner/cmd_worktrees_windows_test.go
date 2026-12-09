//go:build windows

package main

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/sys/windows"

	"github.com/luispabon/steiner/internal/delegation"
)

// shortPathName returns path spelled with 8.3 short names.
func shortPathName(t *testing.T, path string) string {
	t.Helper()
	return pathName(t, path, windows.GetShortPathName)
}

// longPathName returns path spelled with long names.
func longPathName(t *testing.T, path string) string {
	t.Helper()
	return pathName(t, path, windows.GetLongPathName)
}

func pathName(t *testing.T, path string, convert func(*uint16, *uint16, uint32) (uint32, error)) string {
	t.Helper()
	ptr, err := windows.UTF16PtrFromString(path)
	if err != nil {
		t.Fatalf("utf16 %q: %v", path, err)
	}
	buf := make([]uint16, 64)
	for {
		n, err := convert(ptr, &buf[0], uint32(len(buf)))
		if err != nil {
			t.Fatalf("convert path name %q: %v", path, err)
		}
		if n == 0 {
			t.Fatalf("convert path name %q: empty result", path)
		}
		if int(n) < len(buf) {
			return windows.UTF16ToString(buf[:n])
		}
		buf = make([]uint16, n)
	}
}

// shortRootFixture creates <temp>/longdirectoryname-8dot3 and returns its long
// spelling plus the spelling that uses 8.3 short names. It skips when the
// volume has 8.3 names disabled.
func shortRootFixture(t *testing.T) (longDir, shortDir string) {
	t.Helper()
	longDir = filepath.Join(t.TempDir(), "longdirectoryname-8dot3")
	if err := os.Mkdir(longDir, 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", longDir, err)
	}
	shortDir = shortPathName(t, longDir)
	if strings.EqualFold(shortDir, longDir) {
		t.Skip("8.3 names disabled on windows volume")
	}
	return longDir, shortDir
}

// TestWorktreeBaseShortRoot proves the worktree base is the long spelling, so
// IDs computed against Git's realpath worktree paths contain no "..".
func TestWorktreeBaseShortRoot(t *testing.T) {
	longDir, shortDir := shortRootFixture(t)
	worktreePath := filepath.Join(longDir, ".steiner", "worktrees", "hash", "branch", "agent")
	if err := os.MkdirAll(worktreePath, 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", worktreePath, err)
	}
	// The long spelling can still inherit short names from TEMP, so resolve the
	// base's long form once the directory exists.
	want := longPathName(t, filepath.Join(longDir, ".steiner", "worktrees"))
	worktreePath = filepath.Join(want, "hash", "branch", "agent")

	base, err := delegation.WorktreeBase(shortDir)
	if err != nil {
		t.Fatalf("WorktreeBase(%q) error = %v", shortDir, err)
	}
	if !strings.EqualFold(base, want) {
		t.Errorf("WorktreeBase(%q) = %q, want %q", shortDir, base, want)
	}

	id, err := filepath.Rel(base, worktreePath)
	if err != nil {
		t.Fatalf("relative ID for %q: %v", worktreePath, err)
	}
	if wantID := filepath.Join("hash", "branch", "agent"); id != wantID {
		t.Errorf("worktree ID for %q = %q, want %q", worktreePath, id, wantID)
	}
}

// TestWorktreesListShortRootIDs lists and prunes worktrees with the project
// root spelled as an 8.3 short name, the form Windows CI starts from.
func TestWorktreesListShortRootIDs(t *testing.T) {
	longDir, shortDir := shortRootFixture(t)
	initRepoAt(t, longDir)

	wt, err := delegation.ProvisionCodeWorktree(context.Background(), longDir, "short-root-agent")
	if err != nil {
		t.Fatalf("provision worktree: %v", err)
	}

	ids := listShortRootIDs(t, shortDir)
	if len(ids) != 1 {
		t.Fatalf("listed %d worktree IDs (%q), want 1", len(ids), ids)
	}
	if strings.Contains(ids[0], "..") {
		t.Errorf("worktree ID %q is not relative to the project root", ids[0])
	}
	if !strings.HasSuffix(filepath.Clean(wt.Path), ids[0]) {
		t.Errorf("worktree ID %q does not name %q", ids[0], wt.Path)
	}

	// The ID printed from the short root must prune the worktree it names.
	cmd := newWorktreesCommand(&cliFlags{})
	cmd.SetContext(context.Background())
	var out bytes.Buffer
	cmd.SetOut(&out)
	if err := runWorktreesPrune(cmd, shortDir, ids[0]); err != nil {
		t.Fatalf("prune worktree %q: %v", ids[0], err)
	}
	if want := "removed worktree: " + ids[0]; !strings.Contains(out.String(), want) {
		t.Errorf("prune output = %q, want it to contain %q", out.String(), want)
	}
	if _, err := os.Stat(wt.Path); !os.IsNotExist(err) {
		t.Errorf("worktree path %q still exists after prune (stat error = %v)", wt.Path, err)
	}
	if ids = listShortRootIDs(t, shortDir); len(ids) != 0 {
		t.Errorf("listed %d worktree IDs (%q) after prune, want 0", len(ids), ids)
	}
}

// listShortRootIDs returns the IDs a worktrees listing prints with the project
// root spelled as an 8.3 short name.
func listShortRootIDs(t *testing.T, projectRoot string) []string {
	t.Helper()
	cmd := newWorktreesCommand(&cliFlags{})
	cmd.SetContext(context.Background())
	var out bytes.Buffer
	cmd.SetOut(&out)
	if err := runWorktreesList(cmd, projectRoot); err != nil {
		t.Fatalf("list worktrees: %v", err)
	}
	if strings.Contains(out.String(), "no worktrees provisioned") {
		return nil
	}
	return worktreeListIDs(t, out.String())
}

// worktreeListIDs returns the ID column of a worktrees listing.
func worktreeListIDs(t *testing.T, listing string) []string {
	t.Helper()
	var ids []string
	for _, line := range strings.Split(strings.TrimSpace(listing), "\n") {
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
