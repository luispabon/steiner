//go:build windows

package sandbox

// This file is the inner half of the private-station route: it adopts the
// standard handles the outer helper passed by value and creates the process's
// own window station and hidden desktop. It is the Windows primitive only; the
// private-station dispatcher that calls it is wired in separately.

import (
	"fmt"
	"unsafe"

	"golang.org/x/sys/windows"
)

// user32 entry points of the private station. The desktop and object-name
// wrappers in windesktop_windows.go are reused for the shared USER calls.
var (
	procCreateWindowStationW    = winUser32.NewProc("CreateWindowStationW")
	procSetProcessWindowStation = winUser32.NewProc("SetProcessWindowStation")
	procSetThreadDesktop        = winUser32.NewProc("SetThreadDesktop")
	procCloseWindowStation      = winUser32.NewProc("CloseWindowStation")
)

const (
	// winStaAllAccess is WINSTA_ALL_ACCESS, the access the reference station
	// creation requested for a station it is about to own.
	winStaAllAccess = 0x37f
	// cwfCreateOnly makes CreateWindowStationW fail instead of opening an
	// existing station, so a foreign station can never be picked up by name.
	cwfCreateOnly = 1
)

// stationHandleDuplicate duplicates one outer handle into this process. The real
// implementation makes a non-inheritable copy with the same access; tests
// substitute it to drive the duplicate and partial-cleanup paths.
type stationHandleDuplicate func(sourceProcess, source windows.Handle) (windows.Handle, error)

// stationFailureReporter writes the single setup-failure line to a stderr
// duplicate whose identity the verified outer already established. It must not
// close the handle: adoption releases every duplicate it obtained, exactly once.
// Tests substitute it to observe the report target and count without a real
// outer process.
type stationFailureReporter func(stderr windows.Handle, err error)

// stationAdoption is the handle-table work adoption performs, so a test can
// supply fakes and prove the parent gate, the partial-failure reporting and the
// cleanup without an outer process.
type stationAdoption struct {
	open      func(pid uint32) (windows.Handle, error)
	created   func(process windows.Handle) (uint64, error)
	duplicate stationHandleDuplicate
	report    stationFailureReporter
}

// adoptPrivateStationStdHandles duplicates the three standard handles the outer
// helper passed in --std from the process named by --parent and returns them in
// stdin, stdout and stderr order.
//
// CreateProcessWithLogonW hands no handles to the inner process, so the outer
// passes its standard-handle values and the inner pulls them. The outer is
// opened with PROCESS_DUP_HANDLE to copy out of its handle table and
// PROCESS_QUERY_LIMITED_INFORMATION to read the creation FILETIME, which must
// equal --parent's, so a recycled PID cannot stand in for the outer. Each value
// is duplicated non-inheritable with DUPLICATE_SAME_ACCESS; the outer keeps and
// closes its own originals when it exits. stderr is duplicated first, so a later
// stdin or stdout failure is written once to that verified stream before every
// duplicate obtained so far is closed.
//
// The function performs no process-global mutation: it installs no standard
// handle, so the caller owns the returned handles and must both use them and
// close them. On any failure it closes every handle it obtained, returns the
// zero array and leaves neither a duplicate nor the outer handle open, so a
// refused adoption happens before anything is launched. A failure after stderr
// adoption also writes its one error line to that duplicate and returns a
// reportedAdoptionError, which tells the caller not to report it a second time.
func adoptPrivateStationStdHandles(a launchArgs) ([3]windows.Handle, error) {
	return adoptStationStdHandles(a, stationAdoption{
		open:      openStationOuter,
		created:   stationProcessCreated,
		duplicate: duplicateStationHandle,
		report:    reportStationFailure,
	})
}

// adoptStationStdHandles is adoptPrivateStationStdHandles with the Windows calls
// injected, so the refusal and cleanup paths are testable.
func adoptStationStdHandles(a launchArgs, adoption stationAdoption) ([3]windows.Handle, error) {
	outer, err := adoption.open(a.ParentPID)
	if err != nil {
		return [3]windows.Handle{}, fmt.Errorf("open outer process %d: %w", a.ParentPID, err)
	}
	defer closeLaunchHandle(outer)
	created, err := adoption.created(outer)
	if err != nil {
		return [3]windows.Handle{}, fmt.Errorf("read outer process %d creation time: %w", a.ParentPID, err)
	}
	if created != a.ParentCreated {
		return [3]windows.Handle{}, fmt.Errorf("outer process %d was created at %d, not %d", a.ParentPID, created, a.ParentCreated)
	}
	return duplicateStationStdHandles(outer, a.StdHandles, adoption.duplicate, adoption.report)
}

