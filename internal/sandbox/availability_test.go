package sandbox

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

const (
	availabilityTestLauncher = `C:\Users\me\AppData\Local\steiner\mxc\1.2.0-0123456789ab\wxc-exec.exe`
	availabilityTestHelper   = `C:\Users\me\AppData\Local\steiner\mxc\helper\0123456789ab\steiner.exe`
	availabilityTestDir      = `C:\Users\me\AppData\Local\steiner\mxc`
)

type availabilityTestHeldFile struct {
	path     string
	closeErr error
	closes   int
}

func (f *availabilityTestHeldFile) Path() string { return f.path }

func (f *availabilityTestHeldFile) Close() error {
	f.closes++
	return f.closeErr
}

type availabilityTestCloser struct {
	once     sync.Once
	closeErr error
	closes   int
}

// Close mirrors desktopCloser: the one close runs once and every later call
// reports its outcome without closing again.
func (c *availabilityTestCloser) Close() error {
	c.once.Do(func() { c.closes++ })
	return c.closeErr
}

// availabilityFakes records the order of the availability steps and answers
// each with the outcome a test sets.
type availabilityFakes struct {
	steps []string

	buildErr    error
	buildOnce   func()
	stageErr    error
	probeOut    []byte
	probeErr    error
	probeOnce   func()
	desktop     string
	desktopErr  error
	closer      *availabilityTestCloser
	pid         uint32
	created     uint64
	identityErr error

	staged   mxcLaunchFiles
	launcher *availabilityTestHeldFile
	helper   *availabilityTestHeldFile
	seenOpts AvailabilityOptions
}

func newAvailabilityFakes() *availabilityFakes {
	launcher := &availabilityTestHeldFile{path: availabilityTestLauncher}
	helper := &availabilityTestHeldFile{path: availabilityTestHelper}
	return &availabilityFakes{
		probeOut: []byte(`{"tier":"base-container"}`),
		desktop:  `WinSta0\steiner-sbx-4242`,
		closer:   &availabilityTestCloser{},
		pid:      4242,
		created:  9876543210,
		launcher: launcher,
		helper:   helper,
		staged: mxcLaunchFiles{
			Dir:      availabilityTestDir,
			RunDir:   availabilityTestDir + `\run\0123456789abcdef`,
			LocksDir: availabilityTestDir + `\locks`,
			Launcher: launcher,
			Helper:   helper,
			Source:   mxcSourceEmbedded,
			Version:  "1.2.0",
			own:      &launchOwnership{files: []heldFile{launcher, helper}},
		},
	}
}

func (f *availabilityFakes) deps() availabilityDeps {
	return availabilityDeps{
		CheckBuild: func() error {
			f.steps = append(f.steps, "build")
			if f.buildOnce != nil {
				f.buildOnce()
			}
			return f.buildErr
		},
		Stage: func(_ context.Context, opts AvailabilityOptions) (mxcLaunchFiles, error) {
			f.steps = append(f.steps, "stage")
			f.seenOpts = opts
			if f.stageErr != nil {
				return mxcLaunchFiles{}, f.stageErr
			}
			return f.staged, nil
		},
		Probe: func(ctx context.Context, _ mxcLaunchFiles) ([]byte, error) {
			f.steps = append(f.steps, "probe")
			if f.probeOnce != nil {
				f.probeOnce()
				return nil, ctx.Err()
			}
			return f.probeOut, f.probeErr
		},
		Desktop: func() (string, io.Closer, error) {
			f.steps = append(f.steps, "desktop")
			if f.desktopErr != nil {
				return "", nil, f.desktopErr
			}
			return f.desktop, f.closer, nil
		},
		Identity: func() (uint32, uint64, error) {
			f.steps = append(f.steps, "identity")
			return f.pid, f.created, f.identityErr
		},
	}
}

func availabilityTestOptions() AvailabilityOptions {
	return AvailabilityOptions{
		BashPath:           `C:\Program Files\Git\bin\bash.exe`,
		GitRoot:            `C:\Program Files\Git`,
		LauncherConfigPath: `D:\tools\wxc-exec.exe`,
		ProtectedDir:       availabilityTestDir,
	}
}

