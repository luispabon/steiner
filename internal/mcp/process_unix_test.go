//go:build unix

package mcp

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"syscall"
	"testing"
	"time"
)

// processAlive reports whether a process with the given pid still exists.
func processAlive(pid int) bool {
	return !errors.Is(syscall.Kill(pid, 0), syscall.ESRCH)
}

// TestIsExpectedShutdownErrSignalKilled proves a real SIGKILLed server reaps as
// "signal: killed" and stays an expected shutdown, bare and wrapped, exercising
// the Unix text check with a real exit error rather than a literal string.
func TestIsExpectedShutdownErrSignalKilled(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "sleep", "60")
	if err := cmd.Start(); err != nil {
		t.Fatalf("start sleep: %v", err)
	}
	if err := cmd.Process.Signal(syscall.SIGKILL); err != nil {
		t.Fatalf("kill sleep: %v", err)
	}
	err := cmd.Wait()
	var exitErr *exec.ExitError
	if !errors.As(err, &exitErr) {
		t.Fatalf("wait after SIGKILL: %v, want an exit error", err)
	}
	if !isExpectedShutdownErr(err) {
		t.Errorf("isExpectedShutdownErr(%v) = false, want true", err)
	}
	if wrapped := fmt.Errorf("close: %w", err); !isExpectedShutdownErr(wrapped) {
		t.Errorf("isExpectedShutdownErr(%v) = false, want true", wrapped)
	}
}
