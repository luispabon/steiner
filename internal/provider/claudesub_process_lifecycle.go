package provider

import (
	"context"
	"fmt"
	"os"
	"strings"
	"sync"
	"time"
)

// spawnClaudeSubProcess starts path with args and env in dir. It deliberately
// does not use exec.CommandContext: the process outlives the request context
// and is stopped only by Close. It owns the pipes: it creates them, passes the
// child-side ends to the platform launcher and then closes its copies.
func spawnClaudeSubProcess(ctx context.Context, path string, args, env []string, dir string) (claudeSubConn, error) {
	var recorder *claudeSubStdoutRecorder
	if root := os.Getenv("STEINER_CLAUDESUB_RECORD"); root != "" {
		key, ok := claudeSubSessionKeyFromContext(ctx)
		if !ok {
			// The short-lived model discovery process has no pooled session key.
			// Keep its capture separate from conversational sessions.
			key = "discovery"
		}
		var err error
		recorder, err = newClaudeSubStdoutRecorder(root, key)
		if err != nil {
			return nil, err
		}
	}
	closeRecorder := func() {
		if recorder != nil {
			_ = recorder.close()
		}
	}
	stdinR, stdinW, err := os.Pipe()
	if err != nil {
		closeRecorder()
		return nil, fmt.Errorf("create claude CLI stdin pipe: %w", err)
	}
	stdoutR, stdoutW, err := os.Pipe()
	if err != nil {
		closeFiles(stdinR, stdinW)
		closeRecorder()
		return nil, fmt.Errorf("create claude CLI stdout pipe: %w", err)
	}
	stderrR, stderrW, err := os.Pipe()
	if err != nil {
		closeFiles(stdinR, stdinW, stdoutR, stdoutW)
		closeRecorder()
		return nil, fmt.Errorf("create claude CLI stderr pipe: %w", err)
	}

	// The transport-owned ends must never be inheritable: on Windows a
	// CreateProcess without a handle list would otherwise leak them into the
	// child, and the child would keep the read end of stdout open forever.
	if err := claudeSubPrepareInheritance(stdinW, stdoutR, stderrR); err != nil {
		closeFiles(stdinR, stdinW, stdoutR, stdoutW, stderrR, stderrW)
		closeRecorder()
		return nil, err
	}

	child, err := claudeSubLaunch(claudeSubLaunchSpec{
		Path:   path,
		Args:   args,
		Env:    env,
		Dir:    dir,
		Stdin:  stdinR,
		Stdout: stdoutW,
		Stderr: stderrW,
	})
	// The parent never needs the child-side ends, whether or not launch worked.
	closeFiles(stdinR, stdoutW, stderrW)
	if err != nil {
		closeFiles(stdinW, stdoutR, stderrR)
		closeRecorder()
		return nil, err
	}

	p := &claudeSubProcess{
		child:       child,
		stdin:       stdinW,
		stdout:      stdoutR,
		stderr:      stderrR,
		events:      make(chan claudeSubEvent, claudeSubEventBuffer),
		stderrTail:  newClaudeSubStderrTail(claudeSubStderrTailBytes),
		recorder:    recorder,
		grace:       claudeSubCloseGrace,
		started:     make(chan struct{}),
		stopping:    make(chan struct{}),
		terminal:    make(chan struct{}),
		forced:      make(chan struct{}),
		readersDone: make(chan struct{}),
		writerDone:  make(chan struct{}),
	}
	p.readersLeft.Store(2)
	p.sendCond = sync.NewCond(&p.sendMu)

	go p.readStdout()
	go p.drainStderr()
	go p.writeLoop()
	go p.observeExit()
	return p, nil
}

func closeFiles(files ...*os.File) {
	for _, f := range files {
		if f != nil {
			_ = f.Close()
		}
	}
}

