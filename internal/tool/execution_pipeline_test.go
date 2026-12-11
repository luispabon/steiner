package tool

import (
	"context"
	"errors"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/luispabon/steiner/internal/config"
)

// mockBashResult implements BashDenialResult for testing.
type mockBashResult struct {
	exitCode int
	timedOut bool
	output   string
}

func (r *mockBashResult) BashExitCode() int     { return r.exitCode }
func (r *mockBashResult) BashOutput() string    { return r.output }
func (r *mockBashResult) BashTimedOut() bool    { return r.timedOut }
func (r *mockBashResult) AppendOutput(s string) { r.output += s }

// testSandbox satisfies SandboxWrapper for testing. It records the
// readOnlyProject bool passed to the most recent WrapCommandMode call.
type testSandbox struct {
	lastReadOnlyProject bool
}

func (s *testSandbox) Enabled() bool { return true }
func (s *testSandbox) WrapCommandMode(cmd *exec.Cmd, readOnlyProject bool) (*exec.Cmd, error) {
	s.lastReadOnlyProject = readOnlyProject
	return cmd, nil
}

// mockApprover tracks calls to RequestApproval and sends a preconfigured response.
type mockApprover struct {
	called   bool
	lastReq  ApprovalRequest
	response ApprovalResponse
	err      error
}

// isIdentityWrapped reports whether ctx carries a SandboxWrapperKey resolved
// to an identity (Unsandboxed{}) wrapper.
func isIdentityWrapped(ctx context.Context) bool {
	resolved, ok := ctx.Value(SandboxWrapperKey{}).(ResolvedSandbox)
	return ok && resolved.Wrapper == SandboxWrapper(Unsandboxed{})
}

func (m *mockApprover) RequestApproval(_ context.Context, req ApprovalRequest) error {
	m.called = true
	m.lastReq = req
	if m.err != nil {
		return m.err
	}
	req.Response <- m.response
	return nil
}

func TestRunPipelineUnknownTool(t *testing.T) {
	reg := NewRegistry()
	executor := NewExecutor(reg, config.Config{}, nil, t.TempDir(), "", Unsandboxed{})
	_, err := executor.Execute(context.Background(), "nonexistent", "", nil)
	if err == nil {
		t.Fatal("Execute() error = nil, want error")
	}
	if !strings.Contains(err.Error(), "is not registered") {
		t.Fatalf("error = %v, want 'is not registered'", err)
	}
}

func TestRunPipelinePolicyDenied(t *testing.T) {
	reg := NewRegistry(ToolDef{
		Name:    "mutate",
		Handler: func(_ context.Context, _ map[string]any) (any, error) { return nil, nil },
	})
	executor := NewExecutor(reg, rootOnlyConfig(), nil, t.TempDir(), "", Unsandboxed{})
	outside := posixPathOrVolume(t, "/etc/passwd", "passwd")
	_, err := executor.Execute(context.Background(), "mutate", "", map[string]any{
		"operations": []any{
			map[string]any{"type": "write", "path": outside, "content": "x"},
		},
	})
	if err == nil {
		t.Fatal("Execute() error = nil, want policy_denied")
	}
	var toolErr *ToolExecutionError
	if !errors.As(err, &toolErr) {
		t.Fatalf("error type = %T, want *ToolExecutionError", err)
	}
	if toolErr.Kind != "policy_denied" {
		t.Fatalf("error kind = %q, want policy_denied", toolErr.Kind)
	}
}

func TestRunPipelineResolveAndNormalizeSuccess(t *testing.T) {
	helper := toolHelperPath(t)
	reg := NewRegistry(ToolDef{
		Name:     "probe",
		ExecPath: helper,
	})
	executor := NewExecutor(reg, config.Config{}, nil, t.TempDir(), "", Unsandboxed{})
	result, err := executor.Execute(context.Background(), "probe", "", nil)
	if err != nil {
		t.Fatalf("Execute() error = %v", err)
	}
	execResult, ok := result.(ExecutionResult)
	if !ok {
		t.Fatalf("result type = %T, want tool.ExecutionResult", result)
	}
	if execResult.Metadata.ExitCode != 0 {
		t.Fatalf("exit code = %d, want 0", execResult.Metadata.ExitCode)
	}
}

func TestExecuteToolHandlerSuccess(t *testing.T) {
	reg := NewRegistry(ToolDef{
		Name: "greeter",
		Handler: func(_ context.Context, _ map[string]any) (any, error) {
			return map[string]any{"message": "hello"}, nil
		},
	})
	executor := NewExecutor(reg, config.Config{}, nil, t.TempDir(), "", Unsandboxed{})
	result, err := executor.Execute(context.Background(), "greeter", "", nil)
	if err != nil {
		t.Fatalf("Execute() error = %v", err)
	}
	resultMap, ok := result.(map[string]any)
	if !ok {
		t.Fatalf("result type = %T, want map[string]any", result)
	}
	if resultMap["message"] != "hello" {
		t.Fatalf("result message = %v, want 'hello'", resultMap["message"])
	}
}

func TestExecuteToolSubprocessSuccess(t *testing.T) {
	helper := toolHelperPath(t)
	reg := NewRegistry(ToolDef{
		Name:     "probe",
		ExecPath: helper,
	})
	executor := NewExecutor(reg, config.Config{}, nil, t.TempDir(), "", Unsandboxed{})
	result, err := executor.Execute(context.Background(), "probe", "", nil)
	if err != nil {
		t.Fatalf("Execute() error = %v", err)
	}
	execResult, ok := result.(ExecutionResult)
	if !ok {
		t.Fatalf("result type = %T, want tool.ExecutionResult", result)
	}
	if execResult.Metadata.ExitCode != 0 {
		t.Fatalf("exit code = %d, want 0", execResult.Metadata.ExitCode)
	}
}

func TestExecuteToolTimeout(t *testing.T) {
	helper := toolHelperPath(t)
	reg := NewRegistry(ToolDef{
		Name:       "probe",
		ExecPath:   helper,
		Subcommand: "sleep",
		Timeout:    15 * time.Millisecond,
	})
	executor := NewExecutor(reg, config.Config{}, nil, t.TempDir(), "", Unsandboxed{})
	_, err := executor.Execute(context.Background(), "probe", "", nil)
	if err == nil {
		t.Fatal("Execute() error = nil, want DeadlineExceeded")
	}
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("error = %v, want context.DeadlineExceeded", err)
	}
}

func TestDecodeExecutionOutputCommandNotFound(t *testing.T) {
	reg := NewRegistry(ToolDef{
		Name:     "nonexistent",
		ExecPath: "/path/to/nonexistent/binary",
	})
	executor := NewExecutor(reg, config.Config{}, nil, t.TempDir(), "", Unsandboxed{})
	_, err := executor.Execute(context.Background(), "nonexistent", "", nil)
	if err == nil {
		t.Fatal("Execute() error = nil, want subprocess_failed")
	}
	var toolErr *ToolExecutionError
	if !errors.As(err, &toolErr) {
		t.Fatalf("error type = %T, want *ToolExecutionError", err)
	}
	if toolErr.Kind != "subprocess_failed" {
		t.Fatalf("error kind = %q, want subprocess_failed", toolErr.Kind)
	}
}

func TestDecodeExecutionOutputEnvelopeNotOK(t *testing.T) {
	metadata := ExecutionMetadata{ExitCode: 1}
	_, err := decodeExecutionOutput([]byte(`{"ok":false,"error":{"kind":"custom_fail","message":"nope"}}`), metadata, "test_tool")
	if err == nil {
		t.Fatal("decodeExecutionOutput() error = nil, want ToolExecutionError")
	}
	var toolErr *ToolExecutionError
	if !errors.As(err, &toolErr) {
		t.Fatalf("error type = %T, want *ToolExecutionError", err)
	}
	if toolErr.Kind != "custom_fail" {
		t.Fatalf("error kind = %q, want custom_fail", toolErr.Kind)
	}
	if toolErr.Message != "nope" {
		t.Fatalf("error message = %q, want 'nope'", toolErr.Message)
	}
	if toolErr.ExitCode != 1 {
		t.Fatalf("error exit code = %d, want 1", toolErr.ExitCode)
	}
}

