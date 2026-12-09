//go:build unix

package main

import (
	"errors"
	"syscall"
	"testing"
	"time"

	"github.com/luispabon/steiner/internal/output"
)

// TestCloseRuntimeTerminatesLSPServers proves closeRuntime invokes the LSP
// manager's Close: after teardown a connected server process no longer exists.
func TestCloseRuntimeTerminatesLSPServers(t *testing.T) {
	t.Parallel()
	cacheDir := t.TempDir()
	workDir := t.TempDir()
	mgr, pid := lspFixtureManagerWithPID(t, cacheDir, workDir)

	// Sanity: before closeRuntime, the server process is alive. We verify this by
	// attempting to send signal 0 (a no-op that only tests if the process exists).
	// If this fails, the server is already gone and the test is not meaningful.
	if err := syscall.Kill(pid, 0); err != nil {
		t.Fatalf("server process %d not alive before closeRuntime: %v", pid, err)
	}

	rt := cliRuntime{
		lspManager: mgr,
		events:     output.NoopSink{},
	}
	closeRuntime(&rt)

	// After closeRuntime, poll for the process to exit. The manager's Close()
	// should have terminated the underlying process. Signalling a dead process
	// returns "no such process" error (ESRCH); other errors like EPERM indicate
	// the process is still alive.
	const maxAttempts = 50
	const pollInterval = 100 * time.Millisecond
	var lastErr error
	for i := 0; i < maxAttempts; i++ {
		err := syscall.Kill(pid, 0)
		if errors.Is(err, syscall.ESRCH) {
			return // Process is confirmed dead.
		}
		lastErr = err
		time.Sleep(pollInterval)
	}
	t.Fatalf("server process %d still alive after closeRuntime (polled %v, last error: %v)", pid, maxAttempts*pollInterval, lastErr)
}
