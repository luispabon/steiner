//go:build windows

package mcp

import (
	"context"
	"fmt"
	"io"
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
// command, attaches the Job Object holder before the sole Wait, and releases the
// command's resources only once that Wait completes. The SDK still frames the
// messages, through mcpsdk.IOTransport over the same pipes the SDK's own
// CommandTransport would use.
//
// The SDK's CommandTransport cannot express this contract: its Wait runs inside
// the connection's Close, and that Close returns early on a stdin close error,
// on a failed termination, or on its timeout, so the policy seal behind
// ReleaseFn could be released while the helper still runs.
type windowsStdioTransport struct {
	cmd     *exec.Cmd
	tree    processTreeHolder
	release *commandRelease

	mu   sync.Mutex
	conn *windowsStdioConnection
}

// newStdioCommandTransport returns the Windows transport that owns the process
// and its release.
func newStdioCommandTransport(cmd *exec.Cmd, tree processTreeHolder, release *commandRelease) mcpsdk.Transport {
	return &windowsStdioTransport{cmd: cmd, tree: tree, release: release}
}

// Connect starts the command and returns a connection over its pipes. A pipe or
// Start failure closes what it acquired and releases the command once; after a
// successful Start the returned connection owns the sole Wait and the release.
func (t *windowsStdioTransport) Connect(ctx context.Context) (mcpsdk.Connection, error) {
	// Claim before anything can fail: from here on the caller's deferred release
	// is a no-op and this transport releases exactly once.
	t.release.claim()

	stdout, err := t.cmd.StdoutPipe()
	if err != nil {
		t.release.releaseOwned()
		return nil, err
	}
	stdin, err := t.cmd.StdinPipe()
	if err != nil {
		_ = stdout.Close()
		t.release.releaseOwned()
		return nil, err
	}
	if err := t.cmd.Start(); err != nil {
		_ = stdin.Close()
		_ = stdout.Close()
		t.release.releaseOwned()
		return nil, err
	}
	// Attaching must not race the sole Wait, so it runs before the waiter starts.
	if t.tree != nil {
		t.tree.attach(t.cmd)
	}
	proc := &windowsStdioProcess{
		cmd:     t.cmd,
		stdin:   stdin,
		tree:    t.tree,
		release: t.release,
		done:    make(chan struct{}),
	}
	go proc.wait()

	conn, err := (&mcpsdk.IOTransport{
		Reader: io.NopCloser(stdout),
		Writer: stdioStdinPipe{stdin},
	}).Connect(ctx)
	if err != nil {
		_ = proc.close()
		return nil, err
	}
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

// stdioStdinPipe hides stdin's Close from the SDK connection. The process owner
// closes stdin itself so its EOF happens once, before the bounded wait and the
// tree termination.
type stdioStdinPipe struct{ io.WriteCloser }

func (stdioStdinPipe) Close() error { return nil }

// windowsStdioConnection is the SDK connection over the server's pipes. Closing
// it shuts the process down; the SDK may call Close more than once, concurrently.
type windowsStdioConnection struct {
	mcpsdk.Connection
	proc *windowsStdioProcess
}

func (c *windowsStdioConnection) Close() error { return c.proc.close() }

// windowsStdioProcess owns one started server: the stdin pipe, the sole Wait,
// the process tree, and the command's release.
type windowsStdioProcess struct {
	cmd     *exec.Cmd
	stdin   io.WriteCloser
	tree    processTreeHolder
	release *commandRelease

	// done closes only after the Wait returned and the release ran, so a Close
	// that observed it cannot return before the seal is released. waitErr is
	// written before done closes and read only after it.
	done    chan struct{}
	waitErr error

	closeOnce sync.Once
	closeErr  error
}

// wait is the only Wait this process runs. exec closes the parent pipe ends when
// it observes the exit, so a reader blocked on stdout is released too.
func (p *windowsStdioProcess) wait() {
	p.waitErr = p.cmd.Wait()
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

// shutdown closes stdin, waits a bounded grace for the server to exit, then
// terminates its process tree and waits again. A Close that gives up at the
// bound leaves the sole Wait running: the process is still reaped and the
// command's resources are released only when it exits.
func (p *windowsStdioProcess) shutdown() error {
	stdinErr := p.stdin.Close()
	select {
	case <-p.done:
		return p.result(stdinErr)
	case <-time.After(stdioShutdownGrace):
	}
	if p.tree != nil {
		p.tree.kill(p.cmd)
	}
	select {
	case <-p.done:
		return p.result(stdinErr)
	case <-time.After(stdioShutdownGrace):
	}
	if stdinErr != nil {
		return stdinErr
	}
	return fmt.Errorf("stop stdio server %q: process did not exit within %s", p.cmd.Path, stdioShutdownGrace)
}

// result prefers the stdin close error, as the SDK's own Close reports it first,
// and otherwise returns the Wait outcome.
func (p *windowsStdioProcess) result(stdinErr error) error {
	if stdinErr != nil {
		return stdinErr
	}
	return p.waitErr
}