func TestDecodeExecutionOutputSuccess(t *testing.T) {
	metadata := ExecutionMetadata{ExitCode: 0}
	result, err := decodeExecutionOutput([]byte(`{"ok":true,"result":{"status":"ok"}}`), metadata, "test_tool")
	if err != nil {
		t.Fatalf("decodeExecutionOutput() error = %v", err)
	}
	execResult, ok := result.(ExecutionResult)
	if !ok {
		t.Fatalf("result type = %T, want tool.ExecutionResult", result)
	}
	resultMap, ok := execResult.Value.(map[string]any)
	if !ok {
		t.Fatalf("result value type = %T, want map[string]any", execResult.Value)
	}
	if resultMap["status"] != "ok" {
		t.Fatalf("result status = %v, want 'ok'", resultMap["status"])
	}
	if execResult.Metadata.ExitCode != 0 {
		t.Fatalf("exit code = %d, want 0", execResult.Metadata.ExitCode)
	}
}

func TestDecodeExecutionOutputModelResultProjection(t *testing.T) {
	metadata := ExecutionMetadata{ExitCode: 0}
	result, err := decodeExecutionOutput([]byte(`{"ok":true,"result":{"status":"ok","diff":"...huge..."},"model_result":{"status":"ok"}}`), metadata, "test_tool")
	if err != nil {
		t.Fatalf("decodeExecutionOutput() error = %v", err)
	}
	execResult, ok := result.(ExecutionResult)
	if !ok {
		t.Fatalf("result type = %T, want tool.ExecutionResult", result)
	}
	resultMap, ok := execResult.Value.(map[string]any)
	if !ok {
		t.Fatalf("result value type = %T, want map[string]any", execResult.Value)
	}
	if _, hasDiff := resultMap["diff"]; hasDiff {
		t.Fatalf("result value = %v, want model_result projection without 'diff'", resultMap)
	}
	if resultMap["status"] != "ok" {
		t.Fatalf("result status = %v, want 'ok'", resultMap["status"])
	}
}

func TestDecodeExecutionOutputEmptyModelResultGuard(t *testing.T) {
	metadata := ExecutionMetadata{ExitCode: 0}
	result, err := decodeExecutionOutput([]byte(`{"ok":true,"model_result":""}`), metadata, "test_tool")
	if err != nil {
		t.Fatalf("decodeExecutionOutput() error = %v", err)
	}
	execResult, ok := result.(ExecutionResult)
	if !ok {
		t.Fatalf("result type = %T, want tool.ExecutionResult", result)
	}
	if execResult.Value != "(no content)" {
		t.Fatalf("result value = %q, want '(no content)'", execResult.Value)
	}
}

func TestDecodeExecutionOutputNonzeroExit(t *testing.T) {
	metadata := ExecutionMetadata{ExitCode: 1}
	_, err := decodeExecutionOutput([]byte(`{"ok":true,"result":{"status":"ok"}}`), metadata, "test_tool")
	if err == nil {
		t.Fatal("decodeExecutionOutput() error = nil, want ToolExecutionError")
	}
	var toolErr *ToolExecutionError
	if !errors.As(err, &toolErr) {
		t.Fatalf("error type = %T, want *ToolExecutionError", err)
	}
	if toolErr.Kind != "nonzero_exit" {
		t.Fatalf("error kind = %q, want nonzero_exit", toolErr.Kind)
	}
	if toolErr.ExitCode != 1 {
		t.Fatalf("error exit code = %d, want 1", toolErr.ExitCode)
	}
}

func TestExecuteToolBashCwdOverride(t *testing.T) {
	helper := toolHelperPath(t)
	reg := NewRegistry(ToolDef{
		Name:     "bash",
		ExecPath: helper,
	})
	workDir := t.TempDir()
	executor := NewExecutor(reg, config.Config{}, nil, workDir, "", Unsandboxed{})
	result, err := executor.Execute(context.Background(), "bash", "", map[string]any{
		"cwd": workDir,
	})
	if err != nil {
		t.Fatalf("Execute() error = %v", err)
	}
	execResult, ok := result.(ExecutionResult)
	if !ok {
		t.Fatalf("result type = %T, want tool.ExecutionResult", result)
	}
	if execResult.Metadata.ExitCode != 0 {
		t.Fatalf("exit code = %d, want 0", execResult.Metadata.ExitCode)
	}
}

func TestDecodeExecutionOutputInvalidJSON(t *testing.T) {
	metadata := ExecutionMetadata{ExitCode: 1}
	_, err := decodeExecutionOutput([]byte(`not json`), metadata, "test_tool")
	if err == nil {
		t.Fatal("decodeExecutionOutput() error = nil, want ToolExecutionError")
	}
	var toolErr *ToolExecutionError
	if !errors.As(err, &toolErr) {
		t.Fatalf("error type = %T, want *ToolExecutionError", err)
	}
	if toolErr.Kind != "invalid_json" {
		t.Fatalf("error kind = %q, want invalid_json", toolErr.Kind)
	}
	if toolErr.ExitCode != 1 {
		t.Fatalf("error exit code = %d, want 1", toolErr.ExitCode)
	}
	if !strings.Contains(toolErr.Message, "not valid JSON") {
		t.Fatalf("error message = %q, want 'not valid JSON'", toolErr.Message)
	}
}

func TestRunPipelineInvalidJSON(t *testing.T) {
	reg := NewRegistry(ToolDef{
		Name:       "echoer",
		ExecPath:   toolHelperPath(t),
		Subcommand: "invalidjson",
	})
	executor := NewExecutor(reg, config.Config{}, nil, t.TempDir(), "", Unsandboxed{})
	_, err := executor.Execute(context.Background(), "echoer", "", nil)
	if err == nil {
		t.Fatal("Execute() error = nil, want invalid_json")
	}
	var toolErr *ToolExecutionError
	if !errors.As(err, &toolErr) {
		t.Fatalf("error type = %T, want *ToolExecutionError", err)
	}
	if toolErr.Kind != "invalid_json" {
		t.Fatalf("error kind = %q, want invalid_json", toolErr.Kind)
	}
	if !strings.Contains(toolErr.Error(), "not valid JSON") {
		t.Fatalf("error = %v, want 'not valid JSON'", toolErr.Error())
	}
}

func TestRunPipelineNilRegistry(t *testing.T) {
	_, err := NewExecutor(nil, config.Config{}, nil, t.TempDir(), "", Unsandboxed{}).Execute(context.Background(), "test", "", nil)
	if err == nil {
		t.Fatal("Execute() error = nil, want error")
	}
	if !strings.Contains(err.Error(), "not configured") {
		t.Fatalf("error = %v, want 'not configured'", err)
	}
}

// --- Sandbox denial detection tests ---

// windowsDenialGuidance is the guidance a Windows sandbox appends to a denied
// bash result. The exact per-OS text is pinned in execution_denial_test.go.
const windowsDenialGuidance = "\nAdd a sandbox.host_mounts entry in .steiner/config.yaml or re-run with --unsafe"

func TestExecuteTool_BashDenialDetection_ApproverCalled(t *testing.T) {
	approver := &mockApprover{response: ApprovalResponse{Allow: false}}
	var handlerCallCount int
	reg := NewRegistry(ToolDef{
		Name: "bash",
		Handler: func(_ context.Context, _ map[string]any) (any, error) {
			handlerCallCount++
			return &mockBashResult{
				exitCode: 1,
				output:   "Permission denied /host/path",
			}, nil
		},
	})
	executor := NewExecutor(reg, config.Config{}, approver, t.TempDir(), "", &testSandbox{})
	result, err := executor.Execute(context.Background(), "bash", "", map[string]any{"command": "cat /host/path"})
	if err != nil {
		t.Fatalf("Execute() error = %v, want nil", err)
	}
	if runtime.GOOS == "windows" {
		// D9: a Windows sandbox answers a denial with guidance only, even when
		// an approver is wired.
		if approver.called {
			t.Fatal("approver.RequestApproval() was called, want no approval request on Windows")
		}
		br, ok := result.(*mockBashResult)
		if !ok {
			t.Fatalf("result type = %T, want *mockBashResult", result)
		}
		want := "Permission denied /host/path" + windowsDenialGuidance
		if br.exitCode != 1 || br.output != want {
			t.Fatalf("result = %+v, want exitCode=1 output=%q", br, want)
		}
		if handlerCallCount != 1 {
			t.Fatalf("handler call count = %d, want 1 (no retry)", handlerCallCount)
		}
		return
	}
	if !approver.called {
		t.Fatal("approver.RequestApproval() was not called, want called")
	}
	if approver.lastReq.Reason != "command blocked by sandbox" {
		t.Fatalf("req.Reason = %q, want 'command blocked by sandbox'", approver.lastReq.Reason)
	}
	if approver.lastReq.Path.DeniedPath != "/host/path" {
		t.Fatalf("req.DeniedPath = %q, want '/host/path'", approver.lastReq.Path.DeniedPath)
	}
	// A sandbox retry runs the whole command outside the sandbox, so its
	// approval must never become a session-wide grant.
	if !approver.lastReq.NoPersist {
		t.Fatal("req.NoPersist = false, want true for a sandbox retry")
	}
	br, ok := result.(*mockBashResult)
	if !ok {
		t.Fatalf("result type = %T, want *mockBashResult", result)
	}
	if !strings.Contains(br.output, "host_mount") {
		t.Fatalf("result output = %q, want grant instructions appended", br.output)
	}
	if handlerCallCount != 1 {
		t.Fatalf("handler call count = %d, want 1 (no retry on deny)", handlerCallCount)
	}
}

