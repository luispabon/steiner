package tool

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/luispabon/steiner/internal/config"
)

// toolHelperEnv marks a re-executed test binary as the subprocess helper for
// these tests. The helper is this binary rather than a program built with `go
// build`, because the Windows test VM has no Go toolchain.
const toolHelperEnv = "STEINER_TOOL_HELPER_PROCESS"

func TestMain(m *testing.M) {
	if mode, ok := toolHelperMode(); ok {
		os.Exit(runToolHelper(mode))
	}
	// Every subprocess the tests start inherits this process's environment, so
	// setting the guard here is what lets a child recognise itself as the
	// helper. The other tests also re-execute this binary, with -test.run
	// arguments; those stay test runs.
	if err := os.Setenv(toolHelperEnv, "1"); err != nil {
		fmt.Fprintf(os.Stderr, "set %s: %v\n", toolHelperEnv, err)
		os.Exit(1)
	}
	os.Exit(m.Run())
}

// toolHelperMode reports whether this process was started as the subprocess
// helper and, if so, the mode to run. The mode is the sole argument, matching
// ToolDef.Subcommand.
func toolHelperMode() (string, bool) {
	if os.Getenv(toolHelperEnv) != "1" {
		return "", false
	}
	if len(os.Args) < 2 {
		return "stderr", true
	}
	if strings.HasPrefix(os.Args[1], "-") {
		return "", false
	}
	return os.Args[1], true
}

// runToolHelper executes one helper mode and returns the process exit code.
func runToolHelper(mode string) int {
	// A helper whose write fails still has to report the mode's exit code, so
	// leaked write errors are ignored deliberately.
	write := func(f *os.File, text string) { _, _ = fmt.Fprint(f, text) }
	switch mode {
	case "stderr":
		write(os.Stdout, `{"ok":true,"result":{"status":"ok"}}`)
		write(os.Stderr, strings.Repeat("e", 128))
	case "binary":
		_, _ = os.Stdout.Write([]byte{0x00, 0xff, 0x42})
		_, _ = os.Stderr.Write([]byte{0x00, 0x01, 0x02})
		return 1
	case "sleep":
		time.Sleep(10 * time.Second)
		write(os.Stdout, `{"ok":true,"result":null}`)
	case "fail":
		write(os.Stdout, `{"ok":false,"error":{"kind":"tool_failed","message":"something went wrong"}}`)
		return 1
	case "invalidjson":
		write(os.Stdout, "not json")
		return 1
	case "exit42":
		return 42
	default:
		write(os.Stdout, `{"ok":true,"result":null}`)
	}
	return 0
}

func TestExecutorCapturesTruncatedOutputAndMetadata(t *testing.T) {
	helper := toolHelperPath(t)
	reg := NewRegistry(ToolDef{Name: "probe", ExecPath: helper, Subcommand: "stderr"})
	cfg := config.Config{
		Limits: config.LimitsConfig{
			ToolOutputMaxBytes: 48,
		},
	}

	result, err := NewExecutor(reg, cfg, nil, t.TempDir(), "", Unsandboxed{}).Execute(context.Background(), "probe", "", nil)
	if err != nil {
		t.Fatalf("Execute() error = %v", err)
	}
	execResult, ok := result.(ExecutionResult)
	if !ok {
		t.Fatalf("result type = %T, want tool.ExecutionResult", result)
	}
	if execResult.Metadata.Stdout.Truncated {
		t.Fatalf("stdout truncated = true, want false")
	}
	if !execResult.Metadata.Stderr.Truncated {
		t.Fatalf("stderr truncated = false, want true")
	}
	if execResult.Metadata.Stderr.Preview == "" {
		t.Fatal("stderr preview = empty, want captured preview")
	}
	if execResult.Metadata.Stderr.Binary {
		t.Fatal("stderr binary = true, want false")
	}
}

func TestExecutorMarksBinaryOutputSafely(t *testing.T) {
	helper := toolHelperPath(t)
	reg := NewRegistry(ToolDef{Name: "probe", ExecPath: helper, Subcommand: "binary"})
	cfg := config.Config{
		Limits: config.LimitsConfig{
			ToolOutputMaxBytes: 8,
		},
	}

	_, err := NewExecutor(reg, cfg, nil, t.TempDir(), "", Unsandboxed{}).Execute(context.Background(), "probe", "", nil)
	if err == nil {
		t.Fatal("Execute() error = nil, want binary-output failure")
	}
	var toolErr *ToolExecutionError
	if !errors.As(err, &toolErr) {
		t.Fatalf("error type = %T, want *ToolExecutionError", err)
	}
	if toolErr.Kind != "invalid_json" {
		t.Fatalf("error kind = %q, want invalid_json", toolErr.Kind)
	}
	if !toolErr.Output.Stdout.Binary {
		t.Fatal("stdout binary = false, want true")
	}
	if toolErr.Output.Stdout.Preview == "" {
		t.Fatal("stdout preview = empty, want safe binary preview")
	}
	if strings.Contains(toolErr.Error(), "000") || strings.Contains(toolErr.Error(), "\x00") {
		t.Fatalf("error string leaked raw binary data: %q", toolErr.Error())
	}
}

