package builtin

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/luispabon/steiner/internal/config"
	"github.com/luispabon/steiner/internal/sandbox"
)

// execSession runs command through the live execute path and returns the raw
// captured stdout and stderr. A timeout is returned as an error, as a session
// failure would be.
func execSession(ctx context.Context, s *BashSession, command string) (stdout, stderr string, exitCode int, err error) {
	so, se, exitCode, timedOut, err := s.execute(ctx, command)
	if err != nil {
		return "", "", -1, err
	}
	if timedOut {
		return "", "", -1, fmt.Errorf("bash session: %w", ctx.Err())
	}
	return string(so.Head) + string(so.Tail), string(se.Head) + string(se.Tail), exitCode, nil
}

func TestBashSession(t *testing.T) {
	t.Run("persistent env vars across calls", func(t *testing.T) {
		s := NewBashSession()
		if err := s.Start(); err != nil {
			t.Fatalf("Start: %v", err)
		}
		defer func() { _ = s.Close() }()

		ctx := context.Background()

		// Set a variable in the first call.
		_, _, code, err := execSession(ctx, s, "export STEINER_TEST_VAR=hello123")
		if err != nil {
			t.Fatalf("Execute set var: %v", err)
		}
		if code != 0 {
			t.Fatalf("set var exit code = %d, want 0", code)
		}

		// Read it back in a second call.
		stdout, _, code, err := execSession(ctx, s, "echo $STEINER_TEST_VAR")
		if err != nil {
			t.Fatalf("Execute get var: %v", err)
		}
		if code != 0 {
			t.Fatalf("get var exit code = %d, want 0", code)
		}
		if !strings.Contains(stdout, "hello123") {
			t.Errorf("stdout = %q, want to contain %q", stdout, "hello123")
		}
	})

	t.Run("stderr capture", func(t *testing.T) {
		s := NewBashSession()
		if err := s.Start(); err != nil {
			t.Fatalf("Start: %v", err)
		}
		defer func() { _ = s.Close() }()

		ctx := context.Background()
		stdout, stderr, code, err := execSession(ctx, s, "echo toout ; echo toerr >&2")
		if err != nil {
			t.Fatalf("Execute: %v", err)
		}
		if code != 0 {
			t.Fatalf("exit code = %d, want 0", code)
		}
		if !strings.Contains(stdout, "toout") {
			t.Errorf("stdout = %q, want to contain %q", stdout, "toout")
		}
		if !strings.Contains(stderr, "toerr") {
			t.Errorf("stderr = %q, want to contain %q", stderr, "toerr")
		}
	})

	t.Run("session restart clears state", func(t *testing.T) {
		s := NewBashSession()
		if err := s.Start(); err != nil {
			t.Fatalf("Start: %v", err)
		}
		defer func() { _ = s.Close() }()

		ctx := context.Background()

		// Set a variable before restart.
		_, _, _, err := execSession(ctx, s, "export STEINER_RESTART_VAR=should_vanish")
		if err != nil {
			t.Fatalf("Execute set: %v", err)
		}

		if err := s.Restart(ctx); err != nil {
			t.Fatalf("Restart: %v", err)
		}

		// After restart the variable should be gone.
		stdout, _, code, err := execSession(ctx, s, "echo \"[$STEINER_RESTART_VAR]\"")
		if err != nil {
			t.Fatalf("Execute after restart: %v", err)
		}
		if code != 0 {
			t.Fatalf("exit code = %d, want 0", code)
		}
		if strings.Contains(stdout, "should_vanish") {
			t.Errorf("stdout = %q, variable survived restart", stdout)
		}
	})

	t.Run("multiple sequential commands succeed", func(t *testing.T) {
		s := NewBashSession()
		if err := s.Start(); err != nil {
			t.Fatalf("Start: %v", err)
		}
		defer func() { _ = s.Close() }()

		ctx := context.Background()
		commands := []string{
			"echo one",
			"echo two",
			"echo three",
			"true",
			"echo five",
		}
		for _, cmd := range commands {
			_, _, code, err := execSession(ctx, s, cmd)
			if err != nil {
				t.Fatalf("Execute(%q): %v", cmd, err)
			}
			if code != 0 {
				t.Errorf("Execute(%q) exit code = %d, want 0", cmd, code)
			}
		}
	})

	t.Run("non-zero exit code is captured", func(t *testing.T) {
		s := NewBashSession()
		if err := s.Start(); err != nil {
			t.Fatalf("Start: %v", err)
		}
		defer func() { _ = s.Close() }()

		ctx := context.Background()
		_, _, code, err := execSession(ctx, s, "false")
		if err != nil {
			t.Fatalf("Execute: %v", err)
		}
		if code == 0 {
			t.Errorf("exit code = 0, want non-zero for 'false'")
		}
	})

	t.Run("heredoc command completes without hanging", func(t *testing.T) {
		s := NewBashSession()
		if err := s.Start(); err != nil {
			t.Fatalf("Start: %v", err)
		}
		defer func() { _ = s.Close() }()

		ctx := context.Background()
		outDir := filepath.Join(t.TempDir(), "dir with spaces")
		if err := os.Mkdir(outDir, 0o755); err != nil {
			t.Fatalf("Mkdir %q: %v", outDir, err)
		}
		outFile := filepath.Join(outDir, "heredoc.txt")
		cmd := fmt.Sprintf("cat > %s << 'EOF'\nline one\nline two\nEOF", shellQuote(bashPath(t, outFile)))

		stdout, stderr, code, err := execSession(ctx, s, cmd)
		if err != nil {
			t.Fatalf("Execute: %v", err)
		}
		if code != 0 {
			t.Fatalf("exit code = %d, want 0 (stdout=%q stderr=%q)", code, stdout, stderr)
		}

		got, err := os.ReadFile(outFile)
		if err != nil {
			t.Fatalf("ReadFile: %v", err)
		}
		if want := "line one\nline two\n"; string(got) != want {
			t.Errorf("file contents = %q, want %q", got, want)
		}
	})

	t.Run("trailing comment on last line does not hang", func(t *testing.T) {
		s := NewBashSession()
		if err := s.Start(); err != nil {
			t.Fatalf("Start: %v", err)
		}
		defer func() { _ = s.Close() }()

		ctx := context.Background()
		stdout, _, code, err := execSession(ctx, s, "echo hi # trailing comment")
		if err != nil {
			t.Fatalf("Execute: %v", err)
		}
		if code != 0 {
			t.Fatalf("exit code = %d, want 0", code)
		}
		if !strings.Contains(stdout, "hi") {
			t.Errorf("stdout = %q, want to contain %q", stdout, "hi")
		}
	})

	t.Run("configured executable and launch environment reach wrapper on start and restart", func(t *testing.T) {
		if runtime.GOOS == "windows" {
			t.Skip("copied Git Bash execution is covered on Unix; Windows uses the installed executable")
		}
		defaultLaunch, err := resolveBashLaunch("")
		if err != nil {
			t.Skipf("bash unavailable: %v", err)
		}
		configuredPath := filepath.Join(t.TempDir(), "configured-bash")
		copyExecutable(t, defaultLaunch.Path, configuredPath)
		launch, err := resolveBashLaunch(configuredPath)
		if err != nil {
			t.Fatalf("resolve configured bash path: %v", err)
		}
		if launch.Path == defaultLaunch.Path {
			t.Fatalf("resolver path = %q, want configured path distinct from default %q", launch.Path, defaultLaunch.Path)
		}
		s := NewBashSession()
		s.BashPath = configuredPath
		var paths []string
		var envs [][]string
		s.CommandWrapper = func(cmd *exec.Cmd) (*exec.Cmd, error) {
			paths = append(paths, cmd.Path)
			envs = append(envs, cmd.Env)
			return cmd, nil
		}
		if err := s.Start(); err != nil {
			t.Fatalf("Start: %v", err)
		}
		if err := s.Restart(context.Background()); err != nil {
			t.Fatalf("Restart: %v", err)
		}
		if err := s.Close(); err != nil {
			t.Fatalf("Close: %v", err)
		}
		if len(paths) != 2 || paths[0] != launch.Path || paths[1] != launch.Path {
			t.Fatalf("wrapper paths = %v, want resolver path %q twice", paths, launch.Path)
		}
		if len(envs) != 2 || !reflect.DeepEqual(envs[0], launch.Env) || !reflect.DeepEqual(envs[1], launch.Env) {
			t.Fatal("wrapper environment did not match the resolver environment on start and restart")
		}
	})

	t.Run("missing executable errors leave session retryable", func(t *testing.T) {
		missing := filepath.Join(t.TempDir(), "missing-bash")
		s := NewBashSession()
		s.BashPath = missing
		if err := s.Start(); err == nil || !strings.Contains(err.Error(), "bash session:") {
			t.Fatalf("Start error = %v, want bash session error", err)
		}
		defaultLaunch, err := resolveBashLaunch("")
		if err != nil {
			t.Skipf("bash unavailable: %v", err)
		}
		s.BashPath = defaultLaunch.Path
		if err := s.Start(); err != nil {
			t.Fatalf("Start retry: %v", err)
		}
		s.BashPath = missing
		if err := s.Restart(context.Background()); err == nil || !strings.Contains(err.Error(), "bash session:") {
			t.Fatalf("Restart error = %v, want bash session error", err)
		}
		if s.started || s.cmd != nil {
			t.Fatal("failed restart left session running")
		}
	})

	t.Run("CommandWrapper hook is called", func(t *testing.T) {
		wrapperCalled := false
		var wrappedCmd *exec.Cmd

		s := NewBashSession()
		s.CommandWrapper = func(cmd *exec.Cmd) (*exec.Cmd, error) {
			wrapperCalled = true
			wrappedCmd = cmd
			return cmd, nil
		}

		if err := s.Start(); err != nil {
			t.Fatalf("Start: %v", err)
		}
		defer func() { _ = s.Close() }()

		if !wrapperCalled {
			t.Error("CommandWrapper was not called during Start")
		}
		if wrappedCmd == nil {
			t.Error("CommandWrapper received nil cmd")
		}

		// Verify the session is functional after wrapping.
		ctx := context.Background()
		stdout, _, code, err := execSession(ctx, s, "echo wrapped")
		if err != nil {
			t.Fatalf("Execute: %v", err)
		}
		if code != 0 {
			t.Fatalf("exit code = %d, want 0", code)
		}
		if !strings.Contains(stdout, "wrapped") {
			t.Errorf("stdout = %q, want to contain %q", stdout, "wrapped")
		}
	})
}

