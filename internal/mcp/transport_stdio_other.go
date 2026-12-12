//go:build !windows

package mcp

import (
	"os/exec"

	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

// newStdioCommandTransport leaves Start and Wait to the SDK's CommandTransport
// and releases the command's resources when Connect returns, whichever ownership
// the caller's wrapper and release pairing asks for. Windows may take the
// process over instead.
func newStdioCommandTransport(cmd *exec.Cmd, tree processTreeHolder, resources *commandRelease, _ bool) mcpsdk.Transport {
	return newSDKStdioTransport(cmd, tree, resources)
}
