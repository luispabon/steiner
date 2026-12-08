//go:build windows

package mcp

import (
	"errors"
	"log/slog"
	"os/exec"
	"sync"
	"syscall"
	"time"

	"github.com/luispabon/steiner/internal/proctree"
)

// forcedShutdownExitCode is the exit status the holder gives a server's Job
// Object whenever steiner terminates the tree: manager-context cancellation
// (including shutdown) and a failed connect. It marks our own termination, so
// isExpectedShutdownErr can tell it from a real failure. It stays outside the
// ordinary 0-255 range, avoids STILL_ACTIVE (259) and exit(-1) (0xFFFFFFFF),
// avoids the NTSTATUS crash range (0xC0000000 and above), and stays below
// 0x80000000 so the code reads the same on every GOARCH. Only a server that
// exits with this code on its own is masked, and only at manager shutdown.
const forcedShutdownExitCode uint32 = 0x53544D43 // "STMC"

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
		if err := h.tree.Terminate(forcedShutdownExitCode); err == nil {
			return
		} else {
			slog.Warn("mcp server: kill process tree failed, using direct process kill", "error", err)
		}
	}
	if cmd != nil && cmd.Process != nil {
		_ = cmd.Process.Kill() // may race a reap
	}
}

// isForcedTerminationErr reports whether the unwrap tree of err holds nothing
// but the exit status the holder's Job Object termination gives a server. It
// walks one unwrap level at a time so a join behind a wrapper is inspected
// branch by branch rather than traversed by errors.As, compares the process
// exit code through syscall.WaitStatus, and never matches error text. The direct
// Process.Kill fallback exits with status 1 and is deliberately not matched.
func isForcedTerminationErr(err error) bool {
	if joined, ok := err.(interface{ Unwrap() []error }); ok {
		children := joined.Unwrap()
		if len(children) == 0 {
			return false
		}
		for _, child := range children {
			if !isForcedTerminationErr(child) {
				return false
			}
		}
		return true
	}
	if cause := errors.Unwrap(err); cause != nil {
		return isForcedTerminationErr(cause)
	}
	exitErr, ok := err.(*exec.ExitError)
	if !ok {
		return false
	}
	status, ok := exitErr.Sys().(syscall.WaitStatus)
	return ok && status.ExitCode == forcedShutdownExitCode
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
