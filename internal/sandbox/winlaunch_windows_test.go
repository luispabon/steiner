//go:build windows

package sandbox

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"unsafe"

	"golang.org/x/sys/windows"
)

// The helper must own a kill-on-close job, so the test runner never runs a
// launch route in its own process: every route test re-executes the test binary
// as the helper and inspects the child process instead.
const (
	launchHelperTestEnv     = "STEINER_TEST_SANDBOX_LAUNCH_HELPER"
	launchHelperTestPinsEnv = "STEINER_TEST_SANDBOX_LAUNCH_PINS"
)

// TestLaunchHelperProcess is the subprocess half of the helper tests. It runs the
// real helper with the arguments after the "--" separator and the launcher pins
// from the environment, then exits with the helper's code.
func TestLaunchHelperProcess(t *testing.T) {
	if os.Getenv(launchHelperTestEnv) != "1" {
		t.Skipf("only runs as the sandbox-launch helper subprocess (%s=1)", launchHelperTestEnv)
	}
	os.Exit(launchHelperProcessExitCode())
}

// launchHelperProcessExitCode runs the helper for the subprocess, refusing a
// missing or malformed pin value with its own code so a harness mistake is not
// reported as a helper refusal.
func launchHelperProcessExitCode() int {
	raw := os.Getenv(launchHelperTestPinsEnv)
	sizeText, digest, ok := strings.Cut(raw, ":")
	size, err := strconv.ParseInt(sizeText, 10, 64)
	if !ok || err != nil {
		_, _ = fmt.Fprintf(os.Stderr, "test helper: %s=%q is not <size>:<sha256>\n", launchHelperTestPinsEnv, raw)
		return 2
	}
	return runLaunchHelper(launchHelperProcessArgs(), os.Stderr, mxcLaunchPins{Size: size, SHA256: digest})
}

// launchHelperProcessArgs returns the helper arguments after the "--" the test
// binary passes to the subprocess.
func launchHelperProcessArgs() []string {
	for i, arg := range os.Args {
		if arg == launchSeparator {
			return os.Args[i+1:]
		}
	}
	return nil
}

// runLaunchHelperSubprocess re-executes the test binary as the helper and
// returns the child's exit status and stderr.
func runLaunchHelperSubprocess(t *testing.T, pins mxcLaunchPins, args []string) (int, string) {
	t.Helper()
	executable, err := os.Executable()
	if err != nil {
		t.Fatalf("resolve the test binary: %v", err)
	}
	commandArgs := append([]string{"-test.run=^TestLaunchHelperProcess$", "-test.timeout=60s", launchSeparator}, args...)
	command := exec.CommandContext(t.Context(), executable, commandArgs...)
	command.Env = append(os.Environ(),
		launchHelperTestEnv+"=1",
		launchHelperTestPinsEnv+"="+strconv.FormatInt(pins.Size, 10)+":"+pins.SHA256,
	)
	var stderr bytes.Buffer
	command.Stderr = &stderr
	err = command.Run()
	var exitErr *exec.ExitError
	if !errors.As(err, &exitErr) {
		t.Fatalf("run the sandbox-launch helper subprocess: %v; stderr:\n%s", err, stderr.String())
	}
	return exitErr.ExitCode(), stderr.String()
}

// assertLaunchHelperRefusal requires the single documented setup-failure line
// that names want, so the test can tell which verification refused the launch.
func assertLaunchHelperRefusal(t *testing.T, stderr string, want string) {
	t.Helper()
	lines := strings.Split(strings.TrimSuffix(stderr, "\n"), "\n")
	for i, line := range lines {
		lines[i] = strings.TrimSuffix(line, "\r")
	}
	const prefix = "steiner sandbox-launch: "
	if len(lines) != 1 || !strings.HasPrefix(lines[0], prefix) {
		t.Fatalf("helper wrote %d stderr lines, want exactly one %q line; stderr:\n%s", len(lines), prefix, stderr)
	}
	if !strings.Contains(lines[0], want) {
		t.Fatalf("helper stderr line = %q, want it to name %q", lines[0], want)
	}
}

