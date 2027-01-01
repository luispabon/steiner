package sandbox

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"sync"
	"testing"

	"github.com/luispabon/steiner/internal/config"
)

// goFlagsRecorder stands in for `go env GOFLAGS` so tests never run go. run is
// called at most once per Sandbox, so the plain fields need no lock.
type goFlagsRecorder struct {
	value       string
	err         error
	calls       int
	hadDeadline bool
	env         []string
}

func (r *goFlagsRecorder) run(ctx context.Context, env []string) (string, error) {
	r.calls++
	r.env = env
	_, r.hadDeadline = ctx.Deadline()
	if r.err != nil {
		return "", r.err
	}
	return r.value, nil
}

func newGoTrimpathSandbox(cfg config.SandboxConfig, root, workDir string, runner func(context.Context, []string) (string, error)) *Sandbox {
	s := New(cfg, config.PermissionsConfig{}, root, workDir, "/home/user", "/tmp")
	s.goFlagsRunner = runner
	return s
}

func worktreeDir(root string) string {
	return filepath.Join(root, ".steiner", "worktrees", "wt-1")
}

func TestSandboxGoTrimpathEnv(t *testing.T) {
	tests := []struct {
		name     string
		trimpath bool
		env      []string
		extra    []string
		cmdDir   func(root string) string
		workDir  func(root string) string
		runner   goFlagsRecorder
		foldCase bool
		want     []string
	}{
		{
			name:     "empty GOFLAGS gets the flag",
			trimpath: true,
			env:      []string{"PATH=/usr/bin"},
			cmdDir:   worktreeDir,
			want:     []string{"PATH=/usr/bin", "GOFLAGS=-trimpath"},
		},
		{
			name:     "existing GOFLAGS is kept",
			trimpath: true,
			env:      []string{"PATH=/usr/bin", "GOFLAGS=-count=1"},
			cmdDir:   worktreeDir,
			runner:   goFlagsRecorder{value: "-count=1"},
			want:     []string{"PATH=/usr/bin", "GOFLAGS=-count=1 -trimpath"},
		},
		{
			name:     "go env -w value from the runner is kept",
			trimpath: true,
			env:      []string{"PATH=/usr/bin"},
			cmdDir:   worktreeDir,
			runner:   goFlagsRecorder{value: "-mod=mod -v"},
			want:     []string{"PATH=/usr/bin", "GOFLAGS=-mod=mod -v -trimpath"},
		},
		{
			name:     "existing -trimpath injects nothing",
			trimpath: true,
			env:      []string{"GOFLAGS=-trimpath"},
			cmdDir:   worktreeDir,
			runner:   goFlagsRecorder{value: "-trimpath"},
			want:     []string{"GOFLAGS=-trimpath"},
		},
		{
			name:     "existing -trimpath=false injects nothing",
			trimpath: true,
			env:      []string{"GOFLAGS=-trimpath=false"},
			cmdDir:   worktreeDir,
			runner:   goFlagsRecorder{value: "-trimpath=false"},
			want:     []string{"GOFLAGS=-trimpath=false"},
		},
		{
			name:     "runner failure falls back to the env GOFLAGS",
			trimpath: true,
			env:      []string{"GOFLAGS=-mod=mod"},
			cmdDir:   worktreeDir,
			runner:   goFlagsRecorder{err: errors.New("go is not installed")},
			want:     []string{"GOFLAGS=-mod=mod -trimpath"},
		},
		{
			name:     "runner failure without an env GOFLAGS",
			trimpath: true,
			env:      []string{"PATH=/usr/bin"},
			cmdDir:   worktreeDir,
			runner:   goFlagsRecorder{err: errors.New("go is not installed")},
			want:     []string{"PATH=/usr/bin", "GOFLAGS=-trimpath"},
		},
		{
			name:     "command directory below a worktree",
			trimpath: true,
			env:      []string{"PATH=/usr/bin"},
			cmdDir:   func(root string) string { return filepath.Join(worktreeDir(root), "pkg") },
			want:     []string{"PATH=/usr/bin", "GOFLAGS=-trimpath"},
		},
		{
			name:     "command directory at the project root",
			trimpath: true,
			env:      []string{"PATH=/usr/bin"},
			cmdDir:   func(root string) string { return root },
			want:     []string{"PATH=/usr/bin"},
		},
		{
			name:     "sibling worktrees directory",
			trimpath: true,
			env:      []string{"PATH=/usr/bin"},
			cmdDir:   func(root string) string { return filepath.Join(root, ".steiner", "worktrees-other", "wt") },
			want:     []string{"PATH=/usr/bin"},
		},
		{
			name:     "command directory outside the project",
			trimpath: true,
			env:      []string{"PATH=/usr/bin"},
			cmdDir:   filepath.Dir,
			want:     []string{"PATH=/usr/bin"},
		},
		{
			name:     "sandbox work directory inside the worktrees tree",
			trimpath: true,
			env:      []string{"PATH=/usr/bin"},
			workDir:  worktreeDir,
			want:     []string{"PATH=/usr/bin", "GOFLAGS=-trimpath"},
		},
		{
			name:     "caller GOFLAGS wins",
			trimpath: true,
			env:      []string{"PATH=/usr/bin"},
			extra:    []string{"GOFLAGS=-trimpath=false"},
			cmdDir:   worktreeDir,
			want:     []string{"PATH=/usr/bin"},
		},
		{
			name:   "sandbox.go_trimpath false injects nothing",
			env:    []string{"PATH=/usr/bin"},
			cmdDir: worktreeDir,
			want:   []string{"PATH=/usr/bin"},
		},
		{
			name:     "windows folds the caller name",
			trimpath: true,
			env:      []string{`PATH=C:\tools`},
			extra:    []string{"goflags=-trimpath"},
			cmdDir:   worktreeDir,
			foldCase: true,
			want:     []string{`PATH=C:\tools`},
		},
		{
			name:     "windows replaces a case variant of GOFLAGS",
			trimpath: true,
			env:      []string{`PATH=C:\tools`, "goflags=-mod=mod"},
			cmdDir:   worktreeDir,
			runner:   goFlagsRecorder{value: "-mod=mod"},
			foldCase: true,
			want:     []string{`PATH=C:\tools`, "GOFLAGS=-mod=mod -trimpath"},
		},
		{
			name:     "other platforms keep a differently cased name",
			trimpath: true,
			env:      []string{"PATH=/usr/bin", "goflags=-mod=mod"},
			extra:    []string{"goflags=-trimpath"},
			cmdDir:   worktreeDir,
			want:     []string{"PATH=/usr/bin", "goflags=-mod=mod", "GOFLAGS=-trimpath"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			root := t.TempDir()
			workDir := root
			if tt.workDir != nil {
				workDir = tt.workDir(root)
			}
			cmdDir := ""
			if tt.cmdDir != nil {
				cmdDir = tt.cmdDir(root)
			}
			runner := tt.runner
			s := newGoTrimpathSandbox(config.SandboxConfig{GoTrimpath: tt.trimpath}, root, workDir, runner.run)
			if got := s.goTrimpathEnv(tt.env, tt.extra, cmdDir, tt.foldCase); !slices.Equal(got, tt.want) {
				t.Fatalf("goTrimpathEnv() = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestSandboxGoTrimpathRunnerRunsOnce(t *testing.T) {
	root := t.TempDir()
	recorder := &goFlagsRecorder{value: "-mod=mod"}
	s := newGoTrimpathSandbox(config.SandboxConfig{GoTrimpath: true}, root, root, recorder.run)
	wt := worktreeDir(root)
	env := []string{"PATH=/usr/bin", "GOTOOLCHAIN=auto"}
	want := []string{"PATH=/usr/bin", "GOTOOLCHAIN=auto", "GOFLAGS=-mod=mod -trimpath"}

	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if got := s.goTrimpathEnv(env, nil, wt, false); !slices.Equal(got, want) {
				t.Errorf("goTrimpathEnv() = %q, want %q", got, want)
			}
		}()
	}
	wg.Wait()

	if recorder.calls != 1 {
		t.Fatalf("runner calls = %d, want 1", recorder.calls)
	}
	if !recorder.hadDeadline {
		t.Error("runner context has no deadline")
	}
	// The probe must never download a toolchain, whatever the host carries.
	if env, wantEnv := recorder.env, []string{"PATH=/usr/bin", "GOTOOLCHAIN=local"}; !slices.Equal(env, wantEnv) {
		t.Errorf("runner env = %q, want %q", env, wantEnv)
	}
}

// TestSandboxGoTrimpathProbeRetries pins the failed-probe policy: a failure is
// not remembered, so a later wrap probes again and keeps the go env value, and
// a Sandbox gives up after goFlagsProbeAttempts.
func TestSandboxGoTrimpathProbeRetries(t *testing.T) {
	t.Run("failure then success keeps the go env value", func(t *testing.T) {
		root := t.TempDir()
		recorder := &goFlagsRecorder{err: errors.New("go is busy")}
		s := newGoTrimpathSandbox(config.SandboxConfig{GoTrimpath: true}, root, root, func(ctx context.Context, env []string) (string, error) {
			value, err := recorder.run(ctx, env)
			if recorder.calls == 1 {
				recorder.err = nil
				recorder.value = "-mod=mod"
			}
			return value, err
		})
		wt := worktreeDir(root)
		env := []string{"GOFLAGS=-count=1"}

		if got, want := s.goTrimpathEnv(env, nil, wt, false), []string{"GOFLAGS=-count=1 -trimpath"}; !slices.Equal(got, want) {
			t.Fatalf("first call env = %q, want the env fallback %q", got, want)
		}
		if got, want := s.goTrimpathEnv(env, nil, wt, false), []string{"GOFLAGS=-mod=mod -trimpath"}; !slices.Equal(got, want) {
			t.Fatalf("second call env = %q, want the go env value %q", got, want)
		}
		if recorder.calls != 2 {
			t.Fatalf("runner calls = %d, want 2", recorder.calls)
		}
	})

	t.Run("attempts are capped", func(t *testing.T) {
		root := t.TempDir()
		recorder := &goFlagsRecorder{err: errors.New("go is missing")}
		s := newGoTrimpathSandbox(config.SandboxConfig{GoTrimpath: true}, root, root, recorder.run)
		wt := worktreeDir(root)
		env := []string{"GOFLAGS=-count=1"}

		for i := 0; i < goFlagsProbeAttempts+2; i++ {
			if got, want := s.goTrimpathEnv(env, nil, wt, false), []string{"GOFLAGS=-count=1 -trimpath"}; !slices.Equal(got, want) {
				t.Fatalf("call %d env = %q, want the env fallback %q", i, got, want)
			}
		}
		if recorder.calls != goFlagsProbeAttempts {
			t.Fatalf("runner calls = %d, want %d", recorder.calls, goFlagsProbeAttempts)
		}
	})
}

// TestGoTrimpathSymlinkedWorktree pins the canonical-root check: a command
// directory that reaches the worktrees tree through a symlink still matches.
func TestGoTrimpathSymlinkedWorktree(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlink creation needs privileges on Windows")
	}
	root := t.TempDir()
	if resolved, err := filepath.EvalSymlinks(root); err == nil {
		root = resolved
	}
	wt := worktreeDir(root)
	if err := os.MkdirAll(wt, 0o755); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(root, "wt-link")
	if err := os.Symlink(wt, link); err != nil {
		t.Fatal(err)
	}
	outside := filepath.Join(root, "outside-link")
	if err := os.Symlink(t.TempDir(), outside); err != nil {
		t.Fatal(err)
	}
	recorder := &goFlagsRecorder{}
	s := newGoTrimpathSandbox(config.SandboxConfig{GoTrimpath: true}, root, root, recorder.run)

	if got, want := s.goTrimpathEnv([]string{"PATH=/usr/bin"}, nil, link, false), []string{"PATH=/usr/bin", "GOFLAGS=-trimpath"}; !slices.Equal(got, want) {
		t.Errorf("symlinked worktree env = %q, want %q", got, want)
	}
	if got, want := s.goTrimpathEnv([]string{"PATH=/usr/bin"}, nil, outside, false), []string{"PATH=/usr/bin"}; !slices.Equal(got, want) {
		t.Errorf("symlink outside the worktrees tree env = %q, want %q", got, want)
	}
}

func TestSetEnvName(t *testing.T) {
	tests := []struct {
		name     string
		env      []string
		foldCase bool
		want     []string
	}{
		{name: "appends when absent", env: []string{"PATH=/usr/bin"}, want: []string{"PATH=/usr/bin", "GOFLAGS=-trimpath"}},
		{name: "replaces an exact match", env: []string{"GOFLAGS=-v"}, want: []string{"GOFLAGS=-trimpath"}},
		{
			name:     "replaces every case variant when folding",
			env:      []string{"goflags=-v", "GoFlags=-x"},
			foldCase: true,
			want:     []string{"GOFLAGS=-trimpath"},
		},
		{
			name: "keeps other spellings without folding",
			env:  []string{"goflags=-v"},
			want: []string{"goflags=-v", "GOFLAGS=-trimpath"},
		},
		{name: "keeps entries without a value separator", env: []string{"GOFLAGS"}, want: []string{"GOFLAGS", "GOFLAGS=-trimpath"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := setEnvName(tt.env, "GOFLAGS", "-trimpath", tt.foldCase); !slices.Equal(got, tt.want) {
				t.Fatalf("setEnvName() = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestGoFlagsHasTrimpath(t *testing.T) {
	tests := []struct {
		flags string
		want  bool
	}{
		{flags: "", want: false},
		{flags: "-mod=mod", want: false},
		{flags: "-trimpathx", want: false},
		{flags: "-trimpath", want: true},
		{flags: "-mod=mod  -trimpath", want: true},
		{flags: "-trimpath=false", want: true},
	}
	for _, tt := range tests {
		if got := goFlagsHasTrimpath(tt.flags); got != tt.want {
			t.Errorf("goFlagsHasTrimpath(%q) = %v, want %v", tt.flags, got, tt.want)
		}
	}
}
