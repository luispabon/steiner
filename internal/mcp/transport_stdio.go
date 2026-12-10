package mcp

import (
	"context"
	"io"
	"os/exec"
	"sync"

	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

// newStdioTransport constructs a stdio transport by launching the server
// command. The returned release closure releases the wrapped command's
// resources at most once. A transport that takes the process over claims the
// release, which makes the caller's deferred call a no-op there; otherwise the
// deferred call is still the release.
//
// A local owner is only needed when the stdio path takes both a wrapper and a
// release callback: that is the pairing whose resources must outlive the SDK's
// own close. Any other stdio path keeps the SDK's ownership.
func newStdioTransport(ctx context.Context, spec ServerSpec, wrap WrapFn, release ReleaseFn, stderr io.Writer) (mcpsdk.Transport, *exec.Cmd, func(), error) {
	cmd, wrapped, tree, err := buildCommandTracked(ctx, spec, wrap, stderr)
	if err != nil {
		return nil, nil, nil, err
	}
	resources := newCommandRelease(release, wrapped)
	return newStdioCommandTransport(cmd, tree, resources, wrap != nil && release != nil), cmd, resources.release, nil
}

// newSDKStdioTransport leaves the command's Start and Wait to the SDK's
// CommandTransport: the SDK starts it, waits for it inside the connection close,
// and the command's resources are released when Connect returns.
func newSDKStdioTransport(cmd *exec.Cmd, tree processTreeHolder, resources *commandRelease) mcpsdk.Transport {
	return &releaseTransport{
		inner:   &mcpsdk.CommandTransport{Command: cmd},
		release: resources,
		cmd:     cmd,
		tree:    tree,
	}
}

// commandRelease releases a stdio command's resources exactly once. The release
// key is the command the wrap returned, which is what the sandbox registered.
//
// Ownership moves in one direction: a transport that owns the process claims the
// release in Connect and calls releaseOwned when its sole Wait completes, so the
// caller's deferred release cannot run while the server is still alive. Without
// a claim (every non-Windows platform, and a Windows transport whose Connect
// never ran) the caller's call is the release.
type commandRelease struct {
	mu       sync.Mutex
	fn       func()
	owned    bool
	released bool
}

// newCommandRelease wraps release so it runs at most once, with the wrapped
// command as its key. A nil release is tolerated.
func newCommandRelease(release ReleaseFn, wrapped *exec.Cmd) *commandRelease {
	return &commandRelease{fn: func() {
		if release != nil {
			release(wrapped)
		}
	}}
}

// release runs the release once, unless a process owner claimed it.
func (r *commandRelease) release() { r.run(false) }

// run runs the release once, from the caller or from the owner that claimed it.
func (r *commandRelease) run(fromOwner bool) {
	r.mu.Lock()
	if r.released || (r.owned && !fromOwner) {
		r.mu.Unlock()
		return
	}
	r.released = true
	fn := r.fn
	r.mu.Unlock()
	if fn != nil {
		fn()
	}
}

// connectionAbandoner is implemented by a stdio transport that owns its
// command's process. The SDK's Client.Connect does not close the connection on
// every error (an unsupported negotiated protocol version returns without
// closing it), so the caller closes what the transport acquired.
type connectionAbandoner interface {
	abandonConnection()
}

// abandonAcquiredConnection closes the connection t acquired, so a process the
// SDK abandoned is still reaped and released. It is a no-op for transports that
// leave the process to the SDK.
func abandonAcquiredConnection(t mcpsdk.Transport) {
	if a, ok := t.(connectionAbandoner); ok {
		a.abandonConnection()
	}
}

// releaseTransport keeps the SDK's process ownership for transports that do not
// take the command over. It attaches the started command's process tree before
// the handshake and releases it when the connection closes. Attaching here
// covers both initial connects and reconnect attempts, which build this
// transport directly rather than through killOnTimeoutTransport.
type releaseTransport struct {
	inner   mcpsdk.Transport
	release *commandRelease
	cmd     *exec.Cmd
	tree    processTreeHolder
}

func (t *releaseTransport) Connect(ctx context.Context) (mcpsdk.Connection, error) {
	defer t.release.release()
	conn, err := t.inner.Connect(ctx)
	// proctree.Attach must not race the SDK's Wait: the command is not waited
	// on until the returned connection is closed.
	if t.tree != nil {
		t.tree.attach(t.cmd)
	}
	if err != nil {
		// A failed connect returns no connection to close, so release any state
		// the attempt may hold in case a process was started.
		if t.tree != nil {
			t.tree.kill(t.cmd)
			t.tree.release()
		}
		return nil, err
	}
	return &releaseConnection{Connection: conn, tree: t.tree}, nil
}

// releaseConnection releases the command's process tree after the SDK's Close.
// The SDK normally waits for the direct process first, but its close can return
// early on an I/O error; closing the job still terminates the server and its
// descendants.
type releaseConnection struct {
	mcpsdk.Connection
	tree processTreeHolder
}

func (c *releaseConnection) Close() error {
	err := c.Connection.Close()
	if c.tree != nil {
		c.tree.release()
	}
	return err
}
