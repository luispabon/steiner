//go:build windows

package mcp

import (
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/sys/windows"
)

// releaseRecorder records every command release and its key.
type releaseRecorder struct {
	mu   sync.Mutex
	cmds []*exec.Cmd
}

func (r *releaseRecorder) record(cmd *exec.Cmd) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.cmds = append(r.cmds, cmd)
}

func (r *releaseRecorder) count() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.cmds)
}

func (r *releaseRecorder) keys() []*exec.Cmd {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]*exec.Cmd(nil), r.cmds...)
}

// windowsStdioSpec returns a tree-helper spec that records the pids it spawns
// into record.
func windowsStdioSpec(t *testing.T, record, mode string) ServerSpec {
	t.Helper()
	return ServerSpec{
		Name:    "stdio",
		Command: treeTestExecutable(t),
		Args:    []string{"-test.run=^TestMCPTreeHelperProcess$"},
		Env:     map[string]string{treeHelperEnv: mode, treeHelperRecordEnv: record},
	}
}

// shortenStdioShutdownGrace shortens the close grace for one test. Tests that
// touch it must not run in parallel.
func shortenStdioShutdownGrace(t *testing.T, d time.Duration) {
	t.Helper()
	previous := stdioShutdownGrace
	stdioShutdownGrace = d
	t.Cleanup(func() { stdioShutdownGrace = previous })
}

// TestWindowsStdioTransportFailedStartReleasesOnce proves a pipe-setup or Start
// failure closes what it acquired and releases the command once, keyed by the
// command the wrap returned, and that the caller's deferred release cannot
// release a second time.
func TestWindowsStdioTransportFailedStartReleasesOnce(t *testing.T) {
	t.Run("pipe setup failure", func(t *testing.T) {
		var wrapped *exec.Cmd
		var releases releaseRecorder
		wrap := func(c *exec.Cmd) (*exec.Cmd, error) {
			wrapped = &exec.Cmd{Path: c.Path, Args: c.Args, Env: c.Env, Stderr: c.Stderr, Stdout: io.Discard}
			return wrapped, nil
		}
		transport, cmd, releaseCommand, err := newStdioTransport(context.Background(), ServerSpec{Command: "cmd.exe", Args: []string{"/c", "exit 0"}}, wrap, releases.record, io.Discard)
		if err != nil {
			t.Fatalf("newStdioTransport: %v", err)
		}
		if _, err := transport.Connect(context.Background()); err == nil {
			t.Fatal("Connect with an already-set Stdout succeeded")
		}
		if got := releases.count(); got != 1 {
			t.Fatalf("release called %d times, want 1", got)
		}
		if keys := releases.keys(); keys[0] != wrapped {
			t.Errorf("release key %p = the rebuilt execution command, want the wrapped command %p", keys[0], wrapped)
		}
		if cmd.Process != nil {
			t.Error("pipe setup failure left a started process")
		}
		releaseCommand() // the caller's deferred release after a failed Connect
		if got := releases.count(); got != 1 {
			t.Errorf("release called %d times after the caller's deferred call, want 1", got)
		}
	})

	t.Run("start failure", func(t *testing.T) {
		missing := filepath.Join(t.TempDir(), "missing-mcp-server.exe")
		var wrapped *exec.Cmd
		var releases releaseRecorder
		wrap := func(c *exec.Cmd) (*exec.Cmd, error) {
			wrapped = &exec.Cmd{Path: missing, Args: []string{missing}, Env: c.Env, Stderr: c.Stderr}
			return wrapped, nil
		}
		transport, cmd, releaseCommand, err := newStdioTransport(context.Background(), ServerSpec{Command: "cmd.exe"}, wrap, releases.record, io.Discard)
		if err != nil {
			t.Fatalf("newStdioTransport: %v", err)
		}
		if _, err := transport.Connect(context.Background()); err == nil {
			t.Fatal("Connect to a missing executable succeeded")
		}
		if got := releases.count(); got != 1 {
			t.Fatalf("release called %d times, want 1", got)
		}
		if keys := releases.keys(); keys[0] != wrapped {
			t.Errorf("release key %p = the rebuilt execution command, want the wrapped command %p", keys[0], wrapped)
		}
		if cmd.Process != nil {
			t.Error("failed Start left a process")
		}
		releaseCommand()
		if got := releases.count(); got != 1 {
			t.Errorf("release called %d times after the caller's deferred call, want 1", got)
		}
	})

	t.Run("abandon before connect", func(t *testing.T) {
		var releases releaseRecorder
		record := filepath.Join(t.TempDir(), "pids.txt")
		transport, cmd, releaseCommand, err := newStdioTransport(context.Background(), windowsStdioSpec(t, record, treeHelperServer), nil, releases.record, io.Discard)
		if err != nil {
			t.Fatalf("newStdioTransport: %v", err)
		}
		abandonAcquiredConnection(transport) // nothing acquired yet: a no-op
		if cmd.Process != nil {
			t.Error("abandon before Connect started a process")
		}
		if got := releases.count(); got != 0 {
			t.Errorf("release called %d times before Connect, want 0", got)
		}
		releaseCommand() // the caller's deferred release is the only one
		if got := releases.count(); got != 1 {
			t.Errorf("release called %d times, want 1", got)
		}
	})
}

