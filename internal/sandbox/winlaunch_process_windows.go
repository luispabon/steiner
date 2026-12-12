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

// This file is the explicit process-creation boundary of the --desktop route:
// the fixed system environment, the inheritable standard-handle copies and the
// one suspended CreateProcess call. Nothing here decides whether a launch may
// happen; winlaunch_windows.go verifies first and only then calls in.

// mxcSystemEnv returns the fixed environment a sandboxed child starts with. It
// is built only from the Windows and system directories, so no inherited entry
// (per-user paths, temporary directories, proxy settings) reaches the child.
func mxcSystemEnv() ([]string, error) {
	windowsDir, err := windows.GetWindowsDirectory()
	if err != nil {
		return nil, fmt.Errorf("read the Windows directory: %w", err)
	}
	systemDir, err := windows.GetSystemDirectory()
	if err != nil {
		return nil, fmt.Errorf("read the system directory: %w", err)
	}
	drive := filepath.VolumeName(windowsDir)
	if drive == "" {
		return nil, fmt.Errorf("windows directory %q is not on a drive", windowsDir)
	}
	return []string{
		"SystemRoot=" + windowsDir,
		"windir=" + windowsDir,
		"SystemDrive=" + drive,
		"ComSpec=" + filepath.Join(systemDir, "cmd.exe"),
		"PATH=" + systemDir,
	}, nil
}

// mxcEnvBlockUTF16 encodes environment entries as the double-NUL-terminated
// UTF-16 block CreateProcess reads under CREATE_UNICODE_ENVIRONMENT. An empty
// list is refused rather than encoded as a single NUL, which is not a block.
func mxcEnvBlockUTF16(env []string) ([]uint16, error) {
	if len(env) == 0 {
		return nil, errors.New("environment block is empty")
	}
	block := make([]uint16, 0, len(env)*16)
	for _, entry := range env {
		name, _, ok := strings.Cut(entry, "=")
		if !ok || name == "" {
			return nil, fmt.Errorf("environment entry %q is not name=value", entry)
		}
		encoded, err := windows.UTF16FromString(entry)
		if err != nil {
			return nil, fmt.Errorf("encode environment entry %q: %w", entry, err)
		}
		block = append(block, encoded...)
	}
	// Each entry ends in one NUL; the empty entry that closes the block is the
	// second.
	return append(block, 0), nil
}

// stdHandleSources reads this process's standard handles. The --desktop route
// makes its inheritable copies from these values; the --private-station inner
// route supplies the handles it adopted from the outer helper instead.
func stdHandleSources() ([3]windows.Handle, error) {
	var sources [3]windows.Handle
	for i, which := range [launchStdHandleCount]uint32{windows.STD_INPUT_HANDLE, windows.STD_OUTPUT_HANDLE, windows.STD_ERROR_HANDLE} {
		handle, err := windows.GetStdHandle(which)
		if err != nil {
			return [3]windows.Handle{}, fmt.Errorf("read standard handle %d: %w", i, err)
		}
		sources[i] = handle
	}
	return sources, nil
}

// launchDuplicateHandle makes one inheritable copy of a standard handle in this
// process. Tests replace it to drive the partial-copy cleanup path: a handle
// value that was closed is not a fixture, because Windows reuses the lowest free
// index and DuplicateHandle then copies an unrelated handle instead of failing.
var launchDuplicateHandle = func(source windows.Handle) (windows.Handle, error) {
	var duplicate windows.Handle
	process := windows.CurrentProcess()
	if err := windows.DuplicateHandle(process, source, process, &duplicate, 0, true, windows.DUPLICATE_SAME_ACCESS); err != nil {
		return 0, err
	}
	return duplicate, nil
}

// duplicateInheritableHandles makes inheritable copies of exactly the three
// supplied standard handles and changes nothing process-global. They are the
// only handles the child inherits, because CreateProcess passes exactly this
// list through PROC_THREAD_ATTRIBUTE_HANDLE_LIST, so an inheritable handle the
// helper happens to hold never reaches the child. The caller owns the result and
// must close it; the sources stay open.
func duplicateInheritableHandles(sources [3]windows.Handle) ([3]windows.Handle, error) {
	var duplicates [3]windows.Handle
	for i, source := range sources {
		duplicate, err := launchDuplicateHandle(source)
		if err != nil {
			closeLaunchHandles(duplicates[:i])
			return [3]windows.Handle{}, fmt.Errorf("duplicate standard handle %d: %w", i, err)
		}
		duplicates[i] = duplicate
	}
	return duplicates, nil
}

// closeLaunchHandles releases handles this process owns. The helper is at its
// process boundary, so a close failure has no recovery path: the OS releases
// every handle when the process exits.
func closeLaunchHandles(handles []windows.Handle) {
	for _, handle := range handles {
		closeLaunchHandle(handle)
	}
}

