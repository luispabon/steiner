package lsp

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os/exec"
	"runtime"
	"sync"

	"go.lsp.dev/jsonrpc2"
)

// WrapFn wraps a server command before launch, e.g. inside the sandbox.
type WrapFn func(*exec.Cmd) (*exec.Cmd, error)

// ReleaseFn releases resources owned by a wrapped server command.
type ReleaseFn func(*exec.Cmd)

// TransportSpec specifies how to spawn and initialize a language server.
type TransportSpec struct {
	Command string
	Args    []string
	Env     []string
	// RootPath is the absolute workspace directory of the server.
	RootPath string
	// InitializationOptions is passed verbatim as the initialize request's
	// initializationOptions.
	InitializationOptions map[string]any
	Stderr                io.Writer
	// Wrap transforms the command before launch, e.g. inside the sandbox.
	Wrap WrapFn
	// Release releases resources owned by the wrapped command.
	Release ReleaseFn
}

// childProcess abstracts process lifecycle so session construction is testable
// without a real language server binary.
type childProcess interface {
	// Exited is closed once the process has exited.
	Exited() <-chan struct{}
	// Kill force-terminates the process. It is safe to call after Exited is closed.
	Kill()
}

// processTree is the platform process-tree handle attached to a started server.
type processTree interface {
	// Kill terminates every process in the tree.
	Kill() error
	// Close releases the handle, terminating processes the server left behind.
	Close() error
}

// newTransport spawns a language server process and completes the handshake.
func newTransport(handshakeCtx, processCtx context.Context, spec TransportSpec) (session, error) {
	cmd := exec.CommandContext(processCtx, spec.Command, spec.Args...)
	cmd.Env = spec.Env
	releaseKey := cmd
	if spec.Wrap != nil {
		wrapped, err := spec.Wrap(cmd)
		if err != nil {
			return nil, fmt.Errorf("wrap server command: %w", err)
		}
		if wrapped == nil {
			// A nil result has no command to start and no admitted resources to
			// release, so fail the spawn rather than start the original.
			return nil, errors.New("wrap server command: wrapper returned no command")
		}
		// The wrapper's command stays the release key even when a replacement is
		// started, and a replacement must keep processCtx's cancellation.
		releaseKey = wrapped
		if wrapped != cmd {
			cmd = bindProcessContext(processCtx, wrapped)
		}
	}
	release := onceRelease(spec.Release, releaseKey)
	if spec.Stderr != nil {
		cmd.Stderr = spec.Stderr
	} else {
		cmd.Stderr = io.Discard
	}
	setProcessGroup(cmd)
	setWaitDelay(cmd)

	stdin, err := cmd.StdinPipe()
	if err != nil {
		release()
		return nil, fmt.Errorf("stdin pipe: %w", err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		// No process exists to inherit the write end taken above.
		_ = stdin.Close()
		release()
		return nil, fmt.Errorf("stdout pipe: %w", err)
	}

	if startErr := cmd.Start(); startErr != nil {
		release()
		return nil, fmt.Errorf("start server: %w", startErr)
	}

	// A release handed to the Wait owner runs once the server is gone;
	// otherwise it runs at Start, before the handshake.
	var proc *execProcess
	if wrapperReleaseAfterWait() {
		proc = reapExecProcess(cmd, release)
	} else {
		release()
		proc = newExecProcess(cmd)
	}

	stream := jsonrpc2.NewStream(&readWriteCloser{r: stdout, w: stdin})

	// newSession aborts the transport on every failure path, which kills proc, so
	// a failed spawn needs no further cleanup here.
	s, err := newSession(handshakeCtx, stream, spec.RootPath, spec.InitializationOptions, proc)
	if err != nil {
		return nil, err
	}
	return s, nil
}

// wrapperReleaseAfterWait reports whether a wrapped server command's release is
// owned by the process Wait owner instead of Start. A Windows wrapper's release
// removes launch state that the helper it starts still reads, so it must run
// only after the server exits; portable wrappers close file descriptors, which
// must close at Start so the server alone holds them.
func wrapperReleaseAfterWait() bool {
	return runtime.GOOS == "windows"
}

func onceRelease(releaseFn ReleaseFn, cmd *exec.Cmd) func() {
	var once sync.Once
	return func() {
		once.Do(func() {
			if releaseFn != nil {
				releaseFn(cmd)
			}
		})
	}
}

// execProcess is the childProcess backed by a spawned command.
type execProcess struct {
	cmd    *exec.Cmd
	tree   processTree
	exited chan struct{}
	once   sync.Once
}

// newExecProcess takes ownership of cmd's process tree and starts reaping cmd;
// cmd must already have been started.
func newExecProcess(cmd *exec.Cmd) *execProcess {
	return reapExecProcess(cmd, nil)
}

// reapExecProcess starts the only cmd.Wait goroutine for a started command and
// runs afterWait, when non-nil, once Wait returns and before Exited closes. The
// tree is attached before that goroutine exists, as Attach forbids a concurrent
// Wait, and the goroutine closes it once the process has exited.
func reapExecProcess(cmd *exec.Cmd, afterWait func()) *execProcess {
	p := &execProcess{cmd: cmd, tree: attachProcessTree(cmd), exited: make(chan struct{})}
	go func() {
		// Only the fact of the exit matters here: a server that dies reports its
		// reason on stderr, which the caller wires up through TransportSpec.
		_ = cmd.Wait()
		closeProcessTree(p.tree)
		if afterWait != nil {
			afterWait()
		}
		p.markExited()
	}()
	return p
}

// closeProcessTree releases the platform tree handle after Wait; closing a
// kill-on-close tree terminates descendants the server left behind.
func closeProcessTree(tree processTree) {
	if tree == nil {
		return
	}
	if err := tree.Close(); err != nil {
		slog.Warn("lsp: close process tree", "error", err)
	}
}

func (p *execProcess) Exited() <-chan struct{} {
	return p.exited
}

func (p *execProcess) Kill() {
	// Best-effort: the process may already be gone, and there is no fallback
	// beyond signalling it once the graceful sequence has failed.
	_ = killProcess(p.cmd, p.tree)
}

func (p *execProcess) markExited() {
	p.once.Do(func() { close(p.exited) })
}

// readWriteCloser adapts the process stdio pipes to io.ReadWriteCloser.
type readWriteCloser struct {
	r io.ReadCloser
	w io.WriteCloser
}

func (rwc *readWriteCloser) Read(b []byte) (int, error) {
	return rwc.r.Read(b)
}

func (rwc *readWriteCloser) Write(b []byte) (int, error) {
	return rwc.w.Write(b)
}

// Close closes both pipes, reporting the first failure.
func (rwc *readWriteCloser) Close() error {
	werr := rwc.w.Close()
	rerr := rwc.r.Close()
	if werr != nil {
		return fmt.Errorf("close stdin: %w", werr)
	}
	if rerr != nil {
		return fmt.Errorf("close stdout: %w", rerr)
	}
	return nil
}
