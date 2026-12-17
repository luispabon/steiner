// Adapted from github.com/deepnoodle-ai/dive (MIT License)
package builtin

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"runtime"
	"sync"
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
		return errors.New("bash session: already started")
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
