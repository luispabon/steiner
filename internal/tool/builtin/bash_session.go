// Adapted from github.com/deepnoodle-ai/dive (MIT License)
package builtin

import (
	"bufio"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"runtime"
	"strconv"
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

type bashTree interface {
	Kill() error
	Close() error
}

// BashSession is a persistent bash process with marker-based output capture.
// Attribution: forked and adapted from github.com/deepnoodle-ai/dive
type BashSession struct {
	WorkDir  string
	BashPath string

	// CommandWrapper is called before starting the bash process. If non-nil,
	// the returned *exec.Cmd replaces the original. Set this to wrap the process
	// in a sandbox (e.g. bubblewrap). nil means no-op.
	CommandWrapper          func(*exec.Cmd) (*exec.Cmd, error)
	ReleaseCommandResources func(*exec.Cmd)

	mu      sync.Mutex
	cmd     *exec.Cmd
	tree    bashTree
	stdin   io.WriteCloser
	stdoutR *bufio.Reader
	stderrR *bufio.Reader

	// holdCommandResources keeps the wrapped command's resources alive until
	// the shell process has been reaped. Windows wrappers own mounts and
	// containers the running shell still uses, so releasing before Wait can
	// pull them out from under it; other platforms release right after Start.
	holdCommandResources bool
	// releaseAfterWait is the once-only wrapper release transferred by
	// launchLocked. restartLocked and Close invoke it once Wait has returned
	// and the process-tree close has been attempted.
	releaseAfterWait func()

	// ownStreams makes the session create the shell's stdout and stderr pipes
	// itself and own a single asynchronous Wait. Set for active Windows
	// sandboxed calls, where the outer helper relays the shell's status: Wait
	// must not close the capture pipes, and teardown must collect the helper's
	// natural status instead of replacing it with a forced kill. Such a
	// session never launches a replacement shell.
	ownStreams bool

	// waitOwner is the session's single Wait for the shell process; nil when a
	// later cmd.Wait collects it inline.
	waitOwner *bashWaitResult

	// stdoutFile and stderrFile are the read ends the session owns; nil when
	// exec owns them.
	stdoutFile, stderrFile *os.File

	// shellStatus is the shell's own process exit code collected from Wait and
	// shellNatural records that it exited without a forced kill. markerEvidence
	// records what the last call established about its stdout marker, and
	// exitGraceExpired that the call's bounded window ended before Wait did.
	shellStatus      int
	shellStatusKnown bool
	shellNatural     bool
	markerEvidence   bashMarkerEvidence
	exitGraceExpired bool

	started bool
}

// NewBashSession creates a new BashSession. Call Start before execute.
func NewBashSession() *BashSession {
	return &BashSession{holdCommandResources: runtime.GOOS == "windows"}
}

// Start starts the bash process. Calls CommandWrapper if set.
func (s *BashSession) Start() error {
	s.mu.Lock()
	defer s.mu.Unlock()

	if s.started {
		return fmt.Errorf("bash session: already started")
	}
	return s.launchLocked(bashLaunchFirst)
}

// bashLaunchMode selects the differences between a first launch and a restart:
// a restart prefixes wrapper, pipe and start failures with "restart" (resolve
// failures keep the plain prefix) and, when cmd.Start fails, releases the
// wrapper's resources before closing the pipes; on that same cmd.Start failure,
// a first launch defers its release until after the pipes are closed.
type bashLaunchMode int

const (
	bashLaunchFirst bashLaunchMode = iota
	bashLaunchRestart
)

// launchLocked resolves the launch, applies the wrapper, starts the process and
// installs its pipes and process tree on the session. The lock must be held. A
// failed launch leaves the session fields untouched.
func (s *BashSession) launchLocked(mode bashLaunchMode) error {
	restart := mode == bashLaunchRestart
	prefix := "bash session: "
	if restart {
		prefix = "bash session: restart "
	}

	launch, err := resolveBashLaunch(s.BashPath)
	if err != nil {
		return fmt.Errorf("bash session: %w", err)
	}
	cmd := exec.Command(launch.Path, launch.Args...) //nolint:noctx // persistent session process, not tied to a single request context
	cmd.Env = launch.Env
	cmd.Dir = s.WorkDir

	// Apply the wrapper (for sandbox integration) before starting.
	if s.CommandWrapper != nil {
		wrapped, err := s.CommandWrapper(cmd)
		if err != nil {
			return fmt.Errorf("%swrap command: %w", prefix, err)
		}
		cmd = wrapped
	}
	setBashProcessGroup(cmd)
	release := onceRelease(s.ReleaseCommandResources, cmd)
	// handedOff records that release is already invoked or owned by the
	// session; only the failure returns below still release on return.
	handedOff := false
	defer func() {
		if !handedOff {
			release()
		}
	}()

	streams, err := attachShellStreams(cmd, s.ownStreams)
	if err != nil {
		return fmt.Errorf("%s%w", prefix, err)
	}

	startErr := cmd.Start()
	if startErr != nil {
		if restart {
			release()
		}
		streams.abort()
		return fmt.Errorf("%sstart: %w", prefix, startErr)
	}
	streams.closeWrite()

	s.tree = attachBashTree(cmd)
	if s.holdCommandResources {
		s.releaseAfterWait = release
	} else {
		release()
	}
	handedOff = true
	s.cmd = cmd
	s.stdin = streams.stdin
	s.stdoutR = bufio.NewReader(streams.stdout)
	s.stderrR = bufio.NewReader(streams.stderr)
	s.stdoutFile, s.stderrFile = streams.stdoutFile, streams.stderrFile
	s.shellStatus, s.shellStatusKnown, s.shellNatural = 0, false, false
	s.markerEvidence = bashMarkerUnknown
	s.exitGraceExpired = false
	if s.ownStreams {
		s.waitOwner = startBashWait(cmd)
	}
	s.started = true
	return nil
}

// shellStreams holds the shell's standard streams. A session that owns them
// creates the pipes itself, so cmd.Wait neither closes nor drains them.
type shellStreams struct {
	stdin          io.WriteCloser
	stdout, stderr io.ReadCloser
	stdoutFile     *os.File
	stderrFile     *os.File
	closeWrite     func()
}

// attachShellStreams installs the shell's standard streams on cmd. Without
// ownStreams the default exec pipes are used and Wait keeps closing them.
func attachShellStreams(cmd *exec.Cmd, ownStreams bool) (*shellStreams, error) {
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, fmt.Errorf("stdin pipe: %w", err)
	}
	if !ownStreams {
		stdout, err := cmd.StdoutPipe()
		if err != nil {
			_ = stdin.Close()
			return nil, fmt.Errorf("stdout pipe: %w", err)
		}
		stderr, err := cmd.StderrPipe()
		if err != nil {
			_ = stdin.Close()
			_ = stdout.Close()
			return nil, fmt.Errorf("stderr pipe: %w", err)
		}
		return &shellStreams{stdin: stdin, stdout: stdout, stderr: stderr, closeWrite: func() {}}, nil
	}

	stdoutFile, stdoutW, err := os.Pipe()
	if err != nil {
		_ = stdin.Close()
		return nil, fmt.Errorf("stdout pipe: %w", err)
	}
	stderrFile, stderrW, err := os.Pipe()
	if err != nil {
		_ = stdin.Close()
		_ = stdoutFile.Close()
		_ = stdoutW.Close()
		return nil, fmt.Errorf("stderr pipe: %w", err)
	}
	cmd.Stdout, cmd.Stderr = stdoutW, stderrW
	return &shellStreams{
		stdin:      stdin,
		stdout:     stdoutFile,
		stderr:     stderrFile,
		stdoutFile: stdoutFile,
		stderrFile: stderrFile,
		// The child holds its own copies after Start; the parent's write ends
		// must close for the reads to end when the shell and its descendants do.
		closeWrite: func() { _ = stdoutW.Close(); _ = stderrW.Close() },
	}, nil
}