func TestExecuteTool_BashDenialRetry_AllowRetries(t *testing.T) {
	approver := &mockApprover{response: ApprovalResponse{Allow: true}}
	var callContexts []context.Context
	reg := NewRegistry(ToolDef{
		Name: "bash",
		Handler: func(ctx context.Context, _ map[string]any) (any, error) {
			callContexts = append(callContexts, ctx)
			if isIdentityWrapped(ctx) {
				return &mockBashResult{exitCode: 0, output: "success"}, nil
			}
			return &mockBashResult{exitCode: 1, output: "Permission denied /host/path"}, nil
		},
	})
	executor := NewExecutor(reg, config.Config{}, approver, t.TempDir(), "", &testSandbox{})
	result, err := executor.Execute(context.Background(), "bash", "", map[string]any{"command": "cat /host/path"})
	if err != nil {
		t.Fatalf("Execute() error = %v, want nil", err)
	}
	if runtime.GOOS == "windows" {
		// D9: no approval-gated rerun on Windows; the denial keeps the first
		// result plus guidance.
		if len(callContexts) != 1 {
			t.Fatalf("handler call count = %d, want 1: Windows must not rerun", len(callContexts))
		}
		if approver.called {
			t.Fatal("approver.RequestApproval() was called, want no approval request on Windows")
		}
		br, ok := result.(*mockBashResult)
		if !ok {
			t.Fatalf("result type = %T, want *mockBashResult", result)
		}
		want := "Permission denied /host/path" + windowsDenialGuidance
		if br.exitCode != 1 || br.output != want {
			t.Fatalf("result = %+v, want exitCode=1 output=%q", br, want)
		}
		return
	}
	if len(callContexts) != 2 {
		t.Fatalf("handler call count = %d, want 2 (initial + retry)", len(callContexts))
	}
	// Second call must carry an identity (Unsandboxed{}) SandboxWrapperKey: the
	// escape hatch actually escapes the sandbox.
	if !isIdentityWrapped(callContexts[1]) {
		t.Fatal("retry context does not carry an identity SandboxWrapperKey")
	}
	br, ok := result.(*mockBashResult)
	if !ok {
		t.Fatalf("result type = %T, want *mockBashResult", result)
	}
	if br.exitCode != 0 || br.output != "success" {
		t.Fatalf("result = %+v, want exitCode=0 output='success'", br)
	}
}

func TestExecuteTool_BashDenialNoRetry_Denied(t *testing.T) {
	approver := &mockApprover{response: ApprovalResponse{Allow: false}}
	reg := NewRegistry(ToolDef{
		Name: "bash",
		Handler: func(_ context.Context, _ map[string]any) (any, error) {
			return &mockBashResult{exitCode: 1, output: "Permission denied /secret"}, nil
		},
	})
	executor := NewExecutor(reg, config.Config{}, approver, t.TempDir(), "", &testSandbox{})
	result, err := executor.Execute(context.Background(), "bash", "", map[string]any{"command": "cat /secret"})
	if err != nil {
		t.Fatalf("Execute() error = %v, want nil", err)
	}
	br, ok := result.(*mockBashResult)
	if !ok {
		t.Fatalf("result type = %T, want *mockBashResult", result)
	}
	if br.exitCode != 1 {
		t.Fatalf("exit code = %d, want 1", br.exitCode)
	}
	if !strings.Contains(br.output, "host_mount") {
		t.Fatalf("output = %q, want grant instructions appended", br.output)
	}
}

func TestExecuteTool_BashNoDenialPrompt_SandboxNil(t *testing.T) {
	approver := &mockApprover{response: ApprovalResponse{Allow: true}}
	reg := NewRegistry(ToolDef{
		Name: "bash",
		Handler: func(_ context.Context, _ map[string]any) (any, error) {
			return &mockBashResult{exitCode: 1, output: "Permission denied /host/path"}, nil
		},
	})
	// Explicitly unsandboxed — sandboxing off by choice, not by omission.
	executor := NewExecutor(reg, config.Config{}, approver, t.TempDir(), "", Unsandboxed{})
	result, err := executor.Execute(context.Background(), "bash", "", map[string]any{"command": "cat /host/path"})
	if err != nil {
		t.Fatalf("Execute() error = %v", err)
	}
	if approver.called {
		t.Fatal("approver was called, want no call when sandbox is nil")
	}
	br, ok := result.(*mockBashResult)
	if !ok {
		t.Fatalf("result type = %T, want *mockBashResult", result)
	}
	// Output must not have grant instructions appended.
	if strings.Contains(br.output, "host_mount") {
		t.Fatalf("output = %q, want no grant instructions when sandbox nil", br.output)
	}
}

func TestExecuteTool_BashNoDenialPrompt_ApproverNil(t *testing.T) {
	var handlerCalls int
	reg := NewRegistry(ToolDef{
		Name: "bash",
		Handler: func(_ context.Context, _ map[string]any) (any, error) {
			handlerCalls++
			return &mockBashResult{exitCode: 1, output: "Permission denied /host/path"}, nil
		},
	})
	// Sandbox set but no approver.
	executor := NewExecutor(reg, config.Config{}, nil, t.TempDir(), "", &testSandbox{})
	result, err := executor.Execute(context.Background(), "bash", "", map[string]any{"command": "cat /host/path"})
	if err != nil {
		t.Fatalf("Execute() error = %v", err)
	}
	br, ok := result.(*mockBashResult)
	if !ok {
		t.Fatalf("result type = %T, want *mockBashResult", result)
	}
	if handlerCalls != 1 {
		t.Fatalf("handler call count = %d, want 1: a nil approver must not grant a retry", handlerCalls)
	}
	if runtime.GOOS == "windows" {
		// D9: Windows appends guidance even without an approver, exactly once.
		want := "Permission denied /host/path" + windowsDenialGuidance
		if br.output != want {
			t.Fatalf("output = %q, want %q", br.output, want)
		}
		return
	}
	if strings.Contains(br.output, "host_mount") {
		t.Fatalf("output = %q, want no grant instructions when approver nil", br.output)
	}
}

