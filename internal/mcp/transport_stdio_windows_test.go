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
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/sys/windows"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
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

// identityWrap is the smallest wrapper: it passes the server's env through and
// returns the command unchanged, which is what pairs with a release callback to
// select the Windows process owner.
func identityWrap(c *exec.Cmd, extraEnv []string) (*exec.Cmd, error) {
	c.Env = append(c.Env, extraEnv...)
	return c, nil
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

// TestWindowsStdioTransportSelection proves the local owner is selected only when
// the stdio path pairs a wrapper with a release callback. Every other path keeps
// the SDK's CommandTransport ownership, so the release still runs as Connect
// returns, exactly as it does on other platforms.
func TestWindowsStdioTransportSelection(t *testing.T) {
	record := filepath.Join(t.TempDir(), "pids.txt")

	t.Run("wrapper and release own the process", func(t *testing.T) {
		var releases releaseRecorder
		transport, _, releaseCommand, err := newStdioTransport(context.Background(), windowsStdioSpec(t, record, treeHelperServer), identityWrap, releases.record, io.Discard)
		if err != nil {
			t.Fatalf("newStdioTransport: %v", err)
		}
		if _, ok := transport.(*windowsStdioTransport); !ok {
			t.Fatalf("transport = %T, want the Windows process owner", transport)
		}
		conn, err := transport.Connect(context.Background())
		if err != nil {
			t.Fatalf("Connect: %v", err)
		}
		releaseCommand() // the caller's deferred release must not release a live server
		if got := releases.count(); got != 0 {
			t.Errorf("release called %d times while the server was live, want 0", got)
		}
		if err := conn.Close(); err != nil {
			t.Fatalf("Close: %v", err)
		}
		if got := releases.count(); got != 1 {
			t.Errorf("release called %d times after Close, want 1", got)
		}
	})

	t.Run("no wrapper keeps SDK ownership", func(t *testing.T) {
		var releases releaseRecorder
		transport, _, _, err := newStdioTransport(context.Background(), windowsStdioSpec(t, record, treeHelperServer), nil, releases.record, io.Discard)
		if err != nil {
			t.Fatalf("newStdioTransport: %v", err)
		}
		if _, ok := transport.(*releaseTransport); !ok {
			t.Fatalf("transport = %T, want the SDK-owned transport", transport)
		}
		conn, err := transport.Connect(context.Background())
		if err != nil {
			t.Fatalf("Connect: %v", err)
		}
		if got := releases.count(); got != 1 {
			t.Errorf("release called %d times as Connect returned, want 1", got)
		}
		if err := conn.Close(); err != nil {
			t.Fatalf("Close: %v", err)
		}
		if got := releases.count(); got != 1 {
			t.Errorf("release called %d times after Close, want 1", got)
		}
	})

	t.Run("no release keeps SDK ownership", func(t *testing.T) {
		transport, _, releaseCommand, err := newStdioTransport(context.Background(), windowsStdioSpec(t, record, treeHelperServer), identityWrap, nil, io.Discard)
		if err != nil {
			t.Fatalf("newStdioTransport: %v", err)
		}
		if _, ok := transport.(*releaseTransport); !ok {
			t.Fatalf("transport = %T, want the SDK-owned transport", transport)
		}
		conn, err := transport.Connect(context.Background())
		if err != nil {
			t.Fatalf("Connect: %v", err)
		}
		if err := conn.Close(); err != nil {
			t.Fatalf("Close: %v", err)
		}
		releaseCommand() // a nil release stays a no-op
	})
}

// TestWindowsStdioTransportFailedStart releases once proves a pipe-setup or Start
// failure closes what it acquired and releases the command once, keyed by the
// command the wrap returned, and that the caller's deferred release cannot
// release a second time.
func TestWindowsStdioTransportFailedStartReleasesOnce(t *testing.T) {
	t.Run("stdin pipe failure", func(t *testing.T) {
		var wrapped *exec.Cmd
		var releases releaseRecorder
		wrap := func(c *exec.Cmd, extraEnv []string) (*exec.Cmd, error) {
			// StdinPipe rejects a command whose Stdin is already set, which is the
			// first pipe the owner can fail to acquire.
			wrapped = &exec.Cmd{Path: c.Path, Args: c.Args, Env: append(c.Env, extraEnv...), Stderr: c.Stderr, Stdin: strings.NewReader("")}
			return wrapped, nil
		}
		transport, cmd, releaseCommand, err := newStdioTransport(context.Background(), ServerSpec{Command: "cmd.exe", Args: []string{"/c", "exit 0"}}, wrap, releases.record, io.Discard)
		if err != nil {
			t.Fatalf("newStdioTransport: %v", err)
		}
		if _, ok := transport.(*windowsStdioTransport); !ok {
			t.Fatalf("transport = %T, want the Windows process owner", transport)
		}
		if _, err := transport.Connect(context.Background()); err == nil {
			t.Fatal("Connect with an already-set Stdin succeeded")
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
		wrap := func(c *exec.Cmd, extraEnv []string) (*exec.Cmd, error) {
			wrapped = &exec.Cmd{Path: missing, Args: []string{missing}, Env: append(c.Env, extraEnv...), Stderr: c.Stderr}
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
		transport, cmd, releaseCommand, err := newStdioTransport(context.Background(), windowsStdioSpec(t, filepath.Join(t.TempDir(), "pids.txt"), treeHelperServer), identityWrap, releases.record, io.Discard)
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
	var releases releaseRecorder
	transport, cmd, releaseCommand, err := newStdioTransport(context.Background(), windowsStdioSpec(t, filepath.Join(t.TempDir(), "pids.txt"), treeHelperServer), identityWrap, releases.record, io.Discard)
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

// TestWindowsStdioTransportFinalLineAfterExit proves the owner's stdout pipe
// survives the exit: a server that writes one NDJSON line and exits leaves that
// line decodable through the SDK connection once the sole Wait has completed, so
// a final response is never cut off by reaping the process.
func TestWindowsStdioTransportFinalLineAfterExit(t *testing.T) {
	var releases releaseRecorder
	transport, _, _, err := newStdioTransport(context.Background(), windowsStdioSpec(t, filepath.Join(t.TempDir(), "pids.txt"), treeHelperFinalLine), identityWrap, releases.record, io.Discard)
	if err != nil {
		t.Fatalf("newStdioTransport: %v", err)
	}
	owning, ok := transport.(*windowsStdioTransport)
	if !ok {
		t.Fatalf("transport = %T, want the Windows process owner", transport)
	}
	conn, err := owning.Connect(context.Background())
	if err != nil {
		t.Fatalf("Connect: %v", err)
	}
	owning.mu.Lock()
	process := owning.conn
	owning.mu.Unlock()
	if process == nil {
		t.Fatal("transport kept no connection")
	}

	select {
	case <-process.proc.done:
	case <-time.After(15 * time.Second):
		t.Fatal("the process owner did not finish its sole Wait")
	}
	if got := releases.count(); got != 1 {
		t.Fatalf("release called %d times after the sole Wait, want 1", got)
	}

	// The server is gone; its last line must still decode through the SDK.
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	msg, err := conn.Read(ctx)
	if err != nil {
		t.Fatalf("read the final line after the sole Wait: %v", err)
	}
	req, ok := msg.(*jsonrpc.Request)
	if !ok {
		t.Fatalf("final message = %T, want a JSON-RPC request", msg)
	}
	if req.Method != "notifications/final" {
		t.Errorf("final method = %q, want notifications/final", req.Method)
	}
	if err := conn.Close(); err != nil && !isExpectedShutdownErr(err) {
		t.Errorf("Close after the exit: %v", err)
	}
}

// TestWindowsStdioTransportClose covers a normal close, concurrent closes, and a
// close that has to terminate a server which ignores stdin EOF. Every case must
// release exactly once, after the sole Wait.
func TestWindowsStdioTransportClose(t *testing.T) {
	t.Run("normal close", func(t *testing.T) {
		var releases releaseRecorder
		transport, cmd, _, err := newStdioTransport(context.Background(), windowsStdioSpec(t, filepath.Join(t.TempDir(), "pids.txt"), treeHelperServer), identityWrap, releases.record, io.Discard)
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
		var releases releaseRecorder
		transport, cmd, _, err := newStdioTransport(context.Background(), windowsStdioSpec(t, filepath.Join(t.TempDir(), "pids.txt"), treeHelperServer), identityWrap, releases.record, io.Discard)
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
		var releases releaseRecorder
		transport, cmd, _, err := newStdioTransport(context.Background(), windowsStdioSpec(t, filepath.Join(t.TempDir(), "pids.txt"), treeHelperGrandchild), identityWrap, releases.record, io.Discard)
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

// gatedProcessWait is a process's sole Wait that reports when it started and
// blocks until the test lets it finish, standing in for a server that ignores
// termination.
type gatedProcessWait struct {
	mu      sync.Mutex
	calls   int
	started chan struct{}
	finish  chan struct{}
	once    sync.Once
}

func newGatedProcessWait() *gatedProcessWait {
	return &gatedProcessWait{started: make(chan struct{}), finish: make(chan struct{})}
}

func (w *gatedProcessWait) wait() error {
	w.mu.Lock()
	w.calls++
	w.mu.Unlock()
	w.once.Do(func() { close(w.started) })
	<-w.finish
	return errors.New("fake server exit")
}

func (w *gatedProcessWait) count() int {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.calls
}

// recordingTreeHolder records the tree lifecycle and stamps its kill time
// without terminating anything: the gated Wait ignores the kill so both grace
// periods have to expire.
type recordingTreeHolder struct {
	mu       sync.Mutex
	kills    int
	killAt   time.Time
	releases int
}

func (h *recordingTreeHolder) attach(*exec.Cmd) {}

func (h *recordingTreeHolder) kill(*exec.Cmd) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.kills++
	h.killAt = time.Now()
}

func (h *recordingTreeHolder) release() {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.releases++
}

func (h *recordingTreeHolder) counts() (kills, releases int) {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.kills, h.releases
}

func (h *recordingTreeHolder) killedAt() time.Time {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.killAt
}

// countingPipe is a fake process pipe that records its Close calls.
type countingPipe struct {
	mu     sync.Mutex
	closes int
}

func (*countingPipe) Read([]byte) (int, error)    { return 0, io.EOF }
func (*countingPipe) Write(b []byte) (int, error) { return len(b), nil }

func (p *countingPipe) Close() error {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.closes++
	return nil
}

func (p *countingPipe) closeCount() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.closes
}

// TestWindowsStdioProcessCloseTimeoutKeepsWait proves a Close that expires both
// grace periods returns the timeout and closes stdout, while the process tree
// and the command's release stay with the sole Wait: they run only once the
// gated Wait completes, and the caller's deferred release is already a no-op.
func TestWindowsStdioProcessCloseTimeoutKeepsWait(t *testing.T) {
	const grace = 20 * time.Millisecond
	shortenStdioShutdownGrace(t, grace)

	stdin := &countingPipe{}
	stdout := &countingPipe{}
	tree := &recordingTreeHolder{}
	var released atomic.Int32
	wrapped := &exec.Cmd{Path: `C:\fake\mcp-server.exe`}
	release := newCommandRelease(func(*exec.Cmd) { released.Add(1) }, wrapped)
	// Connect claims the release for the process owner, so the caller's deferred
	// call must not release the command while the server is live.
	release.claim()
	release.release()
	if got := released.Load(); got != 0 {
		t.Fatalf("the caller's deferred release ran %d times after the claim, want 0", got)
	}

	wait := newGatedProcessWait()
	proc := &windowsStdioProcess{
		cmd:         wrapped,
		stdin:       stdin,
		stdout:      stdout,
		tree:        tree,
		release:     release,
		done:        make(chan struct{}),
		waitProcess: wait.wait,
	}
	conn := &windowsStdioConnection{proc: proc}
	go proc.wait()
	select {
	case <-wait.started:
	case <-time.After(5 * time.Second):
		t.Fatal("the sole Wait never started")
	}

	// begin is taken before Close is entered, so both elapsed checks below are
	// conservative lower bounds; no upper bound can flake on a loaded host.
	begin := time.Now()
	closed := make(chan error, 1)
	go func() { closed <- conn.Close() }()
	var closeErr error
	select {
	case closeErr = <-closed:
	case <-time.After(5 * time.Second):
		t.Fatalf("Close did not return after both %s grace periods", grace)
	}
	closedAt := time.Now()
	if closeErr == nil {
		t.Fatal("Close of a process that ignores termination returned nil")
	}
	if want := "did not exit within"; !strings.Contains(closeErr.Error(), want) {
		t.Errorf("Close error %q does not report the %q timeout", closeErr, want)
	}
	if got := stdout.closeCount(); got != 1 {
		t.Errorf("stdout closed %d times after the timeout, want 1", got)
	}
	if kills, releasesCount := tree.counts(); kills != 1 || releasesCount != 0 {
		t.Errorf("tree killed %d and released %d times after the timeout, want 1 and 0", kills, releasesCount)
	}
	killAt := tree.killedAt()
	if killAt.IsZero() {
		t.Fatal("the tree holder never recorded a kill time")
	}
	// A skipped first grace would kill early; a skipped second grace would time
	// out early. Both minimums use monotonic time from the fake's own stamp.
	if elapsed := killAt.Sub(begin); elapsed < grace {
		t.Errorf("tree killed after %v, want at least the first %s grace", elapsed, grace)
	}
	if elapsed := closedAt.Sub(killAt); elapsed < grace {
		t.Errorf("Close gave up %v after the tree kill, want at least the second %s grace", elapsed, grace)
	}
	if got := released.Load(); got != 0 {
		t.Errorf("release ran %d times before the sole Wait completed, want 0", got)
	}

	close(wait.finish)
	select {
	case <-proc.done:
	case <-time.After(5 * time.Second):
		t.Fatal("the sole Wait did not finish after the test released it")
	}
	if got := wait.count(); got != 1 {
		t.Errorf("Wait ran %d times, want 1", got)
	}
	if kills, releasesCount := tree.counts(); kills != 1 || releasesCount != 1 {
		t.Errorf("tree killed %d and released %d times after the Wait, want 1 and 1", kills, releasesCount)
	}
	if got := released.Load(); got != 1 {
		t.Errorf("release ran %d times after the Wait, want 1", got)
	}

	if again := conn.Close(); !errors.Is(again, closeErr) {
		t.Errorf("repeated Close returned %v, want the first result %v", again, closeErr)
	}
	if got := wait.count(); got != 1 {
		t.Errorf("Wait ran %d times after a repeated Close, want 1", got)
	}
	if kills, releasesCount := tree.counts(); kills != 1 || releasesCount != 1 {
		t.Errorf("tree killed %d and released %d times after a repeated Close, want 1 and 1", kills, releasesCount)
	}
	if got := released.Load(); got != 1 {
		t.Errorf("release ran %d times after a repeated Close, want 1", got)
	}
	if got := stdout.closeCount(); got != 1 {
		t.Errorf("stdout closed %d times after a repeated Close, want 1", got)
	}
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
		_, err := ConnectSession(ctx, windowsStdioSpec(t, record, treeHelperStall), identityWrap, SessionOptions{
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
		_, err := ConnectSession(context.Background(), windowsStdioSpec(t, record, treeHelperProtoMismatch), identityWrap, SessionOptions{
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
	sess, err := ConnectSession(context.Background(), windowsStdioSpec(t, record, treeHelperHandshakeOnce), identityWrap, SessionOptions{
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
