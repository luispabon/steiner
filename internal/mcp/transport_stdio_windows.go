//go:build windows

package mcp

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"sync"
	"time"

	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

// stdioShutdownGrace bounds how long a Windows stdio Close waits for the server
// to exit after stdin EOF, and again after the process tree is terminated. It
// matches the holder's cmd.WaitDelay and the SDK's terminate grace. Mutable for
// tests.
var stdioShutdownGrace = 5 * time.Second

// claim hands the release to the transport that owns the process. It is defined
// where that ownership exists, so no platform carries an unused entry point.
func (r *commandRelease) claim() {
	r.mu.Lock()
	r.owned = true
	r.mu.Unlock()
}

// releaseOwned runs the release once on behalf of the claimed process owner.
func (r *commandRelease) releaseOwned() { r.run(true) }

// windowsStdioTransport owns a Windows stdio server's process: it starts the
// command, owns both of its pipes, attaches the Job Object holder before the
// sole Wait, and releases the command's resources only once that Wait completes.
// The SDK still frames the messages, through mcpsdk.IOTransport over those pipes.
//
// The SDK's CommandTransport cannot express this contract: its Wait runs inside
// the connection's Close, and that Close returns early on a stdin close error,
// on a failed termination, or on its timeout, so the policy seal behind
// ReleaseFn could be released while the helper still runs. Its StdoutPipe also
// cannot be waited on early: exec closes that pipe when Wait observes the exit,
// which can cut off a final response the SDK has not decoded yet.
type windowsStdioTransport struct {
	cmd     *exec.Cmd
	tree    processTreeHolder
	release *commandRelease

	mu   sync.Mutex
	conn *windowsStdioConnection
}

// newStdioCommandTransport returns the process-owning transport on Windows when
// the stdio path pairs a wrapper with a release callback, and the SDK-owned
// transport otherwise, matching every other platform.
func newStdioCommandTransport(cmd *exec.Cmd, tree processTreeHolder, resources *commandRelease, ownProcess bool) mcpsdk.Transport {
	if !ownProcess {
		return newSDKStdioTransport(cmd, tree, resources)
	}
	return &windowsStdioTransport{cmd: cmd, tree: tree, release: resources}
}

// Connect starts the command and returns a connection over its pipes. A pipe or
// Start failure closes what it acquired and releases the command once; after a
// successful Start the returned connection owns the sole Wait and the release.
func (t *windowsStdioTransport) Connect(ctx context.Context) (mcpsdk.Connection, error) {
	// Claim before anything can fail: from here on the caller's deferred release
	// is a no-op and this transport releases exactly once.
	t.release.claim()

	// stdout is an os.Pipe the owner keeps: exec closes a StdoutPipe when Wait
	// observes the exit, but the server's last line must stay readable after it.
	stdout, stdoutW, err := os.Pipe()
	if err != nil {
		t.release.releaseOwned()
		return nil, fmt.Errorf("create stdout pipe: %w", err)
	}
	t.cmd.Stdout = stdoutW
	stdin, err := t.cmd.StdinPipe()
	if err != nil {
		closePipe(stdout, stdoutW)
		t.release.releaseOwned()
		return nil, err
	}
	if err := t.cmd.Start(); err != nil {
		_ = stdin.Close()
		closePipe(stdout, stdoutW)
		t.release.releaseOwned()
		return nil, err
	}
	// The child inherited its own handle: closing the parent copy is what lets
	// the reader see EOF when the server exits.
	_ = stdoutW.Close()
	// Attaching must not race the sole Wait, so it runs before the waiter starts.
	if t.tree != nil {
		t.tree.attach(t.cmd)
	}
	proc := &windowsStdioProcess{
		cmd:         t.cmd,
		stdin:       stdin,
		stdout:      stdout,
		tree:        t.tree,
		release:     t.release,
		done:        make(chan struct{}),
		waitProcess: t.cmd.Wait,
	}
	// Start the sole Wait before the SDK can close anything over these pipes.
	go proc.wait()

	conn, err := (&mcpsdk.IOTransport{
		Reader: stdioPipeReadCloser{stdout},
		Writer: stdioPipeWriteCloser{stdin},
	}).Connect(ctx)
	if err != nil {
		_ = proc.close()
		return nil, err
	}
	proc.sdk = conn
	c := &windowsStdioConnection{Connection: conn, proc: proc}
	t.mu.Lock()
	t.conn = c
	t.mu.Unlock()
	return c, nil
}

// abandonConnection closes the connection Client.Connect acquired when the SDK
// returns an error without closing it, so the server is reaped and released.
func (t *windowsStdioTransport) abandonConnection() {
	t.mu.Lock()
	conn := t.conn
	t.mu.Unlock()
	if conn != nil {
		_ = conn.Close()
	}
}