func TestExecuteTool_BashSSHConfigDenial_AllowRetriesOutsideSandbox(t *testing.T) {
	approver := &mockApprover{response: ApprovalResponse{Allow: true}}
	var callContexts []context.Context
	reg := NewRegistry(ToolDef{
		Name: "bash",
		Handler: func(ctx context.Context, _ map[string]any) (any, error) {
			callContexts = append(callContexts, ctx)
			if isIdentityWrapped(ctx) {
				return &mockBashResult{exitCode: 0, output: "ssh config accepted"}, nil
			}
			return &mockBashResult{exitCode: 1, output: "Bad owner or permissions on /etc/ssh/ssh_config.d/10-main.conf"}, nil
		},
	})
	executor := NewExecutor(reg, config.Config{}, approver, t.TempDir(), "", &testSandbox{})
	result, err := executor.Execute(context.Background(), "bash", "", map[string]any{"command": "ssh -G github.com"})
	if err != nil {
		t.Fatalf("Execute() error = %v, want nil", err)
	}
	if runtime.GOOS == "windows" {
		// D9: a stderr-based SSH denial is guidance-only on Windows.
		if approver.called {
			t.Fatal("approver.RequestApproval() was called, want no approval request on Windows")
		}
		if len(callContexts) != 1 {
			t.Fatalf("handler call count = %d, want 1: Windows must not rerun", len(callContexts))
		}
		br, ok := result.(*mockBashResult)
		if !ok {
			t.Fatalf("result type = %T, want *mockBashResult", result)
		}
		if br.exitCode != 1 {
			t.Fatalf("exit code = %d, want the original 1", br.exitCode)
		}
		if !strings.Contains(br.output, "The command was not rerun outside the sandbox.") {
			t.Fatalf("output = %q, want the SSH guidance appended", br.output)
		}
		return
	}
	if !approver.called {
		t.Fatal("approver.RequestApproval() was not called, want called")
	}
	if approver.lastReq.Reason != "SSH config rejected inside sandbox" {
		t.Fatalf("req.Reason = %q, want SSH config rejected inside sandbox", approver.lastReq.Reason)
	}
	if approver.lastReq.GrantInstructions != "Re-run outside the sandbox with --unsafe" {
		t.Fatalf("req.GrantInstructions = %q, want SSH rerun instructions", approver.lastReq.GrantInstructions)
	}
	// The SSH rerun approval is also a one-time escape from the sandbox.
	if !approver.lastReq.NoPersist {
		t.Fatal("req.NoPersist = false, want true for an SSH rerun approval")
	}
	if len(callContexts) != 2 {
		t.Fatalf("handler call count = %d, want 2 (initial + retry)", len(callContexts))
	}
	if !isIdentityWrapped(callContexts[1]) {
		t.Fatal("retry context does not carry an identity SandboxWrapperKey")
	}
	br, ok := result.(*mockBashResult)
	if !ok {
		t.Fatalf("result type = %T, want *mockBashResult", result)
	}
	if br.exitCode != 0 || br.output != "ssh config accepted" {
		t.Fatalf("result = %+v, want exitCode=0 output='ssh config accepted'", br)
	}
}

// TestExecuteTool_BashDenialRetry_ReadOnlyProjectWinsOverEscapeHatch pins the
// precedence rule: a child forced read-only via BashReadOnlyProjectKey must not
// be able to reach an unsandboxed retry through the sandbox-denial approval
// escape hatch. The retry must stay read-only-wrapped.
func TestExecuteTool_BashDenialRetry_ReadOnlyProjectWinsOverEscapeHatch(t *testing.T) {
	approver := &mockApprover{response: ApprovalResponse{Allow: true}}
	var callContexts []context.Context
	reg := NewRegistry(ToolDef{
		Name: "bash",
		Handler: func(ctx context.Context, _ map[string]any) (any, error) {
			callContexts = append(callContexts, ctx)
			if len(callContexts) == 1 {
				return &mockBashResult{exitCode: 1, output: "Permission denied /host/path"}, nil
			}
			return &mockBashResult{exitCode: 0, output: "success"}, nil
		},
	})
	executor := NewExecutor(reg, config.Config{}, approver, t.TempDir(), "", &testSandbox{})
	ctx := WithReadOnlyProjectBash(context.Background(), true)
	result, err := executor.Execute(ctx, "bash", "", map[string]any{"command": "cat /host/path"})
	if err != nil {
		t.Fatalf("Execute() error = %v, want nil", err)
	}
	if runtime.GOOS == "windows" {
		// D9: no rerun, so there is no escape hatch to keep read-only; the
		// single call stays read-only and the denial gets guidance.
		if approver.called {
			t.Fatal("approver.RequestApproval() was called, want no approval request on Windows")
		}
		if len(callContexts) != 1 {
			t.Fatalf("handler call count = %d, want 1: Windows must not rerun", len(callContexts))
		}
		resolved, ok := callContexts[0].Value(SandboxWrapperKey{}).(ResolvedSandbox)
		if !ok || !resolved.ReadOnlyProject {
			t.Fatalf("initial call sandbox = %+v (ok=%v), want the read-only project wrapper", resolved, ok)
		}
		br, ok := result.(*mockBashResult)
		if !ok {
			t.Fatalf("result type = %T, want *mockBashResult", result)
		}
		want := "Permission denied /host/path" + windowsDenialGuidance
		if br.exitCode != 1 || br.output != want {
			t.Fatalf("result = %+v, want exitCode=1 output=%q", br, want)
		}
		return
	}
	if len(callContexts) != 2 {
		t.Fatalf("handler call count = %d, want 2 (initial + retry)", len(callContexts))
	}
	resolved, ok := callContexts[1].Value(SandboxWrapperKey{}).(ResolvedSandbox)
	if !ok {
		t.Fatal("retry context missing SandboxWrapperKey")
	}
	if resolved.Wrapper == SandboxWrapper(Unsandboxed{}) {
		t.Fatal("retry context was identity-wrapped despite BashReadOnlyProjectKey being set")
	}
	if !resolved.ReadOnlyProject {
		t.Fatal("retry context lost ReadOnlyProject despite BashReadOnlyProjectKey being set")
	}
}

func TestExecuteTool_BashSSHConfigDenial_DeniedAppendsExplanation(t *testing.T) {
	approver := &mockApprover{response: ApprovalResponse{Allow: false}}
	reg := NewRegistry(ToolDef{
		Name: "bash",
		Handler: func(_ context.Context, _ map[string]any) (any, error) {
			return &mockBashResult{exitCode: 1, output: "Bad owner or permissions on /etc/ssh/ssh_config.d/10-main.conf"}, nil
		},
	})
	executor := NewExecutor(reg, config.Config{}, approver, t.TempDir(), "", &testSandbox{})
	result, err := executor.Execute(context.Background(), "bash", "", map[string]any{"command": "ssh -G github.com"})
	if err != nil {
		t.Fatalf("Execute() error = %v, want nil", err)
	}
	br, ok := result.(*mockBashResult)
	if !ok {
		t.Fatalf("result type = %T, want *mockBashResult", result)
	}
	if !strings.Contains(br.output, "OpenSSH rejected config ownership inside the sandbox") {
		t.Fatalf("output = %q, want SSH explanation appended", br.output)
	}
	if strings.Contains(br.output, "host_mount") {
		t.Fatalf("output = %q, want no host_mount instructions for SSH denial", br.output)
	}
}

func TestExecuteTool_BashSSHConfigSyntaxErrorNotClassified(t *testing.T) {
	approver := &mockApprover{response: ApprovalResponse{Allow: true}}
	reg := NewRegistry(ToolDef{
		Name: "bash",
		Handler: func(_ context.Context, _ map[string]any) (any, error) {
			return &mockBashResult{exitCode: 1, output: "Bad configuration option: FooBar"}, nil
		},
	})
	executor := NewExecutor(reg, config.Config{}, approver, t.TempDir(), "", &testSandbox{})
	result, err := executor.Execute(context.Background(), "bash", "", map[string]any{"command": "ssh -G github.com"})
	if err != nil {
		t.Fatalf("Execute() error = %v, want nil", err)
	}
	if approver.called {
		t.Fatal("approver.RequestApproval() was called, want no call for config syntax errors")
	}
	br, ok := result.(*mockBashResult)
	if !ok {
		t.Fatalf("result type = %T, want *mockBashResult", result)
	}
	if strings.Contains(br.output, "outside the sandbox") {
		t.Fatalf("output = %q, want no SSH fallback text for config syntax errors", br.output)
	}
}

// TestExecuteTool_BashDenialSkipped_TimedOut pins that a timed-out result whose
// partial output contains denial markers neither prompts for approval nor gets
// denial guidance appended.
func TestExecuteTool_BashDenialSkipped_TimedOut(t *testing.T) {
	tests := []struct {
		name   string
		output string
	}{
		{"permission denied", "Permission denied /host/path"},
		{"ssh config ownership", "Bad owner or permissions on /etc/ssh/ssh_config.d/10-main.conf"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			approver := &mockApprover{response: ApprovalResponse{Allow: true}}
			var handlerCalls int
			reg := NewRegistry(ToolDef{
				Name: "bash",
				Handler: func(_ context.Context, _ map[string]any) (any, error) {
					handlerCalls++
					return &mockBashResult{exitCode: 1, timedOut: true, output: tt.output}, nil
				},
			})
			executor := NewExecutor(reg, config.Config{}, approver, t.TempDir(), "", &testSandbox{})
			result, err := executor.Execute(context.Background(), "bash", "", map[string]any{"command": "cat /host/path"})
			if err != nil {
				t.Fatalf("Execute() error = %v, want nil", err)
			}
			if approver.called {
				t.Fatalf("approver.RequestApproval() was called (reason %q), want no prompt for a timed-out result", approver.lastReq.Reason)
			}
			if handlerCalls != 1 {
				t.Fatalf("handler call count = %d, want 1 (no retry)", handlerCalls)
			}
			br, ok := result.(*mockBashResult)
			if !ok {
				t.Fatalf("result type = %T, want *mockBashResult", result)
			}
			if br.output != tt.output {
				t.Fatalf("output = %q, want unchanged %q", br.output, tt.output)
			}
		})
	}
}

