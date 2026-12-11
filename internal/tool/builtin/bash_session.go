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
	// launchLocked. restartLocked and Close invoke it once Wait has returned.
	releaseAfterWait func()

	// exitCode is the shell's own process exit code, recorded by the Wait in
	// restartLocked or Close; exitKnown is false until that Wait has run. A
	// shell that died before running anything reports it only here.
	exitCode  int
	exitKnown bool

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

	stdinPipe, err := cmd.StdinPipe()
	if err != nil {
		return fmt.Errorf("%sstdin pipe: %w", prefix, err)
	}

	stdoutPipe, err := cmd.StdoutPipe()
	if err != nil {
		_ = stdinPipe.Close()
		return fmt.Errorf("%sstdout pipe: %w", prefix, err)
	}

	stderrPipe, err := cmd.StderrPipe()
	if err != nil {
		_ = stdinPipe.Close()
		_ = stdoutPipe.Close()
		return fmt.Errorf("%sstderr pipe: %w", prefix, err)
	}

	startErr := cmd.Start()
	if startErr != nil {
		if restart {
			release()
		}
		_ = stdinPipe.Close()
		_ = stdoutPipe.Close()
		_ = stderrPipe.Close()
		return fmt.Errorf("%sstart: %w", prefix, startErr)
	}

	s.tree = attachBashTree(cmd)
	if s.holdCommandResources {
		s.releaseAfterWait = release
	} else {
		release()
	}
	handedOff = true
	s.cmd = cmd
	s.stdin = stdinPipe
	s.stdoutR = bufio.NewReader(stdoutPipe)
	s.stderrR = bufio.NewReader(stderrPipe)
	s.started = true
	return nil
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
	err      error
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
		if res.err == nil {
			_, res.err = stderrR.ReadString('\n')
		}
		stderrCh <- res
	}()
	return stdoutCh, stderrCh, wg
}

// execute runs command and returns bounded captures of both streams. When ctx
// ends first, the shell is killed and restarted, the partial captures are
// returned with timedOut set and a nil error.
func (s *BashSession) execute(ctx context.Context, command string) (stdout, stderr streamCapture, exitCode int, timedOut bool, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if !s.started {
		return stdout, stderr, -1, false, errors.New("bash session: not started")
	}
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
	if _, err := io.WriteString(s.stdin, script); err != nil {
		return stdout, stderr, -1, false, fmt.Errorf("bash session: write command: %w", err)
	}

	stdoutCh, stderrCh, captures := s.startCaptures(m)
	var stdoutRes, stderrRes bashCaptureResult
	var stdoutDone, stderrDone bool

	// Wait for both streams, respecting ctx cancellation.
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
			return stdoutRes.capture, stderrRes.capture, -1, true, nil
		case stdoutRes = <-stdoutCh:
			stdoutDone = true
		case stderrRes = <-stderrCh:
			stderrDone = true
		}
	}

	if stdoutRes.err != nil || stderrRes.err != nil {
		return stdoutRes.capture, stderrRes.capture, -1, false, bashStreamReadError(
			string(stdoutRes.capture.Head)+string(stdoutRes.capture.Tail), stdoutRes.err,
			string(stderrRes.capture.Head)+string(stderrRes.capture.Tail), stderrRes.err)
	}

	code, parseErr := parseBashExitLine(strings.TrimSpace(stdoutRes.exitLine), m.exit)
	if parseErr != nil {
		return stdoutRes.capture, stderrRes.capture, -1, false, fmt.Errorf("bash session: %w", parseErr)
	}
	return stdoutRes.capture, stderrRes.capture, code, false, nil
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
// captures can be collected, then restarts the session. Killing the shell's
// process group closes the pipes, and the restart closes the read ends, so
// background descendants holding the descriptors cannot hang the caller.
func (s *BashSession) cancelInFlight(captures *sync.WaitGroup) {
	if s.cmd != nil {
		_ = s.stdin.Close()
		killBashProcess(s.cmd, s.tree)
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
		_ = s.stdin.Close()
		killBashProcess(s.cmd, s.tree)
		_ = s.reapLocked()
		s.releaseHeldCommandResources()
		if err := s.closeBashTree(); err != nil {
			slog.Warn("bash session: close process tree", "error", err)
		}
	}
	s.cmd = nil
	s.stdin = nil
	s.stdoutR = nil
	s.stderrR = nil
	s.started = false

	return s.launchLocked(bashLaunchRestart)
}

// Close shuts down the bash process. Later calls have nothing left to close.
func (s *BashSession) Close() error {
	s.mu.Lock()
	defer s.mu.Unlock()

	if !s.started || s.cmd == nil {
		return s.closeBashTree()
	}

	_ = s.stdin.Close()
	killBashProcess(s.cmd, s.tree)
	err := s.reapLocked()
	s.releaseHeldCommandResources()
	treeErr := s.closeBashTree()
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

// reapLocked waits for the shell process and records its own exit code, which
// is the only evidence of a shell that died before the command's markers were
// written. The lock must be held.
func (s *BashSession) reapLocked() error {
	err := s.cmd.Wait()
	s.exitCode, s.exitKnown = 0, false
	if s.cmd.ProcessState != nil {
		s.exitCode, s.exitKnown = s.cmd.ProcessState.ExitCode(), true
	}
	return err
}

// shellExitCode reports the exit code recorded by the last reap.
func (s *BashSession) shellExitCode() (int, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.exitCode, s.exitKnown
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

	// bashStartupFlakeMessage is the guidance for that failure. The call is
	// never retried or relaunched; a later command starts a fresh shell.
	bashStartupFlakeMessage = "sandboxed bash failed to start (0xC0000142, a known intermittent Git for Windows startup failure under MXC); re-run the command"
)

// bashSessionFailureNotice formats the notice for a failed call. It names the
// Windows MXC startup flake when the active sandbox could not start the shell:
// the command never ran, so no command output exists and the shell's own
// process exit code (read after Close reaped it) is the only signal. Windows
// reports a process exit code as a uint32, which Go widens into a positive int
// on 64-bit builds and narrows into a negative one on 32-bit, so the sentinel
// comparison goes through uint32 to match either representation.
func bashSessionFailureNotice(goos string, sandboxed, exitMarkerSeen bool, exitCode int, cause string) string {
	if !exitMarkerSeen && sandboxed && goos == "windows" && uint32(exitCode) == bashStartupFlakeExit {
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
