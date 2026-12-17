// Adapted from github.com/deepnoodle-ai/dive (MIT License)
package builtin

import (
	"fmt"
	"strconv"
	"strings"
	"time"
)

// bashMarkerEvidence records what a failed call established about its stdout
// marker. Only bashMarkerAbsent comes from a published capture result that did
// not reach the marker; bashMarkerUnknown means no result was available, which
// is not evidence of absence.
type bashMarkerEvidence int

const (
	bashMarkerUnknown bashMarkerEvidence = iota
	bashMarkerAbsent
	bashMarkerPresent
)

// bashMarkerEvidenceFrom classifies a stdout capture result. A result the
// capture goroutine never published leaves the marker unknown.
func bashMarkerEvidenceFrom(stdoutRes bashCaptureResult) bashMarkerEvidence {
	if !stdoutRes.published {
		return bashMarkerUnknown
	}
	if stdoutRes.markerSeen {
		return bashMarkerPresent
	}
	return bashMarkerAbsent
}

// bashMarkerSeenOrUnknown reports whether the notice must treat the marker as
// possibly seen: anything other than a positively absent marker keeps the
// generic notice.
func bashMarkerSeenOrUnknown(evidence bashMarkerEvidence) bool {
	return evidence != bashMarkerAbsent
}

// failureFacts reports what the last call and the last reap established about
// an unsuccessful call: whether its stdout marker was captured, whether the
// shell exited on its own, and its then-recorded status.
func (s *BashSession) failureFacts() (exitMarkerSeen, naturalExit bool, status int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	markerSeen := s.markerEvidence == bashMarkerPresent
	if !s.shellStatusKnown {
		return markerSeen, false, 0
	}
	return markerSeen, s.shellNatural, s.shellStatus
}

// markerEvidence reports the marker tri-state the last call established.
func (s *BashSession) markerEvidenceState() bashMarkerEvidence {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.markerEvidence
}

const (
	// bashStartupFlakeExit is the NTSTATUS exit code Git for Windows bash
	// reports when the MXC sandboxed shell fails DLL initialisation at startup.
	bashStartupFlakeExit = 0xC0000142

	// bashStartupFlakeMessage is the guidance for that failure. A missing exit
	// marker does not prove the command never ran, so the notice reports the
	// ambiguity and requires a state check instead of a bare re-run. The call is
	// never retried or relaunched; a later command starts a fresh shell.
	bashStartupFlakeMessage = "sandboxed bash failed to start or exited with 0xC0000142 (a known intermittent Git for Windows startup failure under MXC); the command may have run partly or not at all, so check the workspace before re-running, and re-run only if repeating it is safe"

	// bashProcessGrace bounds how long a failed call waits for the shell to exit
	// on its own, and how long a capture may drain after the shell exits while
	// descendants still hold its streams.
	bashProcessGrace = 100 * time.Millisecond
)

// bashSessionFailureNotice formats the notice for a failed call. It names the
// Windows MXC startup flake when the active sandbox captured no stdout marker
// and the shell helper exited on its own with the DLL-init status, and says the
// command may or may not have run because an absent marker is not proof.
// markerSeenOrUnknown keeps the generic notice for a known or unknown marker, so
// only a positively absent marker qualifies. Windows reports a process exit code
// as a uint32, which Go widens into a positive int on 64-bit builds and narrows
// into a negative one on 32-bit, so the sentinel comparison goes through uint32
// to match either representation.
func bashSessionFailureNotice(goos string, sandboxed, markerSeenOrUnknown, naturalExit bool, exitCode int, cause string) string {
	if !markerSeenOrUnknown && naturalExit && sandboxed && goos == "windows" && uint32(exitCode) == bashStartupFlakeExit {
		return "[" + bashStartupFlakeMessage + "]"
	}
	return fmt.Sprintf("[bash session error: %s; output above is partial]", cause)
}

// parseBashExitLine parses the exit code from a bash session exit marker line.
// The line must match the format "exitMarker:code" where code is an integer.
// If the line doesn't match or the code cannot be parsed, an error is returned.
func parseBashExitLine(line, exitMarker string) (int, error) {
	prefix := exitMarker + ":"
	if !strings.HasPrefix(line, prefix) {
		return -1, fmt.Errorf("missing exit marker %q", exitMarker)
	}

	code, err := strconv.Atoi(strings.TrimSpace(line[len(prefix):]))
	if err != nil {
		return -1, fmt.Errorf("parse exit code: %w", err)
	}

	return code, nil
}