// reportedAdoptionError marks an adoption failure already written once to the
// verified stderr duplicate, so the caller returns the setup code without
// writing the line again.
type reportedAdoptionError struct {
	err error
}

func (e *reportedAdoptionError) Error() string { return e.err.Error() }

func (e *reportedAdoptionError) Unwrap() error { return e.err }

// duplicateStationStdHandles duplicates the handle values the outer passed,
// taking stderr first and filling the result in stdin, stdout and stderr order.
// stderr goes first because it is the only stream whose identity the outer check
// already verified: a later stdin or stdout failure is reported once on it
// before every duplicate obtained so far is closed. The caller is the only owner
// of the result.
//
// A failure returns the zero array and leaves nothing open. A failure before
// stderr exists (its own duplication) has no verified stream, so it returns a
// plain error for the caller's best-effort local report; a later failure returns
// a reportedAdoptionError because the report already happened here.
func duplicateStationStdHandles(sourceProcess windows.Handle, sources [3]uintptr, duplicate stationHandleDuplicate, report stationFailureReporter) ([3]windows.Handle, error) {
	var handles [3]windows.Handle
	stderr, err := duplicate(sourceProcess, windows.Handle(sources[2]))
	if err != nil {
		return [3]windows.Handle{}, fmt.Errorf("duplicate standard handle %d: %w", 2, err)
	}
	handles[2] = stderr
	for _, i := range [2]int{0, 1} {
		handle, err := duplicate(sourceProcess, windows.Handle(sources[i]))
		if err != nil {
			failure := fmt.Errorf("duplicate standard handle %d: %w", i, err)
			report(stderr, failure)
			closeLaunchHandles(handles[:])
			return [3]windows.Handle{}, &reportedAdoptionError{err: failure}
		}
		handles[i] = handle
	}
	return handles, nil
}

// reportStationFailure writes the single setup-failure line to the verified
// stderr duplicate. The handle stays owned by adoption, so this uses
// windows.WriteFile rather than an os.File that would close it. A refused or
// empty write is dropped: there is no second verified stream to fall back to,
// and the caller reports nothing further.
func reportStationFailure(stderr windows.Handle, err error) {
	data := fmt.Appendf(nil, "steiner sandbox-launch: %v\n", err)
	for len(data) > 0 {
		var written uint32
		if writeErr := windows.WriteFile(stderr, data, &written, nil); writeErr != nil || written == 0 {
			return
		}
		data = data[written:]
	}
}

// openStationOuter opens the outer helper with the two accesses adoption needs:
// PROCESS_DUP_HANDLE to copy handles out of it and
// PROCESS_QUERY_LIMITED_INFORMATION to read the creation time that identifies it.
func openStationOuter(pid uint32) (windows.Handle, error) {
	return windows.OpenProcess(windows.PROCESS_DUP_HANDLE|windows.PROCESS_QUERY_LIMITED_INFORMATION, false, pid)
}

// stationProcessCreated returns the creation FILETIME of an open process handle.
func stationProcessCreated(process windows.Handle) (uint64, error) {
	var creation, exitTime, kernel, user windows.Filetime
	if err := windows.GetProcessTimes(process, &creation, &exitTime, &kernel, &user); err != nil {
		return 0, err
	}
	return filetimeValue(creation), nil
}

// duplicateStationHandle copies one outer standard handle into this process as a
// non-inheritable handle with the same access, so the child's inheritable copies
// are made only by the desktop launch step.
func duplicateStationHandle(sourceProcess, source windows.Handle) (windows.Handle, error) {
	var duplicate windows.Handle
	if err := windows.DuplicateHandle(sourceProcess, source, windows.CurrentProcess(), &duplicate, 0, false, windows.DUPLICATE_SAME_ACCESS); err != nil {
		return 0, err
	}
	return duplicate, nil
}

// createPrivateStationDesktop creates a window station owned by this process and
// a hidden desktop on it, then makes them the process window station and the
// calling thread's desktop. It returns the station-qualified desktop value
// (`<station>\<desktop>`) the child is launched on.
//
// The caller must run this on the locked OS thread runPrivateStationThread owns:
// SetThreadDesktop binds the calling thread and SetProcessWindowStation binds the
// process, and Windows refuses to release either object while that association is
// live. The station, its desktop and that thread are therefore owned until the
// helper exits, which is what the inner helper does after its one launch. Only an
// object that never got associated is released here: a station whose
// SetProcessWindowStation failed is closed, while after that call succeeds the
// station handle belongs to process exit and no later failure closes it. A
// desktop whose SetThreadDesktop failed is closed too, because no thread is bound
// to it.
//
// The route runs in the net-only logon session the outer created, where the
// unnamed station is derived from that session. The first window station touch
// binds win32k to it; without that call CreateWindowStationW(NULL) would still
// name the station from the process's original session, where the station
// already exists, and fail. Only objects this call creates are described or
// changed: the station is created create-only and the desktop is created on that
// new station, the desktop carries no interactive or visible flag, and nothing
// switches or enables a desktop, so no other user's interactive desktop is
// touched.
func createPrivateStationDesktop() (string, error) {
	return createPrivateStationDesktopWith(privateStationCalls{
		touchStation: func() error {
			_, err := currentWindowStationName()
			return err
		},
		securityAttributes: desktopSecurityAttributes,
		createStation:      createPrivateWin32Station,
		stationName:        userObjectName,
		assignProcess:      setProcessWindowStation,
		createDesktop:      createWin32Desktop,
		assignThread:       setThreadDesktop,
		closeStation:       closeWin32Station,
		closeDesktop:       closeWin32Desktop,
	})
}