// TestWindowsStdioTransportReleasesOnlyAfterWait proves a live server keeps the
// command's resources: the caller's deferred release is a no-op once the
// transport owns the process, and the release runs exactly once after the sole
// Wait reaps it.
func TestWindowsStdioTransportReleasesOnlyAfterWait(t *testing.T) {
	record := filepath.Join(t.TempDir(), "pids.txt")
	var releases releaseRecorder
	transport, cmd, releaseCommand, err := newStdioTransport(context.Background(), windowsStdioSpec(t, record, treeHelperServer), nil, releases.record, io.Discard)
	if err != nil {
		t.Fatalf("newStdioTransport: %v", err)
	}
	conn, err := transport.Connect(context.Background())
	if err != nil {
		t.Fatalf("Connect: %v", err)
	}
	handle := treeOpenHandle(t, cmd.Process.Pid)
	defer func() { _ = windows.CloseHandle(handle) }()

	releaseCommand() // the caller's deferred release must not release a live server
	if got := releases.count(); got != 0 {
		t.Fatalf("release called %d times while the server was live, want 0", got)
	}
	if err := conn.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if got := releases.count(); got != 1 {
		t.Errorf("release called %d times after Close, want 1", got)
	}
	treeWaitExited(t, handle)
}

// TestWindowsStdioTransportClose covers a normal close, concurrent closes, and
// a close that has to terminate a server which ignores stdin EOF. Every case
// must release exactly once, after the sole Wait.
func TestWindowsStdioTransportClose(t *testing.T) {
	t.Run("normal close", func(t *testing.T) {
		record := filepath.Join(t.TempDir(), "pids.txt")
		var releases releaseRecorder
		transport, cmd, _, err := newStdioTransport(context.Background(), windowsStdioSpec(t, record, treeHelperServer), nil, releases.record, io.Discard)
		if err != nil {
			t.Fatalf("newStdioTransport: %v", err)
		}
		conn, err := transport.Connect(context.Background())
		if err != nil {
			t.Fatalf("Connect: %v", err)
		}
		handle := treeOpenHandle(t, cmd.Process.Pid)
		defer func() { _ = windows.CloseHandle(handle) }()

		if err := conn.Close(); err != nil {
			t.Fatalf("Close: %v", err)
		}
		if err := conn.Close(); err != nil {
			t.Errorf("repeated Close: %v, want the first result", err)
		}
		if got := releases.count(); got != 1 {
			t.Errorf("release called %d times, want 1", got)
		}
		treeWaitExited(t, handle)
	})

	t.Run("concurrent close", func(t *testing.T) {
		record := filepath.Join(t.TempDir(), "pids.txt")
		var releases releaseRecorder
		transport, cmd, _, err := newStdioTransport(context.Background(), windowsStdioSpec(t, record, treeHelperServer), nil, releases.record, io.Discard)
		if err != nil {
			t.Fatalf("newStdioTransport: %v", err)
		}
		conn, err := transport.Connect(context.Background())
		if err != nil {
			t.Fatalf("Connect: %v", err)
		}
		handle := treeOpenHandle(t, cmd.Process.Pid)
		defer func() { _ = windows.CloseHandle(handle) }()

		const callers = 8
		errs := make([]error, callers)
		start := make(chan struct{})
		var wg sync.WaitGroup
		for i := range errs {
			wg.Add(1)
			go func(i int) {
				defer wg.Done()
				<-start
				errs[i] = conn.Close()
			}(i)
		}
		close(start)
		wg.Wait()

		for i, err := range errs {
			if err != errs[0] { //nolint:errorlint // the same stored result is expected
				t.Errorf("close caller %d returned %v, want caller 0's %v", i, err, errs[0])
			}
		}
		if got := releases.count(); got != 1 {
			t.Errorf("release called %d times after %d concurrent closes, want 1", got, callers)
		}
		treeWaitExited(t, handle)
	})

	t.Run("forced close terminates the tree", func(t *testing.T) {
		shortenStdioShutdownGrace(t, 200*time.Millisecond)
		record := filepath.Join(t.TempDir(), "pids.txt")
		var releases releaseRecorder
		transport, cmd, _, err := newStdioTransport(context.Background(), windowsStdioSpec(t, record, treeHelperGrandchild), nil, releases.record, io.Discard)
		if err != nil {
			t.Fatalf("newStdioTransport: %v", err)
		}
		conn, err := transport.Connect(context.Background())
		if err != nil {
			t.Fatalf("Connect: %v", err)
		}
		handle := treeOpenHandle(t, cmd.Process.Pid)
		defer func() { _ = windows.CloseHandle(handle) }()

		begin := time.Now()
		err = conn.Close()
		if elapsed := time.Since(begin); elapsed > 5*time.Second {
			t.Errorf("Close took %v, want the bounded grace plus a prompt termination", elapsed)
		}
		var exitErr *exec.ExitError
		if !errors.As(err, &exitErr) {
			t.Fatalf("Close of a server that ignores stdin EOF = %v, want its exit status", err)
		}
		if !isExpectedShutdownErr(err) {
			t.Errorf("forced-close exit %v is not treated as an expected shutdown", err)
		}
		if got := releases.count(); got != 1 {
			t.Errorf("release called %d times, want 1", got)
		}
		treeWaitExited(t, handle)
	})
}

