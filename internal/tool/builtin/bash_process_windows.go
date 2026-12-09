//go:build windows

package builtin

import (
	"log/slog"
	"os/exec"

	"github.com/luispabon/steiner/internal/proctree"
)

func setBashProcessGroup(_ *exec.Cmd) {}

func attachBashTree(cmd *exec.Cmd) bashTree {
	tree, err := proctree.Attach(cmd)
	if err != nil {
		slog.Warn("bash session: attach process tree failed, using direct process kill", "error", err)
		return nil
	}
	return tree
}

func killBashProcess(cmd *exec.Cmd, tree bashTree) {
	if tree != nil {
		if err := tree.Kill(); err == nil {
			return
		} else {
			slog.Warn("bash session: kill process tree failed, using direct process kill", "error", err)
		}
	}
	if cmd.Process != nil {
		if err := cmd.Process.Kill(); err != nil {
			slog.Warn("bash session: direct process kill failed", "error", err)
		}
	}
}