// privateStationCalls is the USER object work createPrivateStationDesktop does.
// Tests inject it to prove which failures still release an unassociated object,
// because a station cannot be created in the test process.
type privateStationCalls struct {
	touchStation       func() error
	securityAttributes func() (*windows.SecurityAttributes, error)
	createStation      func(*windows.SecurityAttributes) (windows.Handle, error)
	stationName        func(windows.Handle) (string, error)
	assignProcess      func(windows.Handle) error
	createDesktop      func(string, *windows.SecurityAttributes) (windows.Handle, error)
	assignThread       func(windows.Handle) error
	closeStation       func(windows.Handle) error
	closeDesktop       func(windows.Handle) error
}

// createPrivateStationDesktopWith is createPrivateStationDesktop with the USER
// calls injected.
func createPrivateStationDesktopWith(calls privateStationCalls) (string, error) {
	if err := calls.touchStation(); err != nil {
		return "", fmt.Errorf("touch the session window station: %w", err)
	}
	// The station and the desktop share the desktop route's attributes: the
	// owner, SYSTEM and ALL APPLICATION PACKAGES get access and the objects are
	// low integrity, so an MXC container child can use them.
	sa, err := calls.securityAttributes()
	if err != nil {
		return "", err
	}
	station, err := calls.createStation(sa)
	if err != nil {
		return "", err
	}
	stationName, err := calls.stationName(station)
	if err != nil {
		// Neither the process nor the thread is associated with the new station
		// yet, so it can still be released.
		_ = calls.closeStation(station)
		return "", err
	}
	if err := calls.assignProcess(station); err != nil {
		_ = calls.closeStation(station)
		return "", err
	}
	// The process is assigned to the station now, so the station handle stays
	// open: CloseWindowStation would fail and process exit releases it.
	// The station is new and private to this logon session, so the desktop name
	// only has to be stable and readable in a diagnostic.
	desktopName := fmt.Sprintf("steiner-sbx-%d", windows.GetCurrentProcessId())
	desktop, err := calls.createDesktop(desktopName, sa)
	if err != nil {
		return "", err
	}
	if err := calls.assignThread(desktop); err != nil {
		// No thread is bound to the desktop, so it is not exit-owned.
		_ = calls.closeDesktop(desktop)
		return "", err
	}
	return stationName + `\` + desktopName, nil
}

// createPrivateWin32Station creates the unnamed station of the calling process's
// logon session with the supplied security attributes. The caller owns the handle
// and releases it with closeWin32Station while the station is not yet this
// process's station; after assignment the handle belongs to process exit.
func createPrivateWin32Station(sa *windows.SecurityAttributes) (windows.Handle, error) {
	h, _, callErr := procCreateWindowStationW.Call(0, cwfCreateOnly, winStaAllAccess, uintptr(unsafe.Pointer(sa)))
	if h == 0 {
		return 0, fmt.Errorf("CreateWindowStation: %w", callErr)
	}
	return windows.Handle(h), nil
}

// setProcessWindowStation makes station the calling process's window station.
func setProcessWindowStation(station windows.Handle) error {
	if r, _, callErr := procSetProcessWindowStation.Call(uintptr(station)); r == 0 {
		return fmt.Errorf("SetProcessWindowStation: %w", callErr)
	}
	return nil
}

// setThreadDesktop makes desktop the calling thread's desktop.
func setThreadDesktop(desktop windows.Handle) error {
	if r, _, callErr := procSetThreadDesktop.Call(uintptr(desktop)); r == 0 {
		return fmt.Errorf("SetThreadDesktop: %w", callErr)
	}
	return nil
}

// closeWin32Station closes a window station handle. A station is a USER object,
// so CloseHandle is the wrong call for it.
func closeWin32Station(station windows.Handle) error {
	if r, _, callErr := procCloseWindowStation.Call(uintptr(station)); r == 0 {
		return fmt.Errorf("CloseWindowStation: %w", callErr)
	}
	return nil
}
