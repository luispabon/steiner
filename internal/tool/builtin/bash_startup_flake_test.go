package builtin

import (
	"context"
	"os/exec"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/luispabon/steiner/internal/config"
	"github.com/luispabon/steiner/internal/tool"
)

// TestBashSessionFailureNotice pins the exact Windows MXC startup-flake text
// and its gate: only a Windows call in an active sandbox whose shell exited
// with 0xC0000142 before printing its exit marker is reclassified. Everything
// else keeps the generic session error.
func TestBashSessionFailureNotice(t *testing.T) {
	const wantMessage = "sandboxed bash failed to start (0xC0000142, a known intermittent Git for Windows startup failure under MXC); re-run the command"
	if bashStartupFlakeMessage != wantMessage {
		t.Errorf("bashStartupFlakeMessage = %q, want %q", bashStartupFlakeMessage, wantMessage)
	}

	const cause = "bash session: read stdout: EOF; read stderr: EOF"
	flake := "[" + wantMessage + "]"
	generic := "[bash session error: " + cause + "; output above is partial]"

	// Windows exit codes reach Go as uint32: a positive int on 64-bit builds,
	// a negative one on 32-bit. Both spell the sentinel.
	sentinel := uint32(bashStartupFlakeExit)
	flakeWide, flakeNarrow := int(sentinel), int(int32(sentinel))

	tests := []struct {
		name           string
		goos           string
		sandboxed      bool
		exitMarkerSeen bool
		exitCode       int
		want           string
	}{
		{name: "windows sandboxed startup flake", goos: "windows", sandboxed: true, exitCode: flakeWide, want: flake},
		{name: "windows 32-bit negative exit code", goos: "windows", sandboxed: true, exitCode: flakeNarrow, want: flake},
		{name: "linux keeps the session error", goos: "linux", sandboxed: true, exitCode: flakeWide, want: generic},
		{name: "unsandboxed windows keeps the session error", goos: "windows", sandboxed: false, exitCode: flakeWide, want: generic},
		{name: "exit marker seen keeps the session error", goos: "windows", sandboxed: true, exitMarkerSeen: true, exitCode: flakeWide, want: generic},
		{name: "other exit code keeps the session error", goos: "windows", sandboxed: true, exitCode: flakeWide + 1, want: generic},
		{name: "ordinary command failure keeps the session error", goos: "windows", sandboxed: true, exitCode: 1, want: generic},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := bashSessionFailureNotice(tt.goos, tt.sandboxed, tt.exitMarkerSeen, tt.exitCode, cause)
			if got != tt.want {
				t.Errorf("bashSessionFailureNotice() = %q, want %q", got, tt.want)
			}
		})
	}
}

// fakeShellLaunch replaces a session's launch with a shell that exits
// immediately without reading its stdin or printing the call's markers.
func fakeShellLaunch(t *testing.T, s *BashSession, launches *atomic.Int32) error {
	t.Helper()
	launch, err := resolveBashLaunch("")
	if err != nil {
		t.Skipf("bash unavailable: %v", err)
	}
	s.CommandWrapper = func(*exec.Cmd) (*exec.Cmd, error) {
		launches.Add(1)
		return exec.CommandContext(context.Background(), launch.Path, "-c", "exit 3"), nil
	}
	return s.Start()
}

// TestBashSessionOrdinaryFailureRecordsExitCode proves an ordinary failed call
// is left alone: the shell is launched once, the process exit code is recorded
// from Wait rather than from command output, and Close still owns Wait.
func TestBashSessionOrdinaryFailureRecordsExitCode(t *testing.T) {
	var launches atomic.Int32
	s := NewBashSession()
	if err := fakeShellLaunch(t, s, &launches); err != nil {
		t.Fatalf("Start: %v", err)
	}

	if _, _, _, _, err := s.execute(context.Background(), "echo hi"); err == nil {
		t.Fatal("execute returned no error for a shell that never printed its markers")
	}
	if got := launches.Load(); got != 1 {
		t.Errorf("launches = %d, want 1 (the failed call must not relaunch the shell)", got)
	}

	if err := s.Close(); err != nil {
		t.Errorf("Close after failed call: %v", err)
	}
	exitCode, known := s.shellExitCode()
	if !known {
		t.Fatal("shell exit code unknown after Close")
	}
	if exitCode != 3 {
		t.Errorf("shell exit code = %d, want 3", exitCode)
	}
}

// TestBashToolOrdinarySessionFailureIsNotRetried proves a failed bash call
// returns its generic partial result once: no relaunch, and no startup-flake
// message on a platform or state where it cannot apply.
func TestBashToolOrdinarySessionFailureIsNotRetried(t *testing.T) {
	var launches atomic.Int32
	launch, err := resolveBashLaunch("")
	if err != nil {
		t.Skipf("bash unavailable: %v", err)
	}

	policy := tool.NewPathPolicy(t.TempDir(), config.PathsConfig{})
	wrapper := commandWrapperFunc(func(*exec.Cmd, bool) (*exec.Cmd, error) {
		launches.Add(1)
		return exec.CommandContext(context.Background(), launch.Path, "-c", "exit 3"), nil
	})
	ctx := context.WithValue(context.Background(), tool.SandboxWrapperKey{}, tool.ResolvedSandbox{Wrapper: wrapper})

	value, err := NewBashTool(Env{PathPolicy: &policy}).Handler(ctx, map[string]any{"command": "echo hi"})
	if err != nil {
		t.Fatalf("Handler: %v", err)
	}
	result, ok := value.(*BashResult)
	if !ok {
		t.Fatalf("result type = %T, want *BashResult", value)
	}
	if got := launches.Load(); got != 1 {
		t.Errorf("launches = %d, want 1 (the failed call must not retry)", got)
	}
	if result.ExitCode != -1 {
		t.Errorf("ExitCode = %d, want -1", result.ExitCode)
	}
	if !strings.Contains(result.Message, "bash session error") {
		t.Errorf("Message = %q, want a bash session error", result.Message)
	}
	if strings.Contains(result.Output, bashStartupFlakeMessage) {
		t.Errorf("Output = %q, must not claim a sandboxed startup failure", result.Output)
	}
}