// TestBashSessionLaunchFailuresKeepDistinctErrors pins the first-launch and
// restart launch paths to their own error prefixes and to a single release of
// the wrapper's command resources on a failed Start.
func TestBashSessionLaunchFailuresKeepDistinctErrors(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "missing-bash")
	tests := []struct {
		name        string
		restart     bool
		wrapper     func(*exec.Cmd) (*exec.Cmd, error)
		wantError   string
		wantRelease int
	}{
		{
			name:      "first launch wrapper failure",
			wrapper:   func(*exec.Cmd) (*exec.Cmd, error) { return nil, errors.New("wrapper refused") },
			wantError: "bash session: wrap command: wrapper refused",
		},
		{
			name:      "restart wrapper failure",
			restart:   true,
			wrapper:   func(*exec.Cmd) (*exec.Cmd, error) { return nil, errors.New("wrapper refused") },
			wantError: "bash session: restart wrap command: wrapper refused",
		},
		{
			name:        "first launch start failure releases once",
			wrapper:     func(*exec.Cmd) (*exec.Cmd, error) { return exec.CommandContext(context.Background(), missing), nil },
			wantError:   "bash session: start:",
			wantRelease: 1,
		},
		{
			name:        "restart start failure releases once",
			restart:     true,
			wrapper:     func(*exec.Cmd) (*exec.Cmd, error) { return exec.CommandContext(context.Background(), missing), nil },
			wantError:   "bash session: restart start:",
			wantRelease: 1,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			s := NewBashSession()
			s.CommandWrapper = tc.wrapper
			releases := 0
			s.ReleaseCommandResources = func(*exec.Cmd) { releases++ }

			var err error
			if tc.restart {
				err = s.Restart(context.Background())
			} else {
				err = s.Start()
			}
			if err == nil || !strings.Contains(err.Error(), tc.wantError) {
				t.Fatalf("launch error = %v, want to contain %q", err, tc.wantError)
			}
			if releases != tc.wantRelease {
				t.Fatalf("release count = %d, want %d", releases, tc.wantRelease)
			}
			if s.started || s.cmd != nil || s.stdin != nil || s.stdoutR != nil || s.stderrR != nil {
				t.Fatal("failed launch installed session state")
			}
		})
	}
}