// TestWindowsStdioConnectFailuresReapAndRelease covers the connect errors after
// a successful Start: a handshake deadline and an unsupported negotiated
// protocol version, which the SDK reports without closing the connection.
func TestWindowsStdioConnectFailuresReapAndRelease(t *testing.T) {
	t.Run("handshake deadline", func(t *testing.T) {
		record := filepath.Join(t.TempDir(), "pids.txt")
		var releases releaseRecorder
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_, err := ConnectSession(ctx, windowsStdioSpec(t, record, treeHelperStall), nil, SessionOptions{
			Release: releases.record,
			Stderr:  io.Discard,
			Timeout: 5 * time.Second,
		})
		if err == nil {
			t.Fatal("ConnectSession succeeded, want a handshake timeout")
		}
		if got := releases.count(); got != 1 {
			t.Fatalf("release called %d times, want 1", got)
		}
		windowsTreeWaitRecordedExited(t, record)
	})

	t.Run("unsupported protocol version", func(t *testing.T) {
		record := filepath.Join(t.TempDir(), "pids.txt")
		var releases releaseRecorder
		_, err := ConnectSession(context.Background(), windowsStdioSpec(t, record, treeHelperProtoMismatch), nil, SessionOptions{
			Release: releases.record,
			Stderr:  io.Discard,
			Timeout: 10 * time.Second,
		})
		if err == nil {
			t.Fatal("ConnectSession accepted an unsupported protocol version")
		}
		if !strings.Contains(err.Error(), "unsupported protocol version") {
			t.Errorf("ConnectSession error %q does not name the protocol version", err)
		}
		if got := releases.count(); got != 1 {
			t.Fatalf("release called %d times, want 1", got)
		}
		windowsTreeWaitRecordedExited(t, record)
	})
}

// TestWindowsStdioReconnectHandshakeFailure proves a reconnect that fails its
// handshake still reaps the respawned process, releases it once, and leaves no
// grandchild behind, while the connected session kept its release until the
// server exited.
func TestWindowsStdioReconnectHandshakeFailure(t *testing.T) {
	record := filepath.Join(t.TempDir(), "pids.txt")
	var releases releaseRecorder
	sess, err := ConnectSession(context.Background(), windowsStdioSpec(t, record, treeHelperHandshakeOnce), nil, SessionOptions{
		Release: releases.record,
		Stderr:  io.Discard,
		Timeout: 10 * time.Second,
	})
	if err != nil {
		t.Fatalf("ConnectSession: %v", err)
	}
	if got := releases.count(); got != 0 {
		t.Fatalf("release called %d times while the server was live, want 0", got)
	}

	if _, err := sess.Call(context.Background(), "die", nil); err == nil {
		t.Fatal("die call returned a nil error")
	}
	// The initial process exits on die, and every reconnect attempt respawns one
	// that fails its handshake.
	want := 1 + maxReconnectAttempts
	deadline := time.Now().Add(30 * time.Second)
	for releases.count() < want && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	if got := releases.count(); got != want {
		t.Errorf("release called %d times, want %d (initial plus %d failed reconnects)", got, want, maxReconnectAttempts)
	}
	if err := sess.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if got := releases.count(); got != want {
		t.Errorf("release called %d times after Close, want %d", got, want)
	}
	windowsTreeWaitRecordedExited(t, record)
}

// windowsTreeWaitRecordedExited polls every pid the helper recorded until all
// have exited, so a process that escaped the Job Object fails the test.
func windowsTreeWaitRecordedExited(t *testing.T, record string) {
	t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	for {
		var pids []int
		if data, err := os.ReadFile(record); err == nil {
			for _, line := range strings.Split(string(data), "\n") {
				_, pidStr, ok := strings.Cut(strings.TrimSpace(line), "=")
				if !ok {
					continue
				}
				pid, err := strconv.Atoi(pidStr)
				if err != nil {
					continue
				}
				pids = append(pids, pid)
			}
		}
		alive := 0
		for _, pid := range pids {
			if processAlive(pid) {
				alive++
			}
		}
		if len(pids) > 0 && alive == 0 {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("recorded %d pids, %d still alive", len(pids), alive)
		}
		time.Sleep(20 * time.Millisecond)
	}
}
