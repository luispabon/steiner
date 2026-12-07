//go:build windows

package lsp

import (
	"fmt"
	"log/slog"
	"os/exec"
	"time"

	"github.com/luispabon/steiner/internal/proctree"
)

// waitDelayAfterExit bounds Wait once the server has exited but a descendant
// still holds the stderr pipe open. Descendants inherit that pipe, so without
// the bound Wait would block and the tree close would never run.
const waitDelayAfterExit = 5 * time.Second

// setProcessGroup is a no-op: Windows terminates the server's tree through a
// Job Object instead of a process group.
func setProcessGroup(cmd *exec.Cmd) {}

// setWaitDelay bounds Wait after the server exits, so an inherited stderr pipe
// cannot hold the Wait goroutine and the tree close indefinitely.
func setWaitDelay(cmd *exec.Cmd) {
	cmd.WaitDelay = waitDelayAfterExit
}

// attachProcessTree places the started server in a kill-on-close Job Object so
// shutdown also terminates helpers it spawned. Attachment is best-effort: a
// failure leaves the server on the direct-kill path and never fails the spawn.
func attachProcessTree(cmd *exec.Cmd) processTree {
	tree, err := proctree.Attach(cmd)
	if err != nil {
		slog.Warn("lsp: attach process tree failed, using direct process kill", "error", err)
		return nil
	}
	return tree
}

// killProcess terminates the server's process tree, falling back to the direct
// process when no tree was attached or the tree kill fails.
func killProcess(cmd *exec.Cmd, tree processTree) error {
	if tree != nil {
		err := tree.Kill()
		if err == nil {
			return nil
		}
		slog.Warn("lsp: kill process tree failed, using direct process kill", "error", err)
	}
	if cmd.Process == nil {
		return nil
	}
	if err := cmd.Process.Kill(); err != nil {
		return fmt.Errorf("kill process: %w", err)
	}
	return nil
}