// TestExecuteTool_BashDenialSkipped_Cancelled pins that a cancelled run returns
// its result unchanged even when the handler did not flag a timeout.
func TestExecuteTool_BashDenialSkipped_Cancelled(t *testing.T) {
	approver := &mockApprover{response: ApprovalResponse{Allow: true}}
	var handlerCalls int
	reg := NewRegistry(ToolDef{
		Name: "bash",
		Handler: func(_ context.Context, _ map[string]any) (any, error) {
			handlerCalls++
			return &mockBashResult{exitCode: 1, output: "Permission denied /host/path"}, nil
		},
	})
	executor := NewExecutor(reg, config.Config{}, approver, t.TempDir(), "", &testSandbox{})
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	result, err := executor.Execute(ctx, "bash", "", map[string]any{"command": "cat /host/path"})
	if err != nil {
		t.Fatalf("Execute() error = %v, want nil", err)
	}
	if approver.called {
		t.Fatalf("approver.RequestApproval() was called (reason %q), want no prompt after cancellation", approver.lastReq.Reason)
	}
	if handlerCalls != 1 {
		t.Fatalf("handler call count = %d, want 1 (no retry)", handlerCalls)
	}
	br, ok := result.(*mockBashResult)
	if !ok {
		t.Fatalf("result type = %T, want *mockBashResult", result)
	}
	if br.output != "Permission denied /host/path" {
		t.Fatalf("output = %q, want unchanged denial output", br.output)
	}
}

// TestExecuteTool_BashDenialStillPrompts_NotTimedOut pins that the timeout guard
// does not disable the normal denial retry.
func TestExecuteTool_BashDenialStillPrompts_NotTimedOut(t *testing.T) {
	approver := &mockApprover{response: ApprovalResponse{Allow: true}}
	var handlerCalls int
	reg := NewRegistry(ToolDef{
		Name: "bash",
		Handler: func(ctx context.Context, _ map[string]any) (any, error) {
			handlerCalls++
			if isIdentityWrapped(ctx) {
				return &mockBashResult{exitCode: 0, output: "success"}, nil
			}
			return &mockBashResult{exitCode: 1, output: "Permission denied /host/path"}, nil
		},
	})
	executor := NewExecutor(reg, config.Config{}, approver, t.TempDir(), "", &testSandbox{})
	result, err := executor.Execute(context.Background(), "bash", "", map[string]any{"command": "cat /host/path"})
	if err != nil {
		t.Fatalf("Execute() error = %v, want nil", err)
	}
	if runtime.GOOS == "windows" {
		// The timeout guard does not disable handling; on Windows that handling
		// is guidance only.
		if approver.called {
			t.Fatal("approver.RequestApproval() was called, want no approval request on Windows")
		}
		if handlerCalls != 1 {
			t.Fatalf("handler call count = %d, want 1: Windows must not rerun", handlerCalls)
		}
		br, ok := result.(*mockBashResult)
		if !ok {
			t.Fatalf("result type = %T, want *mockBashResult", result)
		}
		want := "Permission denied /host/path" + windowsDenialGuidance
		if br.exitCode != 1 || br.output != want {
			t.Fatalf("result = %+v, want exitCode=1 output=%q", br, want)
		}
		return
	}
	if !approver.called {
		t.Fatal("approver.RequestApproval() was not called, want prompt for a non-timed-out denial")
	}
	if handlerCalls != 2 {
		t.Fatalf("handler call count = %d, want 2 (initial + retry)", handlerCalls)
	}
	br, ok := result.(*mockBashResult)
	if !ok {
		t.Fatalf("result type = %T, want *mockBashResult", result)
	}
	if br.exitCode != 0 || br.output != "success" {
		t.Fatalf("result = %+v, want exitCode=0 output='success'", br)
	}
}

// --- Built-in tool path violation tests ---

func rootOnlyConfig() config.Config {
	return config.Config{Paths: config.PathsConfig{ProjectRootOnly: true}}
}

// posixPathOrVolume returns posix where it is an absolute system path and the
// volume-root path named name on Windows, where a POSIX literal such as
// /etc/passwd is relative and would resolve inside the workspace.
func posixPathOrVolume(t *testing.T, posix, name string) string {
	t.Helper()
	if runtime.GOOS == "windows" {
		return policyVolumePath(t, name)
	}
	return posix
}

// mutateOutsideRoot returns a mutate batch that writes to an absolute path
// outside every temp root and outside the /tmp sandbox rewrite, plus that path.
func mutateOutsideRoot(t *testing.T) (string, map[string]any) {
	t.Helper()
	outside := posixPathOrVolume(t, "/etc/passwd", "passwd")
	return outside, map[string]any{
		"operations": []any{
			map[string]any{"type": "write", "path": outside, "content": "x"},
		},
	}
}

func TestNormalizeExecutionInput_PathViolation_ApproverCalled(t *testing.T) {
	approver := &mockApprover{response: ApprovalResponse{Allow: false}}
	reg := NewRegistry(ToolDef{
		Name:    "mutate",
		Handler: func(_ context.Context, _ map[string]any) (any, error) { return nil, nil },
	})
	workDir := t.TempDir()
	outside, input := mutateOutsideRoot(t)
	executor := NewExecutor(reg, rootOnlyConfig(), approver, workDir, "", &testSandbox{})
	_, err := executor.Execute(context.Background(), "mutate", "", input)
	if err == nil {
		t.Fatal("Execute() error = nil, want policy_denied")
	}
	if !approver.called {
		t.Fatal("approver.RequestApproval() was not called, want called")
	}
	if got, want := approver.lastReq.Path.DeniedPath, outside; got != want {
		t.Fatalf("req.DeniedPath = %q, want %q", got, want)
	}
	// A path approval relaxes the project root only, so it may persist.
	if approver.lastReq.NoPersist {
		t.Fatal("req.NoPersist = true, want false for a path policy approval")
	}
	var toolErr *ToolExecutionError
	if !errors.As(err, &toolErr) {
		t.Fatalf("error type = %T, want *ToolExecutionError", err)
	}
	if toolErr.Kind != "policy_denied" {
		t.Fatalf("error kind = %q, want policy_denied", toolErr.Kind)
	}
}

func TestNormalizeExecutionInput_PathViolation_ListsEveryOutsidePath(t *testing.T) {
	approver := &mockApprover{response: ApprovalResponse{Allow: false}}
	reg := NewRegistry(ToolDef{
		Name:    "mutate",
		Handler: func(_ context.Context, _ map[string]any) (any, error) { return nil, nil },
	})
	workDir := t.TempDir()
	executor := NewExecutor(reg, rootOnlyConfig(), approver, workDir, "", &testSandbox{})
	outsideCreated := filepath.Join(t.TempDir(), "created.txt")
	outsideMoved := filepath.Join(t.TempDir(), "moved.txt")
	_, err := executor.Execute(context.Background(), "mutate", "", map[string]any{
		"operations": []any{
			map[string]any{"type": "create", "path": "inside.txt", "content": "inside\n"},
			map[string]any{"type": "create", "path": outsideCreated, "content": "outside\n"},
			map[string]any{"type": "move", "from": outsideMoved, "to": "moved.txt"},
		},
	})
	if err == nil {
		t.Fatal("Execute() error = nil, want policy_denied")
	}
	if !approver.called {
		t.Fatal("approver.RequestApproval() was not called, want called")
	}
	if want := []string{outsideCreated, outsideMoved}; !slices.Equal(approver.lastReq.Path.DeniedPaths, want) {
		t.Fatalf("req.DeniedPaths = %v, want %v", approver.lastReq.Path.DeniedPaths, want)
	}
	if got, want := approver.lastReq.Path.DeniedPathCount, 2; got != want {
		t.Fatalf("req.DeniedPathCount = %d, want %d", got, want)
	}
	if got, want := approver.lastReq.Path.DeniedPath, outsideCreated; got != want {
		t.Fatalf("req.DeniedPath = %q, want %q", got, want)
	}
}

