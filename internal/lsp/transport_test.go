package lsp

import (
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"go.lsp.dev/jsonrpc2"
	"go.lsp.dev/protocol"
)

// helperEnv selects the behaviour of the child process spawned by
// TestNewTransportRejectsProcessesThatDoNotSpeakLSP.
const helperEnv = "STEINER_LSP_TEST_HELPER"

// TestLSPHelperProcess is not a test: it is the entry point of the child
// process the transport test spawns, and does nothing in a normal test run.
func TestLSPHelperProcess(t *testing.T) {
	mode := os.Getenv(helperEnv)
	switch mode {
	case "":
	case "exit":
		os.Exit(0)
	case "silent":
		// Never speak LSP, and outlive the test so the transport has to give up
		// on its own and terminate the process.
		time.Sleep(time.Minute)
		os.Exit(1)
	case "lsp":
		// Speak LSP over stdio: accept initialize and exit cleanly.
		runLSPServerHelper()
	default:
		t.Fatalf("unknown helper mode %q", mode)
	}
}

// runLSPServerHelper implements an in-process LSP server for testing.
// It speaks the LSP protocol over stdin/stdout.
func runLSPServerHelper() {
	ctx := context.Background()
	stream := jsonrpc2.NewStream(&readWriteCloser{r: os.Stdin, w: os.Stdout})
	fs := fakeServerForHelper()
	_, serverConn, _ := protocol.NewServer(ctx, fs, stream)
	defer func() { _ = serverConn.Close() }()

	<-fs.exited
}

// fakeServerForHelper creates a minimal LSP server for helper process testing.
func fakeServerForHelper() *fakeServer {
	fs := &fakeServer{exited: make(chan struct{})}
	fs.onExit = func() {
		close(fs.exited)
	}
	return fs
}

// TestNewTransportAbortsInitializeBlockedOnPipe pins that the handshake deadline
// ends a spawn whose initialize request cannot be written: the silent helper never
// reads its stdin, so a payload larger than the pipe buffer blocks the write, and
// aborting the transport is what releases it. EOF on the helper's stderr pipe
// means no writer is left, which a helper that outlives the test would not reach.
func TestNewTransportAbortsInitializeBlockedOnPipe(t *testing.T) {
	t.Parallel()

	stderrR, stderrW, err := os.Pipe()
	if err != nil {
		t.Fatalf("stderr pipe: %v", err)
	}
	t.Cleanup(func() { _ = stderrR.Close() })

	spec := TransportSpec{
		Command: os.Args[0],
		Args:    []string{"-test.run=TestLSPHelperProcess"},
		Env:     append(os.Environ(), helperEnv+"=silent"),
		// Far larger than any pipe buffer, so the write cannot complete while the
		// helper leaves stdin unread.
		InitializationOptions: map[string]any{"padding": strings.Repeat("x", 256*1024)},
		Stderr:                stderrW,
		// Dropping our copy of the write end after Start leaves the child as the
		// only writer, so the read end sees EOF when the child is gone.
		Release: func(*exec.Cmd) { _ = stderrW.Close() },
	}

	handshakeCtx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()

	// The command context kills the helper if an assertion below fails before the
	// abort does, so a leaked test fails rather than leaving it sleeping.
	processCtx, stopProcess := context.WithCancel(context.Background())
	t.Cleanup(stopProcess)

	done := make(chan error, 1)
	go func() {
		_, err := newTransport(handshakeCtx, processCtx, spec)
		done <- err
	}()

	select {
	case err := <-done:
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("newTransport error = %v, want the handshake deadline", err)
		}
	case <-time.After(testTimeout):
		t.Fatal("newTransport did not return after the initialize write blocked")
	}

	terminated := make(chan error, 1)
	go func() {
		_, readErr := stderrR.Read(make([]byte, 1))
		terminated <- readErr
	}()
	select {
	case readErr := <-terminated:
		if !errors.Is(readErr, io.EOF) {
			t.Errorf("stderr read error = %v, want EOF once the helper terminated", readErr)
		}
	case <-time.After(testTimeout):
		t.Fatal("the helper process was still running after the aborted handshake")
	}
}

func TestNewTransportRejectsProcessesThatDoNotSpeakLSP(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		mode string
		// timeout bounds the handshake; a silent server can only be given up on
		// once the deadline passes.
		timeout time.Duration
	}{
		{name: "process exits immediately", mode: "exit", timeout: testTimeout},
		{name: "process never answers initialize", mode: "silent", timeout: 300 * time.Millisecond},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), tt.timeout)
			defer cancel()

			start := time.Now()
			s, err := newTransport(ctx, ctx, TransportSpec{
				Command:  os.Args[0],
				Args:     []string{"-test.run=TestLSPHelperProcess"},
				Env:      append(os.Environ(), helperEnv+"="+tt.mode),
				RootPath: t.TempDir(),
			})
			if err == nil {
				_ = s.Close(ctx)
				t.Fatal("expected the handshake to fail against a process that does not speak LSP")
			}
			// Allow reasonable scheduling margin above the case's own context
			// timeout, rather than the unrelated (and much larger) testTimeout.
			bound := tt.timeout + 500*time.Millisecond
			if elapsed := time.Since(start); elapsed >= bound {
				t.Errorf("newTransport took %v, want it bounded by the context deadline (%v)", elapsed, bound)
			}
		})
	}
}

