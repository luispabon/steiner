package tool

import (
	"context"
	"strings"
	"testing"

	"github.com/luispabon/steiner/internal/config"
)

// denialExecutor builds an executor and an execution context whose bash
// handler records how often it runs, so a rerun is observable if one happens.
func denialExecutor(t *testing.T, approver ApprovalResponder) (*Executor, *executionContext, func() int) {
	t.Helper()
	calls := 0
	def := ToolDef{
		Name: "bash",
		Handler: func(_ context.Context, _ map[string]any) (any, error) {
			calls++
			return &mockBashResult{exitCode: 0, output: "rerun happened"}, nil
		},
	}
	ec := &executionContext{
		Def:             def,
		CallID:          "call-1",
		NormalizedInput: map[string]any{"command": "cat /host/path"},
	}
	executor := NewExecutor(NewRegistry(def), config.Config{}, approver, t.TempDir(), "", &testSandbox{})
	return executor, ec, func() int { return calls }
}

func TestSandboxDenialGuidanceOnly(t *testing.T) {
	tests := []struct {
		goos string
		want bool
	}{
		{goos: "windows", want: true},
		{goos: "linux", want: false},
		{goos: "darwin", want: false},
	}
	for _, tc := range tests {
		if got := sandboxDenialGuidanceOnly(tc.goos); got != tc.want {
			t.Errorf("sandboxDenialGuidanceOnly(%q) = %v, want %v", tc.goos, got, tc.want)
		}
	}
}

func TestIsSandboxDenial(t *testing.T) {
	tests := []struct {
		name   string
		goos   string
		output string
		want   bool
	}{
		{name: "windows permission denied", goos: "windows", output: "cat: /host/path: Permission denied", want: true},
		{name: "windows operation not permitted", goos: "windows", output: "rm: Operation not permitted", want: true},
		{name: "windows access is denied", goos: "windows", output: "bash.exe: Access is denied.", want: true},
		{name: "linux permission denied", goos: "linux", output: "cat: /host/path: Permission denied", want: true},
		{name: "linux operation not permitted", goos: "linux", output: "rm: Operation not permitted", want: true},
		{name: "linux access is denied", goos: "linux", output: "bash.exe: Access is denied.", want: false},
		{name: "unrelated output", goos: "windows", output: "build ok", want: false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := isSandboxDenial(tc.goos, tc.output); got != tc.want {
				t.Fatalf("isSandboxDenial(%q, %q) = %v, want %v", tc.goos, tc.output, got, tc.want)
			}
		})
	}
}

func TestSandboxDenialGuidanceMessage(t *testing.T) {
	tests := []struct {
		goos string
		want string
	}{
		{goos: "windows", want: "\nAdd a sandbox.host_mounts entry in .steiner/config.yaml or re-run with --unsafe"},
		{goos: "linux", want: "\nAdd a sandbox.host_mount in .steiner/config.yaml or re-run with --unsafe"},
	}
	for _, tc := range tests {
		if got := sandboxDenialGuidanceMessage(tc.goos); got != tc.want {
			t.Errorf("sandboxDenialGuidanceMessage(%q) = %q, want %q", tc.goos, got, tc.want)
		}
	}
}

func TestDenialHandlingEnabled(t *testing.T) {
	tests := []struct {
		name     string
		goos     string
		approver ApprovalResponder
		sandbox  SandboxWrapper
		want     bool
	}{
		{name: "linux approver with sandbox", goos: "linux", approver: &mockApprover{}, sandbox: &testSandbox{}, want: true},
		{name: "windows guidance without approver", goos: "windows", sandbox: &testSandbox{}, want: true},
		{name: "linux without approver", goos: "linux", sandbox: &testSandbox{}, want: false},
		{name: "windows unsandboxed without approver", goos: "windows", sandbox: Unsandboxed{}, want: false},
		{name: "linux unsandboxed with approver", goos: "linux", approver: &mockApprover{}, sandbox: Unsandboxed{}, want: false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			executor := NewExecutor(nil, config.Config{}, tc.approver, t.TempDir(), "", tc.sandbox)
			if got := executor.denialHandlingEnabled(tc.goos); got != tc.want {
				t.Fatalf("denialHandlingEnabled(%q) = %v, want %v", tc.goos, got, tc.want)
			}
		})
	}
}

