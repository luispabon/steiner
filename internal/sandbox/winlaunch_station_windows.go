//go:build windows

package sandbox

// This file is the inner half of the private-station route: it adopts the
// standard handles the outer helper passed by value and creates the process's
// own window station and hidden desktop. It is the Windows primitive only; the
// private-station dispatcher that calls it is wired in separately.

import (
	"errors"
	"fmt"
	"io"
	"sync"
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

// stationAdoption is the handle-table work adoption performs, so a test can
// supply fakes and prove the parent gate and the cleanup without an outer
// process.
type stationAdoption struct {
	open      func(pid uint32) (windows.Handle, error)
	created   func(process windows.Handle) (uint64, error)
	duplicate stationHandleDuplicate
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
// closes its own originals when it exits.
//
// The function performs no process-global mutation: it installs no standard
// handle, so the caller owns the returned handles and must both use them and
// close them. On any failure it closes every handle it obtained, returns the
// zero array and leaves neither a duplicate nor the outer handle open, so a
// refused adoption happens before anything is launched.
func adoptPrivateStationStdHandles(a launchArgs) ([3]windows.Handle, error) {
	return adoptStationStdHandles(a, stationAdoption{
		open:      openStationOuter,
		created:   stationProcessCreated,
		duplicate: duplicateStationHandle,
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
	return duplicateStationStdHandles(outer, a.StdHandles, adoption.duplicate)
}

// duplicateStationStdHandles duplicates the handle values the outer passed. A
// failure closes the duplicates already obtained and reports the zero array, so
// a partial adoption leaves nothing open.
func duplicateStationStdHandles(sourceProcess windows.Handle, sources [3]uintptr, duplicate stationHandleDuplicate) ([3]windows.Handle, error) {
	var handles [3]windows.Handle
	for i, source := range sources {
		handle, err := duplicate(sourceProcess, windows.Handle(source))
		if err != nil {
			closeLaunchHandles(handles[:i])
			return [3]windows.Handle{}, fmt.Errorf("duplicate standard handle %d: %w", i, err)
		}
		handles[i] = handle
	}
	return handles, nil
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
// (`<station>\<desktop>`) the child is launched on and a closer for the two USER
// handles.
//
// The caller must call runtime.LockOSThread before this function and keep that
// thread locked until the closer has run on it: SetThreadDesktop binds the
// calling thread, and the desktop may only be released while the thread still
// points at it as the last user32 work that thread does. The process stays on
// the private station for the rest of its life; there is no switch back. After
// SetProcessWindowStation succeeds the process is assigned to the station, so a
// later failure leaves the station handle open until process exit instead of
// closing it, as the reference route does. The function therefore belongs to the
// inner helper, which launches one child and exits.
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
func createPrivateStationDesktop() (name string, closer io.Closer, err error) {
	if _, err := currentWindowStationName(); err != nil {
		return "", nil, fmt.Errorf("touch the session window station: %w", err)
	}
	// The station and the desktop share the desktop route's attributes: the
	// owner, SYSTEM and ALL APPLICATION PACKAGES get access and the objects are
	// low integrity, so an MXC container child can use them.
	sa, err := desktopSecurityAttributes()
	if err != nil {
		return "", nil, err
	}
	station, err := createPrivateWin32Station(sa)
	if err != nil {
		return "", nil, err
	}
	stationName, err := userObjectName(station)
	if err != nil {
		_ = closeWin32Station(station)
		return "", nil, err
	}
	if err := setProcessWindowStation(station); err != nil {
		_ = closeWin32Station(station)
		return "", nil, err
	}
	// The station is new and private to this logon session, so the desktop name
	// only has to be stable and readable in a diagnostic.
	desktopName := fmt.Sprintf("steiner-sbx-%d", windows.GetCurrentProcessId())
	desktop, err := createWin32Desktop(desktopName, sa)
	if err != nil {
		return "", nil, err
	}
	if err := setThreadDesktop(desktop); err != nil {
		_ = closeWin32Desktop(desktop)
		return "", nil, err
	}
	return stationName + `\` + desktopName, &privateStationCloser{desktop: desktop, station: station}, nil
}

// createPrivateWin32Station creates the unnamed station of the calling process's
// logon session with the supplied security attributes. The caller owns the
// handle and must release it with closeWin32Station.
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

// privateStationCloser releases the private desktop and station handles once.
type privateStationCloser struct {
	once    sync.Once
	desktop windows.Handle
	station windows.Handle
	err     error
}

// Close releases the desktop before the station that owns it. It is idempotent
// and must run on the locked OS thread that created the pair, so the thread's
// desktop association is released while the desktop still exists.
func (c *privateStationCloser) Close() error {
	c.once.Do(func() {
		c.err = errors.Join(closeWin32Desktop(c.desktop), closeWin32Station(c.station))
	})
	return c.err
}