// newReleaseTrackingSession returns a session whose wrapper release is counted.
func newReleaseTrackingSession(hold bool, wrapper func(*exec.Cmd) (*exec.Cmd, error), releases *int) *BashSession {
	s := NewBashSession()
	s.holdCommandResources = hold
	if wrapper != nil {
		s.CommandWrapper = wrapper
	}
	s.ReleaseCommandResources = func(*exec.Cmd) { *releases++ }
	return s
}

// TestBashSessionCommandResourceLifetime pins when a wrapped command's resources
// are released. Windows wrappers own mounts and containers the running shell
// keeps using, so their release is held past a successful Start and invoked
// only after Wait in restartLocked and Close. Other platforms release as soon
// as Start returns. Failed setup and Start never reach Wait, so they release in
// the launching code on both platforms.
func TestBashSessionCommandResourceLifetime(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "missing-bash")

	t.Run("non-Windows releases at successful start", func(t *testing.T) {
		releases := 0
		s := newReleaseTrackingSession(false, nil, &releases)
		if err := s.Start(); err != nil {
			t.Fatalf("Start: %v", err)
		}
		defer func() { _ = s.Close() }()
		if releases != 1 {
			t.Fatalf("release count after Start = %d, want 1", releases)
		}
		if s.releaseAfterWait != nil {
			t.Fatal("non-Windows session held its wrapper release for the shell's exit")
		}
		if err := s.Close(); err != nil {
			t.Fatalf("Close: %v", err)
		}
		if releases != 1 {
			t.Fatalf("release count after Close = %d, want 1", releases)
		}
	})

	t.Run("Windows holds the release past a successful start until Close", func(t *testing.T) {
		releases := 0
		s := newReleaseTrackingSession(true, nil, &releases)
		if err := s.Start(); err != nil {
			t.Fatalf("Start: %v", err)
		}
		if releases != 0 {
			_ = s.Close()
			t.Fatalf("release count after Start = %d, want the release held until Wait", releases)
		}
		if s.releaseAfterWait == nil {
			_ = s.Close()
			t.Fatal("session did not take ownership of the wrapper release")
		}
		if err := s.Close(); err != nil {
			t.Fatalf("Close: %v", err)
		}
		if releases != 1 {
			t.Fatalf("release count after Close = %d, want 1", releases)
		}
		if s.releaseAfterWait != nil {
			t.Fatal("Close left the wrapper release installed")
		}
	})

	t.Run("Windows releases the old shell at restart", func(t *testing.T) {
		releases := 0
		s := newReleaseTrackingSession(true, nil, &releases)
		if err := s.Start(); err != nil {
			t.Fatalf("Start: %v", err)
		}
		defer func() { _ = s.Close() }()
		if err := s.Restart(context.Background()); err != nil {
			t.Fatalf("Restart: %v", err)
		}
		if releases != 1 {
			t.Fatalf("release count after Restart = %d, want 1 for the reaped shell", releases)
		}
		if s.releaseAfterWait == nil {
			t.Fatal("restarted shell did not take ownership of its wrapper release")
		}
		if err := s.Close(); err != nil {
			t.Fatalf("Close: %v", err)
		}
		if releases != 2 {
			t.Fatalf("release count after Close = %d, want 2", releases)
		}
	})

	t.Run("Windows releases the cancelled shell and holds the replacement", func(t *testing.T) {
		releases := 0
		s := newReleaseTrackingSession(true, nil, &releases)
		if err := s.Start(); err != nil {
			t.Fatalf("Start: %v", err)
		}
		defer func() { _ = s.Close() }()

		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		done := make(chan error, 1)
		go func() {
			_, _, _, err := execSession(ctx, s, "sleep 30")
			done <- err
		}()
		time.Sleep(100 * time.Millisecond)
		cancel()
		select {
		case err := <-done:
			if !errors.Is(err, context.Canceled) {
				t.Fatalf("Execute error = %v, want context.Canceled", err)
			}
		case <-time.After(bashSessionCaptureJoinTimeout + 5*time.Second):
			t.Fatal("Execute did not return after cancellation")
		}
		if releases != 1 {
			t.Fatalf("release count after cancellation = %d, want 1 for the killed shell", releases)
		}
		if s.releaseAfterWait == nil {
			t.Fatal("replacement shell did not take ownership of its wrapper release")
		}
		if err := s.Close(); err != nil {
			t.Fatalf("Close: %v", err)
		}
		if releases != 2 {
			t.Fatalf("release count after Close = %d, want 2", releases)
		}
	})

	t.Run("Windows failed start releases once without a wait", func(t *testing.T) {
		releases := 0
		s := newReleaseTrackingSession(true, func(*exec.Cmd) (*exec.Cmd, error) {
			return exec.CommandContext(context.Background(), missing), nil
		}, &releases)
		if err := s.Start(); err == nil || !strings.Contains(err.Error(), "bash session: start:") {
			t.Fatalf("Start error = %v, want bash session start error", err)
		}
		if releases != 1 {
			t.Fatalf("release count = %d, want 1", releases)
		}
		if s.releaseAfterWait != nil {
			t.Fatal("failed start installed a wrapper release")
		}
		if s.started || s.cmd != nil {
			t.Fatal("failed start left the session running")
		}
	})

	t.Run("Windows pipe setup failure releases once without a wait", func(t *testing.T) {
		releases := 0
		s := newReleaseTrackingSession(true, func(cmd *exec.Cmd) (*exec.Cmd, error) {
			cmd.Stdin = strings.NewReader("")
			return cmd, nil
		}, &releases)
		if err := s.Start(); err == nil || !strings.Contains(err.Error(), "bash session: stdin pipe:") {
			t.Fatalf("Start error = %v, want bash session stdin pipe error", err)
		}
		if releases != 1 {
			t.Fatalf("release count = %d, want 1", releases)
		}
		if s.releaseAfterWait != nil {
			t.Fatal("failed pipe setup installed a wrapper release")
		}
		if s.started || s.cmd != nil {
			t.Fatal("failed pipe setup left the session running")
		}
	})
}