// toolHelperPath returns this binary's path. Tests use it as a tool's ExecPath:
// the binary is re-executed as the subprocess helper.
func toolHelperPath(t *testing.T) string {
	t.Helper()

	exe, err := os.Executable()
	if err != nil {
		t.Fatalf("resolve test binary: %v", err)
	}
	return exe
}

func TestExecutorContextCancellation(t *testing.T) {
	helper := toolHelperPath(t)
	reg := NewRegistry(ToolDef{
		Name:       "probe",
		ExecPath:   helper,
		Subcommand: "sleep",
	})

	executor := NewExecutor(reg, config.Config{}, nil, t.TempDir(), "", Unsandboxed{})

	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	_, err := executor.Execute(ctx, "probe", "", nil)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("error = %v, want context.Canceled", err)
	}
}

func TestExecutorTimeoutExceeded(t *testing.T) {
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

func TestExecutorNonZeroExitCode(t *testing.T) {
	helper := toolHelperPath(t)
	reg := NewRegistry(ToolDef{
		Name:       "probe",
		ExecPath:   helper,
		Subcommand: "fail",
	})

	executor := NewExecutor(reg, config.Config{}, nil, t.TempDir(), "", Unsandboxed{})
	_, err := executor.Execute(context.Background(), "probe", "", nil)
	if err == nil {
		t.Fatal("Execute() error = nil, want non-zero exit error")
	}
	var toolErr *ToolExecutionError
	if !errors.As(err, &toolErr) {
		t.Fatalf("error type = %T, want *ToolExecutionError", err)
	}
	if toolErr.ExitCode == 0 {
		t.Fatalf("error exit code = %d, want non-zero", toolErr.ExitCode)
	}
	if toolErr.Kind != "tool_failed" {
		t.Fatalf("error kind = %q, want tool_failed", toolErr.Kind)
	}
}

func TestExitCodeFromError(t *testing.T) {
	if got := exitCodeFromError(nil); got != 0 {
		t.Fatalf("exitCodeFromError(nil) = %d, want 0", got)
	}
	if got := exitCodeFromError(errors.New("random error")); got != 1 {
		t.Fatalf("exitCodeFromError(errors.New) = %d, want 1", got)
	}

	err := exec.CommandContext(context.Background(), toolHelperPath(t), "exit42").Run()
	if got := exitCodeFromError(err); got != 42 {
		t.Fatalf("exitCodeFromError(exit 42) = %d, want 42", got)
	}
}

func TestNormalizeExecutionRoot(t *testing.T) {
	if got := normalizeExecutionRoot(""); got != "" {
		t.Fatalf("normalizeExecutionRoot(\"\") = %q, want \"\"", got)
	}
	if got := normalizeExecutionRoot("  "); got != "" {
		t.Fatalf("normalizeExecutionRoot(\"  \") = %q, want \"\"", got)
	}
	cwd, _ := filepath.Abs(".")
	want := filepath.Clean(cwd)
	if got := normalizeExecutionRoot("."); got != want {
		t.Fatalf("normalizeExecutionRoot(\".\") = %q, want %q", got, want)
	}
}

func TestExecutorSandboxIsExplicit(t *testing.T) {
	reg := NewRegistry(ToolDef{
		Name:    "probe",
		Handler: func(_ context.Context, _ map[string]any) (any, error) { return nil, nil },
	})
	executor := NewExecutor(reg, config.Config{}, nil, t.TempDir(), "", Unsandboxed{})
	if executor.sandbox == nil {
		t.Fatal("sandbox should never be nil; NewExecutor requires an explicit SandboxWrapper")
	}
	if executor.sandbox.Enabled() {
		t.Fatal("Unsandboxed{} must report Enabled() == false")
	}
}

func TestNewExecutorNilSandboxDefaults(t *testing.T) {
	reg := NewRegistry(ToolDef{
		Name:    "probe",
		Handler: func(_ context.Context, _ map[string]any) (any, error) { return nil, nil },
	})
	executor := NewExecutor(reg, config.Config{}, nil, t.TempDir(), "", nil)
	if executor.sandbox == nil {
		t.Fatal("sandbox should never be nil; NewExecutor should default to Unsandboxed{}")
	}
	if executor.sandbox.Enabled() {
		t.Fatal("default sandbox should be Unsandboxed{} with Enabled() == false")
	}
}