func TestHandleBashDenialForOS_WindowsAppendsGuidanceOnly(t *testing.T) {
	const denialGuidance = "\nAdd a sandbox.host_mounts entry in .steiner/config.yaml or re-run with --unsafe"
	const sshGuidance = "\nSSH failed because OpenSSH rejected config ownership inside the sandbox.\nThe command was not rerun outside the sandbox."
	tests := []struct {
		name     string
		output   string
		guidance string
	}{
		{name: "permission denied", output: "cat: /host/path: Permission denied", guidance: denialGuidance},
		{name: "operation not permitted", output: "rm: Operation not permitted", guidance: denialGuidance},
		{name: "access is denied", output: "bash.exe: Access is denied.", guidance: denialGuidance},
		{name: "ssh config ownership", output: "Bad owner or permissions on /home/user/.ssh/config", guidance: sshGuidance},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			// Allow: true is the response that would trigger a rerun if the
			// approval path were ever reached on Windows.
			approver := &mockApprover{response: ApprovalResponse{Allow: true}}
			executor, ec, calls := denialExecutor(t, approver)
			result, err := executor.handleBashDenialForOS(context.Background(), ec, &mockBashResult{exitCode: 1, output: tc.output}, "windows")
			if err != nil {
				t.Fatalf("handleBashDenialForOS() error = %v", err)
			}
			if approver.called {
				t.Fatal("approver.RequestApproval() was called, want no approval request for a Windows sandbox denial")
			}
			if got := calls(); got != 0 {
				t.Fatalf("handler call count = %d, want 0: an active Windows sandbox never reruns a denied call", got)
			}
			br, ok := result.(*mockBashResult)
			if !ok {
				t.Fatalf("result type = %T, want *mockBashResult", result)
			}
			if br.exitCode != 1 {
				t.Fatalf("exit code = %d, want the original 1", br.exitCode)
			}
			if want := tc.output + tc.guidance; br.output != want {
				t.Fatalf("output = %q, want %q", br.output, want)
			}
		})
	}
}

func TestHandleBashDenialForOS_WindowsReadOnlyAppendsGuidanceOnly(t *testing.T) {
	approver := &mockApprover{response: ApprovalResponse{Allow: true}}
	executor, ec, calls := denialExecutor(t, approver)
	ctx := WithReadOnlyProjectBash(context.Background(), true)
	const output = "cat: /host/path: Permission denied"
	result, err := executor.handleBashDenialForOS(ctx, ec, &mockBashResult{exitCode: 1, output: output}, "windows")
	if err != nil {
		t.Fatalf("handleBashDenialForOS() error = %v", err)
	}
	if approver.called {
		t.Fatal("approver.RequestApproval() was called, want no approval request for a forced read-only Windows call")
	}
	if got := calls(); got != 0 {
		t.Fatalf("handler call count = %d, want 0: a forced read-only call never reruns", got)
	}
	br, ok := result.(*mockBashResult)
	if !ok {
		t.Fatalf("result type = %T, want *mockBashResult", result)
	}
	if want := output + "\nAdd a sandbox.host_mounts entry in .steiner/config.yaml or re-run with --unsafe"; br.output != want {
		t.Fatalf("output = %q, want %q", br.output, want)
	}
}

func TestHandleBashDenialForOS_LinuxStillRequestsApproval(t *testing.T) {
	tests := []struct {
		name       string
		output     string
		reason     string
		deniedPath string
		guidance   string
	}{
		{
			name:       "permission denied",
			output:     "cat: /host/path: Permission denied",
			reason:     "command blocked by sandbox",
			deniedPath: "/host/path",
			guidance:   "\nAdd a sandbox.host_mount in .steiner/config.yaml or re-run with --unsafe",
		},
		{
			name:     "operation not permitted",
			output:   "rm: Operation not permitted",
			reason:   "command blocked by sandbox",
			guidance: "\nAdd a sandbox.host_mount in .steiner/config.yaml or re-run with --unsafe",
		},
		{
			name:     "ssh config ownership",
			output:   "Bad owner or permissions on /home/user/.ssh/config",
			reason:   "SSH config rejected inside sandbox",
			guidance: "\nSSH failed because OpenSSH rejected config ownership inside the sandbox.\nThe command was not rerun outside the sandbox.",
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			approver := &mockApprover{response: ApprovalResponse{Allow: false}}
			executor, ec, calls := denialExecutor(t, approver)
			result, err := executor.handleBashDenialForOS(context.Background(), ec, &mockBashResult{exitCode: 1, output: tc.output}, "linux")
			if err != nil {
				t.Fatalf("handleBashDenialForOS() error = %v", err)
			}
			if !approver.called {
				t.Fatal("approver.RequestApproval() was not called, want the Linux approval prompt")
			}
			if approver.lastReq.Reason != tc.reason {
				t.Fatalf("req.Reason = %q, want %q", approver.lastReq.Reason, tc.reason)
			}
			if approver.lastReq.Path.DeniedPath != tc.deniedPath {
				t.Fatalf("req.DeniedPath = %q, want %q", approver.lastReq.Path.DeniedPath, tc.deniedPath)
			}
			if got := calls(); got != 0 {
				t.Fatalf("handler call count = %d, want 0 after a denied approval", got)
			}
			br, ok := result.(*mockBashResult)
			if !ok {
				t.Fatalf("result type = %T, want *mockBashResult", result)
			}
			if want := tc.output + tc.guidance; br.output != want {
				t.Fatalf("output = %q, want %q", br.output, want)
			}
		})
	}
}

