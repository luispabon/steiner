//go:build windows

package lsp

import (
	"fmt"
	"log/slog"
	"os/exec"

	"github.com/luispabon/steiner/internal/proctree"
)

// setProcessGroup is a no-op: Windows terminates the server's tree through a
// Job Object instead of a process group.
func setProcessGroup(cmd *exec.Cmd) {}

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
		if err := tree.Kill(); err == nil {
			return nil
		} else {
			slog.Warn("lsp: kill process tree failed, using direct process kill", "error", err)
		}
	}
	if cmd.Process == nil {
		return nil
	}
	if err := cmd.Process.Kill(); err != nil {
		return fmt.Errorf("kill process: %w", err)
	}
	return nil
}
