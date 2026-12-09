//go:build !unix && !windows

package mcp

import "os/exec"

// isForcedTerminationErr is always false on platforms without a Job Object
// forced-termination exit status.
func isForcedTerminationErr(error) bool { return false }

// isNoSuchProcessErr is always false on platforms without a Unix process group
// kill; the text it matches comes from syscall.Kill.
func isNoSuchProcessErr(error) bool { return false }

// isShutdownExitStatus is always false on platforms without process-group or
// Job Object termination.
func isShutdownExitStatus(*exec.ExitError) bool { return false }

// applyProcessGroup is a no-op on platforms without process groups.
func applyProcessGroup(cmd *exec.Cmd) processTreeHolder {
	// Process groups are not available on this platform.
	return nil
}