func TestRunLaunchHelperRejectsMalformedArgs(t *testing.T) {
	const (
		launcher = `C:\Program Files\Steiner\wxc-exec.exe`
		policy   = `C:\ProgramData\Steiner\policy.json`
	)
	pins := mxcLaunchPins{Size: 1, SHA256: launchTestSHA256}
	tests := []struct {
		name string
		args []string
		want string
	}{
		{name: "no arguments", want: "missing --desktop"},
		{
			name: "unknown flag",
			args: []string{"--nope", "--", launcher, policy, "--", "cmd.exe"},
			want: `unknown launch argument "--nope"`,
		},
		{
			name: "desktop and private station",
			args: []string{"--desktop", `WinSta0\steiner-sbx-7`, "--private-station", "--parent", "1:2", "--policy-sha256", launchTestSHA256, "--", launcher, policy, "--", "cmd.exe"},
			want: "cannot be combined with",
		},
		{
			name: "inner without std handles",
			args: []string{"--private-station", "--inner", "--parent", "1:2", "--policy-sha256", launchTestSHA256, "--", launcher, policy, "--", "cmd.exe"},
			want: "must be given together",
		},
		{
			name: "relative launcher",
			args: []string{"--desktop", `WinSta0\steiner-sbx-7`, "--parent", "1:2", "--policy-sha256", launchTestSHA256, "--", "wxc-exec.exe", policy, "--", "cmd.exe"},
			want: "launcher path",
		},
		{
			name: "no payload",
			args: []string{"--desktop", `WinSta0\steiner-sbx-7`, "--parent", "1:2", "--policy-sha256", launchTestSHA256, "--", launcher, policy, "--"},
			want: "missing payload executable",
		},
		{
			name: "foreign station",
			args: []string{"--desktop", `Private\steiner-sbx-7`, "--parent", "1:2", "--policy-sha256", launchTestSHA256, "--", launcher, policy, "--", "cmd.exe"},
			want: "is not WinSta0",
		},
		{
			name: "short policy digest",
			args: []string{"--desktop", `WinSta0\steiner-sbx-7`, "--parent", "1:2", "--policy-sha256", "abc", "--", launcher, policy, "--", "cmd.exe"},
			want: "is not 64 hex digits",
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			// Only a case that the parser refuses is safe to run in this process:
			// a case that reached the launch route would join a kill-on-close job.
			if _, err := parseLaunchArgs(tc.args); err == nil {
				t.Fatalf("args %q parse, so they belong in a helper subprocess test", tc.args)
			}
			var stderr bytes.Buffer
			if got := runLaunchHelper(tc.args, &stderr, pins); got != helperSetupExitCode {
				t.Fatalf("exit = %d, want %d; stderr:\n%s", got, helperSetupExitCode, stderr.String())
			}
			assertLaunchHelperRefusal(t, stderr.String(), tc.want)
		})
	}
}

// TestRunLaunchHelperRejectsPrivateStation pins the step-5 contract for the
// routes step 6 owns: a private-station or inner request is refused before any
// handle work, so it exits with the setup code instead of launching anything.
func TestRunLaunchHelperRejectsPrivateStation(t *testing.T) {
	a := launchArgs{
		PrivateStation: true,
		Inner:          true,
		StdHandles:     [3]uintptr{4, 8, 12},
		ParentPID:      1,
		ParentCreated:  2,
		PolicySHA256:   launchTestSHA256,
		Argv: []string{
			`C:\Program Files\Steiner\wxc-exec.exe`,
			`C:\ProgramData\Steiner\policy.json`,
			launchSeparator,
			"cmd.exe",
		},
	}
	var stderr bytes.Buffer
	if got := runLaunchHelper(formatLaunchArgs(a), &stderr, mxcLaunchPins{}); got != helperSetupExitCode {
		t.Fatalf("exit = %d, want %d; stderr:\n%s", got, helperSetupExitCode, stderr.String())
	}
	assertLaunchHelperRefusal(t, stderr.String(), "private-station")
}

// TestRunLaunchHelperRejectsUnverifiedParent passes a creation time that does not
// belong to the claimed parent. The parent check runs before the desktop is
// opened, so this exits with the setup code and no child.
func TestRunLaunchHelperRejectsUnverifiedParent(t *testing.T) {
	pid, created := currentLaunchParentIdentity(t)
	launcher := writeLaunchFixture(t, "wxc-exec.exe", "not the pinned launcher")
	policy := writeLaunchFixture(t, "policy.json", `{"version":"1.0"}`)
	a := launchArgs{
		Desktop:       `WinSta0\steiner-sbx-parent-mismatch`,
		ParentPID:     pid,
		ParentCreated: created + 1,
		PolicySHA256:  launchTestSHA256,
		Argv:          []string{launcher, policy, launchSeparator, "cmd.exe"},
	}
	exit, stderr := runLaunchHelperSubprocess(t, mxcLaunchPins{Size: 1, SHA256: launchTestSHA256}, formatLaunchArgs(a))
	if exit != helperSetupExitCode {
		t.Fatalf("exit = %d, want %d; stderr:\n%s", exit, helperSetupExitCode, stderr)
	}
	assertLaunchHelperRefusal(t, stderr, "was created at")
}