// TestNormalizeExecutionInput_NonPromptableViolationSkipsApproval pins that a
// batch holding both an outside path and a rule the user cannot approve is
// denied without prompting, so no part of it can run.
func TestNormalizeExecutionInput_NonPromptableViolationSkipsApproval(t *testing.T) {
	// blockedOutside blocks a directory outside the project root, so its paths
	// are both outside the root and blocked.
	tests := []struct {
		name           string
		blockedOutside bool
	}{
		{name: "blocked path in another operation"},
		{name: "blocked path that is also outside the root", blockedOutside: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			approver := &mockApprover{response: ApprovalResponse{Allow: true}}
			reg := NewRegistry(ToolDef{
				Name:    "mutate",
				Handler: func(_ context.Context, _ map[string]any) (any, error) { return nil, nil },
			})
			workDir := t.TempDir()
			cfg := rootOnlyConfig()
			outside := posixPathOrVolume(t, "/etc/passwd", "passwd")
			operations := []any{
				map[string]any{"type": "create", "path": outside, "content": "x"},
				map[string]any{"type": "create", "path": "blocked/secret.txt", "content": "x"},
			}
			if tt.blockedOutside {
				outsideDir := t.TempDir()
				cfg.Paths.BlockedPaths = []string{outsideDir}
				operations = []any{
					map[string]any{"type": "create", "path": filepath.Join(outsideDir, "secret.txt"), "content": "x"},
				}
			} else {
				cfg.Paths.BlockedPaths = []string{filepath.Join(workDir, "blocked")}
			}
			executor := NewExecutor(reg, cfg, approver, workDir, "", &testSandbox{})
			_, err := executor.Execute(context.Background(), "mutate", "", map[string]any{"operations": operations})
			if err == nil {
				t.Fatal("Execute() error = nil, want policy_denied")
			}
			if approver.called {
				t.Fatal("approver.RequestApproval() was called, want no prompt for a nonpromptable violation")
			}
			var toolErr *ToolExecutionError
			if !errors.As(err, &toolErr) {
				t.Fatalf("error type = %T, want *ToolExecutionError", err)
			}
			if toolErr.Kind != "policy_denied" {
				t.Fatalf("error kind = %q, want policy_denied", toolErr.Kind)
			}
			if !strings.Contains(toolErr.Message, "blocked by policy") {
				t.Fatalf("error message = %q, want 'blocked by policy'", toolErr.Message)
			}
		})
	}
}

func TestNormalizeExecutionInput_PathViolation_Allow(t *testing.T) {
	approver := &mockApprover{response: ApprovalResponse{Allow: true}}
	workDir := t.TempDir()
	outside, input := mutateOutsideRoot(t)
	var handlerInput map[string]any
	var handlerCalled bool
	reg := NewRegistry(ToolDef{
		Name: "mutate",
		Handler: func(ctx context.Context, input map[string]any) (any, error) {
			handlerCalled = true
			handlerInput = input
			effectivePolicy, ok := ctx.Value(EffectivePolicyKey{}).(*PathPolicy)
			if !ok || effectivePolicy == nil {
				t.Fatal("handler: expected EffectivePolicyKey in context after approval")
			}
			_, err := effectivePolicy.ResolvePath(outside, true)
			if err != nil {
				t.Fatalf("handler: resolvePath with effective policy failed: %v", err)
			}
			return map[string]any{"ok": true}, nil
		},
	})
	executor := NewExecutor(reg, rootOnlyConfig(), approver, workDir, "", &testSandbox{})
	result, err := executor.Execute(context.Background(), "mutate", "", input)
	if err != nil {
		t.Fatalf("Execute() error = %v, want nil on approval", err)
	}
	if !approver.called {
		t.Fatal("approver was not called")
	}
	if !handlerCalled {
		t.Fatal("handler was not called after approval")
	}
	if handlerInput == nil {
		t.Fatal("handler input is nil")
	}
	if result == nil {
		t.Fatal("result is nil, want content")
	}
}

func TestNormalizeExecutionInput_PathViolation_Deny(t *testing.T) {
	approver := &mockApprover{response: ApprovalResponse{Allow: false}}
	reg := NewRegistry(ToolDef{
		Name:    "mutate",
		Handler: func(_ context.Context, _ map[string]any) (any, error) { return nil, nil },
	})
	workDir := t.TempDir()
	_, input := mutateOutsideRoot(t)
	executor := NewExecutor(reg, rootOnlyConfig(), approver, workDir, "", &testSandbox{})
	_, err := executor.Execute(context.Background(), "mutate", "", input)
	if err == nil {
		t.Fatal("Execute() error = nil, want policy_denied after denial")
	}
	var toolErr *ToolExecutionError
	if !errors.As(err, &toolErr) {
		t.Fatalf("error type = %T, want *ToolExecutionError", err)
	}
	if toolErr.Kind != "policy_denied" {
		t.Fatalf("error kind = %q, want policy_denied", toolErr.Kind)
	}
}

func TestNormalizeExecutionInput_PathViolation_ApprovalWithoutSandbox(t *testing.T) {
	approver := &mockApprover{response: ApprovalResponse{Allow: false}}
	reg := NewRegistry(ToolDef{
		Name:    "mutate",
		Handler: func(_ context.Context, _ map[string]any) (any, error) { return nil, nil },
	})
	workDir := t.TempDir()
	_, input := mutateOutsideRoot(t)
	// No sandbox — approval must still be requested.
	executor := NewExecutor(reg, rootOnlyConfig(), approver, workDir, "", Unsandboxed{})
	_, err := executor.Execute(context.Background(), "mutate", "", input)
	if err == nil {
		t.Fatal("Execute() error = nil, want policy_denied")
	}
	if !approver.called {
		t.Fatal("approver.RequestApproval() was not called, want called even without sandbox")
	}
	var toolErr *ToolExecutionError
	if !errors.As(err, &toolErr) {
		t.Fatalf("error type = %T, want *ToolExecutionError", err)
	}
	if toolErr.Kind != "policy_denied" {
		t.Fatalf("error kind = %q, want policy_denied", toolErr.Kind)
	}
}

func TestNormalizeExecutionInput_NonPromptableError_NoPrompt(t *testing.T) {
	// Blocked paths produce non-promptable errors.
	approver := &mockApprover{response: ApprovalResponse{Allow: true}}
	reg := NewRegistry(ToolDef{
		Name:    "read",
		Handler: func(_ context.Context, _ map[string]any) (any, error) { return nil, nil },
	})
	workDir := t.TempDir()
	cfg := config.Config{}
	cfg.Paths.BlockedPaths = []string{workDir + "/secrets"}
	executor := NewExecutor(reg, cfg, approver, workDir, "", &testSandbox{})
	_, err := executor.Execute(context.Background(), "read", "", map[string]any{"path": workDir + "/secrets/key.txt"})
	if err == nil {
		t.Fatal("Execute() error = nil, want policy_denied")
	}
	if approver.called {
		t.Fatal("approver was called for non-promptable error, want no call")
	}
	var toolErr *ToolExecutionError
	if !errors.As(err, &toolErr) {
		t.Fatalf("error type = %T, want *ToolExecutionError", err)
	}
	if toolErr.Kind != "policy_denied" {
		t.Fatalf("error kind = %q, want policy_denied", toolErr.Kind)
	}
}

func TestRunPipeline_ModeGetter_NilGetter_NoModeInContext(t *testing.T) {
	// With no mode getter, ExecutionModeKey should not be set
	reg := NewRegistry(ToolDef{
		Name: "probe",
		Handler: func(ctx context.Context, _ map[string]any) (any, error) {
			if _, ok := ctx.Value(ExecutionModeKey{}).(config.ExecutionMode); ok {
				t.Error("ExecutionModeKey found in context when getter is nil")
			}
			return nil, nil
		},
	})
	executor := NewExecutor(reg, config.Config{}, nil, t.TempDir(), "", Unsandboxed{})
	_, err := executor.Execute(context.Background(), "probe", "", nil)
	if err != nil {
		t.Fatalf("Execute() error = %v", err)
	}
}