func TestCheckPlatformOrderAndLaunchContext(t *testing.T) {
	fakes := newAvailabilityFakes()
	opts := availabilityTestOptions()
	a, err := checkPlatform(context.Background(), opts, fakes.deps())
	if err != nil {
		t.Fatalf("checkPlatform() error: %v", err)
	}
	wantSteps := []string{"build", "stage", "probe", "desktop", "identity"}
	if !slices.Equal(fakes.steps, wantSteps) {
		t.Errorf("steps = %v, want %v", fakes.steps, wantSteps)
	}
	if fakes.seenOpts != opts {
		t.Errorf("stage options = %+v, want %+v", fakes.seenOpts, opts)
	}
	if a.rt == nil {
		t.Fatal("checkPlatform() returned no runtime")
	}
	if a.rt.files.Dir != availabilityTestDir {
		t.Errorf("runtime files dir = %q, want %q", a.rt.files.Dir, availabilityTestDir)
	}
	if a.rt.gitRoot != opts.GitRoot {
		t.Errorf("runtime git root = %q, want %q", a.rt.gitRoot, opts.GitRoot)
	}
	if a.bashPath != opts.BashPath {
		t.Errorf("availability bash path = %q, want %q", a.bashPath, opts.BashPath)
	}
	if a.rt.desktop != fakes.desktop || a.rt.privateStation {
		t.Errorf("runtime desktop = %q private = %v, want %q public", a.rt.desktop, a.rt.privateStation, fakes.desktop)
	}
	if a.rt.parentPID != fakes.pid || a.rt.parentCreated != fakes.created {
		t.Errorf("runtime parent = %d:%d, want %d:%d", a.rt.parentPID, a.rt.parentCreated, fakes.pid, fakes.created)
	}

	copyOfAvailability := a
	if err := copyOfAvailability.Close(); err != nil {
		t.Fatalf("Close() error: %v", err)
	}
	if fakes.launcher.closes != 1 || fakes.helper.closes != 1 || fakes.closer.closes != 1 {
		t.Errorf("closes after first Close = launcher %d, helper %d, desktop %d; want 1 each",
			fakes.launcher.closes, fakes.helper.closes, fakes.closer.closes)
	}
	if err := a.Close(); err != nil {
		t.Errorf("second Close() error: %v", err)
	}
	if fakes.launcher.closes != 1 || fakes.helper.closes != 1 || fakes.closer.closes != 1 {
		t.Errorf("closes after second Close = launcher %d, helper %d, desktop %d; want 1 each",
			fakes.launcher.closes, fakes.helper.closes, fakes.closer.closes)
	}
}

func TestCheckPlatformPrivateStation(t *testing.T) {
	fakes := newAvailabilityFakes()
	fakes.desktop = ""
	a, err := checkPlatform(context.Background(), availabilityTestOptions(), fakes.deps())
	if err != nil {
		t.Fatalf("checkPlatform() error: %v", err)
	}
	if !a.rt.privateStation {
		t.Error("privateStation = false, want true for an empty desktop name")
	}
}

func TestCheckPlatformRequiresProtectedDir(t *testing.T) {
	fakes := newAvailabilityFakes()
	opts := availabilityTestOptions()
	opts.ProtectedDir = ""
	_, err := checkPlatform(context.Background(), opts, fakes.deps())
	if err == nil || !strings.Contains(err.Error(), "protected MXC directory is required") {
		t.Fatalf("checkPlatform() error = %v, want the missing protected directory", err)
	}
	if len(fakes.steps) != 0 {
		t.Errorf("steps = %v, want none", fakes.steps)
	}
}

func TestCheckPlatformCancellation(t *testing.T) {
	t.Run("before any step", func(t *testing.T) {
		fakes := newAvailabilityFakes()
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		if _, err := checkPlatform(ctx, availabilityTestOptions(), fakes.deps()); !errors.Is(err, context.Canceled) {
			t.Fatalf("checkPlatform() error = %v, want context.Canceled", err)
		}
		if len(fakes.steps) != 0 {
			t.Errorf("steps = %v, want none", fakes.steps)
		}
	})

	t.Run("during the build check", func(t *testing.T) {
		fakes := newAvailabilityFakes()
		ctx, cancel := context.WithCancel(context.Background())
		fakes.buildOnce = cancel
		if _, err := checkPlatform(ctx, availabilityTestOptions(), fakes.deps()); !errors.Is(err, context.Canceled) {
			t.Fatalf("checkPlatform() error = %v, want context.Canceled", err)
		}
		if !slices.Equal(fakes.steps, []string{"build"}) {
			t.Errorf("steps = %v, want only the build check", fakes.steps)
		}
	})

	t.Run("during the probe", func(t *testing.T) {
		fakes := newAvailabilityFakes()
		ctx, cancel := context.WithCancel(context.Background())
		fakes.probeOnce = cancel
		if _, err := checkPlatform(ctx, availabilityTestOptions(), fakes.deps()); !errors.Is(err, context.Canceled) {
			t.Fatalf("checkPlatform() error = %v, want context.Canceled", err)
		}
		if fakes.launcher.closes != 1 || fakes.helper.closes != 1 {
			t.Errorf("staged closes = launcher %d, helper %d; want 1 each", fakes.launcher.closes, fakes.helper.closes)
		}
		if fakes.closer.closes != 0 {
			t.Errorf("desktop closes = %d, want 0", fakes.closer.closes)
		}
	})
}

