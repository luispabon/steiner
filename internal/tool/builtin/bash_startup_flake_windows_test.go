//go:build windows

package builtin

import (
	"context"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// TestWindowsBashStartupFlakeRelayHelper is the fixture child: it closes its
// standard streams, waits, then exits with the sentinel status, the way an
// outer helper relays a failed shell start.
func TestWindowsBashStartupFlakeRelayHelper(t *testing.T) {
	if os.Getenv("STEINER_BASH_FLAKE_HELPER") != "1" {
		t.Skip("relay fixture child only")
	}
	_ = os.Stdout.Close()
	_ = os.Stderr.Close()
	time.Sleep(20 * time.Millisecond)
	status := uint32(bashStartupFlakeExit)
	os.Exit(int(status))
}

// TestWindowsBashSessionPreservesSentinelStatus covers the local
// helper-process semantics the MXC relay relies on: an owned-stream session
// collects a sentinel status that arrives after stream EOF, without killing the
// helper, and the notice names the startup flake. The opaque launcher hop is
// left to the sandbox end-to-end run.
func TestWindowsBashSessionPreservesSentinelStatus(t *testing.T) {
	// The session resolves its launch before the wrapper replaces the command,
	// so point the explicit path override at this test executable: resolution
	// then needs no Git for Windows install, and a non-bash.exe name skips the
	// Git-root remap.
	helperPath, err := os.Executable()
	if err != nil {
		t.Fatalf("test executable: %v", err)
	}
	var launches atomic.Int32
	s := NewBashSession()
	s.BashPath = helperPath
	s.ownStreams = true
	s.CommandWrapper = func(*exec.Cmd) (*exec.Cmd, error) {
		launches.Add(1)
		helper := exec.CommandContext(context.Background(), helperPath, "-test.run=^TestWindowsBashStartupFlakeRelayHelper$")
		helper.Env = append(os.Environ(), "STEINER_BASH_FLAKE_HELPER=1")
		return helper, nil
	}
	if err := s.Start(); err != nil {
		t.Fatalf("Start: %v", err)
	}

	if _, _, _, _, err := s.execute(context.Background(), "echo hi"); err == nil {
		t.Fatal("execute returned no error for a helper that closed its streams")
	}
	if err := s.Close(); err != nil {
		t.Errorf("Close: %v", err)
	}

	markerSeen, naturalExit, status := s.failureFacts()
	if markerSeen {
		t.Error("stdout marker reported, want none")
	}
	evidence := s.markerEvidenceState()
	if evidence != bashMarkerAbsent {
		t.Errorf("marker evidence = %v, want a positively absent marker", evidence)
	}
	if !naturalExit {
		t.Error("natural exit = false, want the helper's own status")
	}
	if uint32(status) != bashStartupFlakeExit {
		t.Errorf("status = 0x%X, want 0x%X", uint32(status), uint32(bashStartupFlakeExit))
	}
	if got := launches.Load(); got != 1 {
		t.Errorf("launches = %d, want 1", got)
	}

	want := "[" + bashStartupFlakeMessage + "]"
	if got := bashSessionFailureNotice(runtime.GOOS, true, bashMarkerSeenOrUnknown(evidence), naturalExit, status, "cause"); got != want {
		t.Errorf("notice = %q, want %q", got, want)
	}
	// The shell never printed the marker, so the command may still have run; the
	// notice must not read as a harmless rerun instruction.
	if !strings.Contains(want, "may have run partly or not at all") {
		t.Errorf("notice = %q, must report that the command may have run", want)
	}
	if strings.Contains(want, "; re-run the command]") {
		t.Errorf("notice = %q, must not instruct a blind rerun", want)
	}
}
