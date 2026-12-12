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
	os.Exit(launchHelperProcessExitCode(t))
}

// launchHelperProcessExitCode runs the helper for the subprocess, refusing a
// missing or malformed pin value with its own code so a harness mistake is not
// reported as a helper refusal.
func launchHelperProcessExitCode(t *testing.T) int {
	t.Helper()
	raw := os.Getenv(launchHelperTestPinsEnv)
	sizeText, digest, ok := strings.Cut(raw, ":")
	size, err := strconv.ParseInt(sizeText, 10, 64)
	if !ok || err != nil {
		_, _ = fmt.Fprintf(os.Stderr, "test helper: %s=%q is not <size>:<sha256>\n", launchHelperTestPinsEnv, raw)
		return 2
	}
	args := resolveSelfLaunchArgs(t, launchHelperProcessArgs())
	return runLaunchHelper(args, os.Stderr, mxcLaunchPins{Size: size, SHA256: digest})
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

// selfLaunchPlaceholder stands in for the --std and --parent values that only the
// helper subprocess itself can know. The harness needs no knowledge of its PID or
// handle values when the inner route adopts those handles from the process named
// by --parent.
const selfLaunchPlaceholder = "self"

// resolveSelfLaunchArgs replaces the selfLaunchPlaceholder values in the metadata
// region with the helper subprocess's own handle values and process identity.
func resolveSelfLaunchArgs(t *testing.T, args []string) []string {
	t.Helper()
	resolved := append([]string(nil), args...)
	for i := 0; i < len(resolved) && resolved[i] != launchSeparator; i++ {
		if i+1 >= len(resolved) || resolved[i+1] != selfLaunchPlaceholder {
			continue
		}
		switch resolved[i] {
		case launchFlagStd:
			sources, err := stdHandleSources()
			if err != nil {
				t.Fatalf("read this helper's standard handles: %v", err)
			}
			resolved[i+1] = formatLaunchStdHandles([3]uintptr{uintptr(sources[0]), uintptr(sources[1]), uintptr(sources[2])})
		case launchFlagParent:
			pid, created := currentLaunchParentIdentity(t)
			resolved[i+1] = fmt.Sprintf("%d:%d", pid, created)
		}
	}
	return resolved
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
	var stdout bytes.Buffer
	var stderr bytes.Buffer
	// All three standard handles are set so the private-station inner route can
	// adopt them; stdin is empty because no helper test feeds input.
	command.Stdin = strings.NewReader("")
	command.Stdout = &stdout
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

// TestReportAdoptionFailureKeepsOneLine pins the reporter choice: an adoption
// failure already written to the verified stderr is not written again, while a
// failure with no verified stream keeps the local best effort.
func TestReportAdoptionFailureKeepsOneLine(t *testing.T) {
	original := errors.New("duplicate standard handle 0: refused")
	tests := []struct {
		name      string
		err       error
		wantLocal string
	}{
		{name: "reported on verified stderr", err: &reportedAdoptionError{err: original}},
		{name: "no verified stderr", err: original, wantLocal: "steiner sandbox-launch: duplicate standard handle 0: refused\n"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var local bytes.Buffer
			if code := reportAdoptionFailure(&local, tc.err); code != helperSetupExitCode {
				t.Errorf("exit = %d, want %d", code, helperSetupExitCode)
			}
			if local.String() != tc.wantLocal {
				t.Errorf("local stderr = %q, want %q", local.String(), tc.wantLocal)
			}
		})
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

// TestRunLaunchHelperRejectsUnverifiedPrivateStationParent runs the private
// station outer hop with a parent creation time that cannot match. The parent
// check runs before the net-only re-exec, so the helper exits with the setup code
// and nothing is launched.
func TestRunLaunchHelperRejectsUnverifiedPrivateStationParent(t *testing.T) {
	pid, created := currentLaunchParentIdentity(t)
	launcher := writeLaunchFixture(t, "wxc-exec.exe", "not the pinned launcher")
	policy := writeLaunchFixture(t, "policy.json", `{"version":"1.0"}`)
	a := launchArgs{
		PrivateStation: true,
		ParentPID:      pid,
		ParentCreated:  created + 1,
		PolicySHA256:   launchTestSHA256,
		Argv:           []string{launcher, policy, launchSeparator, "cmd.exe"},
	}
	exit, stderr := runLaunchHelperSubprocess(t, mxcLaunchPins{Size: 1, SHA256: launchTestSHA256}, formatLaunchArgs(a))
	if exit != helperSetupExitCode {
		t.Fatalf("exit = %d, want %d; stderr:\n%s", exit, helperSetupExitCode, stderr)
	}
	assertLaunchHelperRefusal(t, stderr, "was created at")
}

// TestRunLaunchHelperRejectsUnknownPrivateStationOuter runs the inner hop with a
// parent creation time that cannot match the process it names. Adoption refuses
// before any standard handle is duplicated, so no job or station is touched and
// the helper exits with the setup code.
func TestRunLaunchHelperRejectsUnknownPrivateStationOuter(t *testing.T) {
	pid, created := currentLaunchParentIdentity(t)
	launcher := writeLaunchFixture(t, "wxc-exec.exe", "not the pinned launcher")
	policy := writeLaunchFixture(t, "policy.json", `{"version":"1.0"}`)
	a := launchArgs{
		PrivateStation: true,
		Inner:          true,
		StdHandles:     [3]uintptr{4, 8, 12},
		ParentPID:      pid,
		ParentCreated:  created + 1,
		PolicySHA256:   launchTestSHA256,
		Argv:           []string{launcher, policy, launchSeparator, "cmd.exe"},
	}
	exit, stderr := runLaunchHelperSubprocess(t, mxcLaunchPins{Size: 1, SHA256: launchTestSHA256}, formatLaunchArgs(a))
	if exit != helperSetupExitCode {
		t.Fatalf("exit = %d, want %d; stderr:\n%s", exit, helperSetupExitCode, stderr)
	}
	assertLaunchHelperRefusal(t, stderr, "was created at")
}

// TestRunLaunchHelperPrivateStationInnerReportsOnAdoptedStderr pins the inner
// route's ownership contract: the adopted stderr becomes the diagnostic writer,
// so a refusal after adoption still prints exactly one setup line, and the
// helper exits with the setup code. The helper subprocess adopts its own
// standard handles and refuses on malformed pins before creating a job, so no
// station or process is touched.
func TestRunLaunchHelperPrivateStationInnerReportsOnAdoptedStderr(t *testing.T) {
	launcher := writeLaunchFixture(t, "wxc-exec.exe", "not the pinned launcher")
	policy := writeLaunchFixture(t, "policy.json", `{"version":"1.0"}`)
	args := []string{
		launchFlagPrivateStation,
		launchFlagInner,
		launchFlagStd, selfLaunchPlaceholder,
		launchFlagParent, selfLaunchPlaceholder,
		launchFlagPolicySHA256, launchTestSHA256,
		launchSeparator, launcher, policy, launchSeparator, "cmd.exe",
	}
	exit, stderr := runLaunchHelperSubprocess(t, mxcLaunchPins{SHA256: launchTestSHA256}, args)
	if exit != helperSetupExitCode {
		t.Fatalf("exit = %d, want %d; stderr:\n%s", exit, helperSetupExitCode, stderr)
	}
	assertLaunchHelperRefusal(t, stderr, "launcher pins")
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

// TestDuplicateInheritableHandles pins the private route's handle step:
// non-inheritable adopted sources are copied as three distinct inheritable
// handles, and nothing process-global changes.
func TestDuplicateInheritableHandles(t *testing.T) {
	sources, err := stdHandleSources()
	if err != nil {
		t.Fatalf("read the standard handle sources: %v", err)
	}
	original := sources
	// Adoption duplicates non-inheritable copies, as the inner helper's
	// adoptPrivateStationStdHandles does; these stand in for the adopted handles.
	var adopted [3]windows.Handle
	for i, source := range sources {
		if err := windows.DuplicateHandle(windows.CurrentProcess(), source, windows.CurrentProcess(), &adopted[i], 0, false, windows.DUPLICATE_SAME_ACCESS); err != nil {
			t.Fatalf("adopt standard handle %d: %v", i, err)
		}
	}
	defer closeLaunchHandles(adopted[:])
	for i, handle := range adopted {
		if handle == 0 || handle == windows.InvalidHandle {
			t.Fatalf("adopted standard handle %d = %#x, want a real handle", i, handle)
		}
		if handleIsInheritable(t, handle) {
			t.Fatalf("adopted standard handle %d = %#x is inheritable, want a non-inheritable copy", i, handle)
		}
	}

	handles, err := duplicateInheritableHandles(adopted)
	if err != nil {
		t.Fatalf("duplicate the adopted handles: %v", err)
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
	after, err := stdHandleSources()
	if err != nil {
		t.Fatalf("read the standard handle sources again: %v", err)
	}
	if !reflect.DeepEqual(after, original) {
		t.Errorf("standard handles changed to %v, want %v", after, original)
	}
}

// TestCreateLaunchChildClosesOnlyItsCopies proves the child startup path copies
// exactly the supplied handles and leaves the caller's sources open: a refused
// stderr copy aborts the launch before any process exists, the copies made
// before it are released, and every source stays valid. The close seam records
// the handles the unwind really closes; a closed handle value is not evidence,
// because Windows may hand that value to an unrelated handle.
func TestCreateLaunchChildClosesOnlyItsCopies(t *testing.T) {
	systemDir, err := windows.GetSystemDirectory()
	if err != nil {
		t.Fatalf("read the system directory: %v", err)
	}
	sources, err := stdHandleSources()
	if err != nil {
		t.Fatalf("read the standard handle sources: %v", err)
	}
	// The stderr copy is refused through the duplicate seam: a closed handle
	// value cannot force the failure, because the OS reuses the lowest free
	// index and DuplicateHandle then copies whatever handle took the slot.
	previousDuplicate := launchDuplicateHandle
	t.Cleanup(func() { launchDuplicateHandle = previousDuplicate })
	previousClose := launchCloseHandle
	t.Cleanup(func() { launchCloseHandle = previousClose })
	var copies [3]windows.Handle
	duplicateCalls := 0
	launchDuplicateHandle = func(source windows.Handle) (windows.Handle, error) {
		index := duplicateCalls
		duplicateCalls++
		if index == 2 {
			return 0, windows.ERROR_INVALID_HANDLE
		}
		duplicate, err := previousDuplicate(source)
		if err != nil {
			return 0, err
		}
		copies[index] = duplicate
		return duplicate, nil
	}
	var closed []windows.Handle
	var closeErrs []error
	launchCloseHandle = func(handle windows.Handle) error {
		closed = append(closed, handle)
		closeErr := previousClose(handle)
		closeErrs = append(closeErrs, closeErr)
		return closeErr
	}
	argv := []string{filepath.Join(systemDir, "cmd.exe"), "/c", "exit", "0"}
	_, err = createLaunchChild(argv, "", sources)
	if err == nil || !strings.Contains(err.Error(), "duplicate standard handle 2") {
		t.Fatalf("createLaunchChild with a refused stderr copy = %v, want duplicate standard handle 2", err)
	}
	if duplicateCalls != 3 {
		t.Errorf("the launch path made %d standard-handle copies, want 3", duplicateCalls)
	}
	if len(closed) != 2 {
		t.Fatalf("createLaunchChild closed %d handles, want the 2 copies made before the refusal", len(closed))
	}
	for i, handle := range closed {
		if copies[i] == 0 || copies[i] == windows.InvalidHandle {
			t.Fatalf("the seam produced no copy of standard handle %d", i)
		}
		if handle != copies[i] {
			t.Errorf("createLaunchChild closed %#x, want its copy %#x of standard handle %d", handle, copies[i], i)
		}
		if closeErrs[i] != nil {
			t.Errorf("closing the copy %#x of standard handle %d: %v", handle, i, closeErrs[i])
		}
		for j, source := range sources {
			if handle == source {
				t.Errorf("createLaunchChild closed the caller's standard handle %d = %#x", j, source)
			}
		}
	}
	for i, source := range sources {
		if !stationHandleOpen(t, source) {
			t.Errorf("caller's standard handle %d = %#x was closed by createLaunchChild", i, source)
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
