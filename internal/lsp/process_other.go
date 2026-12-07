//go:build !unix && !windows

package lsp

import (
	"fmt"
	"os/exec"
)

// setProcessGroup is a no-op: outside unix there is no process group to place
// the server in, and killProcess terminates the process directly.
func setProcessGroup(cmd *exec.Cmd) {}

// attachProcessTree is a no-op off unix and windows.
func attachProcessTree(*exec.Cmd) processTree { return nil }

// setWaitDelay is a no-op off windows: Wait keeps its existing pipe behavior.
func setWaitDelay(*exec.Cmd) {}

// killProcess terminates the process.
func killProcess(cmd *exec.Cmd, _ processTree) error {
	if cmd.Process == nil {
		return nil
	}
	if err := cmd.Process.Kill(); err != nil {
		return fmt.Errorf("kill process: %w", err)
	}
	return nil
}
