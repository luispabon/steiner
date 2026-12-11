//go:build windows

package sandbox

import (
	"errors"
	"fmt"
	"io"
	"os"
	"runtime"
	"strings"
	"unsafe"

	"golang.org/x/sys/windows"
)

// RunLaunchHelper runs the sandbox-launch helper: the process Steiner
// re-executes to start wxc-exec on a verified Windows desktop with only
// inheritable copies of its standard handles, inside its own kill-on-close job,
// tied to a verified parent. The --desktop route launches on the session
// desktop; the --private-station route creates a private station in a net-only
// logon session and launches there.
//
// It performs one launch and returns the payload's own exit status. Every setup
// failure prints exactly one line "steiner sandbox-launch: <error>" to stderr
// and returns helperSetupExitCode before any child exists, so a caller can tell
// a refusal from the payload's status. The caller is the process boundary and
// must exit with the returned code immediately: the helper is a member of a
// kill-on-close job whose handle stays open until process exit.
func RunLaunchHelper(args []string) int {
	return runLaunchHelper(args, os.Stderr, launchPins())
}

// launchPins returns the compiled-in launcher pins the helper enforces.
func launchPins() mxcLaunchPins {
	return mxcLaunchPins{Version: mxcVersion, SHA256: mxcLauncherSHA256, Size: mxcLauncherSize}
}

// runLaunchHelper is RunLaunchHelper with the error stream and the launcher pins
// as parameters, so a test can pin a small fixture and capture the failure line
// without redirecting the process's own stderr.
func runLaunchHelper(args []string, stderr io.Writer, pins mxcLaunchPins) int {
	a, err := parseLaunchArgs(args)
	if err != nil {
		return reportLaunchHelperError(stderr, err)
	}
	if a.PrivateStation {
		if a.Inner {
			return runPrivateStationInner(a, stderr, pins)
		}
		return runPrivateStationOuter(a, stderr)
	}
	code, err := launchOnDesktop(a, pins)
	if err != nil {
		return reportLaunchHelperError(stderr, err)
	}
	return code
}

// runPrivateStationOuter runs the --private-station route's outer hop: it joins
// its own kill-on-close job, verifies Steiner as its parent, and re-executes
// itself as the inner helper in a net-only logon session. The inner is contained
// in this job and reports through the same exit relay.
func runPrivateStationOuter(a launchArgs, stderr io.Writer) int {
	job, err := createLaunchJob()
	if err != nil {
		return reportLaunchHelperError(stderr, err)
	}
	// The job handle stays open for the desktop route's reason: this helper is a
	// member of its own kill-on-close job, and process exit releases the handle
	// after the status is returned.
	parent, err := openVerifiedParent(a.ParentPID, a.ParentCreated)
	if err != nil {
		return reportLaunchHelperError(stderr, err)
	}
	defer closeLaunchHandle(parent)
	code, err := launchPrivateStationOuter(a, job, parent)
	if err != nil {
		return reportLaunchHelperError(stderr, err)
	}
	return code
}

// runPrivateStationInner runs the --private-station --inner route: the inner
// helper the outer started in a net-only logon session. It adopts the standard
// handles the outer passed by value, then creates its private window station and
// desktop on a locked OS thread and runs the same verified launch there.
//
// The adopted stderr becomes the diagnostic writer, so every later refusal is
// reported on the caller's stream. This function owns all three adopted handles
// and closes each exactly once.
//
// Adoption takes stderr first, so a stdin or stdout failure is already reported
// on that verified stream; reportAdoptionFailure must not repeat it locally.
func runPrivateStationInner(a launchArgs, stderr io.Writer, pins mxcLaunchPins) int {
	handles, err := adoptPrivateStationStdHandles(a)
	if err != nil {
		return reportAdoptionFailure(stderr, err)
	}
	// os.NewFile takes the stderr duplicate, and its Close releases the handle
	// once, without a second CloseHandle. stdin and stdout are only sources for
	// the child's inheritable copies.
	stderrFile := os.NewFile(uintptr(handles[2]), "steiner sandbox-launch stderr")
	defer func() { _ = stderrFile.Close() }()
	defer closeLaunchHandle(handles[0])
	defer closeLaunchHandle(handles[1])

	code, err := launchPrivateStationChild(a, handles, pins)
	if err != nil {
		return reportLaunchHelperError(stderrFile, err)
	}
	return code
}

