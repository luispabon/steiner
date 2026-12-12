package main

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/luispabon/steiner/internal/config"
	"github.com/luispabon/steiner/internal/sandbox"
)

// sandboxCheckHelperEnv makes the test binary run the real main entry point, so
// subprocess tests observe the process status main produces.
const sandboxCheckHelperEnv = "STEINER_SANDBOX_CHECK_CLI_HELPER"

func init() {
	if os.Getenv(sandboxCheckHelperEnv) != "1" {
		return
	}
	main()
	os.Exit(0)
}

// sandboxCheckStubs records and controls the three steps the check drives.
type sandboxCheckStubs struct {
	sandbox    *sandbox.Sandbox
	status     string
	detail     string
	buildErr   error
	launchErr  error
	cleanupErr error

	buildCalls   int
	launchCalls  int
	cleanupCalls int
	order        []string
}

// stubSandboxCheckSteps replaces the check's build, launch and cleanup steps.
func stubSandboxCheckSteps(t *testing.T, stubs *sandboxCheckStubs) {
	t.Helper()
	oldBuild, oldLaunch, oldCleanup := sandboxCheckBuild, sandboxCheckLaunch, sandboxCheckCleanup
	t.Cleanup(func() {
		sandboxCheckBuild, sandboxCheckLaunch, sandboxCheckCleanup = oldBuild, oldLaunch, oldCleanup
	})
	sandboxCheckBuild = func(*config.Config, string, string, string, *startupLogger, runtimeBuildOptions) (*sandbox.Sandbox, string, string, error) {
		stubs.buildCalls++
		stubs.order = append(stubs.order, "build")
		return stubs.sandbox, stubs.status, stubs.detail, stubs.buildErr
	}
	sandboxCheckLaunch = func(context.Context, *sandbox.Sandbox, io.Writer) error {
		stubs.launchCalls++
		stubs.order = append(stubs.order, "launch")
		return stubs.launchErr
	}
	sandboxCheckCleanup = func(*sandbox.Sandbox) error {
		stubs.cleanupCalls++
		stubs.order = append(stubs.order, "cleanup")
		return stubs.cleanupErr
	}
}

