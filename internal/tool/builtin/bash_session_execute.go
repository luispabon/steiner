// Adapted from github.com/deepnoodle-ai/dive (MIT License)
package builtin

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"strings"
	"sync"
	"time"
)

const (
	// bashSessionCaptureLimit is the raw head and the raw tail kept per stream.
	bashSessionCaptureLimit = 1 << 20 // 1 MiB

	// bashSessionCaptureJoinTimeout bounds how long a cancelled execute waits
	// for the capture goroutines of the cancelled generation. Killing the shell
	// closes its pipe write ends, so those reads normally return at once;
	// descendants that inherited the pipe descriptors can keep them open past
	// the kill, so the wait is bounded rather than open-ended.
	bashSessionCaptureJoinTimeout = 2 * time.Second
)

// newBashMarker returns an unpredictable per-call marker so command output
// cannot collide with the protocol markers.
func newBashMarker(kind string) (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", fmt.Errorf("generate marker: %w", err)
	}
	return "__STEINER_" + kind + "_" + hex.EncodeToString(b[:]) + "__", nil
}

// bashCaptureResult is what one stream's capture goroutine reports.
type bashCaptureResult struct {
	capture  streamCapture
	exitLine string
	// markerSeen records that the call's marker was captured, which holds even
	// when a later read of this stream fails.
	markerSeen bool
	// published records that the capture goroutine reported a result at all. A
	// nonblocking receive with nothing available returns the zero value, which
	// says nothing about the marker.
	published bool
	err       error
}

// bashMarkers are the per-call protocol markers.
type bashMarkers struct{ stdout, stderr, exit string }

func newBashMarkers() (bashMarkers, error) {
	var m bashMarkers
	for _, e := range []struct {
		dst  *string
		kind string
	}{{&m.stdout, "STDOUT"}, {&m.stderr, "STDERR"}, {&m.exit, "EXIT"}} {
		marker, err := newBashMarker(e.kind)
		if err != nil {
			return m, err
		}
		*e.dst = marker
	}
	return m, nil
}

// startCaptures starts one capture goroutine per stream on the readers of this
// generation: a cancellation restarts the session and replaces
// s.stdoutR/s.stderrR, so the goroutines must keep reading the pipes they were
// started for. The capture leaves the newline that ends each marker line
// unread; the goroutines consume it, and on stdout the exit line that follows,
// so the next call starts clean.
func (s *BashSession) startCaptures(m bashMarkers) (stdoutCh, stderrCh chan bashCaptureResult, wg *sync.WaitGroup) {
	stdoutCh = make(chan bashCaptureResult, 1)
	stderrCh = make(chan bashCaptureResult, 1)
	stdoutR, stderrR := s.stdoutR, s.stderrR
	wg = &sync.WaitGroup{}
	wg.Add(2)

	go func() {
		defer wg.Done()
		res := bashCaptureResult{}
		res.capture, res.err = captureUntilMarker(stdoutR, m.stdout, bashSessionCaptureLimit, bashSessionCaptureLimit)
		res.markerSeen = res.err == nil
		res.published = true
		if res.err == nil {
			if _, res.err = stdoutR.ReadString('\n'); res.err == nil {
				res.exitLine, res.err = stdoutR.ReadString('\n')
			}
			if errors.Is(res.err, io.EOF) && res.exitLine != "" {
				res.err = nil
			}
		}
		stdoutCh <- res
	}()

	go func() {
		defer wg.Done()
		res := bashCaptureResult{}
		res.capture, res.err = captureUntilMarker(stderrR, m.stderr, bashSessionCaptureLimit, bashSessionCaptureLimit)
		res.published = true
		if res.err == nil {
			_, res.err = stderrR.ReadString('\n')
		}
		stderrCh <- res
	}()
	return stdoutCh, stderrCh, wg
}