// launchPrivateStationChild runs the inner hop: its own job and the verified
// outer as parent, then the private station and desktop, then the launch shared
// with the desktop route.
//
// The station work runs on the dedicated thread runPrivateStationThread owns,
// which stays locked and parked with the station and desktop it is bound to until
// the process exits, because Windows will not release either object while that
// association is live and this helper launches one child and exits.
func launchPrivateStationChild(a launchArgs, handles [3]windows.Handle, pins mxcLaunchPins) (int, error) {
	if err := validateLaunchPins(pins); err != nil {
		return 0, err
	}
	job, err := createLaunchJob()
	if err != nil {
		return 0, err
	}
	// The inner is a member of the outer's job, so its own job is nested inside
	// it (Windows 8 or later). The handle stays open until process exit for the
	// desktop route's reason.
	parent, err := openVerifiedParent(a.ParentPID, a.ParentCreated)
	if err != nil {
		return 0, err
	}
	defer closeLaunchHandle(parent)

	return runPrivateStationThread(func() (int, error) {
		desktop, err := createPrivateStationDesktop()
		if err != nil {
			return 0, err
		}
		return launchVerifiedChild(a, pins, job, parent, desktop, handles)
	}, holdPrivateStationThread)
}

// privateStationRun is the one result the station thread hands to its caller.
type privateStationRun struct {
	code int
	err  error
}

// runPrivateStationThread runs op on a dedicated OS thread locked to it and
// returns op's result. After sending the result the thread stays locked and calls
// hold instead of unlocking, so the private station, its desktop and that thread
// keep their association until the process exits, and no other goroutine can run
// on the bound thread.
//
// hold never returns in production; the caller is the process boundary and exits
// immediately after RunLaunchHelper returns. Tests pass a hold that returns,
// which ends the goroutine and with it the locked OS thread it pinned.
func runPrivateStationThread(op func() (int, error), hold func()) (int, error) {
	results := make(chan privateStationRun, 1)
	go func() {
		runtime.LockOSThread()
		code, err := op()
		results <- privateStationRun{code: code, err: err}
		hold()
	}()
	result := <-results
	return result.code, result.err
}

// holdPrivateStationThread parks the station thread for the rest of the process,
// which is how long its station and desktop association lasts.
func holdPrivateStationThread() { select {} }

// validateLaunchPins refuses a helper invocation whose compiled-in pins are
// malformed, before any handle or process work.
func validateLaunchPins(pins mxcLaunchPins) error {
	if pins.Size <= 0 || len(pins.SHA256) != launchSHA256HexLen {
		return fmt.Errorf("launcher pins size %d and sha256 %q are malformed", pins.Size, pins.SHA256)
	}
	return nil
}

// reportAdoptionFailure returns the setup exit code for a failed standard-handle
// adoption. A stdin or stdout failure after stderr adoption was already written
// once on that verified stream and is not written again. Every other failure has
// no verified stream, so it keeps the local stderr best effort, which the
// net-only inner may not be able to deliver because it inherits no handles.
func reportAdoptionFailure(stderr io.Writer, err error) int {
	var reported *reportedAdoptionError
	if errors.As(err, &reported) {
		return helperSetupExitCode
	}
	return reportLaunchHelperError(stderr, err)
}

// reportLaunchHelperError writes the single setup-failure line and returns the
// helper's setup exit code.
func reportLaunchHelperError(stderr io.Writer, err error) int {
	_, _ = fmt.Fprintf(stderr, "steiner sandbox-launch: %v\n", err)
	return helperSetupExitCode
}