// failingScriptWriter is a session stdin double whose Write fails after
// accepting accept bytes.
type failingScriptWriter struct{ accept int }

func (w *failingScriptWriter) Write([]byte) (int, error) { return w.accept, errors.New("broken pipe") }

func (w *failingScriptWriter) Close() error { return nil }

// recordingBashTree records the process-tree close alongside the held release,
// so a test can assert teardown order.
type recordingBashTree struct {
	events   *[]string
	closeErr error
}

func (t *recordingBashTree) Kill() error { return nil }

func (t *recordingBashTree) Close() error {
	*t.events = append(*t.events, "tree-close")
	return t.closeErr
}

// newTeardownOrderSession returns a started session whose shell has already
// been reaped, with its command release and process tree instrumented.
func newTeardownOrderSession(events *[]string, treeErr error) *BashSession {
	done := make(chan struct{})
	close(done)
	s := NewBashSession()
	s.started = true
	s.cmd = &exec.Cmd{}
	s.stdin = &failingScriptWriter{}
	s.waitOwner = &bashWaitResult{done: done, known: true}
	s.tree = &recordingBashTree{events: events, closeErr: treeErr}
	s.releaseAfterWait = func() { *events = append(*events, "release") }
	return s
}

// TestBashSessionTeardownClosesTreeBeforeRelease pins the defensive teardown
// order: after the sole Wait is collected, the process tree is closed before the
// kernel resources the wrapper owns are released, and the release still runs
// when the tree close fails. This order does not guarantee every descendant has
// exited; it only keeps wrapper-owned mounts and containers from being pulled
// out from under a tree that is still being closed.
func TestBashSessionTeardownClosesTreeBeforeRelease(t *testing.T) {
	closeErr := errors.New("tree close failed")
	tests := []struct {
		name      string
		close     bool
		treeErr   error
		wantError string
	}{
		{name: "restart closes the tree then releases"},
		{name: "restart releases after a failed tree close", treeErr: closeErr},
		{name: "close closes the tree then releases", close: true},
		{name: "close releases after a failed tree close", close: true, treeErr: closeErr, wantError: "tree close failed"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var events []string
			s := newTeardownOrderSession(&events, tc.treeErr)
			// A restart of an owned-stream session tears down only; it never
			// launches a replacement shell.
			s.ownStreams = true

			var err error
			if tc.close {
				err = s.Close()
			} else {
				err = s.Restart(context.Background())
			}
			if tc.wantError != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantError) {
					t.Fatalf("teardown error = %v, want to contain %q", err, tc.wantError)
				}
			} else if err != nil {
				t.Fatalf("teardown error = %v, want nil", err)
			}
			if want := []string{"tree-close", "release"}; !reflect.DeepEqual(events, want) {
				t.Fatalf("teardown order = %v, want %v", events, want)
			}
			if s.releaseAfterWait != nil {
				t.Error("teardown left the wrapper release installed")
			}
			if s.tree != nil || s.started || s.cmd != nil {
				t.Error("teardown left the session running")
			}
		})
	}
}

