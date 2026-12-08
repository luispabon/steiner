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
// (including shutdown), a connect deadline that discards the command, and a
// failed connect. It marks our own termination, so isExpectedShutdownErr can
// tell it from a real failure. It stays outside the ordinary 0-255 range,
// avoids STILL_ACTIVE (259) and exit(-1) (0xFFFFFFFF), avoids the NTSTATUS
// crash range (0xC0000000 and above), and stays below 0x80000000 so the code
// reads the same on every GOARCH. The code marks our own termination wherever
// the holder produces it; only the shutdown filter in Manager.Close reads it as
// an expected outcome, so a server that exits with it on its own is masked only
// there.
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

// isForcedTerminationErr reports whether err carries the exit status the
// holder's Job Object termination gives a server. errors.As finds the exit
// error across the whole chain, matching a custom As adapter, and the status is
// read from syscall.WaitStatus, never from error text. Every other exit error on
// the chain and every join branch must also be that status, so a real failure
// beside the sentinel surfaces. The direct Process.Kill fallback exits with
// status 1 and is deliberately not matched.
func isForcedTerminationErr(err error) bool {
	var exitErr *exec.ExitError
	if !errors.As(err, &exitErr) || exitErr == nil || !isShutdownExitStatus(exitErr) {
		return false
	}
	return chainExitErrsAll(err, isShutdownExitStatus) && joinBranchesAll(err, isForcedTerminationErr)
}

// isShutdownExitStatus reports whether an exit error carries the holder's
// forced-termination exit status.
func isShutdownExitStatus(exitErr *exec.ExitError) bool {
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
