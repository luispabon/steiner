//go:build windows

package mcp

import (
	"errors"
	"log/slog"
	"os/exec"
	"sync"
	"syscall"
	"time"

	"golang.org/x/sys/windows"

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

// windowsProcessTree holds one stdio command's Job Object and the holder's own
// process handle. Attach, kill, and release share the mutex because the exec
// context watcher can call kill at any time, including while Connect is
// attaching or the SDK's close is releasing.
type windowsProcessTree struct {
	mu     sync.Mutex
	tree   *proctree.Tree
	cmd    *exec.Cmd
	handle windows.Handle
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

// attach adds the started process to its Job Object. The holder opens its own
// handle to the process first, so a failed attachment still kills the direct
// process with the sentinel exit code. Attachment failure is best-effort. It
// must not race the SDK's Wait (proctree.Attach's contract); attach runs before
// the connection is handed to the handshake and release runs from the
// connection close.
func (h *windowsProcessTree) attach(cmd *exec.Cmd) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.closed || h.tree != nil || cmd == nil || cmd.Process == nil {
		return
	}
	h.holdProcess(cmd)
	tree, err := proctree.Attach(cmd)
	if err != nil {
		slog.Warn("mcp server: attach process tree failed, using direct process kill", "command", cmd.Path, "error", err)
		return
	}
	h.tree = tree
}

// holdProcess records cmd and opens the holder's own process handle. A second
// hold keeps the handle already open: replacing it would leak the first, which
// nothing else closes. PID reuse cannot name another process here: the child is
// not waited yet and os.Process holds its own handle until it is.
func (h *windowsProcessTree) holdProcess(cmd *exec.Cmd) {
	if h.handle != 0 {
		return
	}
	h.cmd = cmd
	handle, err := windows.OpenProcess(windows.PROCESS_TERMINATE|windows.SYNCHRONIZE, false, uint32(cmd.Process.Pid))
	if err != nil {
		slog.Warn("mcp server: open direct process handle failed, using os.Process.Kill", "command", cmd.Path, "error", err)
		return
	}
	h.handle = handle
}

// kill terminates the process tree, or the direct process when no tree is
// attached. With the holder's handle open, the direct process gets the same
// sentinel exit code the Job Object gives, so the shutdown filter reads it as
// ours. os.Process.Kill (status 1, still reported) is only the last resort.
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
	if h.handle != 0 {
		// An already exited process rejects the termination; the fallback below
		// then reports it, so this error is not worth surfacing.
		if err := windows.TerminateProcess(h.handle, forcedShutdownExitCode); err == nil {
			return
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

// isNoSuchProcessErr is always false on Windows: the text comes from a Unix
// kill racing a reap, and a server's own message must not hide a failure.
func isNoSuchProcessErr(error) bool { return false }

// isShutdownExitStatus reports whether an exit error carries the holder's
// forced-termination exit status.
func isShutdownExitStatus(exitErr *exec.ExitError) bool {
	status, ok := exitErr.Sys().(syscall.WaitStatus)
	return ok && status.ExitCode == forcedShutdownExitCode
}

// release closes the Job Object and the holder's own process handle. Closing
// the job terminates any process left after the SDK's close path; with no job
// the holder terminates the direct process through its handle first, because
// the SDK's close can return early on an I/O error and nothing else would stop
// the server. That termination is best-effort: an already exited process
// rejects it. release is idempotent and serialized with attach and kill.
func (h *windowsProcessTree) release() {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.closed {
		return
	}
	h.closed = true
	switch {
	case h.tree != nil:
		if err := h.tree.Close(); err != nil {
			slog.Warn("mcp server: release process tree failed", "error", err)
		}
		h.tree = nil
	case h.handle != 0:
		_ = windows.TerminateProcess(h.handle, forcedShutdownExitCode) // an exited process rejects it
	case h.cmd != nil && h.cmd.Process != nil:
		_ = h.cmd.Process.Kill()
	}
	if h.handle != 0 {
		if err := windows.CloseHandle(h.handle); err != nil {
			slog.Warn("mcp server: close direct process handle failed", "error", err)
		}
		h.handle = 0
	}
}