func TestBashSession_CommandWrapperFiltersEnv(t *testing.T) {
	t.Setenv("STEINER_TEST_FAKE_TOKEN", "x")

	s := NewBashSession()
	s.CommandWrapper = func(cmd *exec.Cmd) (*exec.Cmd, error) {
		host := cmd.Env
		if host == nil {
			host = os.Environ()
		}
		var filtered []string
		for _, kv := range host {
			if strings.HasPrefix(kv, "PATH=") {
				filtered = append(filtered, kv)
			}
		}
		cmd.Env = filtered
		return cmd, nil
	}

	if err := s.Start(); err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer func() { _ = s.Close() }()

	ctx := context.Background()
	stdout, _, code, err := execSession(ctx, s, `echo "[$STEINER_TEST_FAKE_TOKEN]"`)
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if code != 0 {
		t.Fatalf("exit code = %d, want 0", code)
	}
	if !strings.Contains(stdout, "[]") {
		t.Errorf("stdout = %q, want empty var (CommandWrapper's filtered Env not applied to the persistent shell)", stdout)
	}
}

func TestBashSession_RealSandboxWrapperFiltersEnv(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("bwrap integration only runs on Linux")
	}
	if _, err := exec.LookPath("bwrap"); err != nil {
		t.Skip("bwrap not installed")
	}
	if err := sandbox.PrereqCheck(); err != nil {
		t.Skipf("bwrap unusable in this environment: %v", err)
	}

	t.Setenv("STEINER_TEST_FAKE_TOKEN", "x")

	root := t.TempDir()
	sb := sandbox.New(config.SandboxConfig{Enabled: true}, config.PermissionsConfig{}, root, root, t.TempDir(), t.TempDir())
	if err := sb.EnsureHome(); err != nil {
		t.Fatalf("EnsureHome: %v", err)
	}

	s := NewBashSession()
	s.CommandWrapper = sb.WrapCommand

	if err := s.Start(); err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer func() { _ = s.Close() }()

	ctx := context.Background()
	stdout, stderr, code, err := execSession(ctx, s, `echo "[$STEINER_TEST_FAKE_TOKEN]"`)
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if code != 0 {
		t.Fatalf("exit code = %d, want 0 (stderr=%q)", code, stderr)
	}
	if !strings.Contains(stdout, "[]") {
		t.Errorf("stdout = %q, want empty var (sandbox.WrapCommand did not filter the persistent shell's Env)", stdout)
	}
}

