package builtin

import (
	"context"
	"os/exec"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/luispabon/steiner/internal/config"
	"github.com/luispabon/steiner/internal/tool"
)

// TestBashSessionFailureNotice pins the exact Windows MXC startup-flake text
// and its gate: only a Windows call in an active sandbox that captured no
// stdout marker and whose shell helper exited on its own with 0xC0000142 is
// reclassified. Everything else keeps the generic session error.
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
		name        string
		goos        string
		sandboxed   bool
		markerSeen  bool
		naturalExit bool
		exitCode    int
		want        string
	}{
		{name: "windows sandboxed startup flake", goos: "windows", sandboxed: true, naturalExit: true, exitCode: flakeWide, want: flake},
		{name: "windows 32-bit negative exit code", goos: "windows", sandboxed: true, naturalExit: true, exitCode: flakeNarrow, want: flake},
		{name: "linux keeps the session error", goos: "linux", sandboxed: true, naturalExit: true, exitCode: flakeWide, want: generic},
		{name: "unsandboxed windows keeps the session error", goos: "windows", sandboxed: false, naturalExit: true, exitCode: flakeWide, want: generic},
		{name: "stdout marker seen keeps the session error", goos: "windows", sandboxed: true, markerSeen: true, naturalExit: true, exitCode: flakeWide, want: generic},
		{name: "forced kill keeps the session error", goos: "windows", sandboxed: true, naturalExit: false, exitCode: flakeWide, want: generic},
		{name: "other exit code keeps the session error", goos: "windows", sandboxed: true, naturalExit: true, exitCode: flakeWide + 1, want: generic},
		{name: "ordinary command failure keeps the session error", goos: "windows", sandboxed: true, naturalExit: true, exitCode: 1, want: generic},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := bashSessionFailureNotice(tt.goos, tt.sandboxed, tt.markerSeen, tt.naturalExit, tt.exitCode, cause)
			if got != tt.want {
				t.Errorf("bashSessionFailureNotice() = %q, want %q", got, tt.want)
			}
		})
	}
}

// startFixtureSession starts a session whose shell launch is replaced by a
// benign bash script, so a test controls the streams and the exit status.
func startFixtureSession(t *testing.T, script string, ownStreams bool, launches *atomic.Int32) *BashSession {
	t.Helper()
	launch, err := resolveBashLaunch("")
	if err != nil {
		t.Skipf("bash unavailable: %v", err)
	}
	s := NewBashSession()
	s.ownStreams = ownStreams
	s.CommandWrapper = func(*exec.Cmd) (*exec.Cmd, error) {
		launches.Add(1)
		return exec.CommandContext(context.Background(), launch.Path, "-c", script), nil
	}
	if err := s.Start(); err != nil {
		t.Fatalf("Start: %v", err)
	}
	return s
}

// TestBashSessionKeepsNaturalExitAfterStreamEOF covers a shell that closes both
// streams, then exits on its own: the EOF must not lead to a kill before the
// natural status is collected.
func TestBashSessionKeepsNaturalExitAfterStreamEOF(t *testing.T) {
	var launches atomic.Int32
	s := startFixtureSession(t, "exec 1>&- 2>&-; sleep 0.05; exit 7", true, &launches)

	if _, _, _, _, err := s.execute(context.Background(), "echo hi"); err == nil {
		t.Fatal("execute returned no error for a shell that closed its streams")
	}
	if err := s.Close(); err != nil {
		t.Errorf("Close: %v", err)
	}
	markerSeen, naturalExit, status := s.failureFacts()
	if markerSeen {
		t.Error("exit marker reported, want none")
	}
	if !naturalExit {
		t.Error("natural exit = false, want the shell's own status")
	}
	if status != 7 {
		t.Errorf("status = %d, want 7", status)
	}
	if got := launches.Load(); got != 1 {
		t.Errorf("launches = %d, want 1", got)
	}
}