func TestCheckPlatformAbsence(t *testing.T) {
	cases := []struct {
		name     string
		setup    func(*availabilityFakes)
		wantStep string
		wantText string
	}{
		{
			name:     "old build",
			setup:    func(f *availabilityFakes) { f.buildErr = unavailableReason(errors.New("Windows build 22631 is older")) },
			wantStep: "build",
			wantText: "older",
		},
		{
			name:     "launcher not found",
			setup:    func(f *availabilityFakes) { f.stageErr = classifyLaunchFilesError(errMXCLauncherNotFound) },
			wantStep: "stage",
			wantText: "MXC launcher not found",
		},
		{
			name: "probe failure",
			setup: func(f *availabilityFakes) {
				f.probeErr = unavailableReason(errors.New("launcher --probe failed: exit status 1"))
			},
			wantStep: "probe",
			wantText: "exit status 1",
		},
		{
			name:     "lower tier",
			setup:    func(f *availabilityFakes) { f.probeOut = []byte(`{"tier":"appcontainer-dacl"}`) },
			wantStep: "probe",
			wantText: `want "base-container"`,
		},
		{
			name:     "missing tier",
			setup:    func(f *availabilityFakes) { f.probeOut = []byte(`{}`) },
			wantStep: "probe",
			wantText: `want "base-container"`,
		},
		{
			name: "desktop failure",
			setup: func(f *availabilityFakes) {
				f.desktopErr = unavailableReason(errors.New("create session desktop: CreateDesktop denied"))
			},
			wantStep: "desktop",
			wantText: "CreateDesktop denied",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fakes := newAvailabilityFakes()
			tc.setup(fakes)
			_, err := checkPlatform(context.Background(), availabilityTestOptions(), fakes.deps())
			if err == nil {
				t.Fatal("checkPlatform() returned no error")
			}
			if !errors.Is(err, ErrSandboxPlatformUnavailable) {
				t.Errorf("error %v is not platform absence", err)
			}
			if errors.Is(err, ErrSandboxIntegrity) {
				t.Errorf("error %v is classified as integrity failure", err)
			}
			if !strings.Contains(err.Error(), tc.wantText) {
				t.Errorf("error %q does not contain %q", err, tc.wantText)
			}
			if got := fakes.steps[len(fakes.steps)-1]; got != tc.wantStep {
				t.Errorf("last step = %q, want %q (steps %v)", got, tc.wantStep, fakes.steps)
			}
			if tc.wantStep != "build" && tc.wantStep != "stage" {
				if fakes.launcher.closes != 1 || fakes.helper.closes != 1 {
					t.Errorf("staged closes = launcher %d, helper %d; want 1 each", fakes.launcher.closes, fakes.helper.closes)
				}
			}
			if fakes.closer.closes != 0 {
				t.Errorf("desktop closes = %d, want 0", fakes.closer.closes)
			}
		})
	}
}