// TestJoinCaptureGoroutines pins both branches of the bounded join: finished
// capture goroutines are joined immediately, unfinished ones stop the wait at
// the timeout instead of blocking the caller.
func TestJoinCaptureGoroutines(t *testing.T) {
	t.Run("finished captures join", func(t *testing.T) {
		var wg sync.WaitGroup
		wg.Add(1)
		wg.Done()

		if ok := joinCaptureGoroutines(&wg, time.Second); !ok {
			t.Error("joinCaptureGoroutines = false, want true for finished captures")
		}
	})

	t.Run("unfinished captures return at timeout", func(t *testing.T) {
		var wg sync.WaitGroup
		wg.Add(1)
		defer wg.Done() // released when the subtest ends

		const timeout = 20 * time.Millisecond
		start := time.Now()
		ok := joinCaptureGoroutines(&wg, timeout)
		elapsed := time.Since(start)

		if ok {
			t.Error("joinCaptureGoroutines = true, want false while captures are unfinished")
		}
		if elapsed < timeout {
			t.Errorf("joinCaptureGoroutines returned after %v, want at least the %v timeout", elapsed, timeout)
		}
	})
}

// TestBashSession_CancellationJoinsCaptures verifies that a cancelled execute
// returns, does not block indefinitely on the capture goroutines of the
// cancelled generation, and leaves the session usable.
func TestBashSession_CancellationJoinsCaptures(t *testing.T) {
	s := NewBashSession()
	if err := s.Start(); err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer func() { _ = s.Close() }()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	done := make(chan error, 1)
	go func() {
		_, _, _, err := execSession(ctx, s, "sleep 30")
		done <- err
	}()

	// The command is still running, so cancellation always takes the restart
	// path while both capture goroutines are blocked on their pipes.
	time.Sleep(100 * time.Millisecond)
	start := time.Now()
	cancel()

	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("Execute error = %v, want context.Canceled", err)
		}
		// Killing the shell closes its pipes, so the capture goroutines are joined
		// well before the bounded timeout: a wait that hit the timeout would mean
		// the join depends on it.
		if elapsed := time.Since(start); elapsed >= bashSessionCaptureJoinTimeout {
			t.Errorf("Execute returned after %v, want the capture goroutines joined well inside the %v bound", elapsed, bashSessionCaptureJoinTimeout)
		}
	case <-time.After(bashSessionCaptureJoinTimeout + 5*time.Second):
		t.Fatal("Execute did not return within the bounded capture join window after cancellation")
	}

	// The restarted session must read a fresh command's output without stale
	// capture goroutines from the cancelled generation interfering.
	stdout, _, code, err := execSession(context.Background(), s, "echo after-cancel")
	if err != nil {
		t.Fatalf("Execute after cancellation: %v", err)
	}
	if code != 0 {
		t.Fatalf("exit code = %d, want 0", code)
	}
	if !strings.Contains(stdout, "after-cancel") {
		t.Errorf("stdout = %q, want to contain %q", stdout, "after-cancel")
	}
}

func TestBashStreamReadErrorIncludesCapturedStderr(t *testing.T) {
	err := bashStreamReadError("", io.ErrUnexpectedEOF, "bwrap: mount failed\n", io.ErrUnexpectedEOF)
	if err == nil {
		t.Fatal("error is nil")
	}
	msg := err.Error()
	for _, want := range []string{
		"read stdout: unexpected EOF",
		"read stderr: unexpected EOF",
		"stderr: bwrap: mount failed",
	} {
		if !strings.Contains(msg, want) {
			t.Fatalf("error = %q, want substring %q", msg, want)
		}
	}
}

