//go:build windows

package sandbox

import (
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"unsafe"

	"golang.org/x/sys/windows"
)

// This file is the outer hop of the --private-station route: it re-executes the
// held helper copy as the inner helper in a net-only logon session, suspended,
// and only resumes it once it is provably inside the caller's launch job and the
// caller's own parent is still alive. Nothing here decides whether a launch may
// happen; the caller has already joined the kill-on-close job and verified its
// parent, exactly as the --desktop route does.

// privateStationHelperCommand is the hidden cmd/steiner subcommand the inner
// helper re-executes as. It must stay equal to sandboxLaunchCommandName in
// cmd/steiner/sandbox_launch.go.
const privateStationHelperCommand = "sandbox-launch"

// logonNetCredentialsOnly is LOGON_NETCREDENTIALS_ONLY. The logon is local and
// the dummy credentials are used only for network connections, which these
// launches never make; the user profile is not loaded.
const logonNetCredentialsOnly = 2

const (
	privateStationDummyUser     = "x8b"
	privateStationDummyDomain   = "."
	privateStationDummyPassword = "x8b"
)

var (
	winKernel32 = windows.NewLazySystemDLL("kernel32.dll")
	winAdvapi32 = windows.NewLazySystemDLL("advapi32.dll")

	procIsProcessInJob          = winKernel32.NewProc("IsProcessInJob")
	procCreateProcessWithLogonW = winAdvapi32.NewProc("CreateProcessWithLogonW")
)

// launchPrivateStationOuter re-executes the running helper copy as the inner
// helper in a suspended, net-only logon session, contains it in the caller's
// job, and relays its exit status. job is the caller's non-inheritable
// kill-on-close job, which the caller has already joined, and parent is the
// caller's verified parent handle.
//
// The inner is created suspended and is never resumed until it is a member of
// exactly job and parent is still alive. Every failure after creation terminates
// the suspended inner and releases its handles. The status contract is the
// caller's: the inner's own exit code, or 1 when the parent exits first.
func launchPrivateStationOuter(a launchArgs, job, parent windows.Handle) (int, error) {
	return launchPrivateStationOuterWith(a, job, parent, privateStationOps{})
}

// privateStationOps are the process and containment steps of the outer hop.
// Tests replace them to observe ordering and failure handling; the zero value
// uses the real calls.
type privateStationOps struct {
	self      func() (privateStationSelf, error)
	create    func(privateStationRequest) (windows.ProcessInformation, error)
	inJob     func(process, job windows.Handle) (bool, error)
	assign    func(job, process windows.Handle) error
	resume    func(windows.ProcessInformation) error
	terminate func(windows.ProcessInformation)
}

func (o privateStationOps) withDefaults() privateStationOps {
	if o.self == nil {
		o.self = privateStationSelfState
	}
	if o.create == nil {
		o.create = createPrivateStationProcess
	}
	if o.inJob == nil {
		o.inJob = processInJob
	}
	if o.assign == nil {
		o.assign = windows.AssignProcessToJobObject
	}
	if o.resume == nil {
		o.resume = resumeLaunchChild
	}
	if o.terminate == nil {
		o.terminate = terminateLaunchChild
	}
	return o
}

func launchPrivateStationOuterWith(a launchArgs, job, parent windows.Handle, ops privateStationOps) (int, error) {
	ops = ops.withDefaults()
	self, err := ops.self()
	if err != nil {
		return 0, err
	}
	request, err := privateStationCreateRequest(self, privateStationInnerArgs(a, self))
	if err != nil {
		return 0, err
	}
	child, err := ops.create(request)
	if err != nil {
		return 0, err
	}
	// Every path from here either hands the handles to waitLaunchChild or kills
	// the suspended inner first. resume is resumeLaunchChild, which terminates
	// and closes on failure.
	if err := containPrivateStationChild(child, job, ops); err != nil {
		ops.terminate(child)
		return 0, err
	}
	exited, err := parentHasExited(parent)
	if err != nil {
		ops.terminate(child)
		return 0, err
	}
	if exited {
		ops.terminate(child)
		return terminateLaunchJob(job)
	}
	if err := ops.resume(child); err != nil {
		return 0, err
	}
	return waitLaunchChild(job, parent, child)
}

