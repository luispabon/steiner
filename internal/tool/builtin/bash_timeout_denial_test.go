package builtin

import (
	"context"
	"strings"
	"testing"

	"github.com/luispabon/steiner/internal/config"
	"github.com/luispabon/steiner/internal/tool"
)

// TestBashToolTimeoutDenialOutputDoesNotPromptRetry drives the real bash handler
// through the execution pipeline: a command that prints a sandbox denial and
// then blocks past its timeout must return unchanged, without an approval
// request or a sandbox-escape retry.
func TestBashToolTimeoutDenialOutputDoesNotPromptRetry(t *testing.T) {
	dir := t.TempDir()
	policy := tool.NewPathPolicy(dir, config.PathsConfig{})
	sandbox := &recordingWrapper{}
	approvals := 0
	approver := tool.ApprovalResponderFunc(func(_ context.Context, req tool.ApprovalRequest) error {
		approvals++
		req.Response <- tool.ApprovalResponse{Allow: false}
		return nil
	})
	executor := tool.NewExecutor(
		tool.NewRegistry(NewBashTool(Env{WorkDir: dir, PathPolicy: &policy})),
		config.Config{}, approver, dir, "", sandbox,
	)

	result, err := executor.Execute(context.Background(), "bash", "", map[string]any{
		"command":         "printf 'Permission denied /host/path\\n'; sleep 10",
		"timeout_seconds": 1,
	})
	if err != nil {
		t.Fatalf("Execute() error = %v, want nil", err)
	}
	if sandbox.calls == 0 {
		t.Fatal("sandbox wrapper was not invoked, want the pipeline to wrap the bash session")
	}
	if approvals != 0 {
		t.Fatalf("approver calls = %d, want 0 for a timed-out result", approvals)
	}
	res, ok := result.(*BashResult)
	if !ok {
		t.Fatalf("result type = %T, want *BashResult", result)
	}
	if !res.TimedOut {
		t.Fatal("TimedOut = false, want true; the command must time out for this test to prove anything")
	}
	if !strings.Contains(res.Output, "Permission denied /host/path") {
		t.Fatalf("Output = %q, want the partial denial output captured before the timeout", res.Output)
	}
	if strings.Contains(res.Output, "host_mount") {
		t.Fatalf("Output = %q, want no grant instructions appended", res.Output)
	}
}
