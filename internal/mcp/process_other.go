//go:build !unix && !windows

package mcp

import "os/exec"

// applyProcessGroup is a no-op on platforms without process groups.
func applyProcessGroup(cmd *exec.Cmd) processTreeHolder {
	// Process groups are not available on this platform.
	return nil
}