// releaseRecorder stands in for a wrapper release callback: it records every
// call, the command each call was keyed to, and signals the first call.
type releaseRecorder struct {
	mu       sync.Mutex
	calls    int
	wrongKey int
	released chan struct{}
}

func newReleaseRecorder() *releaseRecorder {
	return &releaseRecorder{released: make(chan struct{}, 1)}
}

// record counts one release of key, noting when the released command is not the
// wrapped one the release is keyed to.
func (r *releaseRecorder) record(key, got *exec.Cmd) {
	r.mu.Lock()
	r.calls++
	if got != key {
		r.wrongKey++
	}
	r.mu.Unlock()
	select {
	case r.released <- struct{}{}:
	default:
	}
}

func (r *releaseRecorder) state() (calls, wrongKey int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.calls, r.wrongKey
}

// await blocks until the wrapper has been released, failing the test if that
// never happens.
func (r *releaseRecorder) await(t *testing.T) {
	t.Helper()
	select {
	case <-r.released:
	case <-time.After(testTimeout):
		t.Fatal("wrapper resources were never released")
	}
}

// checkRelease fails unless the wrapper was released exactly once, keyed to the
// wrapped command rather than the command it was built from.
func (r *releaseRecorder) checkRelease(t *testing.T) {
	t.Helper()
	calls, wrongKey := r.state()
	if calls != 1 || wrongKey != 0 {
		t.Fatalf("wrapper releases = %d (keyed to the wrong command: %d), want exactly 1 keyed to the wrapped command", calls, wrongKey)
	}
}

// newFakeWrapper returns a WrapFn that rebuilds the command the way a sandbox
// wrapper does, and a ReleaseFn keyed to the wrapped command. A non-empty
// launchPath replaces the wrapped command's path, so Start fails.
func newFakeWrapper(rec *releaseRecorder, launchPath string) (WrapFn, ReleaseFn) {
	var mu sync.Mutex
	var wrapped *exec.Cmd
	wrap := func(cmd *exec.Cmd) (*exec.Cmd, error) {
		// Mirror sandbox.WrapCommandMode: a fresh command that copies only
		// Path/Args/Stdin/Stdout/Stderr/Env.
		rebuilt := &exec.Cmd{
			Path:   cmd.Path,
			Args:   cmd.Args,
			Stdin:  cmd.Stdin,
			Stdout: cmd.Stdout,
			Stderr: cmd.Stderr,
			Env:    cmd.Env,
		}
		if launchPath != "" {
			rebuilt.Path = launchPath
		}
		mu.Lock()
		wrapped = rebuilt
		mu.Unlock()
		return rebuilt, nil
	}
	release := func(cmd *exec.Cmd) {
		mu.Lock()
		key := wrapped
		mu.Unlock()
		rec.record(key, cmd)
	}
	return wrap, release
}

// TestNewTransportWrapperReleaseTiming pins when a wrapper's resources are
// released while the server is still running: at Start everywhere except
// Windows, which keeps them for the server and hands them to the Wait owner.
func TestNewTransportWrapperReleaseTiming(t *testing.T) {
	t.Parallel()

	rec := newReleaseRecorder()
	wrap, release := newFakeWrapper(rec, "")

	handshakeCtx, cancelHandshake := context.WithCancel(context.Background())
	defer cancelHandshake()
	processCtx, stopProcess := context.WithCancel(context.Background())
	t.Cleanup(stopProcess)

	done := make(chan error, 1)
	go func() {
		// The silent helper never answers initialize, so the transport stays
		// blocked in the handshake with the server alive.
		_, err := newTransport(handshakeCtx, processCtx, TransportSpec{
			Command: os.Args[0],
			Args:    []string{"-test.run=TestLSPHelperProcess"},
			Env:     append(os.Environ(), helperEnv+"=silent"),
			Wrap:    wrap,
			Release: release,
		})
		done <- err
	}()

	if runtime.GOOS == "windows" {
		// Nothing may be released while the server runs: its wrapper resources
		// belong to it until it exits.
		select {
		case <-rec.released:
			cancelHandshake()
			<-done
			t.Fatal("wrapper resources were released while the server was still running")
		case <-time.After(200 * time.Millisecond):
		}
	} else {
		// Everywhere else the release is Start's, so it lands while the server is
		// still alive and blocked in the handshake.
		rec.await(t)
	}

	cancelHandshake()
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Fatalf("newTransport error = %v, want the cancelled handshake", err)
	}
	if runtime.GOOS == "windows" {
		rec.await(t)
	}
	rec.checkRelease(t)
}

