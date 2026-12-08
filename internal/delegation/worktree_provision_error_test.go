package delegation

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"
)

// TestProvisionCodeWorktree_FailureKeepsGitOutput pre-creates the delegate
// branch provisioning would create, so git refuses the worktree add, then
// checks the failure carries git's message instead of only the sentinel.
func TestProvisionCodeWorktree_FailureKeepsGitOutput(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	repo := setupTestRepo(t)

	agentID := "branch-collision"
	sanitizedBranch, processHash, err := worktreeIdentityHost(ctx, repo, HostGitOptions{})
	if err != nil {
		t.Fatalf("worktree identity: %v", err)
	}
	relID := filepath.Join(processHash, sanitizedBranch, agentID)
	branchName := "delegate/" + strings.ReplaceAll(relID, string(filepath.Separator), "/")
	runCmd(t, repo, "git", "branch", branchName)

	_, err = ProvisionCodeWorktree(ctx, repo, agentID)
	if !errors.Is(err, ErrWorktreeProvisioning) {
		t.Fatalf("provision error = %v, want ErrWorktreeProvisioning", err)
	}
	if !strings.Contains(err.Error(), "already exists") {
		t.Fatalf("provision error = %v, want git's branch-exists message", err)
	}
}

// TestProvisionWorktreeFailureBoundsDetail keeps long git output out of the
// model-facing error while preserving the sentinel and a truncated cause.
func TestProvisionWorktreeFailureBoundsDetail(t *testing.T) {
	t.Parallel()
	err := provisionWorktreeFailure(errors.New(strings.Repeat("x", provisioningErrorDetailLimit*2)))
	if !errors.Is(err, ErrWorktreeProvisioning) {
		t.Fatalf("provision error = %v, want ErrWorktreeProvisioning", err)
	}
	if strings.Contains(err.Error(), strings.Repeat("x", provisioningErrorDetailLimit)) {
		t.Fatalf("provision error = %q, want the underlying detail truncated", err)
	}
	if !strings.HasSuffix(err.Error(), "...") {
		t.Fatalf("provision error = %q, want a truncation marker", err)
	}
}
