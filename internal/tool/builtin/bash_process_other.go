//go:build !unix && !windows

package builtin

import "os/exec"

// setBashProcessGroup is a no-op: outside unix there is no process group.
func setBashProcessGroup(cmd *exec.Cmd) {}

func attachBashTree(_ *exec.Cmd) bashTree { return nil }

// killBashProcess terminates the shell process directly.
func killBashProcess(cmd *exec.Cmd, _ bashTree) {
	if cmd.Process != nil {
		_ = cmd.Process.Kill() // best-effort; Wait reports the outcome
	}
}
