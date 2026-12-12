package builtin

import (
	"context"
	"fmt"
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
	const wantMessage = "sandboxed bash failed to start or exited with 0xC0000142 (a known intermittent Git for Windows startup failure under MXC); the command may have run partly or not at all, so check the workspace before re-running, and re-run only if repeating it is safe"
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
		marker      bashMarkerEvidence
		naturalExit bool
		exitCode    int
		want        string
	}{
		{name: "windows sandboxed startup flake", goos: "windows", sandboxed: true, marker: bashMarkerAbsent, naturalExit: true, exitCode: flakeWide, want: flake},
		{name: "windows 32-bit negative exit code", goos: "windows", sandboxed: true, marker: bashMarkerAbsent, naturalExit: true, exitCode: flakeNarrow, want: flake},
		{name: "linux keeps the session error", goos: "linux", sandboxed: true, marker: bashMarkerAbsent, naturalExit: true, exitCode: flakeWide, want: generic},
		{name: "unsandboxed windows keeps the session error", goos: "windows", sandboxed: false, marker: bashMarkerAbsent, naturalExit: true, exitCode: flakeWide, want: generic},
		{name: "stdout marker seen keeps the session error", goos: "windows", sandboxed: true, marker: bashMarkerPresent, naturalExit: true, exitCode: flakeWide, want: generic},
		{name: "unknown marker keeps the session error", goos: "windows", sandboxed: true, marker: bashMarkerUnknown, naturalExit: true, exitCode: flakeWide, want: generic},
		{name: "forced kill keeps the session error", goos: "windows", sandboxed: true, marker: bashMarkerAbsent, naturalExit: false, exitCode: flakeWide, want: generic},
		{name: "other exit code keeps the session error", goos: "windows", sandboxed: true, marker: bashMarkerAbsent, naturalExit: true, exitCode: flakeWide + 1, want: generic},
		{name: "ordinary command failure keeps the session error", goos: "windows", sandboxed: true, marker: bashMarkerAbsent, naturalExit: true, exitCode: 1, want: generic},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := bashSessionFailureNotice(tt.goos, tt.sandboxed, bashMarkerSeenOrUnknown(tt.marker), tt.naturalExit, tt.exitCode, cause)
			if got != tt.want {
				t.Errorf("bashSessionFailureNotice() = %q, want %q", got, tt.want)
			}
		})
	}
}

// TestBashStartupFlakeNoticeDoesNotInstructBlindRerun pins the notice's honesty:
// an absent marker leaves the command's outcome unknown, so the notice must
// report that and require a state check rather than a bare re-run instruction.
func TestBashStartupFlakeNoticeDoesNotInstructBlindRerun(t *testing.T) {
	sentinel := uint32(bashStartupFlakeExit)
	notice := bashSessionFailureNotice("windows", true, false, true, int(sentinel), "bash session: read stdout: EOF")

	for _, want := range []string{
		"failed to start or exited with 0xC0000142",
		"may have run partly or not at all",
		"check the workspace before re-running",
		"re-run only if repeating it is safe",
	} {
		if !strings.Contains(notice, want) {
			t.Errorf("notice = %q, missing %q", notice, want)
		}
	}
	for _, unwanted := range []string{"retry", "; re-run the command]"} {
		if strings.Contains(notice, unwanted) {
			t.Errorf("notice = %q, must not contain %q", notice, unwanted)
		}
	}
}

// TestBashSessionMarkerEvidenceFromCaptureResult covers the marker tri-state
// through the nonblocking receive the deadline path uses: an unpublished result
// is unknown, which keeps the generic notice even for a natural sentinel, while
// a published result decides presence or absence.
func TestBashSessionMarkerEvidenceFromCaptureResult(t *testing.T) {
	const cause = "bash session: read stdout: EOF"
	sentinel := uint32(bashStartupFlakeExit)

	cases := []struct {
		name      string
		load      func(chan bashCaptureResult)
		want      bashMarkerEvidence
		wantFlake bool
	}{
		{
			name:      "no result available",
			load:      func(chan bashCaptureResult) {},
			want:      bashMarkerUnknown,
			wantFlake: false,
		},
		{
			name:      "published without marker",
			load:      func(ch chan bashCaptureResult) { ch <- bashCaptureResult{published: true} },
			want:      bashMarkerAbsent,
			wantFlake: true,
		},
		{
			name:      "published with marker",
			load:      func(ch chan bashCaptureResult) { ch <- bashCaptureResult{published: true, markerSeen: true} },
			want:      bashMarkerPresent,
			wantFlake: false,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ch := make(chan bashCaptureResult, 1)
			tc.load(ch)
			evidence := bashMarkerEvidenceFrom(takeCaptureResult(ch))
			if evidence != tc.want {
				t.Fatalf("evidence = %v, want %v", evidence, tc.want)
			}
			got := bashSessionFailureNotice("windows", true, bashMarkerSeenOrUnknown(evidence), true, int(sentinel), cause)
			if flake := got == "["+bashStartupFlakeMessage+"]"; flake != tc.wantFlake {
				t.Errorf("notice flake = %v, want %v (notice %q)", flake, tc.wantFlake, got)
			}
		})
	}
}