// Send enqueues line for the CLI's stdin. The queue is unbounded and serviced by
// writeLoop, so a full stdin pipe blocks only the writer goroutine, never the
// caller.
func (p *claudeSubProcess) Send(line []byte) error {
	if len(line) > claudeSubMaxSendBytes {
		return &claudeSubLineTooLargeError{limit: claudeSubMaxSendBytes}
	}
	buf := make([]byte, 0, len(line)+1)
	buf = append(buf, line...)
	buf = append(buf, '\n')

	p.sendMu.Lock()
	if p.sendClosed {
		p.sendMu.Unlock()
		// A closed connection is typed evidence that the process is gone, so a
		// pre-output turn may be retried on a replacement process.
		return errClaudeSubConnClosed
	}
	p.sendQueue = append(p.sendQueue, buf)
	p.sendMu.Unlock()
	p.sendCond.Signal()
	return nil
}

// claudeSubLineTooLargeError reports a stdin line over the CLI's limit. It
// carries the limit so a caller can recognise the refusal with errors.As and
// name the payload it could not send.
type claudeSubLineTooLargeError struct{ limit int }

func (e *claudeSubLineTooLargeError) Error() string {
	return fmt.Sprintf("claude CLI stdin line exceeds %d bytes", e.limit)
}

func (p *claudeSubProcess) Events() <-chan claudeSubEvent { return p.events }

func (p *claudeSubProcess) Err() error {
	p.errMu.Lock()
	defer p.errMu.Unlock()
	return p.err
}

// Close starts the single lifecycle coordinator on the first call, then waits
// for the shared terminal cleanup result or ctx. It never lets one caller's
// deadline control another: an expired ctx returns a non-nil error while the
// coordinator keeps running, so a later Close still observes the terminal
// result. It returns the coordinator's terminal cleanup error (a failed tree
// termination) or nil.
func (p *claudeSubProcess) Close(ctx context.Context) error {
	p.startShutdown(nil)
	return p.waitTerminal(ctx)
}

// ForceClose is Close with forced teardown. It arms the coordinator's forced
// mode before starting it, so the two grace intervals are skipped and terminal
// cleanup fits the caller's deadline rather than spending two grace periods
// past it. It is used by discovery, whose reserved teardown budget is smaller
// than two graceful waits. A caller's ctx never controls another caller.
func (p *claudeSubProcess) ForceClose(ctx context.Context) error {
	p.armForced()
	p.startShutdown(nil)
	return p.waitTerminal(ctx)
}

// RequestShutdown starts the single lifecycle coordinator without waiting for
// it. It is the non-blocking fatal handoff used by the control writer: it
// guarantees the tree is torn down and the child reaped even though no caller
// is waiting. The owner still joins through Close or ForceClose.
func (p *claudeSubProcess) RequestShutdown(cause error) {
	p.startShutdown(cause)
}

// waitTerminal waits for the shared terminal result or ctx, whichever comes
// first, and returns the terminal cleanup error or a deadline error.
func (p *claudeSubProcess) waitTerminal(ctx context.Context) error {
	select {
	case <-p.terminal:
		p.errMu.Lock()
		defer p.errMu.Unlock()
		return p.cleanupErr
	case <-ctx.Done():
		return fmt.Errorf("claude CLI shutdown did not complete: %w", ctx.Err())
	}
}

// armForced closes the forced channel exactly once.
func (p *claudeSubProcess) armForced() {
	p.forceOnce.Do(func() { close(p.forced) })
}

// observeExit starts the coordinator when the child exits on its own, so a
// process that exits without Close still gets its tree terminated and is
// reaped. It returns once the coordinator has started.
func (p *claudeSubProcess) observeExit() {
	select {
	case <-p.child.exited():
		p.startShutdown(nil)
	case <-p.started:
	}
}

// startShutdown starts the lifecycle coordinator exactly once. cause is the
// root cause when shutdown was requested by a reader or writer failure; it is
// nil for a caller Close or a natural exit.
func (p *claudeSubProcess) startShutdown(cause error) {
	// Record the cause even if the coordinator already started, so a failure
	// racing an in-progress shutdown is not silently lost.
	if cause != nil {
		p.errMu.Lock()
		if p.rootErr == nil {
			p.rootErr = cause
		}
		p.errMu.Unlock()
	}
	p.startOnce.Do(func() {
		close(p.started)
		go p.coordinator()
	})
}