// TestRunLaunchHelperRejectsUnpinnedLauncher launches through a real desktop with
// a launcher that is a genuine executable, so a launch that reached CreateProcess
// would run it; the mismatched pin must still refuse the launch first.
func TestRunLaunchHelperRejectsUnpinnedLauncher(t *testing.T) {
	desktop := requireSessionDesktop(t)
	pid, created := currentLaunchParentIdentity(t)
	launcher := writeLaunchableLauncher(t)
	policy := writeLaunchFixture(t, "policy.json", `{"version":"1.0"}`)
	data, err := os.ReadFile(launcher)
	if err != nil {
		t.Fatalf("read the launcher fixture: %v", err)
	}
	tests := []struct {
		name string
		pins mxcLaunchPins
		want string
	}{
		{
			name: "size",
			pins: mxcLaunchPins{Size: int64(len(data)) + 1, SHA256: sha256Hex(data)},
			want: "launcher",
		},
		{
			name: "sha256",
			pins: mxcLaunchPins{Size: int64(len(data)), SHA256: strings.Repeat("0", launchSHA256HexLen)},
			want: "launcher",
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			a := launchArgs{
				Desktop:       desktop,
				ParentPID:     pid,
				ParentCreated: created,
				PolicySHA256:  launchTestSHA256,
				Argv:          []string{launcher, policy, launchSeparator, "cmd.exe"},
			}
			exit, stderr := runLaunchHelperSubprocess(t, tc.pins, formatLaunchArgs(a))
			if exit != helperSetupExitCode {
				t.Fatalf("exit = %d, want %d; stderr:\n%s", exit, helperSetupExitCode, stderr)
			}
			assertLaunchHelperRefusal(t, stderr, tc.want)
		})
	}
}

// TestRunLaunchHelperRejectsUnverifiedPolicy pins the launcher correctly against a
// genuine executable and then supplies the wrong policy digest, so the policy
// check is the only reason the launch can be refused.
func TestRunLaunchHelperRejectsUnverifiedPolicy(t *testing.T) {
	desktop := requireSessionDesktop(t)
	pid, created := currentLaunchParentIdentity(t)
	launcher := writeLaunchableLauncher(t)
	policy := writeLaunchFixture(t, "policy.json", `{"version":"1.0"}`)
	data, err := os.ReadFile(launcher)
	if err != nil {
		t.Fatalf("read the launcher fixture: %v", err)
	}
	a := launchArgs{
		Desktop:       desktop,
		ParentPID:     pid,
		ParentCreated: created,
		PolicySHA256:  sha256Hex([]byte("another sealed policy")),
		Argv:          []string{launcher, policy, launchSeparator, "cmd.exe"},
	}
	pins := mxcLaunchPins{Size: int64(len(data)), SHA256: sha256Hex(data)}
	exit, stderr := runLaunchHelperSubprocess(t, pins, formatLaunchArgs(a))
	if exit != helperSetupExitCode {
		t.Fatalf("exit = %d, want %d; stderr:\n%s", exit, helperSetupExitCode, stderr)
	}
	assertLaunchHelperRefusal(t, stderr, "policy")
}

func TestMXCSystemEnv(t *testing.T) {
	windowsDir, err := windows.GetWindowsDirectory()
	if err != nil {
		t.Fatalf("read the Windows directory: %v", err)
	}
	systemDir, err := windows.GetSystemDirectory()
	if err != nil {
		t.Fatalf("read the system directory: %v", err)
	}
	env, err := mxcSystemEnv()
	if err != nil {
		t.Fatalf("build the sandboxed environment: %v", err)
	}
	want := []string{
		"SystemRoot=" + windowsDir,
		"windir=" + windowsDir,
		"SystemDrive=" + filepath.VolumeName(windowsDir),
		"ComSpec=" + filepath.Join(systemDir, "cmd.exe"),
		"PATH=" + systemDir,
	}
	if !reflect.DeepEqual(env, want) {
		t.Fatalf("mxcSystemEnv() = %q, want %q", env, want)
	}
}