// launchOnDesktop runs the --desktop route. Every check that can refuse the
// launch runs before the child is created; the handles it verifies and the
// desktop it launches on stay open until the child has exited.
func launchOnDesktop(a launchArgs, pins mxcLaunchPins) (int, error) {
	if err := validateLaunchPins(pins); err != nil {
		return 0, err
	}
	job, err := createLaunchJob()
	if err != nil {
		return 0, err
	}
	// The job handle is deliberately never closed: the helper is a member of a
	// kill-on-close job, so the last close would terminate the helper and take
	// the child's exit status with it. Process exit releases the handle once
	// RunLaunchHelper has handed the status to main.
	parent, err := openVerifiedParent(a.ParentPID, a.ParentCreated)
	if err != nil {
		return 0, err
	}
	defer closeLaunchHandle(parent)

	// The desktop hold outlives the child. A close failure cannot change a status
	// the child already produced.
	desktop, err := openMXCLaunchDesktop(a.Desktop)
	if err != nil {
		return 0, err
	}
	defer func() { _ = desktop.Close() }()

	sources, err := stdHandleSources()
	if err != nil {
		return 0, err
	}
	return launchVerifiedChild(a, pins, job, parent, a.Desktop, sources)
}

// launchVerifiedChild performs the checks and the launch both routes share: the
// pinned launcher and sealed policy are verified through held handles, the
// suspended child starts from sources on desktop, a dead parent is refused
// before anything resumes, and the child's own status is relayed with the
// parent-first wait. job and parent belong to the caller and outlive the child.
func launchVerifiedChild(a launchArgs, pins mxcLaunchPins, job, parent windows.Handle, desktop string, sources [3]windows.Handle) (int, error) {
	// The launcher and policy holds outlive the child, like the desktop hold.
	launcher, err := openVerifiedLauncher(a.Argv[0], pins)
	if err != nil {
		return 0, err
	}
	defer func() { _ = launcher.Close() }()

	policy, err := openVerifiedPolicy(a.Argv[1], a.PolicySHA256)
	if err != nil {
		return 0, err
	}
	defer func() { _ = policy.Close() }()

	child, err := createLaunchChild(a.Argv, desktop, sources)
	if err != nil {
		return 0, err
	}
	// The child is still suspended: a parent that is already gone must never be
	// given a resumed child, and the job takes the suspended one down with it.
	exited, err := parentHasExited(parent)
	if err != nil {
		terminateLaunchChild(child)
		return 0, err
	}
	if exited {
		return terminateLaunchJob(job)
	}
	if err := resumeLaunchChild(child); err != nil {
		return 0, err
	}
	return waitLaunchChild(job, parent, child)
}

// createLaunchJob creates the non-inheritable kill-on-close job and puts this
// helper in it before anything else exists, so the child is born inside the job
// and no launch can happen outside it. The nested job under Steiner's own
// process-tree job needs Windows 8 or later.
func createLaunchJob() (windows.Handle, error) {
	job, err := windows.CreateJobObject(nil, nil)
	if err != nil {
		return 0, fmt.Errorf("create the sandbox launch job: %w", err)
	}
	limit := windows.JOBOBJECT_EXTENDED_LIMIT_INFORMATION{}
	limit.BasicLimitInformation.LimitFlags = windows.JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE
	if _, err := windows.SetInformationJobObject(job, windows.JobObjectExtendedLimitInformation,
		uintptr(unsafe.Pointer(&limit)), uint32(unsafe.Sizeof(limit))); err != nil {
		closeLaunchHandle(job)
		return 0, fmt.Errorf("set the sandbox launch job kill-on-close limit: %w", err)
	}
	if err := windows.AssignProcessToJobObject(job, windows.CurrentProcess()); err != nil {
		closeLaunchHandle(job)
		return 0, fmt.Errorf("assign the helper to the sandbox launch job: %w", err)
	}
	return job, nil
}

// openVerifiedParent opens the process Steiner claims as this helper's parent
// and requires its creation time to match exactly, so a recycled PID cannot
// stand in for it. The handle is held for the child's lifetime because it is
// what the wait watches.
func openVerifiedParent(pid uint32, created uint64) (windows.Handle, error) {
	parent, err := windows.OpenProcess(windows.SYNCHRONIZE|windows.PROCESS_QUERY_LIMITED_INFORMATION, false, pid)
	if err != nil {
		return 0, fmt.Errorf("open parent process %d: %w", pid, err)
	}
	var creation, exitTime, kernel, user windows.Filetime
	if err := windows.GetProcessTimes(parent, &creation, &exitTime, &kernel, &user); err != nil {
		closeLaunchHandle(parent)
		return 0, fmt.Errorf("read parent process %d creation time: %w", pid, err)
	}
	if got := filetimeValue(creation); got != created {
		closeLaunchHandle(parent)
		return 0, fmt.Errorf("parent process %d was created at %d, not %d", pid, got, created)
	}
	return parent, nil
}

