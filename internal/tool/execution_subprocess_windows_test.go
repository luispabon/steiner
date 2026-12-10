//go:build windows

package tool

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"
)

const subprocessWrapperReadyFile = "wrapper-ready"

// TestSubprocessWrapperChild is the child half of the Windows release-timing
// tests: it signals that it is running, then stays alive until the tool kills
// it. It reuses the shared Windows child harness in subprocess_windows_test.go.
func TestSubprocessWrapperChild(t *testing.T) {
	requireSubprocessChild(t)
	if err := os.WriteFile(subprocessWrapperReadyFile, []byte("ready"), 0o600); err != nil {
		t.Fatalf("write ready file: %v", err)
	}
	time.Sleep(10 * time.Minute)
}

// TestRunSubprocessKeepsWrapperResourcesUntilWait proves the Windows lifecycle:
// the resources the wrapper tracks for a started child stay held while the child
// runs, and are released exactly once, against the original wrapper command,
// after cancellation has ended Wait.
func TestRunSubprocessKeepsWrapperResourcesUntilWait(t *testing.T) {
	sb := &recordingSandbox{env: append(os.Environ(), subprocessChildEnv+"=1")}
	exe := subprocessTestExecutable(t)
	workDir := t.TempDir()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		def := ToolDef{Name: "probe", ExecPath: exe, Subcommand: "-test.run=^TestSubprocessWrapperChild$"}
		_, _, err := runSubprocess(ctx, def, nil, workDir, 1<<20, ResolvedSandbox{Wrapper: sb})
		done <- err
	}()

	waitSubprocessFile(t, filepath.Join(workDir, subprocessWrapperReadyFile))
	if got := sb.releaseCount(); got != 0 {
		cancel()
		t.Fatalf("release count while the child was running = %d, want 0", got)
	}
	time.Sleep(200 * time.Millisecond)
	if got := sb.releaseCount(); got != 0 {
		cancel()
		t.Fatalf("release count after the child had been running = %d, want 0", got)
	}

	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("runSubprocess() error = %v, want context.Canceled", err)
		}
	case <-time.After(30 * time.Second):
		t.Fatal("runSubprocess() did not return after cancellation")
	}
	released := sb.releasedCommands()
	if len(released) != 1 || released[0] != sb.wrappedCommand() {
		t.Fatalf("released = %v, want exactly the wrapper-returned command %p", released, sb.wrappedCommand())
	}
}

// TestRunSubprocessReleasesOnceAfterExit covers the Windows success path: a child
// that exits on its own still yields exactly one release of the wrapper command.
func TestRunSubprocessReleasesOnceAfterExit(t *testing.T) {
	sb := &recordingSandbox{env: append(os.Environ(), subprocessChildEnv+"=1")}
	_, metadata, err := runSubprocess(context.Background(), ToolDef{
		Name:       "probe",
		ExecPath:   subprocessTestExecutable(t),
		Subcommand: "-test.run=^TestSubprocessChildExit$",
	}, nil, t.TempDir(), 1<<20, ResolvedSandbox{Wrapper: sb})
	if err != nil {
		t.Fatalf("runSubprocess() error = %v", err)
	}
	if metadata.ExitCode != 0 {
		t.Fatalf("exit code = %d, want 0", metadata.ExitCode)
	}
	released := sb.releasedCommands()
	if len(released) != 1 || released[0] != sb.wrappedCommand() {
		t.Fatalf("released = %v, want exactly the wrapper-returned command %p", released, sb.wrappedCommand())
	}
}

// waitSubprocessFile blocks until the child's ready marker exists, so the
// assertions after it observe a child that is already running.
func waitSubprocessFile(t *testing.T, path string) {
	t.Helper()
	deadline := time.Now().Add(30 * time.Second)
	for time.Now().Before(deadline) {
		if _, err := os.Stat(path); err == nil {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("child ready file %s was not written before deadline", path)
}