func TestHandleBashDenialForOS_LinuxIgnoresWindowsMarker(t *testing.T) {
	approver := &mockApprover{response: ApprovalResponse{Allow: true}}
	executor, ec, calls := denialExecutor(t, approver)
	const output = "bash.exe: Access is denied."
	result, err := executor.handleBashDenialForOS(context.Background(), ec, &mockBashResult{exitCode: 1, output: output}, "linux")
	if err != nil {
		t.Fatalf("handleBashDenialForOS() error = %v", err)
	}
	if approver.called {
		t.Fatal("approver.RequestApproval() was called, want the Linux marker set unchanged")
	}
	if got := calls(); got != 0 {
		t.Fatalf("handler call count = %d, want 0", got)
	}
	br, ok := result.(*mockBashResult)
	if !ok {
		t.Fatalf("result type = %T, want *mockBashResult", result)
	}
	if br.output != output {
		t.Fatalf("output = %q, want unchanged %q", br.output, output)
	}
}

func TestHandleBashDenialForOS_GuardsSkipGuidance(t *testing.T) {
	approver := &mockApprover{response: ApprovalResponse{Allow: true}}
	executor, ec, calls := denialExecutor(t, approver)
	const output = "bash.exe: Access is denied."
	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	tests := []struct {
		name   string
		ctx    context.Context
		result *mockBashResult
	}{
		{name: "zero exit code", ctx: context.Background(), result: &mockBashResult{output: output}},
		{name: "timed out", ctx: context.Background(), result: &mockBashResult{exitCode: 1, timedOut: true, output: output}},
		{name: "cancelled", ctx: cancelled, result: &mockBashResult{exitCode: 1, output: output}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			result, err := executor.handleBashDenialForOS(tc.ctx, ec, tc.result, "windows")
			if err != nil {
				t.Fatalf("handleBashDenialForOS() error = %v", err)
			}
			if result != any(tc.result) {
				t.Fatalf("result = %#v, want the original result unchanged", result)
			}
			if tc.result.output != output {
				t.Fatalf("output = %q, want unchanged %q", tc.result.output, output)
			}
		})
	}
	if approver.called {
		t.Fatal("approver.RequestApproval() was called, want no approval request on a guarded result")
	}
	if got := calls(); got != 0 {
		t.Fatalf("handler call count = %d, want 0", got)
	}
}

func TestExecuteTool_BashDenialGuard_ExplicitlyUnsandboxedBypassesGuidance(t *testing.T) {
	approver := &mockApprover{response: ApprovalResponse{Allow: true}}
	const output = "bash.exe: Access is denied."
	reg := NewRegistry(ToolDef{
		Name: "bash",
		Handler: func(_ context.Context, _ map[string]any) (any, error) {
			return &mockBashResult{exitCode: 1, output: output}, nil
		},
	})
	// Explicitly unsandboxed: sandboxing off by choice, so the denial guard
	// must not add guidance or prompt even for Windows denial-looking output.
	executor := NewExecutor(reg, config.Config{}, approver, t.TempDir(), "", Unsandboxed{})
	result, err := executor.Execute(context.Background(), "bash", "", map[string]any{"command": "cat /host/path"})
	if err != nil {
		t.Fatalf("Execute() error = %v", err)
	}
	if approver.called {
		t.Fatal("approver.RequestApproval() was called, want no call when the sandbox is off")
	}
	br, ok := result.(*mockBashResult)
	if !ok {
		t.Fatalf("result type = %T, want *mockBashResult", result)
	}
	if br.output != output {
		t.Fatalf("output = %q, want unchanged %q", br.output, output)
	}
	if strings.Contains(br.output, "host_mount") {
		t.Fatalf("output = %q, want no guidance when the sandbox is off", br.output)
	}
}