// startFixtureSession starts an owned-stream session whose shell launch is
// replaced by a benign bash script, so a test controls the streams and the exit
// status.
func startFixtureSession(t *testing.T, script string, launches *atomic.Int32) *BashSession {
	t.Helper()
	launch, err := resolveBashLaunch("")
	if err != nil {
		t.Skipf("bash unavailable: %v", err)
	}
	s := NewBashSession()
	s.ownStreams = true
	s.CommandWrapper = func(*exec.Cmd) (*exec.Cmd, error) {
		launches.Add(1)
		cmd := exec.CommandContext(context.Background(), launch.Path, "-c", script)
		// Same env the session launch applies: nil inherits off Windows, while
		// Windows replaces it so the script's external commands (sleep) resolve
		// without the host PATH already carrying Git's usr\bin.
		cmd.Env = launch.Env
		return cmd, nil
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
	s := startFixtureSession(t, "exec 1>&- 2>&-; sleep 0.05; exit 7", &launches)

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
	if got := s.markerEvidenceState(); got != bashMarkerAbsent {
		t.Errorf("marker evidence = %v, want a positively absent marker", got)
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
	s := startFixtureSession(t, "sleep 3 & exec 1>&- 2>&-; exit 3", &launches)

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
	s := startFixtureSession(t, "sleep 3 & exec 1>&- 2>&-; sleep 3", &launches)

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

// waitForShellExit waits until the session's Wait owner has published the
// shell's status, so fixtures do not depend on fixed sleeps.
func waitForShellExit(t *testing.T, s *BashSession) {
	t.Helper()
	if s.waitOwner == nil {
		t.Fatal("session has no Wait owner")
	}
	deadline := time.Now().Add(5 * time.Second)
	for !s.waitOwner.finished() {
		if time.Now().After(deadline) {
			t.Fatal("shell process did not exit")
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// TestBashSessionEarlyStderrEOFWithLiveHelperIsBounded covers a helper that
// closes stderr while stdout stays open and the process stays alive: the call
// must end on the bounded failure window, not on the tool timeout, and its
// expired window must not leave a sentinel-looking result.
func TestBashSessionEarlyStderrEOFWithLiveHelperIsBounded(t *testing.T) {
	var launches atomic.Int32
	s := startFixtureSession(t, "exec 2>&-; sleep 5", &launches)

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	start := time.Now()
	_, _, _, timedOut, err := s.execute(ctx, "echo hi")
	elapsed := time.Since(start)
	if err == nil {
		t.Fatal("execute returned no error for a helper that closed stderr with stdout held open")
	}
	if timedOut {
		t.Error("timedOut = true, want a bounded generic error")
	}
	if elapsed > 2*time.Second {
		t.Errorf("execute took %v, want the bounded failure window", elapsed)
	}

	if err := s.Close(); err != nil {
		t.Errorf("Close: %v", err)
	}
	_, naturalExit, _ := s.failureFacts()
	if naturalExit {
		t.Error("natural exit = true, want false for a shell killed after the window expired")
	}
	if got := launches.Load(); got != 1 {
		t.Errorf("launches = %d, want 1", got)
	}
}

// TestBashSessionCancellationWinsOverLaterNaturalStatus covers a cancellation
// that lands during the bounded failure window while the helper is still alive:
// the call reports cancellation, and the shell's later natural status (7 here)
// is collected only for the record, never as startup guidance.
func TestBashSessionCancellationWinsOverLaterNaturalStatus(t *testing.T) {
	var launches atomic.Int32
	s := startFixtureSession(t, "exec 1>&- 2>&-; sleep 0.4; exit 7", &launches)

	// Cancel well before the bounded window expires so the cancellation, not
	// the window, is what ends the call.
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()

	_, _, _, timedOut, err := s.execute(ctx, "echo hi")
	if err != nil {
		t.Fatalf("execute error = %v, want the cancellation result", err)
	}
	if !timedOut {
		t.Fatal("timedOut = false, want the cancellation to win over the pending grace")
	}

	// The helper outlives the cancellation and exits on its own afterwards.
	waitForShellExit(t, s)
	if err := s.Close(); err != nil {
		t.Errorf("Close: %v", err)
	}
	markerSeen, naturalExit, status := s.failureFacts()
	if markerSeen {
		t.Error("stdout marker reported, want none")
	}
	if !naturalExit || status != 7 {
		t.Errorf("natural exit = %v, status = %d, want the shell's own exit 7", naturalExit, status)
	}
	if got := launches.Load(); got != 1 {
		t.Errorf("launches = %d, want 1", got)
	}
}

// newWriteFailureSession returns a started session whose shell has already
// exited with status and whose next stdin write fails after accepting accept
// bytes, so the call fails before any capture starts.
func newWriteFailureSession(t *testing.T, accept, status int) *BashSession {
	t.Helper()
	done := make(chan struct{})
	close(done)
	s := NewBashSession()
	s.started = true
	s.cmd = &exec.Cmd{}
	s.stdin = &failingScriptWriter{accept: accept}
	s.waitOwner = &bashWaitResult{done: done, status: status, known: true}
	return s
}

// TestBashSessionWriteFailureEvidence covers the marker evidence a failed
// initial script write leaves behind. Zero bytes accepted means the shell never
// received the call, so its natural sentinel status still names the startup
// flake; bytes accepted before the failure could have carried the marker, so the
// marker stays unknown and the notice stays generic.
func TestBashSessionWriteFailureEvidence(t *testing.T) {
	sentinel := uint32(bashStartupFlakeExit)
	tests := []struct {
		name      string
		accept    int
		want      bashMarkerEvidence
		wantFlake bool
	}{
		{name: "zero bytes accepted keeps the marker absent", accept: 0, want: bashMarkerAbsent, wantFlake: true},
		{name: "bytes accepted leaves the marker unknown", accept: 8, want: bashMarkerUnknown, wantFlake: false},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			s := newWriteFailureSession(t, tc.accept, int(sentinel))

			_, _, code, timedOut, err := s.execute(context.Background(), "echo hi")
			if err == nil || !strings.Contains(err.Error(), "bash session: write command: broken pipe") {
				t.Fatalf("execute error = %v, want the write failure", err)
			}
			if timedOut || code != -1 {
				t.Errorf("timedOut = %v, code = %d; want false, -1", timedOut, code)
			}
			if got := s.markerEvidenceState(); got != tc.want {
				t.Fatalf("marker evidence after the failed write = %v, want %v", got, tc.want)
			}

			if err := s.Close(); err != nil {
				t.Fatalf("Close: %v", err)
			}
			markerSeen, naturalExit, status := s.failureFacts()
			if markerSeen {
				t.Error("stdout marker reported, want none")
			}
			if !naturalExit || uint32(status) != sentinel {
				t.Fatalf("natural exit = %v, status = %#x; want the shell's own sentinel status", naturalExit, uint32(status))
			}
			notice := bashSessionFailureNotice("windows", true, bashMarkerSeenOrUnknown(s.markerEvidenceState()), naturalExit, status, "bash session: write command: broken pipe")
			if flake := notice == "["+bashStartupFlakeMessage+"]"; flake != tc.wantFlake {
				t.Errorf("notice = %q, names the flake = %v, want %v", notice, flake, tc.wantFlake)
			}
		})
	}
}

// TestBashSessionWriteFailureYieldsToCancellation proves a cancelled call still
// reports as cancelled, whatever its failed script write accepted.
func TestBashSessionWriteFailureYieldsToCancellation(t *testing.T) {
	sentinel := uint32(bashStartupFlakeExit)
	for _, accept := range []int{0, 8} {
		t.Run(fmt.Sprintf("accept=%d", accept), func(t *testing.T) {
			s := newWriteFailureSession(t, accept, int(sentinel))
			ctx, cancel := context.WithCancel(context.Background())
			cancel()

			_, _, code, timedOut, err := s.execute(ctx, "echo hi")
			if err != nil {
				t.Fatalf("execute error = %v, want the cancellation result", err)
			}
			if !timedOut || code != -1 {
				t.Errorf("timedOut = %v, code = %d; want true, -1", timedOut, code)
			}
			if err := s.Close(); err != nil {
				t.Errorf("Close: %v", err)
			}
		})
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