func TestRunPipeline_ModeGetter_BuildMode_NoRestriction(t *testing.T) {
	// In build mode, writes should be unrestricted
	reg := NewRegistry(ToolDef{
		Name: "probe",
		Handler: func(ctx context.Context, _ map[string]any) (any, error) {
			mode, ok := ctx.Value(ExecutionModeKey{}).(config.ExecutionMode)
			if !ok {
				t.Error("ExecutionModeKey not found in context")
				return nil, nil
			}
			if mode != config.ExecutionModeBuild {
				t.Errorf("mode = %q, want build", mode)
			}
			return nil, nil
		},
	})
	executor := NewExecutor(reg, config.Config{}, nil, t.TempDir(), "", Unsandboxed{}).
		WithModeGetter(func() config.ExecutionMode { return config.ExecutionModeBuild })
	_, err := executor.Execute(context.Background(), "probe", "", nil)
	if err != nil {
		t.Fatalf("Execute() error = %v", err)
	}
}

func TestRunPipeline_ModeGetter_PlanMode_RestrictsWrites(t *testing.T) {
	// In plan mode, writes outside .steiner should be denied
	reg := NewRegistry(ToolDef{
		Name:    "mutate",
		Handler: func(_ context.Context, _ map[string]any) (any, error) { return nil, nil },
	})
	workDir := t.TempDir()
	executor := NewExecutor(reg, config.Config{}, nil, workDir, "", Unsandboxed{}).
		WithModeGetter(func() config.ExecutionMode { return config.ExecutionModePlan })
	_, err := executor.Execute(context.Background(), "mutate", "", map[string]any{
		"operations": []any{
			map[string]any{"type": "write", "path": "src/main.go", "content": "x"},
		},
	})
	if err == nil {
		t.Fatal("Execute() error = nil, want policy_denied in plan mode")
	}
	var toolErr *ToolExecutionError
	if !errors.As(err, &toolErr) {
		t.Fatalf("error type = %T, want *ToolExecutionError", err)
	}
	if toolErr.Kind != "policy_denied" {
		t.Fatalf("error kind = %q, want policy_denied", toolErr.Kind)
	}
	if !strings.Contains(toolErr.Message, "plan mode") {
		t.Fatalf("error message = %q, want 'plan mode'", toolErr.Message)
	}
}

func TestRunPipeline_ModeGetter_PlanMode_AllowsSteinerWrites(t *testing.T) {
	// In plan mode, writes under .steiner should be allowed
	var handlerCalled bool
	reg := NewRegistry(ToolDef{
		Name: "mutate",
		Handler: func(ctx context.Context, _ map[string]any) (any, error) {
			handlerCalled = true
			policy, ok := ctx.Value(EffectivePolicyKey{}).(*PathPolicy)
			if !ok || policy == nil {
				t.Error("EffectivePolicyKey not in context")
				return nil, nil
			}
			// Verify that the handler sees the restricted policy
			_, err := policy.ResolvePath(".steiner/plans/test.md", true)
			if err != nil {
				t.Errorf("ResolvePath .steiner/plans in plan mode failed: %v", err)
			}
			return map[string]any{"ok": true}, nil
		},
	})
	workDir := t.TempDir()
	executor := NewExecutor(reg, config.Config{}, nil, workDir, "", Unsandboxed{}).
		WithModeGetter(func() config.ExecutionMode { return config.ExecutionModePlan })
	result, err := executor.Execute(context.Background(), "mutate", "", map[string]any{
		"operations": []any{
			map[string]any{"type": "write", "path": ".steiner/plans/test.md", "content": "# Plan"},
		},
	})
	if err != nil {
		t.Fatalf("Execute() error = %v, want nil for .steiner write in plan mode", err)
	}
	if !handlerCalled {
		t.Error("handler not called")
	}
	if result == nil {
		t.Error("result is nil")
	}
}

func TestRunPipeline_ModeGetter_PlanMode_AllowsSteinerPlansPath(t *testing.T) {
	// In plan mode, writes to .steiner/plans should be allowed
	reg := NewRegistry(ToolDef{
		Name: "mutate",
		Handler: func(ctx context.Context, _ map[string]any) (any, error) {
			policy, ok := ctx.Value(EffectivePolicyKey{}).(*PathPolicy)
			if !ok || policy == nil {
				t.Error("EffectivePolicyKey not in context")
				return nil, nil
			}
			// Test .steiner/plans subdirectories
			testPaths := []string{
				".steiner/plans/slug/plan.md",
				".steiner/plans/other.md",
			}
			for _, path := range testPaths {
				_, err := policy.ResolvePath(path, true)
				if err != nil {
					t.Errorf("ResolvePath %s in plan mode failed: %v", path, err)
				}
			}
			return map[string]any{"ok": true}, nil
		},
	})
	workDir := t.TempDir()
	executor := NewExecutor(reg, config.Config{}, nil, workDir, "", Unsandboxed{}).
		WithModeGetter(func() config.ExecutionMode { return config.ExecutionModePlan })
	_, err := executor.Execute(context.Background(), "mutate", "", map[string]any{
		"operations": []any{
			map[string]any{"type": "write", "path": ".steiner/plans/slug/plan.md", "content": "# Plan"},
		},
	})
	if err != nil {
		t.Fatalf("Execute() error = %v, want nil for .steiner/plans/* writes in plan mode", err)
	}
}

func TestRunPipeline_PlanMode_DeniesTypoPath(t *testing.T) {
	// Regression test for #400: plan mode mutate to .steiner/plan/ (singular, typo)
	// must be denied, not silently accepted under overly-broad .steiner binding.
	reg := NewRegistry(ToolDef{
		Name:    "mutate",
		Handler: func(_ context.Context, _ map[string]any) (any, error) { return nil, nil },
	})
	workDir := t.TempDir()
	executor := NewExecutor(reg, config.Config{}, nil, workDir, "", Unsandboxed{}).
		WithModeGetter(func() config.ExecutionMode { return config.ExecutionModePlan })
	_, err := executor.Execute(context.Background(), "mutate", "", map[string]any{
		"operations": []any{
			map[string]any{"type": "write", "path": ".steiner/plan/x.md", "content": "typo"},
		},
	})
	if err == nil {
		t.Fatal("Execute() error = nil, want policy_denied for .steiner/plan/ (singular) in plan mode")
	}
	var toolErr *ToolExecutionError
	if !errors.As(err, &toolErr) {
		t.Fatalf("error type = %T, want *ToolExecutionError", err)
	}
	if toolErr.Kind != "policy_denied" {
		t.Fatalf("error kind = %q, want policy_denied", toolErr.Kind)
	}
	if !strings.Contains(toolErr.Message, "plan mode") {
		t.Fatalf("error message = %q, want 'plan mode'", toolErr.Message)
	}
}

func TestRunPipeline_ModeGetter_PlanMode_AllowsConfigDirsDeniesOthers(t *testing.T) {
	reg := NewRegistry(ToolDef{
		Name:    "mutate",
		Handler: func(_ context.Context, _ map[string]any) (any, error) { return map[string]any{"ok": true}, nil },
	})
	executor := NewExecutor(reg, config.Config{}, nil, t.TempDir(), "", Unsandboxed{}).
		WithModeGetter(func() config.ExecutionMode { return config.ExecutionModePlan })

	tests := []struct {
		name    string
		path    string
		wantErr bool
	}{
		{name: "security report allowed", path: ".steiner/security/audit.md"},
		{name: "plan artifact allowed", path: ".steiner/plans/slug/plan.md"},
		{name: "source write denied", path: "src/main.go", wantErr: true},
		{name: "other steiner dir denied", path: ".steiner/home/note.txt", wantErr: true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			_, err := executor.Execute(context.Background(), "mutate", "", map[string]any{
				"operations": []any{
					map[string]any{"type": "write", "path": tc.path, "content": "x"},
				},
			})
			if !tc.wantErr {
				if err != nil {
					t.Fatalf("Execute() error = %v, want nil for %s in plan mode", err, tc.path)
				}
				return
			}
			if err == nil {
				t.Fatalf("Execute() error = nil, want policy_denied for %s in plan mode", tc.path)
			}
			var toolErr *ToolExecutionError
			if !errors.As(err, &toolErr) {
				t.Fatalf("error type = %T, want *ToolExecutionError", err)
			}
			if toolErr.Kind != "policy_denied" {
				t.Fatalf("error kind = %q, want policy_denied", toolErr.Kind)
			}
			for _, dir := range config.PlanModeWritableDirs() {
				if !strings.Contains(toolErr.Message, "`"+dir+"/`") {
					t.Fatalf("error message = %q, want to list %q", toolErr.Message, "`"+dir+"/`")
				}
			}
		})
	}
}