func TestReportSandboxCheckStatuses(t *testing.T) {
	cleanupErr := errors.New("cleanup failed")
	launchErr := errors.New("start sandbox: run launch probe: exit status 1")

	tests := []struct {
		name        string
		status      string
		detail      string
		sandbox     *sandbox.Sandbox
		launchErr   error
		cleanupErr  error
		wantExit    int
		wantErrs    []string
		wantOutput  bool
		wantLaunch  bool
		wantCleanup bool
	}{
		{
			name:        "active",
			status:      "active",
			sandbox:     &sandbox.Sandbox{},
			wantOutput:  true,
			wantLaunch:  true,
			wantCleanup: true,
		},
		{
			name:        "active with failed launch",
			status:      "active",
			sandbox:     &sandbox.Sandbox{},
			launchErr:   launchErr,
			wantExit:    1,
			wantErrs:    []string{"run launch probe"},
			wantLaunch:  true,
			wantCleanup: true,
		},
		{
			name:        "active with failed launch and release",
			status:      "active",
			sandbox:     &sandbox.Sandbox{},
			launchErr:   launchErr,
			cleanupErr:  cleanupErr,
			wantExit:    1,
			wantErrs:    []string{"run launch probe", "release sandbox: cleanup failed"},
			wantLaunch:  true,
			wantCleanup: true,
		},
		{
			name:        "active with failed release",
			status:      "active",
			sandbox:     &sandbox.Sandbox{},
			cleanupErr:  cleanupErr,
			wantExit:    1,
			wantErrs:    []string{"release sandbox: cleanup failed"},
			wantLaunch:  true,
			wantCleanup: true,
		},
		{
			name:     "active without a sandbox",
			status:   "active",
			wantExit: 1,
			wantErrs: []string{"no sandbox was constructed"},
		},
		{
			name:     "unavailable",
			status:   "unavailable",
			detail:   "windows build 26100.1000 is older than the MXC minimum build 26100.9278",
			wantExit: sandboxCheckUnavailableExit,
			wantErrs: []string{"sandbox unavailable on this host: windows build 26100.1000"},
		},
		{
			name:     "unavailable without a reason",
			status:   "unavailable",
			wantExit: sandboxCheckUnavailableExit,
			wantErrs: []string{"sandbox unavailable on this host"},
		},
		{
			name:     "bypassed",
			status:   "bypassed",
			detail:   "sandbox.enabled=false",
			wantExit: sandboxCheckUnavailableExit,
			wantErrs: []string{"sandbox is disabled for this run: sandbox.enabled=false"},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			stubs := &sandboxCheckStubs{sandbox: tc.sandbox, launchErr: tc.launchErr, cleanupErr: tc.cleanupErr}
			stubSandboxCheckSteps(t, stubs)

			var out bytes.Buffer
			err := reportSandboxCheck(context.Background(), &out, io.Discard, tc.sandbox, tc.status, tc.detail)

			if tc.wantExit == 0 {
				if err != nil {
					t.Fatalf("reportSandboxCheck() error = %v, want nil", err)
				}
			} else if got := exitStatus(err); got != tc.wantExit {
				t.Errorf("exitStatus() = %d, want %d", got, tc.wantExit)
			}
			for _, want := range tc.wantErrs {
				if err == nil || !strings.Contains(err.Error(), want) {
					t.Fatalf("reportSandboxCheck() error = %v, want it to contain %q", err, want)
				}
			}
			gotOutput := strings.Contains(out.String(), "sandbox active")
			if gotOutput != tc.wantOutput {
				t.Errorf("output = %q, want sandbox active output = %t", out.String(), tc.wantOutput)
			}
			wantLaunch, wantCleanup := 0, 0
			if tc.wantLaunch {
				wantLaunch = 1
			}
			if tc.wantCleanup {
				wantCleanup = 1
			}
			if stubs.launchCalls != wantLaunch {
				t.Errorf("launch calls = %d, want %d", stubs.launchCalls, wantLaunch)
			}
			if stubs.cleanupCalls != wantCleanup {
				t.Errorf("cleanup calls = %d, want %d", stubs.cleanupCalls, wantCleanup)
			}
		})
	}
}

// TestReportSandboxCheckLaunchesBeforeReleasing pins the order: a failed launch
// still releases the sandbox, and success is only reported after both steps.
func TestReportSandboxCheckLaunchesBeforeReleasing(t *testing.T) {
	tests := []struct {
		name       string
		launchErr  error
		cleanupErr error
	}{
		{name: "launch and release succeed"},
		{name: "launch fails", launchErr: errors.New("start sandbox: run launch probe: exit status 1")},
		{name: "launch and release fail", launchErr: errors.New("launch failed"), cleanupErr: errors.New("release failed")},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			stubs := &sandboxCheckStubs{sandbox: &sandbox.Sandbox{}, launchErr: tc.launchErr, cleanupErr: tc.cleanupErr}
			stubSandboxCheckSteps(t, stubs)

			var out bytes.Buffer
			err := reportSandboxCheck(context.Background(), &out, io.Discard, stubs.sandbox, "active", "")

			if !slices.Equal(stubs.order, []string{"launch", "cleanup"}) {
				t.Fatalf("step order = %v, want the launch before the release", stubs.order)
			}
			if (tc.launchErr != nil || tc.cleanupErr != nil) && err == nil {
				t.Fatal("reportSandboxCheck() error = nil, want the step failure")
			}
			if err != nil && strings.Contains(out.String(), "sandbox active") {
				t.Fatalf("output = %q, want no success output before the failure", out.String())
			}
		})
	}
}