func TestCheckPlatformHardErrors(t *testing.T) {
	hardStage := errors.New("resolve MXC launch files: access is denied")
	cases := []struct {
		name     string
		setup    func(*availabilityFakes)
		wantInt  bool
		wantStep string
	}{
		{
			name: "registry read failure",
			setup: func(f *availabilityFakes) {
				f.buildErr = errors.New("open Windows version registry key: access is denied")
			},
			wantStep: "build",
		},
		{
			name: "staging integrity failure",
			setup: func(f *availabilityFakes) {
				f.stageErr = fmt.Errorf("%w: launcher digest mismatch", ErrSandboxIntegrity)
			},
			wantInt:  true,
			wantStep: "stage",
		},
		{
			name:     "integrity with a missing launcher",
			setup:    func(f *availabilityFakes) { f.stageErr = errors.Join(ErrSandboxIntegrity, errMXCLauncherNotFound) },
			wantInt:  true,
			wantStep: "stage",
		},
		{
			name:     "staging storage failure",
			setup:    func(f *availabilityFakes) { f.stageErr = hardStage },
			wantStep: "stage",
		},
		{
			name: "process identity failure",
			setup: func(f *availabilityFakes) {
				f.identityErr = errors.New("read Steiner process creation time: access is denied")
			},
			wantStep: "identity",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fakes := newAvailabilityFakes()
			tc.setup(fakes)
			_, err := checkPlatform(context.Background(), availabilityTestOptions(), fakes.deps())
			if err == nil {
				t.Fatal("checkPlatform() returned no error")
			}
			if errors.Is(err, ErrSandboxPlatformUnavailable) {
				t.Errorf("hard error %v was classified as platform absence", err)
			}
			if got := errors.Is(err, ErrSandboxIntegrity); got != tc.wantInt {
				t.Errorf("integrity classification = %v, want %v (error %v)", got, tc.wantInt, err)
			}
			if got := fakes.steps[len(fakes.steps)-1]; got != tc.wantStep {
				t.Errorf("last step = %q, want %q (steps %v)", got, tc.wantStep, fakes.steps)
			}
			if tc.wantStep == "identity" {
				if fakes.launcher.closes != 1 || fakes.helper.closes != 1 || fakes.closer.closes != 1 {
					t.Errorf("closes = launcher %d, helper %d, desktop %d; want 1 each",
						fakes.launcher.closes, fakes.helper.closes, fakes.closer.closes)
				}
			}
		})
	}
}

func TestAvailabilityCloseReportsErrorsOnce(t *testing.T) {
	launcher := &availabilityTestHeldFile{path: availabilityTestLauncher, closeErr: errors.New("handle busy")}
	desktop := &availabilityTestCloser{closeErr: errors.New("desktop busy")}
	rt := &mxcRuntime{
		files:         mxcLaunchFiles{Dir: availabilityTestDir, Launcher: launcher, own: &launchOwnership{files: []heldFile{launcher}}},
		desktop:       `WinSta0\steiner-sbx-4242`,
		desktopCloser: desktop,
	}
	a := Availability{rt: rt}
	err := a.Close()
	if err == nil {
		t.Fatal("Close() returned no error")
	}
	for _, want := range []string{"handle busy", "close session desktop"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("Close() error %q does not contain %q", err, want)
		}
	}
	if err := a.Close(); err == nil {
		t.Error("second Close() returned no error")
	}
	if launcher.closes != 1 || desktop.closes != 1 {
		t.Errorf("closes = launcher %d, desktop %d; want 1 each", launcher.closes, desktop.closes)
	}
}

func TestUnavailableReasonKeepsIntegrity(t *testing.T) {
	if got := unavailableReason(ErrSandboxIntegrity); !errors.Is(got, ErrSandboxIntegrity) || errors.Is(got, ErrSandboxPlatformUnavailable) {
		t.Errorf("unavailableReason(integrity) = %v, want the integrity error unchanged", got)
	}
	joined := errors.Join(ErrSandboxIntegrity, errMXCLauncherNotFound)
	if got := unavailableReason(joined); !errors.Is(got, ErrSandboxIntegrity) || errors.Is(got, ErrSandboxPlatformUnavailable) {
		t.Errorf("unavailableReason(integrity+missing) = %v, want the integrity error unchanged", got)
	}
	cause := errors.New("Windows build 22631 is older")
	if got := unavailableReason(cause); !errors.Is(got, ErrSandboxPlatformUnavailable) || !errors.Is(got, cause) {
		t.Errorf("unavailableReason(cause) = %v, want both the sentinel and the cause", got)
	}
}