// containPrivateStationChild requires the suspended inner to be a member of the
// specific launch job before anything may resume it. Hosts where a net-only
// child is born into the job (the measured behaviour) pass the first query; a
// child that is not a member is assigned while still suspended and re-checked.
//
// Conditional death window: if membership at birth is absent and this outer
// process dies before the assignment, the inner stays suspended and never
// executes any code. It is not a containment hole, only a suspended process
// that lives until the outer's handles are released.
func containPrivateStationChild(child windows.ProcessInformation, job windows.Handle, ops privateStationOps) error {
	member, err := ops.inJob(child.Process, job)
	if err != nil {
		return err
	}
	if member {
		return nil
	}
	if err := ops.assign(job, child.Process); err != nil {
		return fmt.Errorf("assign the suspended net-only helper to the launch job: %w", err)
	}
	member, err = ops.inJob(child.Process, job)
	if err != nil {
		return err
	}
	if !member {
		return errors.New("the suspended net-only helper is not a member of the launch job after assignment")
	}
	return nil
}

// processInJob reports whether process is a member of exactly job. The x/sys
// package does not wrap IsProcessInJob, so it is called through kernel32.
func processInJob(process, job windows.Handle) (bool, error) {
	var member int32
	result, _, callErr := procIsProcessInJob.Call(uintptr(process), uintptr(job), uintptr(unsafe.Pointer(&member)))
	if result == 0 {
		return false, fmt.Errorf("query the suspended net-only helper's job membership: %w", callErr)
	}
	return member != 0, nil
}

// privateStationSelf is this outer helper's launch identity: its own absolute
// executable path, the working directory derived from the staged layout, its
// creation time and PID, and its standard handle values. The inner adopts the
// handles by value, so they are never duplicated or made inheritable here.
type privateStationSelf struct {
	executable string
	workingDir string
	pid        uint32
	created    uint64
	std        [3]uintptr
}

func privateStationSelfState() (privateStationSelf, error) {
	executable, err := resolvedExecutablePath()
	if err != nil {
		return privateStationSelf{}, fmt.Errorf("resolve the running helper executable: %w", err)
	}
	executable = filepath.Clean(executable)
	workingDir, err := privateStationWorkingDir(executable)
	if err != nil {
		return privateStationSelf{}, err
	}
	created, err := currentProcessCreated()
	if err != nil {
		return privateStationSelf{}, err
	}
	std, err := currentStdHandleValues()
	if err != nil {
		return privateStationSelf{}, err
	}
	return privateStationSelf{
		executable: executable,
		workingDir: workingDir,
		pid:        windows.GetCurrentProcessId(),
		created:    created,
		std:        std,
	}, nil
}

// privateStationWorkingDir derives the outer hop's working directory from the
// running executable's own path and refuses any other shape. The helper runs
// from its held copy at <protected>\helper\<sha12>\steiner.exe, so the working
// directory is the protected root three levels up. No environment variable or
// PATH lookup can choose the executable.
func privateStationWorkingDir(executable string) (string, error) {
	if !filepath.IsAbs(executable) {
		return "", fmt.Errorf("running helper executable %q is not absolute", executable)
	}
	if !strings.EqualFold(filepath.Base(executable), mxcHelperName) {
		return "", fmt.Errorf("running helper executable %q is not the staged %s", executable, mxcHelperName)
	}
	hashDir := filepath.Dir(executable)
	if len(filepath.Base(hashDir)) != 12 || !isHex(filepath.Base(hashDir)) {
		return "", fmt.Errorf("running helper executable %q is not under helper/<sha12>", executable)
	}
	helperDir := filepath.Dir(hashDir)
	if !strings.EqualFold(filepath.Base(helperDir), "helper") {
		return "", fmt.Errorf("running helper executable %q is not under helper/<sha12>", executable)
	}
	protected := filepath.Dir(helperDir)
	if filepath.Dir(protected) == protected {
		return "", fmt.Errorf("running helper executable %q is not under a protected directory", executable)
	}
	return protected, nil
}

func currentProcessCreated() (uint64, error) {
	var creation, exitTime, kernel, user windows.Filetime
	if err := windows.GetProcessTimes(windows.CurrentProcess(), &creation, &exitTime, &kernel, &user); err != nil {
		return 0, fmt.Errorf("read this helper's creation time: %w", err)
	}
	return filetimeValue(creation), nil
}

// currentStdHandleValues reads the standard handle values the inner duplicates
// from this process. It neither duplicates nor inherits them for this hop.
func currentStdHandleValues() ([3]uintptr, error) {
	var values [3]uintptr
	for i, which := range [launchStdHandleCount]uint32{windows.STD_INPUT_HANDLE, windows.STD_OUTPUT_HANDLE, windows.STD_ERROR_HANDLE} {
		handle, err := windows.GetStdHandle(which)
		if err != nil {
			return values, fmt.Errorf("read standard handle %d: %w", i, err)
		}
		if handle == 0 || handle == windows.InvalidHandle {
			return values, fmt.Errorf("standard handle %d is not an inheritable handle", i)
		}
		values[i] = uintptr(handle)
	}
	return values, nil
}

