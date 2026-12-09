//go:build unix

package mcp

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"syscall"
	"testing"
	"time"
)

// processAlive reports whether a process with the given pid still exists.
func processAlive(pid int) bool {
	return !errors.Is(syscall.Kill(pid, 0), syscall.ESRCH)
}

// TestIsExpectedShutdownErrSignalKilled pins the Unix exit-status veto with real
// killed processes: SIGKILL is an expected shutdown whether bare, wrapped, or
// behind a custom Is or As that would otherwise claim it, while any other signal
// surfaces whatever a wrapper's marker says.
func TestIsExpectedShutdownErrSignalKilled(t *testing.T) {
	sigkill := signalExitErr(t, syscall.SIGKILL)
	sigterm := signalExitErr(t, syscall.SIGTERM)
	for _, tc := range []struct {
		name string
		err  error
		want bool
	}{
		{name: "bare SIGKILL", err: sigkill, want: true},
		{name: "wrapped SIGKILL", err: fmt.Errorf("close: %w", sigkill), want: true},
		{name: "custom Is over SIGKILL", err: isEOFWrapper{cause: sigkill}, want: true},
		{name: "As adapter over SIGKILL", err: exitAsAdapter{exit: sigkill, cause: io.EOF}, want: true},
		{name: "killed text over SIGTERM", err: fmt.Errorf("signal: killed: %w", sigterm), want: false},
		{name: "custom Is over SIGTERM", err: isEOFWrapper{cause: sigterm}, want: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := isExpectedShutdownErr(tc.err); got != tc.want {
				t.Errorf("isExpectedShutdownErr(%v) = %v, want %v", tc.err, got, tc.want)
			}
		})
	}
}

// TestIsExpectedShutdownErrNoSuchProcess pins the Unix-only "no such process"
// match: exec reports a Cancel that lost the race to the reap through this text,
// so the shutdown filter accepts it unless another join branch fails.
func TestIsExpectedShutdownErrNoSuchProcess(t *testing.T) {
	noSuchProcess := errors.New("no such process")
	for _, tc := range []struct {
		name string
		err  error
		want bool
	}{
		{name: "ESRCH", err: syscall.ESRCH, want: true},
		{name: "text", err: noSuchProcess, want: true},
		{name: "wrapped text", err: fmt.Errorf("exec: canceling Cmd: %w", noSuchProcess), want: true},
		{name: "text joined with a failure", err: errors.Join(noSuchProcess, errors.New("write failed")), want: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := isExpectedShutdownErr(tc.err); got != tc.want {
				t.Errorf("isExpectedShutdownErr(%v) = %v, want %v", tc.err, got, tc.want)
			}
		})
	}
}

// signalExitErr starts a sleeping child, signals it, and returns its exit error.
func signalExitErr(t *testing.T, sig syscall.Signal) *exec.ExitError {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "sleep", "60")
	if err := cmd.Start(); err != nil {
		t.Fatalf("start sleep: %v", err)
	}
	if err := cmd.Process.Signal(sig); err != nil {
		t.Fatalf("signal sleep with %v: %v", sig, err)
	}
	var exitErr *exec.ExitError
	if err := cmd.Wait(); !errors.As(err, &exitErr) {
		t.Fatalf("wait after %v: %v, want an exit error", sig, err)
	}
	return exitErr
}
