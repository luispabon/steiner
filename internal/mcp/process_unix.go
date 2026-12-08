//go:build unix

package mcp

import (
	"os/exec"
	"syscall"
	"time"
)

// isForcedTerminationErr is always false on Unix: a forced shutdown surfaces as
// "signal: killed" from reaping the process group, which isExpectedShutdownErr
// already treats as expected.
func isForcedTerminationErr(error) bool { return false }

// isShutdownExitStatus reports whether an exit error is the SIGKILL that
// shutdown sends to the server's process group.
func isShutdownExitStatus(exitErr *exec.ExitError) bool {
	status, ok := exitErr.Sys().(syscall.WaitStatus)
	return ok && status.Signaled() && status.Signal() == syscall.SIGKILL
}

// applyProcessGroup makes the child a process-group leader and kills the whole
// group on cancellation. The NEGATED pid targets the process group, not the
// single child, so grandchildren spawned by the server do not outlive the
// session. Must be called after sandbox wrapping, which discards SysProcAttr,
// Cancel, and WaitDelay.
func applyProcessGroup(cmd *exec.Cmd) processTreeHolder {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error {
		if cmd.Process == nil {
			return nil
		}
		return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	}
	cmd.WaitDelay = 5 * time.Second
	return nil // process groups need no Job Object holder
}