// runSandboxCheckCommand executes the root command with args and returns its
// streams and error.
func runSandboxCheckCommand(t *testing.T, args ...string) (string, string, error) {
	t.Helper()
	root := newRootCommand()
	var stdout, stderr bytes.Buffer
	root.SetOut(&stdout)
	root.SetErr(&stderr)
	root.SetArgs(args)
	err := root.Execute()
	return stdout.String(), stderr.String(), err
}

// TestRunSandboxCheckThroughCommand drives the command end to end with the
// startup, launch and cleanup steps stubbed, so it covers the wiring the unit
// tests above skip.
func TestRunSandboxCheckThroughCommand(t *testing.T) {
	tests := []struct {
		name        string
		stubs       sandboxCheckStubs
		wantExit    int
		wantErrs    []string
		wantOutput  bool
		wantBuild   int
		wantLaunch  int
		wantCleanup int
	}{
		{
			name:        "active",
			stubs:       sandboxCheckStubs{sandbox: &sandbox.Sandbox{}, status: "active"},
			wantOutput:  true,
			wantBuild:   1,
			wantLaunch:  1,
			wantCleanup: 1,
		},
		{
			name:        "active with failed launch",
			stubs:       sandboxCheckStubs{sandbox: &sandbox.Sandbox{}, status: "active", launchErr: errors.New("start sandbox: run launch probe: exit status 1")},
			wantExit:    1,
			wantErrs:    []string{"run launch probe"},
			wantBuild:   1,
			wantLaunch:  1,
			wantCleanup: 1,
		},
		{
			name:      "unavailable",
			stubs:     sandboxCheckStubs{status: "unavailable", detail: "bwrap not found on PATH"},
			wantExit:  sandboxCheckUnavailableExit,
			wantErrs:  []string{"sandbox unavailable on this host: bwrap not found on PATH"},
			wantBuild: 1,
		},
		{
			name:      "bypassed",
			stubs:     sandboxCheckStubs{status: "bypassed", detail: "sandbox.enabled=false"},
			wantExit:  sandboxCheckUnavailableExit,
			wantErrs:  []string{"sandbox is disabled for this run: sandbox.enabled=false"},
			wantBuild: 1,
		},
		{
			name:      "startup error",
			stubs:     sandboxCheckStubs{buildErr: errors.New("sandbox setup: broken")},
			wantExit:  1,
			wantErrs:  []string{"start sandbox: sandbox setup: broken"},
			wantBuild: 1,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			stubs := tc.stubs
			stubSandboxCheckSteps(t, &stubs)

			stdout, _, err := runSandboxCheckCommand(t, "sandbox", "check", "--trust-project-config")

			if tc.wantExit == 0 {
				if err != nil {
					t.Fatalf("Execute() error = %v, want nil", err)
				}
			} else {
				if got := exitStatus(err); got != tc.wantExit {
					t.Errorf("exitStatus() = %d, want %d (error %v)", got, tc.wantExit, err)
				}
			}
			for _, want := range tc.wantErrs {
				if err == nil || !strings.Contains(err.Error(), want) {
					t.Fatalf("Execute() error = %v, want it to contain %q", err, want)
				}
			}
			if got, want := strings.Contains(stdout, "sandbox active"), tc.wantOutput; got != want {
				t.Errorf("stdout = %q, want sandbox active output = %t", stdout, want)
			}
			if stubs.buildCalls != tc.wantBuild {
				t.Errorf("build calls = %d, want %d", stubs.buildCalls, tc.wantBuild)
			}
			if stubs.launchCalls != tc.wantLaunch {
				t.Errorf("launch calls = %d, want %d", stubs.launchCalls, tc.wantLaunch)
			}
			if stubs.cleanupCalls != tc.wantCleanup {
				t.Errorf("cleanup calls = %d, want %d", stubs.cleanupCalls, tc.wantCleanup)
			}
		})
	}
}