// TestNewTransportFailsClosedOnNilWrapperResult pins that a wrapper returning no
// command fails the spawn: the nil result is never dereferenced, never replaced
// by the original command, and never released.
func TestNewTransportFailsClosedOnNilWrapperResult(t *testing.T) {
	t.Parallel()

	wrap := func(*exec.Cmd) (*exec.Cmd, error) { return nil, nil }
	releaseCalls := 0
	release := func(*exec.Cmd) { releaseCalls++ }

	ctx, cancel := context.WithTimeout(context.Background(), testTimeout)
	defer cancel()

	// The command does not exist, so reaching Start would report a start error;
	// the wrapper error proves no process was created.
	s, err := newTransport(ctx, ctx, TransportSpec{
		Command: filepath.Join(t.TempDir(), "missing-lsp-server"),
		Wrap:    wrap,
		Release: release,
	})
	if err == nil {
		_ = s.Close(ctx)
		t.Fatal("newTransport started a server from a wrapper that returned no command")
	}
	if !strings.Contains(err.Error(), "wrapper returned no command") {
		t.Fatalf("newTransport error = %v, want the nil wrapper result", err)
	}
	if releaseCalls != 0 {
		t.Fatalf("wrapper releases = %d, want none without a wrapped command", releaseCalls)
	}
}

// TestNewTransportReleasesWrapperOnStartFailure pins immediate release when the
// wrapped server cannot be started: no process exists for a Wait owner to reap.
func TestNewTransportReleasesWrapperOnStartFailure(t *testing.T) {
	t.Parallel()

	rec := newReleaseRecorder()
	wrap, release := newFakeWrapper(rec, filepath.Join(t.TempDir(), "missing-lsp-server"))

	ctx, cancel := context.WithTimeout(context.Background(), testTimeout)
	defer cancel()

	_, err := newTransport(ctx, ctx, TransportSpec{
		Command: os.Args[0],
		Args:    []string{"-test.run=TestLSPHelperProcess"},
		Wrap:    wrap,
		Release: release,
	})
	if err == nil {
		t.Fatal("newTransport succeeded with a server path that does not exist")
	}
	rec.checkRelease(t)
}

// TestNewTransportReleasesWrapperOnHandshakeFailure pins one release when the
// server never completes the handshake, across both a server that exits during
// initialize and one that has to be killed at the deadline.
func TestNewTransportReleasesWrapperOnHandshakeFailure(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		mode    string
		timeout time.Duration
	}{
		{name: "server exits before initialize", mode: "exit", timeout: testTimeout},
		{name: "server never answers initialize", mode: "silent", timeout: 300 * time.Millisecond},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			rec := newReleaseRecorder()
			wrap, release := newFakeWrapper(rec, "")

			ctx, cancel := context.WithTimeout(context.Background(), tt.timeout)
			defer cancel()

			_, err := newTransport(ctx, ctx, TransportSpec{
				Command:  os.Args[0],
				Args:     []string{"-test.run=TestLSPHelperProcess"},
				Env:      append(os.Environ(), helperEnv+"="+tt.mode),
				RootPath: t.TempDir(),
				Wrap:     wrap,
				Release:  release,
			})
			if err == nil {
				t.Fatal("expected the handshake to fail")
			}

			rec.await(t)
			rec.checkRelease(t)
		})
	}
}

// TestNewTransportReleasesWrapperOnClose pins the release over a session's whole
// life: already done at Start off Windows, deferred to the Wait owner on Windows,
// and exactly once either way by the time Close returns.
func TestNewTransportReleasesWrapperOnClose(t *testing.T) {
	t.Parallel()

	rec := newReleaseRecorder()
	wrap, release := newFakeWrapper(rec, "")

	ctx, cancel := context.WithTimeout(context.Background(), testTimeout)
	defer cancel()

	s, err := newTransport(ctx, ctx, TransportSpec{
		Command:  os.Args[0],
		Args:     []string{"-test.run=TestLSPHelperProcess"},
		Env:      append(os.Environ(), helperEnv+"=lsp"),
		RootPath: t.TempDir(),
		Wrap:     wrap,
		Release:  release,
	})
	if err != nil {
		t.Fatalf("newTransport: %v", err)
	}

	wantBeforeClose := 1
	if runtime.GOOS == "windows" {
		wantBeforeClose = 0
	}
	if calls, wrongKey := rec.state(); calls != wantBeforeClose || wrongKey != 0 {
		t.Fatalf("wrapper releases before shutdown = %d (keyed to the wrong command: %d), want %d", calls, wrongKey, wantBeforeClose)
	}

	closeCtx, cancelClose := context.WithTimeout(context.Background(), testTimeout)
	defer cancelClose()
	if err := s.Close(closeCtx); err != nil {
		t.Fatalf("close session: %v", err)
	}
	// Close returns once the server has exited, and the Wait owner releases the
	// wrapper before it publishes that exit.
	rec.checkRelease(t)
}