// coordinator is the only code that terminates the process tree and reaps the
// child. It runs once: stop the queues, wait one grace interval for a natural
// exit, terminate the tree (always, exactly once, while the child is unreaped),
// drain and release the readers and writer, reap the child, then publish Err,
// Events and the terminal cleanup result in that order.
//
// The final wait cannot be interrupted by a context: if tree termination fails
// the child may never exit and this goroutine can outlive a caller's deadline.
// That OS-level limitation is why Close waits on ctx rather than forcing the
// wait to return. Forced teardown (ForceClose) skips both grace intervals, so
// cleanup fits a caller's deadline instead of spending two grace periods.
func (p *claudeSubProcess) coordinator() {
	p.stopQueues()

	// Give a well-behaved CLI one grace interval to exit on stdin EOF. The
	// tree is terminated either way, so descendants are always cleaned up.
	// Forced teardown skips the wait.
	p.waitGrace(p.child.exited())

	cleanupErr := p.child.terminateTree()
	p.errMu.Lock()
	p.cleanupErr = cleanupErr
	p.errMu.Unlock()

	// Let the readers drain to EOF, then force-close the owned read handles so
	// a descendant that escaped the tree cannot keep them blocked. Forced
	// teardown skips the wait.
	p.waitGrace(p.readersDone)
	p.closeReadHandles()
	<-p.readersDone

	// The stdin close in stopQueues releases a blocked writer.
	<-p.writerDone

	waitErr := p.child.wait()
	p.errMu.Lock()
	p.waitErr = waitErr
	p.errMu.Unlock()

	p.finalizeErr()
	close(p.events)
	p.child.close()
	close(p.terminal)
}

// waitGrace waits for done or the shutdown grace, whichever comes first. When
// forced teardown is armed the wait is skipped entirely, and an in-flight wait
// is cut short, so forced cleanup cannot spend a grace interval.
func (p *claudeSubProcess) waitGrace(done <-chan struct{}) {
	select {
	case <-p.forced:
		return
	default:
	}
	timer := time.NewTimer(p.grace)
	defer timer.Stop()
	select {
	case <-done:
	case <-timer.C:
	case <-p.forced:
	}
}

// stopQueues stops the outbound queue and closes stdin so the writer is
// released and the CLI sees EOF. It runs once, from the coordinator.
func (p *claudeSubProcess) stopQueues() {
	p.sendMu.Lock()
	p.sendClosed = true
	p.sendQueue = nil
	p.sendCond.Broadcast()
	p.sendMu.Unlock()
	close(p.stopping)
	if p.stdin != nil {
		_ = p.stdin.Close()
	}
}

// closeReadHandles closes the owned stdout/stderr read handles at most once.
// Closing them is always safe and releases readers blocked on a descendant-held
// pipe.
func (p *claudeSubProcess) closeReadHandles() {
	p.handlesOnce.Do(func() {
		closeFiles(p.stdout, p.stderr)
	})
}

// finalizeErr records the exit cause before Events closes, preferring the root
// cause we recorded (forced/scan/write) over the wait result.
func (p *claudeSubProcess) finalizeErr() {
	p.errMu.Lock()
	var err error
	switch {
	case p.rootErr != nil:
		err = p.rootErr
	case p.writeErr != nil:
		err = p.writeErr
	case p.scanErr != nil:
		err = p.scanErr
	case p.waitErr != nil:
		err = fmt.Errorf("claude CLI process exited: %w", p.waitErr)
	}
	if err != nil {
		if tail := strings.TrimSpace(p.stderrTail.String()); tail != "" {
			err = &claudeSubDetailError{
				detail: fmt.Errorf("%w (stderr: %s)", err, tail),
				safe:   err,
			}
		}
	}
	p.err = err
	p.errMu.Unlock()
}