func TestClassifyLaunchFilesError(t *testing.T) {
	storage := errors.New("create protected directory: access is denied")
	integrity := fmt.Errorf("%w: helper digest mismatch", ErrSandboxIntegrity)
	joined := errors.Join(ErrSandboxIntegrity, errMXCLauncherNotFound)
	cases := []struct {
		name          string
		err           error
		wantNil       bool
		wantAbsent    bool
		wantIntegrity bool
	}{
		{name: "nil", err: nil, wantNil: true},
		{name: "missing launcher", err: errMXCLauncherNotFound, wantAbsent: true},
		{name: "wrapped missing launcher", err: fmt.Errorf("resolve launch files: %w", errMXCLauncherNotFound), wantAbsent: true},
		{name: "integrity", err: integrity, wantIntegrity: true},
		{name: "integrity and missing", err: joined, wantIntegrity: true},
		{name: "storage", err: storage},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := classifyLaunchFilesError(tc.err)
			if tc.wantNil {
				if got != nil {
					t.Fatalf("classifyLaunchFilesError(nil) = %v, want nil", got)
				}
				return
			}
			if errors.Is(got, ErrSandboxPlatformUnavailable) != tc.wantAbsent {
				t.Errorf("absence = %v, want %v (error %v)", errors.Is(got, ErrSandboxPlatformUnavailable), tc.wantAbsent, got)
			}
			if errors.Is(got, ErrSandboxIntegrity) != tc.wantIntegrity {
				t.Errorf("integrity = %v, want %v (error %v)", errors.Is(got, ErrSandboxIntegrity), tc.wantIntegrity, got)
			}
			if !tc.wantAbsent && !tc.wantIntegrity && !errors.Is(got, tc.err) {
				t.Errorf("hard failure %v did not keep its cause", got)
			}
		})
	}
}

func TestMXCProbeTier(t *testing.T) {
	cases := []struct {
		name    string
		stdout  string
		wantErr bool
	}{
		{name: "base container", stdout: `{"tier":"base-container","features":["deny-paths"]}`},
		{name: "lower tier", stdout: `{"tier":"appcontainer-dacl"}`, wantErr: true},
		{name: "missing tier", stdout: `{}`, wantErr: true},
		{name: "empty output", stdout: ``, wantErr: true},
		{name: "not json", stdout: `tier: base-container`, wantErr: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			tier, err := mxcProbeTier([]byte(tc.stdout))
			if (err != nil) != tc.wantErr {
				t.Fatalf("mxcProbeTier(%q) error = %v, wantErr %v", tc.stdout, err, tc.wantErr)
			}
			if !tc.wantErr && tier != mxcProbeRequiredTier {
				t.Errorf("tier = %q, want %q", tier, mxcProbeRequiredTier)
			}
		})
	}
}

func TestMXCWindowsBuildSupported(t *testing.T) {
	cases := []struct {
		name    string
		build   uint32
		ubr     uint32
		wantErr bool
	}{
		{name: "24H2 below the servicing floor", build: 26100, ubr: 9277, wantErr: true},
		{name: "24H2 at the servicing floor", build: 26100, ubr: 9278},
		{name: "24H2 above the servicing floor", build: 26100, ubr: 10400},
		{name: "25H2 below the servicing floor", build: 26200, ubr: 9277, wantErr: true},
		{name: "25H2 at the servicing floor", build: 26200, ubr: 9278},
		{name: "newer build without the revision", build: 26300, ubr: 0},
		{name: "older build", build: 22631, ubr: 5000, wantErr: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := mxcWindowsBuildSupported(tc.build, tc.ubr)
			if (err != nil) != tc.wantErr {
				t.Fatalf("mxcWindowsBuildSupported(%d, %d) error = %v, wantErr %v", tc.build, tc.ubr, err, tc.wantErr)
			}
			if err != nil && !errors.Is(err, ErrSandboxPlatformUnavailable) {
				t.Errorf("error %v is not platform absence", err)
			}
			if err != nil && errors.Is(err, ErrSandboxIntegrity) {
				t.Errorf("error %v is classified as integrity failure", err)
			}
		})
	}
}

func TestNewMXCProbeCommand(t *testing.T) {
	env := []string{"SystemRoot=C:\\Windows", "PATH=C:\\Windows\\System32"}
	cmd := newMXCProbeCommand(context.Background(), availabilityTestLauncher, availabilityTestDir, env)
	if cmd.Path != availabilityTestLauncher {
		t.Errorf("Path = %q, want the absolute launcher path %q", cmd.Path, availabilityTestLauncher)
	}
	if want := []string{availabilityTestLauncher, mxcProbeFlag}; !slices.Equal(cmd.Args, want) {
		t.Errorf("Args = %v, want %v", cmd.Args, want)
	}
	if cmd.Dir != availabilityTestDir {
		t.Errorf("Dir = %q, want the held launcher version directory %q", cmd.Dir, availabilityTestDir)
	}
	if !slices.Equal(cmd.Env, env) {
		t.Errorf("Env = %v, want exactly %v", cmd.Env, env)
	}
	if len(cmd.ExtraFiles) != 0 {
		t.Errorf("ExtraFiles = %v, want none", cmd.ExtraFiles)
	}
}

