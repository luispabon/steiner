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

// TestProvisionCodeWorktree_FailureKeepsGitOutput pre-creates the delegate
// branch provisioning would create, so git refuses the worktree add, then
// checks the failure carries git's message instead of only the sentinel. The
// long-root case mimics a deep TEMP directory, where the echoed git command
// line fills the detail budget before git's fatal line.
func TestProvisionCodeWorktree_FailureKeepsGitOutput(t *testing.T) {
	// Serial: the fixture predicts the next worktree sequence, so a parallel
	// test that provisions could take it first.
	type testCase struct {
		name string
		repo string
	}
	tests := []testCase{
		{name: "default temp root", repo: setupTestRepo(t)},
	}
	// Git for Windows refuses the nested branch ref at this depth ("Filename
	// too long") during setup, so the VM long-TEMP run covers that budget.
	if runtime.GOOS != "windows" {
		deepRoot := filepath.Join(t.TempDir(), "longtempdirectoryname")
		for range 4 {
			deepRoot = filepath.Join(deepRoot, "nested-directory-name")
		}
		if err := os.MkdirAll(deepRoot, 0o755); err != nil {
			t.Fatalf("create deep root: %v", err)
		}
		tests = append(tests, testCase{name: "long temp root", repo: setupTestRepoIn(t, deepRoot)})
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assertBranchCollisionKeepsGitOutput(t, tt.repo)
		})
	}
}

func assertBranchCollisionKeepsGitOutput(t *testing.T, repo string) {
	t.Helper()
	ctx := context.Background()

	agentID := "branch-collision"
	// Pre-create the branch the next provisioning will allocate. Holding the
	// worktree lock across prediction and creation keeps that sequence valid
	// until provisioning takes it.
	var branchName string
	func() {
		worktreeMu.Lock()
		defer worktreeMu.Unlock()
		_, branchName = nextProvisionTarget(t, repo, agentID)
		runCmd(t, repo, "git", "branch", branchName)
	}()

	_, err := ProvisionCodeWorktree(ctx, repo, agentID)
	if !errors.Is(err, ErrWorktreeProvisioning) {
		t.Fatalf("provision error = %v, want ErrWorktreeProvisioning", err)
	}
	if !strings.Contains(err.Error(), "already exists") {
		t.Fatalf("provision error = %v, want git's branch-exists message", err)
	}
}

// TestProvisionWorktreeFailureBoundsDetail keeps long git output out of the
// model-facing error while preserving the sentinel and git's final line.
func TestProvisionWorktreeFailureBoundsDetail(t *testing.T) {
	t.Parallel()
	const fatalLine = "fatal: '$GIT_DIR' too big"
	err := provisionWorktreeFailure(errors.New(strings.Repeat("x", provisioningErrorDetailLimit*2) + fatalLine))
	if !errors.Is(err, ErrWorktreeProvisioning) {
		t.Fatalf("provision error = %v, want ErrWorktreeProvisioning", err)
	}
	detail := err.Error()
	if i := strings.LastIndex(detail, "\n"); i >= 0 {
		detail = detail[i+1:]
	}
	if got := len([]rune(detail)); got != provisioningErrorDetailLimit {
		t.Errorf("detail length = %d, want %d", got, provisioningErrorDetailLimit)
	}
	if !strings.HasPrefix(detail, "...") {
		t.Errorf("detail = %q, want an ellipsis marking the dropped head", detail)
	}
	if !strings.HasSuffix(detail, fatalLine) {
		t.Errorf("detail = %q, want git's final line kept", detail)
	}
	if strings.Contains(detail, strings.Repeat("x", provisioningErrorDetailLimit)) {
		t.Errorf("detail = %q, want the leading command line dropped", detail)
	}
}
