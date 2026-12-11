//go:build windows

package tool

import (
	"context"
	"strings"
	"testing"

	"github.com/luispabon/steiner/internal/config"
)

// TestExecuteTool_BashDenialGuidance_WindowsNoApprover pins D9 on a Windows
// host: an active sandbox without an approver still returns the original
// result plus guidance, and never reruns the command.
func TestExecuteTool_BashDenialGuidance_WindowsNoApprover(t *testing.T) {
	const output = "bash.exe: Access is denied."
	const guidance = "\nAdd a sandbox.host_mounts entry in .steiner/config.yaml or re-run with --unsafe"
	tests := []struct {
		name  string
		apply func(context.Context) context.Context
	}{
		{name: "writable project", apply: func(ctx context.Context) context.Context { return ctx }},
		{name: "forced read-only", apply: func(ctx context.Context) context.Context { return WithReadOnlyProjectBash(ctx, true) }},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			reg := NewRegistry(ToolDef{
				Name: "bash",
				Handler: func(_ context.Context, _ map[string]any) (any, error) {
					calls++
					return &mockBashResult{exitCode: 1, output: output}, nil
				},
			})
			// A nil approver leaves only the guidance-only path; Linux would
			// return the original result untouched here.
			executor := NewExecutor(reg, config.Config{}, nil, t.TempDir(), "", &testSandbox{})
			result, err := executor.Execute(tc.apply(context.Background()), "bash", "", map[string]any{"command": "cat C:/Windows/system.ini"})
			if err != nil {
				t.Fatalf("Execute() error = %v", err)
			}
			if calls != 1 {
				t.Fatalf("handler call count = %d, want 1: an active Windows sandbox never reruns", calls)
			}
			br, ok := result.(*mockBashResult)
			if !ok {
				t.Fatalf("result type = %T, want *mockBashResult", result)
			}
			if br.exitCode != 1 {
				t.Fatalf("exit code = %d, want the original 1", br.exitCode)
			}
			if want := output + guidance; br.output != want {
				t.Fatalf("output = %q, want %q", br.output, want)
			}
			if got := strings.Count(br.output, "sandbox.host_mount"); got != 1 {
				t.Fatalf("output = %q, want the guidance appended exactly once, found %d host_mount mentions", br.output, got)
			}
		})
	}
}