func TestSandboxCheckTrustRejectionSkipsBuild(t *testing.T) {
	withProjectTrustSeams(t)
	isInteractiveTerminal = func() bool { return false }
	inspectProject = func(config.LoadOptions) (config.ProjectInspection, error) {
		return config.ProjectInspection{ProjectRoot: "/untrusted-project"}, nil
	}
	stubs := &sandboxCheckStubs{status: "active", sandbox: &sandbox.Sandbox{}}
	stubSandboxCheckSteps(t, stubs)

	stdout, _, err := runSandboxCheckCommand(t, "sandbox", "check")

	if got := exitStatus(err); got != 1 {
		t.Fatalf("exitStatus() = %d, want 1 for an untrusted project (error %v)", got, err)
	}
	if err == nil || !strings.Contains(err.Error(), "is not trusted") {
		t.Fatalf("Execute() error = %v, want a trust refusal", err)
	}
	if stubs.buildCalls != 0 {
		t.Errorf("build calls = %d, want none before the trust refusal", stubs.buildCalls)
	}
	if strings.Contains(stdout, "sandbox active") {
		t.Errorf("stdout = %q, want no success output", stdout)
	}
}

func TestSandboxCheckExplicitTrustStartsSandbox(t *testing.T) {
	withProjectTrustSeams(t)
	isInteractiveTerminal = func() bool { return false }
	inspectProject = func(config.LoadOptions) (config.ProjectInspection, error) {
		return config.ProjectInspection{ProjectRoot: "/explicit-project"}, nil
	}
	stubs := &sandboxCheckStubs{status: "active", sandbox: &sandbox.Sandbox{}}
	stubSandboxCheckSteps(t, stubs)

	stdout, stderr, err := runSandboxCheckCommand(t, "sandbox", "check", "--trust-project-config")

	if err != nil {
		t.Fatalf("Execute() error = %v, want nil", err)
	}
	if !strings.Contains(stdout, "sandbox active") {
		t.Fatalf("stdout = %q, want the success line", stdout)
	}
	if !strings.Contains(stderr, "--trust-project-config") {
		t.Fatalf("stderr = %q, want the explicit trust notice", stderr)
	}
	if stubs.buildCalls != 1 || stubs.launchCalls != 1 || stubs.cleanupCalls != 1 {
		t.Fatalf("calls = %d/%d/%d, want 1/1/1", stubs.buildCalls, stubs.launchCalls, stubs.cleanupCalls)
	}
}

// TestSandboxCheckProcessExitStatus runs the real main entry point in a
// subprocess so the statuses the shell observes come from the process boundary.
func TestSandboxCheckProcessExitStatus(t *testing.T) {
	tests := []struct {
		name       string
		args       []string
		env        []string
		wantCode   int
		wantStderr string
	}{
		{
			name:       "untrusted project",
			args:       []string{"sandbox", "check"},
			wantCode:   1,
			wantStderr: "is not trusted",
		},
		{
			name:       "disabled sandbox",
			args:       []string{"sandbox", "check", "--trust-project-config"},
			wantCode:   sandboxCheckUnavailableExit,
			wantStderr: "sandbox is disabled for this run",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			project := t.TempDir()
			configDir := filepath.Join(project, ".steiner")
			if err := os.MkdirAll(configDir, 0o755); err != nil {
				t.Fatalf("MkdirAll(%q) error = %v", configDir, err)
			}
			if err := os.WriteFile(filepath.Join(configDir, "config.yaml"), []byte("sandbox:\n  enabled: false\n"), 0o644); err != nil {
				t.Fatalf("write project config: %v", err)
			}

			env := sandboxCheckChildEnv(t, t.TempDir(), tc.env...)
			stdout, stderr, code := runSandboxCheckProcess(t, project, env, tc.args...)

			if code != tc.wantCode {
				t.Fatalf("exit code = %d, want %d; stdout = %q; stderr = %q", code, tc.wantCode, stdout, stderr)
			}
			if !strings.Contains(stderr, tc.wantStderr) {
				t.Fatalf("stderr = %q, want it to contain %q", stderr, tc.wantStderr)
			}
			if strings.Contains(stdout, "sandbox active") {
				t.Fatalf("stdout = %q, want no success output", stdout)
			}
		})
	}
}