// launchCloseHandle releases one kernel handle. Tests replace it to observe the
// copies a failed launch really closes: a closed handle value is not evidence,
// because Windows may hand that value to an unrelated handle.
//
// closeLaunchHandle ignores the outcome for the reason closeLaunchHandles
// documents.
var launchCloseHandle = windows.CloseHandle

// closeLaunchHandle releases one kernel handle.
func closeLaunchHandle(handle windows.Handle) {
	if handle != 0 && handle != windows.InvalidHandle {
		_ = launchCloseHandle(handle)
	}
}

// createLaunchChild starts the payload on the named desktop, suspended, with the
// fixed system environment and only inheritable copies of sources as its
// standard handles. The helper already belongs to the launch job, so the child
// is created inside it and no job handle is passed on.
func createLaunchChild(argv []string, desktop string, sources [3]windows.Handle) (windows.ProcessInformation, error) {
	env, err := mxcSystemEnv()
	if err != nil {
		return windows.ProcessInformation{}, err
	}
	envBlock, err := mxcEnvBlockUTF16(env)
	if err != nil {
		return windows.ProcessInformation{}, err
	}
	stdHandles, err := duplicateInheritableHandles(sources)
	if err != nil {
		return windows.ProcessInformation{}, err
	}
	// The duplicates exist only to be inherited, so they are released as soon as
	// CreateProcess has returned, whether or not it created anything.
	child, err := createLaunchProcess(argv, desktop, envBlock, stdHandles)
	closeLaunchHandles(stdHandles[:])
	if err != nil {
		return windows.ProcessInformation{}, err
	}
	return child, nil
}

// createLaunchProcess is the one CreateProcess call of the desktop route. The
// application is the exact absolute launcher path, the command line is composed
// from the same Argv with Windows quoting, the working directory is the held
// launcher's directory, and STARTUPINFOEX restricts inheritance to stdHandles.
// The child is created suspended, on the named desktop and with the supplied
// Unicode environment; nothing switches this process's own desktop.
func createLaunchProcess(argv []string, desktop string, envBlock []uint16, stdHandles [3]windows.Handle) (windows.ProcessInformation, error) {
	var child windows.ProcessInformation
	application, err := windows.UTF16PtrFromString(argv[0])
	if err != nil {
		return child, fmt.Errorf("encode application path %q: %w", argv[0], err)
	}
	commandLine, err := windows.UTF16PtrFromString(windows.ComposeCommandLine(argv))
	if err != nil {
		return child, fmt.Errorf("encode the command line: %w", err)
	}
	desktopName, err := windows.UTF16PtrFromString(desktop)
	if err != nil {
		return child, fmt.Errorf("encode desktop name %q: %w", desktop, err)
	}
	workingDir := filepath.Dir(argv[0])
	workingDirPtr, err := windows.UTF16PtrFromString(workingDir)
	if err != nil {
		return child, fmt.Errorf("encode working directory %q: %w", workingDir, err)
	}

	attributes, err := windows.NewProcThreadAttributeList(1)
	if err != nil {
		return child, fmt.Errorf("create the launch attribute list: %w", err)
	}
	defer attributes.Delete()
	if err := attributes.Update(windows.PROC_THREAD_ATTRIBUTE_HANDLE_LIST,
		unsafe.Pointer(&stdHandles[0]), uintptr(len(stdHandles))*unsafe.Sizeof(stdHandles[0])); err != nil {
		return child, fmt.Errorf("restrict the inherited handles: %w", err)
	}

	startup := windows.StartupInfoEx{}
	startup.Cb = uint32(unsafe.Sizeof(startup))
	startup.Desktop = desktopName
	startup.Flags = windows.STARTF_USESTDHANDLES
	startup.StdInput, startup.StdOutput, startup.StdErr = stdHandles[0], stdHandles[1], stdHandles[2]
	startup.ProcThreadAttributeList = attributes.List()

	flags := uint32(windows.CREATE_SUSPENDED | windows.EXTENDED_STARTUPINFO_PRESENT | windows.CREATE_UNICODE_ENVIRONMENT)
	if err := windows.CreateProcess(application, commandLine, nil, nil, true, flags,
		&envBlock[0], workingDirPtr, &startup.StartupInfo, &child); err != nil {
		return windows.ProcessInformation{}, fmt.Errorf("create the sandboxed child on %s: %w", desktop, err)
	}
	return child, nil
}

// resumeLaunchChild releases a suspended child. A child that cannot be resumed
// is terminated instead of left suspended.
func resumeLaunchChild(child windows.ProcessInformation) error {
	if _, err := windows.ResumeThread(child.Thread); err != nil {
		terminateLaunchChild(child)
		return fmt.Errorf("resume the sandboxed child: %w", err)
	}
	return nil
}

// terminateLaunchChild kills a child that must not run and releases its handles.
func terminateLaunchChild(child windows.ProcessInformation) {
	_ = windows.TerminateProcess(child.Process, 1)
	closeLaunchHandle(child.Thread)
	closeLaunchHandle(child.Process)
}
