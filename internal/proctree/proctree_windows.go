//go:build windows

package proctree

import (
	"errors"
	"fmt"
	"os/exec"
	"runtime"
	"sync"
	"unsafe"

	"golang.org/x/sys/windows"
)

// Tree owns a Windows Job Object containing an attached process and its descendants.
type Tree struct {
	mu     sync.Mutex
	job    windows.Handle
	closed bool
}

// Attach adds a started command's process to a kill-on-close Job Object.
// The caller must not call Wait or Release on cmd.Process until Attach returns,
// and must not do so concurrently with Attach. Attachment is best-effort after
// process start, so descendants may be created before the job assignment.
func Attach(cmd *exec.Cmd) (*Tree, error) {
	if cmd == nil || cmd.Process == nil {
		return nil, errors.New("attach process tree: command has not been started")
	}
	job, err := windows.CreateJobObject(nil, nil)
	if err != nil {
		return nil, fmt.Errorf("create process tree job object: %w", err)
	}
	cleanup := func(cause error) error {
		if closeErr := windows.CloseHandle(job); closeErr != nil {
			return errors.Join(cause, fmt.Errorf("close process tree job object: %w", closeErr))
		}
		return cause
	}
	var limits windows.JOBOBJECT_EXTENDED_LIMIT_INFORMATION
	limits.BasicLimitInformation.LimitFlags = windows.JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE
	if _, err := windows.SetInformationJobObject(job, windows.JobObjectExtendedLimitInformation, uintptr(unsafe.Pointer(&limits)), uint32(unsafe.Sizeof(limits))); err != nil {
		return nil, cleanup(fmt.Errorf("configure process tree job object: %w", err))
	}
	process, err := windows.OpenProcess(windows.PROCESS_SET_QUOTA|windows.PROCESS_TERMINATE, false, uint32(cmd.Process.Pid))
	runtime.KeepAlive(cmd.Process)
	if err != nil {
		return nil, cleanup(fmt.Errorf("open process for tree attachment: %w", err))
	}
	assignErr := windows.AssignProcessToJobObject(job, process)
	closeErr := windows.CloseHandle(process)
	if assignErr != nil {
		cause := fmt.Errorf("attach process to job object: %w", assignErr)
		if closeErr != nil {
			cause = errors.Join(cause, fmt.Errorf("close process handle: %w", closeErr))
		}
		return nil, cleanup(cause)
	}
	if closeErr != nil {
		return nil, cleanup(fmt.Errorf("close process handle: %w", closeErr))
	}
	return &Tree{job: job}, nil
}

// Kill terminates every process in the tree with exit code 1.
// It is a no-op after Close.
func (t *Tree) Kill() error {
	return t.Terminate(1)
}

// Terminate terminates every process in the tree, giving each the given exit
// code. It is a no-op after Close.
func (t *Tree) Terminate(exitCode uint32) error {
	if t == nil {
		return nil
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.closed {
		return nil
	}
	if err := windows.TerminateJobObject(t.job, exitCode); err != nil {
		return fmt.Errorf("terminate process tree: %w", err)
	}
	return nil
}

// Close releases the Job Object handle. Closing it terminates its processes.
func (t *Tree) Close() error {
	if t == nil {
		return nil
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.closed {
		return nil
	}
	t.closed = true
	err := windows.CloseHandle(t.job)
	t.job = 0
	if err != nil {
		return fmt.Errorf("close process tree job object: %w", err)
	}
	return nil
}
