package tool

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"
)

// recordingSandbox is a fake wrapper that returns a fresh, context-less command
// like the real sandbox wrapper, and records every command passed to release.
type recordingSandbox struct {
	env []string

	mu       sync.Mutex
	wrapped  *exec.Cmd
	releases []*exec.Cmd
}

func (s *recordingSandbox) Enabled() bool { return true }

func (s *recordingSandbox) WrapCommandMode(cmd *exec.Cmd, _ bool) (*exec.Cmd, error) {
	wrapped := &exec.Cmd{Path: cmd.Path, Args: cmd.Args, Dir: cmd.Dir, Env: s.env}
	s.mu.Lock()
	s.wrapped = wrapped
	s.mu.Unlock()
	return wrapped, nil
}

func (s *recordingSandbox) ReleaseCommandResources(cmd *exec.Cmd) {
	s.mu.Lock()
	s.releases = append(s.releases, cmd)
	s.mu.Unlock()
}

func (s *recordingSandbox) releaseCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.releases)
}

func (s *recordingSandbox) releasedCommands() []*exec.Cmd {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]*exec.Cmd(nil), s.releases...)
}

func (s *recordingSandbox) wrappedCommand() *exec.Cmd {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.wrapped
}

const (
	// subprocessEnvChildVar marks the re-executed helper that echoes its
	// environment back to the parent.
	subprocessEnvChildVar     = "STEINER_TOOL_SUBPROCESS_ENV_CHILD"
	subprocessWrappedEnvValue = "verbatim"
	// subprocessParentOnlyEnvVar is set in the parent only, so its absence
	// from the child proves the child did not inherit the parent environment.
	subprocessParentOnlyEnvVar = "STEINER_TOOL_SUBPROCESS_PARENT_ONLY"
)

// TestSubprocessEnvChild is the subprocess half of the wrapped-environment
// test: it prints its environment so the parent can assert the wrapped command's
// Env reached the child unchanged.
func TestSubprocessEnvChild(t *testing.T) {
	if os.Getenv(subprocessEnvChildVar) != subprocessWrappedEnvValue {
		t.Skip("runs as a re-executed child process only")
	}
	for _, entry := range os.Environ() {
		fmt.Println(entry)
	}
}

func TestRunSubprocessKeepsWrappedEnv(t *testing.T) {
	t.Setenv(subprocessParentOnlyEnvVar, "1")
	sb := &recordingSandbox{env: []string{subprocessEnvChildVar + "=" + subprocessWrappedEnvValue}}
	stdout, _, err := runSubprocess(context.Background(), ToolDef{
		Name:       "probe",
		ExecPath:   toolHelperPath(t),
		Subcommand: "-test.run=^TestSubprocessEnvChild$",
	}, nil, t.TempDir(), 1<<20, ResolvedSandbox{Wrapper: sb})
	if err != nil {
		t.Fatalf("runSubprocess() error = %v", err)
	}
	env := string(stdout)
	if !strings.Contains(env, subprocessEnvChildVar+"="+subprocessWrappedEnvValue) {
		t.Fatalf("child environment = %q, want the wrapped command's entry", env)
	}
	// The parent carries this marker in its own environment, so its absence
	// proves the child got the wrapped Env instead of inheriting Steiner's.
	if strings.Contains(env, subprocessParentOnlyEnvVar+"=") {
		t.Fatalf("child environment = %q, want only the wrapped environment", env)
	}
	released := sb.releasedCommands()
	if len(released) != 1 || released[0] != sb.wrappedCommand() {
		t.Fatalf("released = %v, want exactly the wrapper-returned command %p", released, sb.wrappedCommand())
	}
}

func TestRunSubprocessReleasesTrackedCommandOnce(t *testing.T) {
	tests := []struct {
		name         string
		def          func(t *testing.T) ToolDef
		wantExitCode int
		wantErr      bool
	}{
		{
			name: "success",
			def: func(t *testing.T) ToolDef {
				return ToolDef{Name: "probe", ExecPath: toolHelperPath(t), Subcommand: "stderr"}
			},
		},
		{
			name: "child failure",
			def: func(t *testing.T) ToolDef {
				return ToolDef{Name: "probe", ExecPath: toolHelperPath(t), Subcommand: "exit42"}
			},
			wantExitCode: 42,
			wantErr:      true,
		},
		{
			name: "start failure",
			def: func(t *testing.T) ToolDef {
				return ToolDef{Name: "probe", ExecPath: filepath.Join(t.TempDir(), "missing-tool")}
			},
			wantExitCode: 1,
			wantErr:      true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			sb := &recordingSandbox{}
			_, metadata, err := runSubprocess(context.Background(), tc.def(t), nil, t.TempDir(), 1024, ResolvedSandbox{Wrapper: sb})
			if gotErr := err != nil; gotErr != tc.wantErr {
				t.Fatalf("runSubprocess() error = %v, want error %t", err, tc.wantErr)
			}
			if metadata.ExitCode != tc.wantExitCode {
				t.Fatalf("exit code = %d, want %d", metadata.ExitCode, tc.wantExitCode)
			}
			released := sb.releasedCommands()
			if len(released) != 1 || released[0] != sb.wrappedCommand() {
				t.Fatalf("released = %v, want exactly the wrapper-returned command %p", released, sb.wrappedCommand())
			}
		})
	}
}

// TestRunSubprocessReleasesAtStartOutsideWindows pins the unchanged release
// timing on platforms where the wrapper's resources are only needed across
// Start: the release happens while the child is still running, not at Wait.
func TestRunSubprocessReleasesAtStartOutsideWindows(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows holds wrapper resources until Wait returns")
	}
	sb := &recordingSandbox{}
	workDir := t.TempDir()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		def := ToolDef{Name: "probe", ExecPath: toolHelperPath(t), Subcommand: "sleep"}
		_, _, err := runSubprocess(ctx, def, nil, workDir, 1024, ResolvedSandbox{Wrapper: sb})
		done <- err
	}()

	deadline := time.Now().Add(10 * time.Second)
	for sb.releaseCount() == 0 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if got := sb.releaseCount(); got != 1 {
		t.Fatalf("release count while the child was still running = %d, want 1", got)
	}

	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("runSubprocess() error = %v, want context.Canceled", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("runSubprocess() did not return after cancellation")
	}
	released := sb.releasedCommands()
	if len(released) != 1 || released[0] != sb.wrappedCommand() {
		t.Fatalf("released = %v, want exactly the wrapper-returned command %p", released, sb.wrappedCommand())
	}
}