// runSandboxCheckProcess runs the test binary through the real main entry point
// with dir as its working directory and returns its streams and exit status.
func runSandboxCheckProcess(t *testing.T, dir string, env []string, args ...string) (string, string, int) {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatalf("resolve test executable: %v", err)
	}
	cmd := exec.Command(exe, args...)
	cmd.Dir = dir
	cmd.Env = append(env, sandboxCheckHelperEnv+"=1")
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	runErr := cmd.Run()
	if runErr == nil {
		return stdout.String(), stderr.String(), 0
	}
	var exitErr *exec.ExitError
	if !errors.As(runErr, &exitErr) {
		t.Fatalf("run sandbox check subprocess: %v", runErr)
	}
	return stdout.String(), stderr.String(), exitErr.ExitCode()
}

// sandboxCheckChildEnv builds a subprocess environment from an explicit
// allowlist instead of inheriting the host's: a temp profile with its config,
// cache, state and tmp dirs inside home, the entries the platform needs to
// start a process, and the entries the test requests. Nothing else crosses over,
// so no host credential or Steiner setting reaches the child.
func sandboxCheckChildEnv(t *testing.T, home string, extra ...string) []string {
	t.Helper()
	tmpDir := filepath.Join(home, "tmp")
	dirs := []string{
		tmpDir,
		filepath.Join(home, ".config"),
		filepath.Join(home, ".local", "state"),
		filepath.Join(home, ".cache"),
	}
	if runtime.GOOS == "windows" {
		dirs = append(dirs, filepath.Join(home, "AppData", "Roaming"), filepath.Join(home, "AppData", "Local"))
	}
	for _, dir := range dirs {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatalf("MkdirAll(%q) error = %v", dir, err)
		}
	}

	env := []string{
		"HOME=" + home,
		"XDG_CONFIG_HOME=" + filepath.Join(home, ".config"),
		"XDG_STATE_HOME=" + filepath.Join(home, ".local", "state"),
		"XDG_CACHE_HOME=" + filepath.Join(home, ".cache"),
		"TMPDIR=" + tmpDir,
	}
	if runtime.GOOS == "windows" {
		env = append(env,
			"USERPROFILE="+home,
			"APPDATA="+filepath.Join(home, "AppData", "Roaming"),
			"LOCALAPPDATA="+filepath.Join(home, "AppData", "Local"),
			"TEMP="+tmpDir,
			"TMP="+tmpDir,
		)
		for _, name := range []string{"SystemRoot", "WINDIR"} {
			if value, ok := os.LookupEnv(name); ok {
				env = append(env, name+"="+value)
			}
		}
	}
	return append(env, extra...)
}

func TestExitStatusDefaultsToOne(t *testing.T) {
	if got := exitStatus(errors.New("start sandbox: broken")); got != 1 {
		t.Errorf("exitStatus() = %d, want 1", got)
	}
}

func TestRootCommandRegistersSandboxCheck(t *testing.T) {
	root := newRootCommand()
	cmd, _, err := root.Find([]string{"sandbox", "check"})
	if err != nil {
		t.Fatalf("Find(sandbox check) error = %v", err)
	}
	if cmd == nil || cmd.Name() != "check" {
		t.Fatalf("Find(sandbox check) = %v, want the check command", cmd)
	}
	if cmd.Parent() == nil || cmd.Parent().Name() != "sandbox" {
		t.Fatalf("check command parent = %v, want sandbox", cmd.Parent())
	}
}