// closePipe closes both ends of an owned pipe, ignoring the errors a partly
// closed pair reports.
func closePipe(ends ...io.Closer) {
	for _, end := range ends {
		_ = end.Close()
	}
}

// stdioPipeReadCloser and stdioPipeWriteCloser hide a pipe end's Close from the
// SDK connection: the process owner owns both ends, so it keeps stdout readable
// past process exit and closes the reader to unblock a read.
type stdioPipeReadCloser struct{ io.ReadCloser }

func (stdioPipeReadCloser) Close() error { return nil }

type stdioPipeWriteCloser struct{ io.WriteCloser }

func (stdioPipeWriteCloser) Close() error { return nil }

// windowsStdioConnection is the SDK connection over the server's pipes. Closing
// it shuts the process down; the SDK may call Close more than once, concurrently.
type windowsStdioConnection struct {
	mcpsdk.Connection
	proc *windowsStdioProcess
}

func (c *windowsStdioConnection) Close() error { return c.proc.close() }

// windowsStdioProcess owns one started server: both pipes, the sole Wait, the
// process tree, and the command's release.
type windowsStdioProcess struct {
	cmd     *exec.Cmd
	stdin   io.WriteCloser
	stdout  io.ReadCloser
	tree    processTreeHolder
	release *commandRelease
	// sdk is the SDK connection over the pipes; shutdown closes it first so a
	// pending protocol read unblocks even when the server ignores stdin EOF.
	sdk mcpsdk.Connection
	// waitProcess is the process's sole Wait, cmd.Wait in production. It is a
	// field so shutdown sequencing can be tested without a real process.
	waitProcess func() error

	// done closes only after the Wait returned and the release ran, so a Close
	// that observed it cannot return before the seal is released. waitErr is
	// written before done closes and read only after it.
	done    chan struct{}
	waitErr error

	closeOnce sync.Once
	closeErr  error
}

// wait is the only Wait this process runs. It releases the process tree and the
// command's resources; it never closes stdout, so the SDK can still decode the
// server's last line after the exit.
func (p *windowsStdioProcess) wait() {
	p.waitErr = p.waitProcess()
	if p.tree != nil {
		p.tree.release()
	}
	p.release.releaseOwned()
	close(p.done)
}

// close shuts the server down once, however many callers reach it (the SDK's
// connection close, a discarded connect, or concurrent session closes).
func (p *windowsStdioProcess) close() error {
	p.closeOnce.Do(func() { p.closeErr = p.shutdown() })
	return p.closeErr
}

// shutdown closes stdin, closes the SDK connection so a pending protocol read
// unblocks, waits a bounded grace for the server to exit, then terminates its
// process tree and waits again. A Close that gives up at the bound leaves the
// sole Wait running: the process is still reaped and the command's resources are
// released only when it exits.
func (p *windowsStdioProcess) shutdown() error {
	stdinErr := p.stdin.Close()
	// exec closes the StdinPipe handle once Wait observes the exit, so this Close
	// of the same handle reports it as already closed; the server saw EOF already.
	if errors.Is(stdinErr, os.ErrClosed) {
		stdinErr = nil
	}
	if p.sdk != nil {
		_ = p.sdk.Close()
	}
	select {
	case <-p.done:
		return p.finish(stdinErr)
	case <-time.After(stdioShutdownGrace):
	}
	if p.tree != nil {
		p.tree.kill(p.cmd)
	}
	select {
	case <-p.done:
		return p.finish(stdinErr)
	case <-time.After(stdioShutdownGrace):
	}
	// The waiter keeps running: closing the reader now is what unblocks a reader
	// that a server ignoring termination could hold forever.
	_ = p.stdout.Close()
	if stdinErr != nil {
		return stdinErr
	}
	return fmt.Errorf("stop stdio server %q: process did not exit within %s", p.cmd.Path, stdioShutdownGrace)
}

// finish closes the owned stdout reader and reports what shutdown saw. By the
// time it runs the JSON-RPC layer has waited for its in-flight calls, so at most
// an unsolicited notification is left undecoded; closing the reader is what
// releases a reader that a server ignoring termination would hold forever.
func (p *windowsStdioProcess) finish(stdinErr error) error {
	_ = p.stdout.Close()
	return p.result(stdinErr)
}

// result prefers the stdin close error, as the SDK's own Close reports it first,
// and otherwise returns the Wait outcome.
func (p *windowsStdioProcess) result(stdinErr error) error {
	if stdinErr != nil {
		return stdinErr
	}
	return p.waitErr
}
