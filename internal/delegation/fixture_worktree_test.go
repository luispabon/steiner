package delegation

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

// testWorktreeDir returns an existing directory under testWorktreesRoot for
// name, creating it on first use. Supervisor jobs check their worktree
// directory after taking the use lock, so a fake job names a real directory.
func testWorktreeDir(name string) string {
	path := filepath.Join(testWorktreesRoot, filepath.FromSlash(name))
	if err := os.MkdirAll(path, 0o755); err != nil {
		panic(fmt.Sprintf("create test worktree %q: %v", path, err))
	}
	return path
}

// plantedBranchSegment keeps a planted worktree path delegation-shaped without
// deriving the parent branch name: listing and pruning filter on the delegate/
// prefix and, for process scope, the hash segment only.
const plantedBranchSegment = "planted"

// plantWorktree registers a delegation worktree for the current process with a
// single git call. Tests whose subject is listing, pruning, cancelling or
// finalising use it instead of ProvisionCodeWorktree, whose identity, prune,
// listing and verification calls belong to the provisioning tests. git itself
// stays real, so the planted worktree is registered and removable like any
// other.
func plantWorktree(t *testing.T, repo, agentID string) CodeWorktree {
	t.Helper()
	processHash, err := getProcessHash()
	if err != nil {
		t.Fatalf("get process hash: %v", err)
	}
	return plantWorktreeAt(t, repo, filepath.Join(processHash, plantedBranchSegment, agentID))
}

// plantWorktreeAt registers a delegation worktree at relID, a path relative to
// .steiner/worktrees, and returns what ProvisionCodeWorktree reports for one.
func plantWorktreeAt(t *testing.T, repo, relID string) CodeWorktree {
	t.Helper()
	branch := "delegate/" + filepath.ToSlash(relID)
	path := filepath.Join(delegationBaseForTest(t, repo), relID)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("create planted worktree parent: %v", err)
	}
	runCmd(t, repo, "git", "worktree", "add", "-b", branch, path, "HEAD")
	return CodeWorktree{Path: path, Branch: branch}
}

// plantProvisionTarget registers a worktree where ProvisionCodeWorktree would
// create one for agentID. It costs only the identity git calls, so tests of the
// registered-worktree guard still assert against production path derivation.
func plantProvisionTarget(t *testing.T, repo, agentID string) CodeWorktree {
	t.Helper()
	// Holding worktreeMu across prediction and planting keeps the predicted
	// sequence valid until the test provisions.
	worktreeMu.Lock()
	defer worktreeMu.Unlock()
	relID, _ := nextProvisionTarget(t, repo, agentID)
	return plantWorktreeAt(t, repo, relID)
}

// nextProvisionTarget returns the worktree path, relative to
// .steiner/worktrees, and the branch that ProvisionCodeWorktree will create
// next for agentID. The caller must hold worktreeMu across this call and the
// action consuming the predicted leaf, so no other provisioning takes the
// sequence first. Callers must also stay serial: a parallel test can allocate
// between prediction and use.
func nextProvisionTarget(t *testing.T, repo, agentID string) (relID, branch string) {
	t.Helper()
	root, err := worktreeRoot(repo)
	if err != nil {
		t.Fatalf("resolve worktree root: %v", err)
	}
	sanitizedBranch, processHash, err := worktreeIdentityHost(context.Background(), root, HostGitOptions{})
	if err != nil {
		t.Fatalf("derive worktree identity: %v", err)
	}
	relID = filepath.Join(processHash, sanitizedBranch, worktreeLeaf(agentID, worktreeSeq.Load()+1))
	return relID, "delegate/" + filepath.ToSlash(relID)
}