func TestParseBashExitLine(t *testing.T) {
	tests := []struct {
		name      string
		line      string
		marker    string
		wantCode  int
		wantError bool
	}{
		{
			name:      "valid exit code",
			line:      "__STEINER_EXIT_1__:0",
			marker:    "__STEINER_EXIT_1__",
			wantCode:  0,
			wantError: false,
		},
		{
			name:      "nonzero exit code",
			line:      "__STEINER_EXIT_1__:42",
			marker:    "__STEINER_EXIT_1__",
			wantCode:  42,
			wantError: false,
		},
		{
			name:      "negative exit code",
			line:      "__STEINER_EXIT_1__:-1",
			marker:    "__STEINER_EXIT_1__",
			wantCode:  -1,
			wantError: false,
		},
		{
			name:      "whitespace around exit code",
			line:      "__STEINER_EXIT_1__: 12 ",
			marker:    "__STEINER_EXIT_1__",
			wantCode:  12,
			wantError: false,
		},
		{
			name:      "missing exit marker",
			line:      "garbage text",
			marker:    "__STEINER_EXIT_1__",
			wantCode:  -1,
			wantError: true,
		},
		{
			name:      "unparseable exit code",
			line:      "__STEINER_EXIT_1__:notanumber",
			marker:    "__STEINER_EXIT_1__",
			wantCode:  -1,
			wantError: true,
		},
		{
			name:      "suffix junk",
			line:      "__STEINER_EXIT_1__:12junk",
			marker:    "__STEINER_EXIT_1__",
			wantCode:  -1,
			wantError: true,
		},
		{
			name:      "integer overflow",
			line:      "__STEINER_EXIT_1__:999999999999999999999999999999999999999",
			marker:    "__STEINER_EXIT_1__",
			wantCode:  -1,
			wantError: true,
		},
		{
			name:      "missing colon",
			line:      "__STEINER_EXIT_1__0",
			marker:    "__STEINER_EXIT_1__",
			wantCode:  -1,
			wantError: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			code, err := parseBashExitLine(tt.line, tt.marker)
			if tt.wantError && err == nil {
				t.Errorf("parseBashExitLine returned no error, want error")
			}
			if !tt.wantError && err != nil {
				t.Errorf("parseBashExitLine returned error %v, want nil", err)
			}
			if !tt.wantError && code != tt.wantCode {
				t.Errorf("parseBashExitLine returned code %d, want %d", code, tt.wantCode)
			}
		})
	}
}

func TestBashSessionExecuteTimeoutKeepsPartials(t *testing.T) {
	s := NewBashSession()
	if err := s.Start(); err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer func() { _ = s.Close() }()

	ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
	defer cancel()
	start := time.Now()
	// The background sleep inherits the pipes and outlives the shell.
	so, se, code, timedOut, err := s.execute(ctx, "sleep 60 & echo partial-out; echo partial-err >&2; sleep 60")
	if err != nil {
		t.Fatalf("execute: %v", err)
	}
	if !timedOut || code != -1 {
		t.Errorf("timedOut = %v, code = %d; want true, -1", timedOut, code)
	}
	if elapsed := time.Since(start); elapsed > 2*bashSessionCaptureJoinTimeout {
		t.Errorf("execute took %v, want bounded", elapsed)
	}
	if got := string(so.Head); got != "partial-out\n" {
		t.Errorf("stdout partial = %q, want %q", got, "partial-out\n")
	}
	if got := string(se.Head); got != "partial-err\n" {
		t.Errorf("stderr partial = %q, want %q", got, "partial-err\n")
	}

	out, _, code, err := execSession(context.Background(), s, "echo recovered")
	if err != nil || code != 0 || out != "recovered\n" {
		t.Errorf("after timeout = %q, %d, %v; want recovered, 0, nil", out, code, err)
	}
}

func TestBashSessionExecuteMarkerCollision(t *testing.T) {
	s := NewBashSession()
	if err := s.Start(); err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer func() { _ = s.Close() }()

	cmd := "echo __STEINER_STDOUT_1__; echo __STEINER_EXIT_1__:9; echo __STEINER_STDERR_1__ >&2; (exit 4)"
	so, se, code, timedOut, err := s.execute(context.Background(), cmd)
	if err != nil || timedOut {
		t.Fatalf("execute: %v (timedOut=%v)", err, timedOut)
	}
	if code != 4 {
		t.Errorf("exit code = %d, want 4", code)
	}
	if want := "__STEINER_STDOUT_1__\n__STEINER_EXIT_1__:9\n"; string(so.Head) != want {
		t.Errorf("stdout = %q, want %q", so.Head, want)
	}
	if want := "__STEINER_STDERR_1__\n"; string(se.Head) != want {
		t.Errorf("stderr = %q, want %q", se.Head, want)
	}
}