func TestMXCEnvBlockUTF16(t *testing.T) {
	block, err := mxcEnvBlockUTF16([]string{"SystemRoot=C:\\Windows", "PATH=C:\\Windows\\System32"})
	if err != nil {
		t.Fatalf("encode the environment block: %v", err)
	}
	want := []uint16{'S', 'y', 's', 't', 'e', 'm', 'R', 'o', 'o', 't', '=', 'C', ':', '\\', 'W', 'i', 'n', 'd', 'o', 'w', 's', 0,
		'P', 'A', 'T', 'H', '=', 'C', ':', '\\', 'W', 'i', 'n', 'd', 'o', 'w', 's', '\\', 'S', 'y', 's', 't', 'e', 'm', '3', '2', 0, 0}
	if !reflect.DeepEqual(block, want) {
		t.Fatalf("environment block = %v, want %v", block, want)
	}
	if _, err := mxcEnvBlockUTF16(nil); err == nil {
		t.Error("mxcEnvBlockUTF16(nil) accepted an empty environment")
	}
	for _, entry := range []string{"", "novalue", "=missing-name", "PATH=C:\\a\x00b"} {
		if _, err := mxcEnvBlockUTF16([]string{entry}); err == nil {
			t.Errorf("mxcEnvBlockUTF16(%q) accepted a malformed entry", entry)
		}
	}
}

func TestDuplicateInheritableStdHandles(t *testing.T) {
	handles, err := duplicateInheritableStdHandles()
	if err != nil {
		t.Fatalf("duplicate the standard handles: %v", err)
	}
	defer closeLaunchHandles(handles[:])
	seen := make(map[windows.Handle]bool, len(handles))
	for i, handle := range handles {
		if handle == 0 || handle == windows.InvalidHandle {
			t.Fatalf("standard handle %d = %#x, want a real handle", i, handle)
		}
		if seen[handle] {
			t.Errorf("standard handle %d = %#x duplicates an earlier handle", i, handle)
		}
		seen[handle] = true
		if !handleIsInheritable(t, handle) {
			t.Errorf("standard handle %d = %#x is not inheritable", i, handle)
		}
	}
}

// procGetHandleInformation reads a handle's flags. x/sys exposes only the setter,
// and the inheritable bit is what the child's inheritance depends on.
var procGetHandleInformation = windows.NewLazySystemDLL("kernel32.dll").NewProc("GetHandleInformation")

// handleIsInheritable reports the HANDLE_FLAG_INHERIT bit of a kernel handle.
func handleIsInheritable(t *testing.T, handle windows.Handle) bool {
	t.Helper()
	var flags uint32
	if r, _, callErr := procGetHandleInformation.Call(uintptr(handle), uintptr(unsafe.Pointer(&flags))); r == 0 {
		t.Fatalf("GetHandleInformation(%#x): %v", handle, callErr)
	}
	return flags&windows.HANDLE_FLAG_INHERIT != 0
}

// currentLaunchParentIdentity returns this process's PID and creation FILETIME,
// the values the helper compares against --parent.
func currentLaunchParentIdentity(t *testing.T) (uint32, uint64) {
	t.Helper()
	var creation, exitTime, kernel, user windows.Filetime
	if err := windows.GetProcessTimes(windows.CurrentProcess(), &creation, &exitTime, &kernel, &user); err != nil {
		t.Fatalf("read this process's creation time: %v", err)
	}
	return windows.GetCurrentProcessId(), filetimeValue(creation)
}

// requireSessionDesktop creates the hidden session desktop the helper must open
// and returns its name. A host without an interactive WinSta0 session has no
// desktop to launch on, so the test skips there instead of faking one.
func requireSessionDesktop(t *testing.T) string {
	t.Helper()
	requireWinSta0(t)
	name, closer, err := createSessionDesktop()
	if err != nil {
		skipNoDesktopSession(t, err)
		t.Fatalf("create the session desktop: %v", err)
	}
	if name == "" || closer == nil {
		t.Fatalf("createSessionDesktop returned name %q and closer %v", name, closer)
	}
	t.Cleanup(func() { _ = closer.Close() })
	return name
}

// writeLaunchFixture writes an ordinary file fixture and returns its path.
func writeLaunchFixture(t *testing.T, name, content string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatalf("write fixture %s: %v", path, err)
	}
	return path
}

// writeLaunchableLauncher copies cmd.exe into the test's temp directory, so a
// launcher-pin test uses a file CreateProcess could really start rather than a
// payload that would fail to load anyway.
func writeLaunchableLauncher(t *testing.T) string {
	t.Helper()
	systemDir, err := windows.GetSystemDirectory()
	if err != nil {
		t.Fatalf("read the system directory: %v", err)
	}
	data, err := os.ReadFile(filepath.Join(systemDir, "cmd.exe"))
	if err != nil {
		t.Fatalf("read cmd.exe: %v", err)
	}
	path := filepath.Join(t.TempDir(), "cmd-fixture.exe")
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatalf("write the launcher fixture %s: %v", path, err)
	}
	return path
}