// TestBashSessionObservesStdoutMarkerDespiteStderrFailure proves the marker
// observation survives a failing stream: the command closes the shell's stderr,
// so the stderr marker never arrives while stdout still delivers the call's
// marker.
func TestBashSessionObservesStdoutMarkerDespiteStderrFailure(t *testing.T) {
	if _, err := resolveBashLaunch(""); err != nil {
		t.Skipf("bash unavailable: %v", err)
	}
	s := NewBashSession()
	if err := s.Start(); err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer func() { _ = s.Close() }()

	if _, _, _, _, err := s.execute(context.Background(), "exec 2>&-"); err == nil {
		t.Fatal("execute returned no error for a missing stderr marker")
	}
	markerSeen, _, _ := s.failureFacts()
	if !markerSeen {
		t.Fatal("stdout marker not reported, want it observed despite the stderr failure")
	}

	// A status relayed after an observed marker must not be read as a startup
	// failure.
	sentinel := uint32(bashStartupFlakeExit)
	notice := bashSessionFailureNotice("windows", true, markerSeen, true, int(sentinel), "cause")
	if strings.Contains(notice, bashStartupFlakeMessage) {
		t.Errorf("notice = %q, must stay generic when the marker was observed", notice)
	}
}

// TestBashSessionHeldStreamKeepsNaturalStatus covers a descendant that inherits
// the shell's streams and outlives it: the natural exit must be observed during
// capture and the owned read ends closed, without a kill and without waiting
// for the descendant.
func TestBashSessionHeldStreamKeepsNaturalStatus(t *testing.T) {
	var launches atomic.Int32
	s := startFixtureSession(t, "sleep 3 & exec 1>&- 2>&-; exit 3", true, &launches)

	start := time.Now()
	if _, _, _, _, err := s.execute(context.Background(), "echo hi"); err == nil {
		t.Fatal("execute returned no error for a shell that closed its streams")
	}
	if elapsed := time.Since(start); elapsed > 2*time.Second {
		t.Errorf("execute took %v, want a bounded drain rather than the descendant's lifetime", elapsed)
	}
	if err := s.Close(); err != nil {
		t.Errorf("Close: %v", err)
	}
	_, naturalExit, status := s.failureFacts()
	if !naturalExit {
		t.Error("natural exit = false, want the shell's own status despite the held stream")
	}
	if status != 3 {
		t.Errorf("status = %d, want 3", status)
	}
	if got := launches.Load(); got != 1 {
		t.Errorf("launches = %d, want 1", got)
	}
}

// TestBashSessionCancellationWithHeldStreamLaunchesOnce proves cancellation
// closes the owned read ends, leaves the session stopped, and never launches a
// replacement shell.
func TestBashSessionCancellationWithHeldStreamLaunchesOnce(t *testing.T) {
	var launches atomic.Int32
	s := startFixtureSession(t, "sleep 3 & exec 1>&- 2>&-; sleep 3", true, &launches)

	ctx, cancel := context.WithTimeout(context.Background(), 150*time.Millisecond)
	defer cancel()

	done := make(chan struct{})
	var timedOut bool
	go func() {
		defer close(done)
		_, _, _, timedOut, _ = s.execute(ctx, "echo hi")
	}()
	select {
	case <-done:
	case <-time.After(bashSessionCaptureJoinTimeout + 5*time.Second):
		t.Fatal("execute did not return after cancellation")
	}
	if !timedOut {
		t.Error("timedOut = false, want true")
	}
	if err := s.Close(); err != nil {
		t.Errorf("Close: %v", err)
	}
	if got := launches.Load(); got != 1 {
		t.Errorf("launches = %d, want 1 (cancellation must not relaunch)", got)
	}
	if _, _, _, _, err := s.execute(context.Background(), "echo again"); err == nil {
		t.Error("execute after cancellation returned no error, want a stopped session")
	}
}

// TestBashToolOrdinarySessionFailureIsNotRetried proves a failed bash call
// returns its generic partial result once: no relaunch, and no startup-flake
// message where it cannot apply.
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