func TestRunMXCProbe(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the probe fixture is a POSIX shell script")
	}
	dir := t.TempDir()
	workDir := filepath.Join(dir, "version")
	if err := os.Mkdir(workDir, 0o700); err != nil {
		t.Fatalf("mkdir work dir: %v", err)
	}
	writeScript := func(name, body string) string {
		t.Helper()
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, []byte("#!/bin/sh\n"+body), 0o700); err != nil {
			t.Fatalf("write %s: %v", name, err)
		}
		return path
	}

	t.Run("argv cwd env and stdout", func(t *testing.T) {
		launcher := writeScript("launcher", "pwd\nprintf '%s\\n' \"$@\"\necho \"mark=$MARK\"\n")
		env := []string{"MARK=present", "PATH=/usr/bin:/bin"}
		out, err := runMXCProbe(context.Background(), launcher, workDir, env)
		if err != nil {
			t.Fatalf("runMXCProbe() error: %v", err)
		}
		lines := strings.Split(strings.TrimSpace(string(out)), "\n")
		want := []string{workDir, mxcProbeFlag, "mark=present"}
		if !slices.Equal(lines, want) {
			t.Errorf("probe output = %q, want %q", lines, want)
		}
	})

	t.Run("exit status is platform absence", func(t *testing.T) {
		launcher := writeScript("failing", "echo 'first failure' >&2\necho 'second line' >&2\nexit 3\n")
		_, err := runMXCProbe(context.Background(), launcher, workDir, []string{"PATH=/usr/bin:/bin"})
		if err == nil {
			t.Fatal("runMXCProbe() returned no error")
		}
		if !errors.Is(err, ErrSandboxPlatformUnavailable) {
			t.Errorf("error %v is not platform absence", err)
		}
		var exitErr *exec.ExitError
		if !errors.As(err, &exitErr) {
			t.Errorf("error %v does not preserve the launcher exit status", err)
		}
		for _, want := range []string{"launcher --probe failed", "exit status 3", "first failure"} {
			if !strings.Contains(err.Error(), want) {
				t.Errorf("error %q does not contain %q", err, want)
			}
		}
		if strings.Contains(err.Error(), "second line") {
			t.Errorf("error %q carries more than the first stderr line", err)
		}
	})

	t.Run("internal deadline is platform absence", func(t *testing.T) {
		launcher := writeScript("deadline", "exec /bin/sleep 30\n")
		previous := mxcProbeDeadline
		mxcProbeDeadline = 100 * time.Millisecond
		t.Cleanup(func() { mxcProbeDeadline = previous })
		_, err := runMXCProbe(context.Background(), launcher, workDir, []string{"PATH=/usr/bin:/bin"})
		if !errors.Is(err, ErrSandboxPlatformUnavailable) {
			t.Fatalf("runMXCProbe() error = %v, want platform absence", err)
		}
		if !strings.Contains(err.Error(), "timed out") {
			t.Errorf("error %q does not name the probe deadline", err)
		}
	})

	t.Run("caller cancellation propagates", func(t *testing.T) {
		launcher := writeScript("slow", "exec /bin/sleep 30\n")
		ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
		defer cancel()
		_, err := runMXCProbe(ctx, launcher, workDir, []string{"PATH=/usr/bin:/bin"})
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("runMXCProbe() error = %v, want context.DeadlineExceeded", err)
		}
		if errors.Is(err, ErrSandboxPlatformUnavailable) {
			t.Errorf("caller cancellation %v was classified as platform absence", err)
		}
	})

	t.Run("failed start is hard", func(t *testing.T) {
		missing := filepath.Join(dir, "missing-launcher")
		_, err := runMXCProbe(context.Background(), missing, workDir, []string{"PATH=/usr/bin:/bin"})
		if err == nil {
			t.Fatal("runMXCProbe() returned no error for a missing launcher")
		}
		if errors.Is(err, ErrSandboxPlatformUnavailable) {
			t.Errorf("start failure %v was classified as platform absence", err)
		}
		if !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("start failure %v does not preserve the missing-executable identity", err)
		}
	})

	t.Run("unusable working directory is hard", func(t *testing.T) {
		launcher := writeScript("launcher-cwd", "exit 0\n")
		missingDir := filepath.Join(dir, "missing-dir")
		_, err := runMXCProbe(context.Background(), launcher, missingDir, []string{"PATH=/usr/bin:/bin"})
		if err == nil {
			t.Fatal("runMXCProbe() returned no error for a missing working directory")
		}
		if errors.Is(err, ErrSandboxPlatformUnavailable) {
			t.Errorf("setup failure %v was classified as platform absence", err)
		}
		if !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("setup failure %v does not preserve the missing-directory identity", err)
		}
	})

	t.Run("refused executable is hard", func(t *testing.T) {
		if os.Geteuid() == 0 {
			t.Skip("root may execute a file without the execute bit")
		}
		launcher := filepath.Join(dir, "not-executable")
		if err := os.WriteFile(launcher, []byte("#!/bin/sh\nexit 0\n"), 0o600); err != nil {
			t.Fatalf("write launcher: %v", err)
		}
		_, err := runMXCProbe(context.Background(), launcher, workDir, []string{"PATH=/usr/bin:/bin"})
		if err == nil {
			t.Fatal("runMXCProbe() returned no error for a non-executable launcher")
		}
		if errors.Is(err, ErrSandboxPlatformUnavailable) {
			t.Errorf("access failure %v was classified as platform absence", err)
		}
		if !errors.Is(err, fs.ErrPermission) {
			t.Errorf("access failure %v does not preserve the permission identity", err)
		}
	})
}