// execute runs command and returns bounded captures of both streams. When ctx
// ends first, the shell is killed, the partial captures are returned with
// timedOut set and a nil error, and a session that owns its streams is left
// stopped rather than relaunched.
func (s *BashSession) execute(ctx context.Context, command string) (stdout, stderr streamCapture, exitCode int, timedOut bool, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if !s.started {
		return stdout, stderr, -1, false, errors.New("bash session: not started")
	}
	// No capture has started, so this call cannot have observed its marker; any
	// later status still describes a start failure.
	s.markerEvidence = bashMarkerAbsent
	m, err := newBashMarkers()
	if err != nil {
		return stdout, stderr, -1, false, fmt.Errorf("bash session: %w", err)
	}

	// Inject markers: run the user command, then echo markers + exit code on both streams.
	// The closing brace and marker suffix must be on their own line: appending them via
	// ";" on the same line as the user's command would corrupt heredocs, here-strings, and
	// trailing comments, whose terminators must appear alone on their line.
	script := fmt.Sprintf(
		"{\n%s\n} </dev/null ; __exit__=$? ; echo %s ; echo %s >&2 ; echo %s:$__exit__ ; unset __exit__\n",
		command, m.stdout, m.stderr, m.exit,
	)
	n, err := io.WriteString(s.stdin, script)
	if err != nil {
		// A failed write that still delivered bytes may have reached the
		// marker, so the call cannot claim the marker was absent.
		if n > 0 {
			s.markerEvidence = bashMarkerUnknown
		}
		s.awaitNaturalExit(ctx)
		if ctx.Err() != nil {
			// A cancelled call reports as cancelled, whatever the shell's
			// status turns out to be afterwards.
			return stdout, stderr, -1, true, nil
		}
		return stdout, stderr, -1, false, fmt.Errorf("bash session: write command: %w", err)
	}

	stdoutCh, stderrCh, captures := s.startCaptures(m)
	stdoutRes, stderrRes, timedOut := s.awaitCaptures(ctx, stdoutCh, stderrCh, captures)
	if timedOut {
		return stdoutRes.capture, stderrRes.capture, -1, true, nil
	}

	// The stdout marker is the call's own evidence that it ran; an exit code
	// relayed afterwards is not enough on its own.
	s.markerEvidence = bashMarkerEvidenceFrom(stdoutRes)
	if stdoutRes.err != nil || stderrRes.err != nil {
		err := bashStreamReadError(
			string(stdoutRes.capture.Head)+string(stdoutRes.capture.Tail), stdoutRes.err,
			string(stderrRes.capture.Head)+string(stderrRes.capture.Tail), stderrRes.err)
		return stdoutRes.capture, stderrRes.capture, -1, false, err
	}

	code, parseErr := parseBashExitLine(strings.TrimSpace(stdoutRes.exitLine), m.exit)
	if parseErr != nil {
		return stdoutRes.capture, stderrRes.capture, -1, false, fmt.Errorf("bash session: %w", parseErr)
	}
	return stdoutRes.capture, stderrRes.capture, code, false, nil
}

// awaitCaptures waits for both capture goroutines and returns their results,
// with timedOut set when ctx ended first. A session that owns its streams gets
// the bounded failure handling in awaitOwnedCaptures.
func (s *BashSession) awaitCaptures(ctx context.Context, stdoutCh, stderrCh chan bashCaptureResult, captures *sync.WaitGroup) (stdoutRes, stderrRes bashCaptureResult, timedOut bool) {
	if s.waitOwner != nil {
		return s.awaitOwnedCaptures(ctx, stdoutCh, stderrCh, captures)
	}

	var stdoutDone, stderrDone bool
	for !stdoutDone || !stderrDone {
		select {
		case <-ctx.Done():
			s.cancelInFlight(captures)
			// Collect partials from goroutines that finished; ones still
			// stuck past the join bound leave an empty capture.
			if !stdoutDone {
				stdoutRes = takeCaptureResult(stdoutCh)
			}
			if !stderrDone {
				stderrRes = takeCaptureResult(stderrCh)
			}
			return stdoutRes, stderrRes, true
		case stdoutRes = <-stdoutCh:
			stdoutDone = true
		case stderrRes = <-stderrCh:
			stderrDone = true
		}
	}
	return stdoutRes, stderrRes, false
}

// awaitOwnedCaptures waits for the captures of a session that owns its streams.
// One bounded deadline starts at the first sign of failure, either a capture
// returning an error or the shell's Wait completing, and it covers everything
// after that: draining the other stream for real marker evidence, and the
// remaining natural-exit observation when both streams finished with an error.
// A deadline that expires stops the wait, unblocks the captures still draining
// and leaves a live shell for teardown to kill.
func (s *BashSession) awaitOwnedCaptures(ctx context.Context, stdoutCh, stderrCh chan bashCaptureResult, captures *sync.WaitGroup) (stdoutRes, stderrRes bashCaptureResult, timedOut bool) {
	var stdoutDone, stderrDone bool
	partials := func() {
		if !stdoutDone {
			stdoutRes = takeCaptureResult(stdoutCh)
			stdoutDone = true
		}
		if !stderrDone {
			stderrRes = takeCaptureResult(stderrCh)
			stderrDone = true
		}
	}

	waitDone := s.waitOwner.done
	var deadline <-chan time.Time
	arm := func() {
		if deadline == nil {
			deadline = time.After(bashProcessGrace)
		}
	}

	for !stdoutDone || !stderrDone {
		select {
		case <-ctx.Done():
			s.cancelInFlight(captures)
			partials()
			return stdoutRes, stderrRes, true
		case stdoutRes = <-stdoutCh:
			stdoutDone = true
			if stdoutRes.err != nil {
				arm()
			}
		case stderrRes = <-stderrCh:
			stderrDone = true
			if stderrRes.err != nil {
				arm()
			}
		case <-waitDone:
			waitDone = nil
			arm()
		case <-deadline:
			s.expireOwnedCapturesLocked(captures)
			partials()
			return s.captureOutcome(ctx, stdoutRes, stderrRes)
		}
	}

	// Both streams finished. A failure with the shell still running gets only
	// what remains of the same deadline, never a fresh grace.
	if stdoutRes.err != nil || stderrRes.err != nil {
		s.awaitRemainder(ctx, deadline)
	}
	return s.captureOutcome(ctx, stdoutRes, stderrRes)
}

