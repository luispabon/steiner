//go:build windows

package lsp

import (
	"context"
	"os"
	"os/exec"
	"reflect"
	"syscall"
	"testing"
	"time"
)

// TestNewTransportKeepsWrapperResourcesUntilServerExits pins the Windows
// transfer: newTransport hands the wrapper release to the sole Wait goroutine,
// so a live session still owns its wrapper resources and shutdown releases them
// exactly once, after the process is reaped rather than at Start.
func TestNewTransportKeepsWrapperResourcesUntilServerExits(t *testing.T) {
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

	// The handshake completed and the server is still running, so nothing may be
	// released yet.
	if calls, wrongKey := rec.state(); calls != 0 || wrongKey != 0 {
		t.Fatalf("wrapper releases while the server runs = %d (keyed to the wrong command: %d), want 0", calls, wrongKey)
	}

	closeCtx, cancelClose := context.WithTimeout(context.Background(), testTimeout)
	defer cancelClose()
	if err := s.Close(closeCtx); err != nil {
		t.Fatalf("close session: %v", err)
	}
	rec.checkRelease(t)
}

// TestBindProcessContextPreservesWrapperLaunchFields pins every field a bound
// replacement command must take from the wrapper's command: Args verbatim
// (including a distinct argv0), Dir, Env with nil kept apart from an explicit
// block, the stdio handles, extra files, and the platform launch attributes.
func TestBindProcessContextPreservesWrapperLaunchFields(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		env  []string
	}{
		{name: "explicit environment", env: []string{helperEnv + "=lsp"}},
		{name: "nil environment", env: nil},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			wrapped := &exec.Cmd{
				Path:        os.Args[0],
				Args:        []string{"sandbox-launch", "-test.run=TestLSPHelperProcess"},
				Dir:         t.TempDir(),
				Env:         tt.env,
				Stdin:       os.Stdin,
				Stdout:      os.Stdout,
				Stderr:      os.Stderr,
				ExtraFiles:  []*os.File{os.Stdout},
				SysProcAttr: &syscall.SysProcAttr{HideWindow: true},
			}

			processCtx, cancel := context.WithCancel(context.Background())
			defer cancel()
			bound := bindProcessContext(processCtx, wrapped)
			if bound == wrapped {
				t.Fatal("bindProcessContext returned the wrapper's own command")
			}

			if bound.Path != wrapped.Path {
				t.Errorf("Path = %q, want %q", bound.Path, wrapped.Path)
			}
			if !reflect.DeepEqual(bound.Args, wrapped.Args) {
				t.Errorf("Args = %q, want %q", bound.Args, wrapped.Args)
			}
			if bound.Dir != wrapped.Dir {
				t.Errorf("Dir = %q, want %q", bound.Dir, wrapped.Dir)
			}
			if !reflect.DeepEqual(bound.Env, wrapped.Env) {
				t.Errorf("Env = %q, want %q", bound.Env, wrapped.Env)
			}
			if bound.Stdin != wrapped.Stdin || bound.Stdout != wrapped.Stdout || bound.Stderr != wrapped.Stderr {
				t.Error("stdio handles were not copied from the wrapped command")
			}
			if !reflect.DeepEqual(bound.ExtraFiles, wrapped.ExtraFiles) {
				t.Error("extra files were not copied from the wrapped command")
			}
			if bound.SysProcAttr != wrapped.SysProcAttr {
				t.Error("platform launch attributes were not copied from the wrapped command")
			}
		})
	}
}

// TestCancelProcessContextStopsWrappedServer pins that cancelling only the
// process context terminates the Windows wrapper's replacement helper, and that
// its release still runs once, after the sole Wait and keyed to the wrapper's
// command. The handshake context is never cancelled and nothing closes the
// session before the exit assertion, so neither a handshake abort nor a manager
// shutdown can account for the exit.
func TestCancelProcessContextStopsWrappedServer(t *testing.T) {
	t.Parallel()

	rec := newReleaseRecorder()
	wrap, release := newFakeWrapper(rec, "")

	handshakeCtx := context.Background()
	processCtx, cancelProcess := context.WithCancel(context.Background())
	defer cancelProcess()

	s, err := newTransport(handshakeCtx, processCtx, TransportSpec{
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
	t.Cleanup(func() {
		closeCtx, cancelClose := context.WithTimeout(context.Background(), testTimeout)
		defer cancelClose()
		// The server is already gone, so Close only retires the connection.
		_ = s.Close(closeCtx)
	})

	// The helper outlives a completed handshake until it is told to exit, so the
	// process context is what decides when it stops.
	server := s.(*impl).proc
	if calls, wrongKey := rec.state(); calls != 0 || wrongKey != 0 {
		t.Fatalf("wrapper releases while the server runs = %d (keyed to the wrong command: %d), want 0", calls, wrongKey)
	}

	cancelProcess()

	select {
	case <-server.Exited():
	case <-time.After(testTimeout):
		t.Fatal("the wrapped server survived cancellation of the process context")
	}
	// The Wait owner releases after Wait returns and before Exited closes, keyed
	// to the wrapper's command rather than the bound one.
	rec.checkRelease(t)
}
