//go:build !windows

package mcp

import (
	"context"
	"os/exec"

	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

// newStdioCommandTransport leaves Start and Wait to the SDK's CommandTransport
// and releases the command's resources when Connect returns. Windows replaces
// this with a transport that owns the process for the whole of its lifetime.
func newStdioCommandTransport(cmd *exec.Cmd, tree processTreeHolder, release *commandRelease) mcpsdk.Transport {
	return &releaseTransport{
		inner:   &mcpsdk.CommandTransport{Command: cmd},
		release: release,
		cmd:     cmd,
		tree:    tree,
	}
}

type releaseTransport struct {
	inner   mcpsdk.Transport
	release *commandRelease
	cmd     *exec.Cmd
	tree    processTreeHolder
}

// Connect attaches the started command's process tree before the handshake and
// releases it when the connection closes. Attaching here covers both initial
// connects and reconnect attempts, which build this transport directly rather
// than through killOnTimeoutTransport.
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