// filetimeValue returns the 64-bit FILETIME value the helper arguments carry.
func filetimeValue(t windows.Filetime) uint64 {
	return uint64(t.HighDateTime)<<32 | uint64(t.LowDateTime)
}

// openVerifiedLauncher opens the launcher through the protected-file hold and
// checks the pinned size and digest with reads on that handle, so the file the
// child is started from is the file that was verified.
func openVerifiedLauncher(path string, pins mxcLaunchPins) (heldReadableFile, error) {
	held, err := openMXCHeldFile(path)
	if err != nil {
		return nil, err
	}
	if got := held.Size(); got != pins.Size {
		_ = held.Close()
		return nil, fmt.Errorf("%w: launcher %s size %d, want %d", ErrSandboxIntegrity, path, got, pins.Size)
	}
	sum, err := hashHeldFile(held, held.Size())
	if err != nil {
		_ = held.Close()
		return nil, fmt.Errorf("%w: launcher %s: %w", ErrSandboxIntegrity, path, err)
	}
	if !strings.EqualFold(sum, pins.SHA256) {
		_ = held.Close()
		return nil, fmt.Errorf("%w: launcher %s sha256 %s, want %s", ErrSandboxIntegrity, path, sum, pins.SHA256)
	}
	return held, nil
}

// openVerifiedPolicy opens the sealed policy through the protected-file hold and
// requires its digest to equal the value the caller passed in --policy-sha256.
func openVerifiedPolicy(path, want string) (heldReadableFile, error) {
	held, err := openMXCHeldFile(path)
	if err != nil {
		return nil, err
	}
	sum, err := hashHeldFile(held, held.Size())
	if err != nil {
		_ = held.Close()
		return nil, fmt.Errorf("%w: policy %s: %w", ErrSandboxIntegrity, path, err)
	}
	if !strings.EqualFold(sum, want) {
		_ = held.Close()
		return nil, fmt.Errorf("%w: policy %s sha256 %s, want %s", ErrSandboxIntegrity, path, sum, want)
	}
	return held, nil
}

// parentHasExited reports whether the verified parent has exited, without
// waiting for it.
func parentHasExited(parent windows.Handle) (bool, error) {
	signaled, err := windows.WaitForSingleObject(parent, 0)
	if err != nil {
		return false, fmt.Errorf("check the parent process: %w", err)
	}
	return signaled == windows.WAIT_OBJECT_0, nil
}

// terminateLaunchJob terminates every process in the launch job because the
// verified parent is gone. The job is also the helper's own, so the termination
// sets this helper's exit status to 1, which is the desktop route's contract for
// a parent exit.
func terminateLaunchJob(job windows.Handle) (int, error) {
	if err := windows.TerminateJobObject(job, 1); err != nil {
		return 0, fmt.Errorf("terminate the launch job after the parent exited: %w", err)
	}
	return 1, nil
}

// waitLaunchChild waits for the verified parent and the child, then reports the
// child's own exit status. There is no retry: whatever the child returned is the
// route's status.
func waitLaunchChild(job, parent windows.Handle, child windows.ProcessInformation) (int, error) {
	defer closeLaunchHandle(child.Thread)
	defer closeLaunchHandle(child.Process)
	// The parent is first in the array, so it wins when both handles are
	// signaled: nothing the child started may outlive the parent whose handles
	// it writes to.
	signaled, err := windows.WaitForMultipleObjects([]windows.Handle{parent, child.Process}, false, windows.INFINITE)
	if err != nil {
		return 0, fmt.Errorf("wait for the sandboxed child: %w", err)
	}
	switch signaled {
	case windows.WAIT_OBJECT_0:
		return terminateLaunchJob(job)
	case windows.WAIT_OBJECT_0 + 1:
		var code uint32
		if err := windows.GetExitCodeProcess(child.Process, &code); err != nil {
			return 0, fmt.Errorf("read the sandboxed child's exit status: %w", err)
		}
		return int(code), nil
	default:
		return 0, fmt.Errorf("wait for the sandboxed child: unexpected wait result %#x", signaled)
	}
}