// awaitRemainder waits out what is left of the bounded window for a shell that
// has not exited yet, so a natural status can still be collected. It never
// starts a new window; an expired one is recorded for teardown.
func (s *BashSession) awaitRemainder(ctx context.Context, deadline <-chan time.Time) {
	if s.waitOwner.finished() {
		return
	}
	select {
	case <-s.waitOwner.done:
	case <-ctx.Done():
	case <-deadline:
		s.expireWaitLocked()
	}
}

// captureOutcome makes ctx authoritative: a cancellation that raced a captured
// result still reports as the call's timeout, never as a failure whose status
// could be read as a startup exit.
func (s *BashSession) captureOutcome(ctx context.Context, stdoutRes, stderrRes bashCaptureResult) (bashCaptureResult, bashCaptureResult, bool) {
	if ctx.Err() != nil {
		return stdoutRes, stderrRes, true
	}
	return stdoutRes, stderrRes, false
}

// takeCaptureResult returns a finished goroutine's result, or the zero value
// if it has not reported.
func takeCaptureResult(ch chan bashCaptureResult) bashCaptureResult {
	select {
	case r := <-ch:
		return r
	default:
		return bashCaptureResult{}
	}
}

// cancelInFlight kills the shell after ctx cancelled an in-flight command and
// joins that generation's capture goroutines (bounded) so their partial
// captures can be collected. Killing the shell's process group closes the
// pipes, closing the read ends a session owns does the same for descendants
// holding them, and the restart closes the rest. A session that owns its
// streams is left stopped instead of relaunched.
func (s *BashSession) cancelInFlight(captures *sync.WaitGroup) {
	if s.cmd != nil {
		_ = s.stdin.Close()
		killBashProcess(s.cmd, s.tree)
	}
	if s.waitOwner != nil {
		s.closeStreamsLocked()
	}
	joined := joinCaptureGoroutines(captures, bashSessionCaptureJoinTimeout)
	s.restartAfterCancel(context.Background())
	if !joined && !joinCaptureGoroutines(captures, bashSessionCaptureJoinTimeout) {
		slog.Warn("bash session: capture goroutines still running after cancellation",
			"timeout", bashSessionCaptureJoinTimeout)
	}
}

// joinCaptureGoroutines waits for the capture goroutines registered with wg to
// finish, up to timeout, and reports whether they did.
func joinCaptureGoroutines(wg *sync.WaitGroup, timeout time.Duration) bool {
	done := make(chan struct{})
	go func() {
		wg.Wait()
		close(done)
	}()

	timer := time.NewTimer(timeout)
	defer timer.Stop()

	select {
	case <-done:
		return true
	case <-timer.C:
		return false
	}
}

// bashStreamError is the error for a failed stream read. Error includes the
// captured stdout and stderr text; cause is the message without that text.
type bashStreamError struct {
	cause, message string
}

// Error returns the full message, including the captured text.
func (e *bashStreamError) Error() string { return e.message }

func bashStreamReadError(stdoutText string, stdoutErr error, stderrText string, stderrErr error) error {
	var parts []string
	if stdoutErr != nil {
		parts = append(parts, fmt.Sprintf("read stdout: %v", stdoutErr))
	}
	if stderrErr != nil {
		parts = append(parts, fmt.Sprintf("read stderr: %v", stderrErr))
	}
	cause := "bash session: " + strings.Join(parts, "; ")
	if stderrText = strings.TrimSpace(stderrText); stderrText != "" {
		parts = append(parts, "stderr: "+stderrText)
	}
	if stdoutText = strings.TrimSpace(stdoutText); stdoutText != "" {
		parts = append(parts, "stdout: "+stdoutText)
	}
	return &bashStreamError{cause: cause, message: "bash session: " + strings.Join(parts, "; ")}
}
