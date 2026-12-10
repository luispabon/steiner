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
// resources at most once. A transport that takes the process over (Windows)
// claims the release, which makes the caller's deferred call a no-op there; on
// every other platform the deferred call is still the release.
func newStdioTransport(ctx context.Context, spec ServerSpec, wrap WrapFn, release ReleaseFn, stderr io.Writer) (mcpsdk.Transport, *exec.Cmd, func(), error) {
	cmd, wrapped, tree, err := buildCommandTracked(ctx, spec, wrap, stderr)
	if err != nil {
		return nil, nil, nil, err
	}
	resources := newCommandRelease(release, wrapped)
	return newStdioCommandTransport(cmd, tree, resources), cmd, resources.release, nil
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