func TestCheckPlatformCleanupFailureIsHard(t *testing.T) {
	t.Run("absence cause with a failed teardown", func(t *testing.T) {
		fakes := newAvailabilityFakes()
		fakes.desktopErr = unavailableReason(errors.New("create session desktop: CreateDesktop denied"))
		fakes.launcher.closeErr = errors.New("handle busy")
		_, err := checkPlatform(context.Background(), availabilityTestOptions(), fakes.deps())
		if err == nil {
			t.Fatal("checkPlatform() returned no error")
		}
		if !errors.Is(err, ErrSandboxCleanup) {
			t.Errorf("error %v is not the hard cleanup classification", err)
		}
		if errors.Is(err, ErrSandboxPlatformUnavailable) {
			t.Errorf("error %v still reads as a clean absence", err)
		}
		for _, want := range []string{"CreateDesktop denied", "handle busy"} {
			if !strings.Contains(err.Error(), want) {
				t.Errorf("error %q lost the diagnostic %q", err, want)
			}
		}
		if fakes.launcher.closes != 1 || fakes.helper.closes != 1 {
			t.Errorf("staged closes = launcher %d, helper %d; want 1 each", fakes.launcher.closes, fakes.helper.closes)
		}
	})

	t.Run("cancellation with a failed teardown stays hard", func(t *testing.T) {
		fakes := newAvailabilityFakes()
		fakes.helper.closeErr = errors.New("handle busy")
		ctx, cancel := context.WithCancel(context.Background())
		fakes.probeOnce = cancel
		_, err := checkPlatform(ctx, availabilityTestOptions(), fakes.deps())
		if !errors.Is(err, ErrSandboxCleanup) {
			t.Fatalf("error %v is not the hard cleanup classification", err)
		}
		if !errors.Is(err, context.Canceled) {
			t.Errorf("error %v lost the caller cancellation", err)
		}
		if errors.Is(err, ErrSandboxPlatformUnavailable) {
			t.Errorf("error %v was classified as platform absence", err)
		}
	})

	t.Run("integrity identity survives", func(t *testing.T) {
		err := &availabilityCleanupError{
			cause:   fmt.Errorf("%w: launcher digest mismatch", ErrSandboxIntegrity),
			cleanup: errors.New("handle busy"),
		}
		if !errors.Is(err, ErrSandboxCleanup) || !errors.Is(err, ErrSandboxIntegrity) {
			t.Errorf("error %v lost the cleanup or integrity classification", err)
		}
		if errors.Is(err, ErrSandboxPlatformUnavailable) {
			t.Errorf("error %v was classified as platform absence", err)
		}
		for _, want := range []string{"launcher digest mismatch", "handle busy"} {
			if !strings.Contains(err.Error(), want) {
				t.Errorf("error %q lost the diagnostic %q", err, want)
			}
		}
	})
}
