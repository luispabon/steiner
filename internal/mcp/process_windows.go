//go:build windows

package mcp

import (
	"log/slog"
	"os/exec"
	"sync"
	"time"

	"github.com/luispabon/steiner/internal/proctree"
)

// windowsProcessTree holds one stdio command's Job Object. Attach, kill, and
// release share the mutex because the exec context watcher can call kill at any
// time, including while Connect is attaching or the SDK's close is releasing.
type windowsProcessTree struct {
	mu     sync.Mutex
	tree   *proctree.Tree
	closed bool
}

// applyProcessGroup installs a Job Object holder as cmd.Cancel. Children the
// server spawns before attachment can escape (best-effort, D6).
func applyProcessGroup(cmd *exec.Cmd) processTreeHolder {
	holder := &windowsProcessTree{}
	cmd.Cancel = func() error {
		holder.kill(cmd)
		return nil
	}
	cmd.WaitDelay = 5 * time.Second
	return holder
}

// attach adds the started process to its Job Object. Attachment failure is
// best-effort: kill falls back to the direct process. It must not race the
// SDK's Wait (proctree.Attach's contract); attach runs before the connection is
// handed to the handshake and release runs from the connection close.
func (h *windowsProcessTree) attach(cmd *exec.Cmd) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.closed || h.tree != nil || cmd == nil || cmd.Process == nil {
		return
	}
	tree, err := proctree.Attach(cmd)
	if err != nil {
		slog.Warn("mcp server: attach process tree failed, using direct process kill", "command", cmd.Path, "error", err)
		return
	}
	h.tree = tree
}

// kill terminates the process tree, or the direct process when no tree is
// attached.
func (h *windowsProcessTree) kill(cmd *exec.Cmd) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.closed {
		return
	}
	if h.tree != nil {
		if err := h.tree.Kill(); err == nil {
			return
		} else {
			slog.Warn("mcp server: kill process tree failed, using direct process kill", "error", err)
		}
	}
	if cmd != nil && cmd.Process != nil {
		_ = cmd.Process.Kill() // may race a reap
	}
}

// release closes the Job Object, terminating any process left after the SDK's
// close path. It is idempotent and serialized with attach and kill. Closing the
// job also terminates the direct process when the SDK close returned before it
// exited.
func (h *windowsProcessTree) release() {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.closed {
		return
	}
	h.closed = true
	if h.tree != nil {
		if err := h.tree.Close(); err != nil {
			slog.Warn("mcp server: release process tree failed", "error", err)
		}
		h.tree = nil
	}
}
