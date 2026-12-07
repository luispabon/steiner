//go:build windows

package tool

import (
	"log/slog"
	"os/exec"
	"sync"
	"time"

	"github.com/luispabon/steiner/internal/proctree"
)

// processTree is the part of proctree.Tree this package uses, so the
// kill-failure fallback can be tested without a real job object.
type processTree interface {
	Kill() error
	Close() error
}

// subprocessTreeHolder owns the Job Object covering one tool subprocess and its
// descendants. It exists before Start because the context watcher reads
// cmd.Cancel once the process starts; attach, kill and release serialize on mu.
type subprocessTreeHolder struct {
	mu   sync.Mutex
	tree processTree
}

// applySubprocessGroup routes cancellation through the tree holder and bounds
// Wait after cancellation. Must run after sandbox wrapping, which discards
// Cancel and WaitDelay.
func applySubprocessGroup(cmd *exec.Cmd) *subprocessTreeHolder {
	holder := &subprocessTreeHolder{}
	cmd.Cancel = func() error { return holder.kill(cmd) }
	cmd.WaitDelay = 5 * time.Second
	return holder
}

// attach adds the started command to a kill-on-close job object. Attachment is
// best-effort, so a failure only leaves cancellation to the direct process
// kill.
func (h *subprocessTreeHolder) attach(cmd *exec.Cmd) {
	tree, err := proctree.Attach(cmd)
	if err != nil {
		slog.Warn("tool subprocess: attach process tree failed, using direct process kill", "error", err)
		return
	}
	h.mu.Lock()
	h.tree = tree
	h.mu.Unlock()
}

// kill terminates the process tree, falling back to the direct process when no
// tree is attached or the tree kill fails.
func (h *subprocessTreeHolder) kill(cmd *exec.Cmd) error {
	h.mu.Lock()
	tree := h.tree
	h.mu.Unlock()
	if tree != nil {
		if err := tree.Kill(); err == nil {
			return nil
		} else {
			slog.Warn("tool subprocess: kill process tree failed, using direct process kill", "error", err)
		}
	}
	if cmd.Process == nil {
		return nil
	}
	return cmd.Process.Kill()
}

// release closes the job object, which terminates anything the tool subprocess
// left behind. It is safe on a holder without a tree and safe to repeat.
func (h *subprocessTreeHolder) release() {
	h.mu.Lock()
	tree := h.tree
	h.tree = nil
	h.mu.Unlock()
	if tree == nil {
		return
	}
	if err := tree.Close(); err != nil {
		slog.Warn("tool subprocess: close process tree job object failed", "error", err)
	}
}
