//go:build unix

package builtin

import (
	"errors"
	"log/slog"
	"os/exec"
	"syscall"
)

// setBashProcessGroup makes the shell a process-group leader so killBashProcess
// can take down background children the shell spawned. Must run after sandbox
// wrapping, which may replace the command.
func setBashProcessGroup(cmd *exec.Cmd) {
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	cmd.SysProcAttr.Setpgid = true
}

func attachBashTree(_ *exec.Cmd) bashTree { return nil }

// killBashProcess SIGKILLs the shell's whole process group.
func killBashProcess(cmd *exec.Cmd, _ bashTree) {
	if cmd.Process == nil {
		return
	}
	if err := syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL); err != nil && !errors.Is(err, syscall.ESRCH) {
		if killErr := cmd.Process.Kill(); killErr != nil {
			slog.Warn("bash session: direct process kill failed", "error", killErr)
		}
	}
}
