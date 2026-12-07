package mcp

import (
	"context"
	"io"
	"os/exec"
	"sync"

	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

// newStdioTransport constructs a stdio transport by launching the server
// command. The release closure is safe to call more than once.
func newStdioTransport(ctx context.Context, spec ServerSpec, wrap WrapFn, release ReleaseFn, stderr io.Writer) (mcpsdk.Transport, *exec.Cmd, func(), error) {
	cmd, wrapped, tree, err := buildCommandTracked(ctx, spec, wrap, stderr)
	if err != nil {
		return nil, nil, nil, err
	}
	var once sync.Once
	releaseCommand := func() {
		once.Do(func() {
			if release != nil {
				release(wrapped)
			}
		})
	}
	return &releaseTransport{
		inner:   &mcpsdk.CommandTransport{Command: cmd},
		release: releaseCommand,
		cmd:     cmd,
		tree:    tree,
	}, cmd, releaseCommand, nil
}

type releaseTransport struct {
	inner   mcpsdk.Transport
	release func()
	cmd     *exec.Cmd
	tree    processTreeHolder
}

// Connect attaches the started command's process tree before the handshake and
// releases it when the connection closes. Attaching here covers both initial
// connects and reconnect attempts, which build this transport directly rather
// than through killOnTimeoutTransport.
func (t *releaseTransport) Connect(ctx context.Context) (mcpsdk.Connection, error) {
	defer t.release()
	conn, err := t.inner.Connect(ctx)
	// proctree.Attach must not race the SDK's Wait: the command is not waited
	// on until the returned connection is closed.
	if t.tree != nil {
		t.tree.attach(t.cmd)
	}
	if err != nil {
		// A started process whose connect failed is never returned, so its
		// tree is killed and released here.
		if t.tree != nil {
			t.tree.kill(t.cmd)
			t.tree.release()
		}
		return nil, err
	}
	return &releaseConnection{Connection: conn, tree: t.tree}, nil
}

// releaseConnection releases the command's process tree after the SDK's Close
// has waited for the direct server process.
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