// privateStationInnerArgs builds the inner helper's arguments. The private
// station and inner flags are set, the desktop is cleared, and the pinned
// launcher arguments and policy digest are passed through unchanged.
func privateStationInnerArgs(a launchArgs, self privateStationSelf) launchArgs {
	return launchArgs{
		PrivateStation: true,
		Inner:          true,
		StdHandles:     self.std,
		ParentPID:      self.pid,
		ParentCreated:  self.created,
		PolicySHA256:   a.PolicySHA256,
		Argv:           a.Argv,
	}
}

// privateStationRequest is the exact CreateProcessWithLogonW input: the
// explicit application and working directory, the command line argv, the fixed
// environment block and the creation flags.
type privateStationRequest struct {
	application string
	argv        []string
	workingDir  string
	env         []uint16
	flags       uint32
}

func privateStationCreateRequest(self privateStationSelf, inner launchArgs) (privateStationRequest, error) {
	env, err := mxcSystemEnv()
	if err != nil {
		return privateStationRequest{}, err
	}
	block, err := mxcEnvBlockUTF16(env)
	if err != nil {
		return privateStationRequest{}, err
	}
	argv := append([]string{self.executable, privateStationHelperCommand}, formatLaunchArgs(inner)...)
	return privateStationRequest{
		application: self.executable,
		argv:        argv,
		workingDir:  self.workingDir,
		env:         block,
		flags:       uint32(windows.CREATE_SUSPENDED | windows.CREATE_UNICODE_ENVIRONMENT),
	}, nil
}

// createPrivateStationProcess is the one net-only logon call of the outer hop.
// The application and working directory are explicit absolute paths and the
// environment is the fixed system block. CreateProcessWithLogonW takes no
// security attributes and no inherit flag, so the inner inherits no handles and
// adopts the standard ones by value instead.
func createPrivateStationProcess(req privateStationRequest) (windows.ProcessInformation, error) {
	if req.application == "" || len(req.argv) == 0 || len(req.env) == 0 {
		return windows.ProcessInformation{}, errors.New("net-only helper request is incomplete")
	}
	user, err := windows.UTF16PtrFromString(privateStationDummyUser)
	if err != nil {
		return windows.ProcessInformation{}, fmt.Errorf("encode the logon user: %w", err)
	}
	domain, err := windows.UTF16PtrFromString(privateStationDummyDomain)
	if err != nil {
		return windows.ProcessInformation{}, fmt.Errorf("encode the logon domain: %w", err)
	}
	password, err := windows.UTF16PtrFromString(privateStationDummyPassword)
	if err != nil {
		return windows.ProcessInformation{}, fmt.Errorf("encode the logon password: %w", err)
	}
	application, err := windows.UTF16PtrFromString(req.application)
	if err != nil {
		return windows.ProcessInformation{}, fmt.Errorf("encode application path %q: %w", req.application, err)
	}
	commandLine, err := windows.UTF16PtrFromString(windows.ComposeCommandLine(req.argv))
	if err != nil {
		return windows.ProcessInformation{}, fmt.Errorf("encode the command line: %w", err)
	}
	workingDir, err := windows.UTF16PtrFromString(req.workingDir)
	if err != nil {
		return windows.ProcessInformation{}, fmt.Errorf("encode working directory %q: %w", req.workingDir, err)
	}
	var startup windows.StartupInfo
	startup.Cb = uint32(unsafe.Sizeof(startup))
	var child windows.ProcessInformation
	result, _, callErr := procCreateProcessWithLogonW.Call(
		uintptr(unsafe.Pointer(user)),
		uintptr(unsafe.Pointer(domain)),
		uintptr(unsafe.Pointer(password)),
		uintptr(logonNetCredentialsOnly),
		uintptr(unsafe.Pointer(application)),
		uintptr(unsafe.Pointer(commandLine)),
		uintptr(req.flags),
		uintptr(unsafe.Pointer(&req.env[0])),
		uintptr(unsafe.Pointer(workingDir)),
		uintptr(unsafe.Pointer(&startup)),
		uintptr(unsafe.Pointer(&child)),
	)
	if result == 0 {
		return windows.ProcessInformation{}, fmt.Errorf("create the suspended net-only helper: %w", callErr)
	}
	return child, nil
}