// TestRunPipeline_PlanMode_BashAndSubprocessBothReadOnly is a regression test
// for the plan-mode divergence that motivated this refactor: bash and
// subprocess-backed tools must receive the same readOnlyProject decision from
// a single resolution point, instead of computing it independently.
func TestRunPipeline_PlanMode_BashAndSubprocessBothReadOnly(t *testing.T) {
	helper := toolHelperPath(t)
	var bashCtx context.Context
	reg := NewRegistry(
		ToolDef{
			Name: "bash",
			Handler: func(ctx context.Context, _ map[string]any) (any, error) {
				bashCtx = ctx
				return &mockBashResult{exitCode: 0, output: "ok"}, nil
			},
		},
		ToolDef{
			Name:     "probe",
			ExecPath: helper,
		},
	)
	sb := &testSandbox{}
	executor := NewExecutor(reg, config.Config{}, nil, t.TempDir(), "", sb).
		WithModeGetter(func() config.ExecutionMode { return config.ExecutionModePlan })

	if _, err := executor.Execute(context.Background(), "bash", "", map[string]any{"command": "true"}); err != nil {
		t.Fatalf("bash Execute() error = %v", err)
	}
	bashResolved, ok := bashCtx.Value(SandboxWrapperKey{}).(ResolvedSandbox)
	if !ok || !bashResolved.ReadOnlyProject {
		t.Fatalf("bash readOnlyProject = %v (present=%v), want true in plan mode", bashResolved.ReadOnlyProject, ok)
	}

	if _, err := executor.Execute(context.Background(), "probe", "", nil); err != nil {
		t.Fatalf("probe Execute() error = %v", err)
	}
	if !sb.lastReadOnlyProject {
		t.Fatal("subprocess-backed tool readOnlyProject = false, want true in plan mode (the bug this refactor fixes)")
	}
}

// TestExecuteToolSubprocess_MissingSandboxWrapperKey_FailsClosed proves the
// subprocess dispatch path fails closed with a structured error when invoked
// with a bare context that carries no SandboxWrapperKey — i.e. outside
// runPipeline, which always sets one. This can only happen via a direct
// executeTool call bypassing the pipeline, which no production code does.
func TestExecuteToolSubprocess_MissingSandboxWrapperKey_FailsClosed(t *testing.T) {
	tests := []struct {
		name string
		ctx  func() context.Context
	}{
		{
			name: "key absent",
			ctx:  context.Background,
		},
		{
			name: "key present with nil wrapper",
			ctx: func() context.Context {
				return context.WithValue(context.Background(), SandboxWrapperKey{}, ResolvedSandbox{})
			},
		},
	}

	helper := toolHelperPath(t)
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			executor := NewExecutor(NewRegistry(), config.Config{}, nil, t.TempDir(), "", Unsandboxed{})
			ec := &executionContext{
				Def: ToolDef{
					Name:     "probe",
					ExecPath: helper,
				},
			}
			_, err := executor.executeTool(tc.ctx(), ec)
			if err == nil {
				t.Fatal("executeTool() error = nil, want sandbox_wrapper_missing")
			}
			var toolErr *ToolExecutionError
			if !errors.As(err, &toolErr) {
				t.Fatalf("error type = %T, want *ToolExecutionError", err)
			}
			if toolErr.Kind != "sandbox_wrapper_missing" {
				t.Fatalf("error kind = %q, want sandbox_wrapper_missing", toolErr.Kind)
			}
		})
	}
}

// freshCmdSandbox returns a context-less exec.Cmd literal, like the real
// sandbox wrapper, and records what it was asked to release.
type freshCmdSandbox struct {
	wrapped  *exec.Cmd
	released []*exec.Cmd
}

func (s *freshCmdSandbox) Enabled() bool { return true }
func (s *freshCmdSandbox) WrapCommandMode(cmd *exec.Cmd, _ bool) (*exec.Cmd, error) {
	s.wrapped = &exec.Cmd{Path: cmd.Path, Args: cmd.Args, Dir: cmd.Dir, Env: []string{"WRAPPED=1"}}
	return s.wrapped, nil
}
func (s *freshCmdSandbox) ReleaseCommandResources(cmd *exec.Cmd) {
	s.released = append(s.released, cmd)
}

func TestRunSubprocessSandboxedHonorsCancellation(t *testing.T) {
	sleep, err := exec.LookPath("sleep")
	if err != nil {
		t.Skip("sleep not available")
	}
	sb := &freshCmdSandbox{}
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()

	done := make(chan error, 1)
	go func() {
		def := ToolDef{Name: "slow", ExecPath: sleep, Subcommand: "30"}
		_, _, runErr := runSubprocess(ctx, def, nil, t.TempDir(), 1024, ResolvedSandbox{Wrapper: sb})
		done <- runErr
	}()
	select {
	case runErr := <-done:
		if !errors.Is(runErr, context.DeadlineExceeded) {
			t.Fatalf("runSubprocess() error = %v, want context.DeadlineExceeded", runErr)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("runSubprocess() did not return after context timeout; sandboxed command ignores cancellation")
	}
	if len(sb.released) != 1 || sb.released[0] != sb.wrapped {
		t.Fatalf("released = %v, want exactly the wrapper-returned command %p", sb.released, sb.wrapped)
	}
}

func TestExecuteTool_BashDenialRetry_PlanModeKeepsReadOnlySandbox(t *testing.T) {
	approver := &mockApprover{response: ApprovalResponse{Allow: true}}
	var callContexts []context.Context
	reg := NewRegistry(ToolDef{
		Name: "bash",
		Handler: func(ctx context.Context, _ map[string]any) (any, error) {
			callContexts = append(callContexts, ctx)
			return &mockBashResult{exitCode: 1, output: "Permission denied /host/path"}, nil
		},
	})
	sb := &testSandbox{}
	executor := NewExecutor(reg, config.Config{}, approver, t.TempDir(), "", sb)
	executor.modeGetter = func() config.ExecutionMode { return config.ExecutionModePlan }
	result, err := executor.Execute(context.Background(), "bash", "", map[string]any{"command": "cat /host/path"})
	if err != nil {
		t.Fatalf("Execute() error = %v, want nil", err)
	}
	if runtime.GOOS == "windows" {
		// D9: plan mode keeps the read-only wrapper but offers no rerun on
		// Windows, so the denial is answered with guidance only.
		if approver.called {
			t.Fatal("approver.RequestApproval() was called, want no approval request on Windows")
		}
		if len(callContexts) != 1 {
			t.Fatalf("handler call count = %d, want 1: Windows must not rerun", len(callContexts))
		}
		resolved, ok := ResolvedSandboxFrom(callContexts[0])
		if !ok || resolved.Wrapper != SandboxWrapper(sb) || !resolved.ReadOnlyProject {
			t.Fatalf("call 0 sandbox = %+v (ok=%v), want read-only project sandbox wrapper", resolved, ok)
		}
		br, ok := result.(*mockBashResult)
		if !ok {
			t.Fatalf("result type = %T, want *mockBashResult", result)
		}
		want := "Permission denied /host/path" + windowsDenialGuidance
		if br.exitCode != 1 || br.output != want {
			t.Fatalf("result = %+v, want exitCode=1 output=%q", br, want)
		}
		return
	}
	if len(callContexts) != 2 {
		t.Fatalf("handler call count = %d, want 2", len(callContexts))
	}
	for i, c := range callContexts {
		resolved, ok := ResolvedSandboxFrom(c)
		if !ok || resolved.Wrapper != SandboxWrapper(sb) || !resolved.ReadOnlyProject {
			t.Fatalf("call %d sandbox = %+v (ok=%v), want read-only project sandbox wrapper", i, resolved, ok)
		}
	}
}