// abort closes every stream after a failed start.
func (st *shellStreams) abort() {
	_ = st.stdin.Close()
	_ = st.stdout.Close()
	_ = st.stderr.Close()
	st.closeWrite()
}

func onceRelease(releaseFn func(*exec.Cmd), cmd *exec.Cmd) func() {
	var once sync.Once
	return func() {
		once.Do(func() {
			if releaseFn != nil {
				releaseFn(cmd)
			}
		})
	}
}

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

// expireOwnedCapturesLocked stops the bounded failure window: the shell's Wait
// is snapshotted, the read ends this session owns are closed and the captures
// still draining are joined. The lock must be held.
func (s *BashSession) expireOwnedCapturesLocked(captures *sync.WaitGroup) {
	s.expireWaitLocked()
	s.closeStreamsLocked()
	joinCaptureGoroutines(captures, bashProcessGrace)
}

// expireWaitLocked records that the bounded window ended before the shell's
// Wait did, so teardown does not read a later natural exit as the call's own
// evidence. The lock must be held.
func (s *BashSession) expireWaitLocked() {
	if !s.waitOwner.finished() {
		s.exitGraceExpired = true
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

// awaitNaturalExit gives the shell a short bounded grace to exit on its own
// after a failed initial write, so teardown collects its natural status instead
// of killing it. A context that is already done returns at once.
func (s *BashSession) awaitNaturalExit(ctx context.Context) {
	owner := s.waitOwner
	if owner == nil || owner.finished() {
		return
	}
	timer := time.NewTimer(bashProcessGrace)
	defer timer.Stop()
	select {
	case <-owner.done:
	case <-ctx.Done():
	case <-timer.C:
		s.expireWaitLocked()
	}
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

// Restart kills and restarts the bash process, clearing all session state.
func (s *BashSession) Restart(ctx context.Context) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.restartLocked(ctx)
}

// restartAfterCancel restarts the session with the lock already held after
// ctx was cancelled mid-command, so a dead session doesn't linger unusable.
// Best-effort: logs a warning rather than surfacing the restart failure,
// since the caller already has a cancellation error to return.
func (s *BashSession) restartAfterCancel(ctx context.Context) {
	if err := s.restartLocked(ctx); err != nil {
		slog.Warn("restart bash session", "error", err)
	}
}

// restartLocked performs the restart with the lock already held.
func (s *BashSession) restartLocked(_ context.Context) error {
	if s.cmd != nil {
		_ = s.stopLocked()
		if err := s.closeBashTree(); err != nil {
			slog.Warn("bash session: close process tree", "error", err)
		}
		s.releaseHeldCommandResources()
		s.closeStreamsLocked()
	}
	s.cmd = nil
	s.stdin = nil
	s.stdoutR = nil
	s.stderrR = nil
	s.started = false

	if s.ownStreams {
		// A Windows sandboxed call never launches a replacement shell; the
		// call ends and the next one starts a fresh session.
		return nil
	}
	return s.launchLocked(bashLaunchRestart)
}

// Close shuts down the bash process. Later calls have nothing left to close.
func (s *BashSession) Close() error {
	s.mu.Lock()
	defer s.mu.Unlock()

	if !s.started || s.cmd == nil {
		return s.closeBashTree()
	}

	err := s.stopLocked()
	treeErr := s.closeBashTree()
	s.releaseHeldCommandResources()
	s.closeStreamsLocked()
	s.started = false
	s.cmd = nil
	s.stdin = nil
	s.stdoutR = nil
	s.stderrR = nil

	if treeErr != nil {
		return fmt.Errorf("bash session: close process tree: %w", treeErr)
	}
	// Ignore "signal: killed" because it is expected from our Kill call.
	if err != nil {
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) {
			return nil
		}
		return fmt.Errorf("bash session: close: %w", err)
	}
	return nil
}

// stopLocked stops the shell and returns Wait's error. A session that owns its
// streams collects the single Wait owner rather than waiting twice, and leaves
// a shell that already exited alone so its natural status survives. The lock
// must be held.
func (s *BashSession) stopLocked() error {
	_ = s.stdin.Close()
	owner := s.waitOwner
	if owner == nil {
		killBashProcess(s.cmd, s.tree)
		return s.cmd.Wait()
	}
	s.waitOwner = nil
	// A natural status only counts when the call's bounded window was still
	// observing it; an expired window is not evidence of a startup exit.
	if owner.finished() && !s.exitGraceExpired {
		s.shellNatural = true
	} else {
		if !owner.finished() {
			killBashProcess(s.cmd, s.tree)
		}
		s.shellNatural = false
	}
	<-owner.done
	s.shellStatus, s.shellStatusKnown = owner.status, owner.known
	return owner.err
}

// closeStreamsLocked closes the read ends the session owns. Closing them
// unblocks captures whose writers are descendants that outlive the shell. The
// lock must be held.
func (s *BashSession) closeStreamsLocked() {
	if s.stdoutFile != nil {
		_ = s.stdoutFile.Close()
		s.stdoutFile = nil
	}
	if s.stderrFile != nil {
		_ = s.stderrFile.Close()
		s.stderrFile = nil
	}
}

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

// bashWaitResult is the outcome of the session's single Wait owner. The fields
// are written before done closes and read only after it, so no lock is needed.
type bashWaitResult struct {
	done   chan struct{}
	err    error
	status int
	known  bool
}

// finished reports whether the owner has published its result.
func (w *bashWaitResult) finished() bool {
	select {
	case <-w.done:
		return true
	default:
		return false
	}
}

// startBashWait reaps cmd asynchronously so the shell's exit status is observed
// independently of its streams, and teardown collects that same result instead
// of waiting again.
func startBashWait(cmd *exec.Cmd) *bashWaitResult {
	w := &bashWaitResult{done: make(chan struct{})}
	go func() {
		w.err = cmd.Wait()
		if cmd.ProcessState != nil {
			w.status, w.known = cmd.ProcessState.ExitCode(), true
		}
		close(w.done)
	}()
	return w
}

// releaseHeldCommandResources invokes the release transferred at start, once
// the shell process has been reaped. The lock must be held.
func (s *BashSession) releaseHeldCommandResources() {
	release := s.releaseAfterWait
	s.releaseAfterWait = nil
	if release != nil {
		release()
	}
}

func (s *BashSession) closeBashTree() error {
	if s.tree == nil {
		return nil
	}
	err := s.tree.Close()
	s.tree = nil
	return err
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