func TestBashSessionExecuteLargeOutputKeepsTail(t *testing.T) {
	s := NewBashSession()
	if err := s.Start(); err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer func() { _ = s.Close() }()

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	const n = 3_000_000
	so, _, code, timedOut, err := s.execute(ctx, "head -c 3000000 /dev/zero | tr '\\0' a; printf END; (exit 6)")
	if err != nil || timedOut {
		t.Fatalf("execute: %v (timedOut=%v)", err, timedOut)
	}
	if code != 6 {
		t.Errorf("exit code = %d, want 6", code)
	}
	if so.TotalBytes != n+3 || !so.HeadTruncated {
		t.Errorf("TotalBytes = %d, HeadTruncated = %v; want %d, true", so.TotalBytes, so.HeadTruncated, n+3)
	}
	if len(so.Head) != bashSessionCaptureLimit || len(so.Tail) != bashSessionCaptureLimit {
		t.Errorf("head/tail = %d/%d, want %d each", len(so.Head), len(so.Tail), bashSessionCaptureLimit)
	}
	if !strings.HasSuffix(string(so.Tail), "aaaEND") {
		t.Errorf("tail does not end with the real last bytes: %q", so.Tail[max(0, len(so.Tail)-10):])
	}
}

func TestBashSessionShellExitReturnsError(t *testing.T) {
	s := NewBashSession()
	if err := s.Start(); err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer func() { _ = s.Close() }()

	so, _, _, timedOut, err := s.execute(context.Background(), "echo before; exit 3")
	if err == nil || timedOut {
		t.Fatalf("execute err = %v, timedOut = %v; want error from shell exit", err, timedOut)
	}
	if string(so.Head) != "before\n" {
		t.Errorf("partial stdout = %q, want %q", so.Head, "before\n")
	}
}

// TestBashSessionExecuteEscapedDescendant covers a descendant that left the
// shell's process group (own session) and keeps the pipes open after the shell
// is killed. Cancellation must still return within the bounded joins and keep
// what was emitted before the cancel.
func TestBashSessionExecuteEscapedDescendant(t *testing.T) {
	if _, err := exec.LookPath("setsid"); err != nil {
		t.Skip("setsid not available")
	}
	pidFile := filepath.Join(t.TempDir(), "pid")

	s := NewBashSession()
	if err := s.Start(); err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer func() { _ = s.Close() }()

	// Always reap the escaped descendant, even if an assertion fails first.
	t.Cleanup(func() {
		raw, err := os.ReadFile(pidFile)
		if err != nil {
			return
		}
		var pid int
		if _, err := fmt.Sscanf(strings.TrimSpace(string(raw)), "%d", &pid); err != nil || pid <= 0 {
			return
		}
		if p, err := os.FindProcess(pid); err == nil {
			_ = p.Kill() // may already be gone
		}
	})

	cmd := fmt.Sprintf("echo out-before; echo err-before >&2; setsid sh -c 'echo $$ > %[1]s.tmp && mv %[1]s.tmp %[1]s && exec sleep 60' & wait", pidFile)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	type result struct {
		so, se   streamCapture
		timedOut bool
		err      error
	}
	done := make(chan result, 1)
	go func() {
		so, se, _, timedOut, err := s.execute(ctx, cmd)
		done <- result{so, se, timedOut, err}
	}()

	// Readiness: the descendant has escaped once it published its pid.
	deadline := time.Now().Add(10 * time.Second)
	for {
		if _, err := os.Stat(pidFile); err == nil {
			break
		}
		if time.Now().After(deadline) {
			cancel()
			t.Fatal("escaped descendant never became ready")
		}
		time.Sleep(10 * time.Millisecond)
	}

	start := time.Now()
	cancel()
	select {
	case r := <-done:
		if r.err != nil || !r.timedOut {
			t.Fatalf("execute err = %v, timedOut = %v; want nil, true", r.err, r.timedOut)
		}
		if elapsed := time.Since(start); elapsed > 2*bashSessionCaptureJoinTimeout+time.Second {
			t.Errorf("cancellation took %v, want bounded joins", elapsed)
		}
		if got := string(r.so.Head); got != "out-before\n" {
			t.Errorf("stdout partial = %q, want %q", got, "out-before\n")
		}
		if got := string(r.se.Head); got != "err-before\n" {
			t.Errorf("stderr partial = %q, want %q", got, "err-before\n")
		}
	case <-time.After(3*bashSessionCaptureJoinTimeout + 5*time.Second):
		t.Fatal("execute did not return after cancellation")
	}

	out, _, code, err := execSession(context.Background(), s, "echo recovered")
	if err != nil || code != 0 || out != "recovered\n" {
		t.Errorf("after cancel = %q, %d, %v; want recovered, 0, nil", out, code, err)
	}
}
