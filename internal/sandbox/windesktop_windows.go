//go:build windows

package sandbox

import (
	"errors"
	"fmt"
	"io"
	"strings"
	"sync"
	"unsafe"

	"golang.org/x/sys/windows"
)

// The hidden desktop path runs sandboxed children on a Steiner-owned desktop of
// the calling process's own window station, so their windows never appear on
// the user's screen. These calls create and open USER objects only: the process
// is never moved to another window station or desktop, which would take
// Steiner's own windows with it.
var (
	winUser32 = windows.NewLazySystemDLL("user32.dll")

	procGetProcessWindowStation   = winUser32.NewProc("GetProcessWindowStation")
	procGetUserObjectInformationW = winUser32.NewProc("GetUserObjectInformationW")
	procCreateDesktopW            = winUser32.NewProc("CreateDesktopW")
	procOpenDesktopW              = winUser32.NewProc("OpenDesktopW")
	procCloseDesktop              = winUser32.NewProc("CloseDesktop")
)

const (
	// winSta0Name is the interactive window station of a logon session.
	winSta0Name = "WinSta0"
	// uoiName is UOI_NAME, the object name information class.
	uoiName = 2
	// desktopLaunchAccess is the access the proven launch route requested for a
	// Steiner-owned desktop. A child launched onto the desktop needs full
	// desktop access, and the owner and ALL APPLICATION PACKAGES ACEs grant it.
	desktopLaunchAccess = windows.GENERIC_ALL
	// desktopSDDL gives the current user, SYSTEM and ALL APPLICATION PACKAGES
	// generic access, so an MXC container child can use the desktop, and labels
	// it low integrity so a low-integrity child is not blocked by mandatory
	// integrity control.
	desktopSDDL = "D:(A;;GA;;;%s)(A;;GA;;;SY)(A;;GA;;;AC)S:(ML;;NW;;;LW)"
)

// createSessionDesktop creates the hidden desktop sandboxed children run on and
// returns its full WinSta0\<desktop> value with a closer for the handle held on
// it. It reads the calling process's window station and never switches station
// or desktop. An empty name with a nil error means the station is not WinSta0,
// so the launch route selects the private station path instead; a failed query
// or creation is an error and never a fallback.
func createSessionDesktop() (name string, closer io.Closer, err error) {
	station, err := currentWindowStationName()
	if err != nil {
		return "", nil, err
	}
	return createSessionDesktopOn(station)
}

// createSessionDesktopOn creates the session desktop when station is WinSta0,
// compared case-insensitively as Windows object names are, and otherwise
// reports no desktop with a no-op closer.
func createSessionDesktopOn(station string) (string, io.Closer, error) {
	if !strings.EqualFold(station, winSta0Name) {
		return "", noopCloser{}, nil
	}
	sa, err := desktopSecurityAttributes()
	if err != nil {
		return "", nil, err
	}
	// A desktop of this name left behind by a crashed process with the same PID
	// is reopened by CreateDesktop; the closer owns the handle either way.
	desktop := fmt.Sprintf("steiner-sbx-%d", windows.GetCurrentProcessId())
	h, err := createWin32Desktop(desktop, sa)
	if err != nil {
		return "", nil, err
	}
	return winSta0Name + `\` + desktop, &desktopCloser{handle: h}, nil
}

// openMXCLaunchDesktop opens the session desktop named by the launch helper's
// --desktop value and holds it until the returned closer runs. The name must be
// exactly the WinSta0\<desktop> value createSessionDesktop returned, and the
// calling process must still be on WinSta0. An existing object is opened, never
// created, and nothing enables desktop interaction or switches the calling
// thread onto it.
func openMXCLaunchDesktop(name string) (io.Closer, error) {
	desktop, err := parseWinSta0Desktop(name)
	if err != nil {
		return nil, err
	}
	station, err := currentWindowStationName()
	if err != nil {
		return nil, err
	}
	if !strings.EqualFold(station, winSta0Name) {
		return nil, fmt.Errorf("open desktop %q: process window station is %q, not %s", name, station, winSta0Name)
	}
	h, err := openWin32Desktop(desktop)
	if err != nil {
		return nil, err
	}
	return &desktopCloser{handle: h}, nil
}

// parseWinSta0Desktop splits a full WinSta0\<desktop> value and rejects every
// other shape. Exactly one desktop component is allowed, so a crafted value
// cannot name another station or add trailing segments.
func parseWinSta0Desktop(name string) (string, error) {
	station, desktop, ok := strings.Cut(name, `\`)
	if !ok || !strings.EqualFold(station, winSta0Name) || desktop == "" || strings.Contains(desktop, `\`) {
		return "", fmt.Errorf("%q is not a %s desktop name", name, winSta0Name)
	}
	return desktop, nil
}

// currentWindowStationName returns UOI_NAME of the calling process's window
// station. The station handle belongs to the process and is never closed.
func currentWindowStationName() (string, error) {
	h, _, _ := procGetProcessWindowStation.Call()
	if h == 0 {
		return "", errors.New("GetProcessWindowStation returned no window station")
	}
	return userObjectName(windows.Handle(h))
}

// userObjectName returns UOI_NAME for a window station or desktop handle.
func userObjectName(h windows.Handle) (string, error) {
	buf := make([]uint16, 256)
	var needed uint32
	r, _, callErr := procGetUserObjectInformationW.Call(uintptr(h), uoiName,
		uintptr(unsafe.Pointer(&buf[0])), uintptr(len(buf)*2), uintptr(unsafe.Pointer(&needed)))
	if r == 0 {
		return "", fmt.Errorf("GetUserObjectInformation(UOI_NAME): %w", callErr)
	}
	return windows.UTF16ToString(buf), nil
}

// desktopSecurityAttributes builds the security attributes for a Steiner-owned
// desktop. Only Steiner-owned objects are described; no existing object's
// security is changed.
func desktopSecurityAttributes() (*windows.SecurityAttributes, error) {
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		return nil, fmt.Errorf("read token user: %w", err)
	}
	sd, err := windows.SecurityDescriptorFromString(fmt.Sprintf(desktopSDDL, user.User.Sid.String()))
	if err != nil {
		return nil, fmt.Errorf("build desktop security descriptor: %w", err)
	}
	sa := &windows.SecurityAttributes{SecurityDescriptor: sd}
	sa.Length = uint32(unsafe.Sizeof(*sa))
	return sa, nil
}

// createWin32Desktop creates a desktop on the calling process's window station.
// The caller owns the handle and must release it with closeWin32Desktop.
func createWin32Desktop(name string, sa *windows.SecurityAttributes) (windows.Handle, error) {
	np, err := windows.UTF16PtrFromString(name)
	if err != nil {
		return 0, fmt.Errorf("encode desktop name %q: %w", name, err)
	}
	h, _, callErr := procCreateDesktopW.Call(uintptr(unsafe.Pointer(np)), 0, 0, 0,
		uintptr(desktopLaunchAccess), uintptr(unsafe.Pointer(sa)))
	if h == 0 {
		return 0, fmt.Errorf("CreateDesktop(%q): %w", name, callErr)
	}
	return windows.Handle(h), nil
}

// openWin32Desktop opens an existing desktop on the calling process's window
// station with the access a sandboxed launch needs.
func openWin32Desktop(name string) (windows.Handle, error) {
	np, err := windows.UTF16PtrFromString(name)
	if err != nil {
		return 0, fmt.Errorf("encode desktop name %q: %w", name, err)
	}
	h, _, callErr := procOpenDesktopW.Call(uintptr(unsafe.Pointer(np)), 0, 0, uintptr(desktopLaunchAccess))
	if h == 0 {
		return 0, fmt.Errorf("OpenDesktop(%q): %w", name, callErr)
	}
	return windows.Handle(h), nil
}

// closeWin32Desktop closes a desktop handle. A desktop is a USER object, so
// CloseHandle is the wrong call for it.
func closeWin32Desktop(h windows.Handle) error {
	if r, _, callErr := procCloseDesktop.Call(uintptr(h)); r == 0 {
		return fmt.Errorf("CloseDesktop: %w", callErr)
	}
	return nil
}

// desktopCloser closes a desktop handle once. Close is idempotent, and every
// call reports the outcome of the one close without closing the handle again.
type desktopCloser struct {
	once   sync.Once
	handle windows.Handle
	err    error
}

// Close releases the desktop handle.
func (c *desktopCloser) Close() error {
	c.once.Do(func() { c.err = closeWin32Desktop(c.handle) })
	return c.err
}

// noopCloser is the non-nil closer returned when no desktop was created.
type noopCloser struct{}

// Close does nothing.
func (noopCloser) Close() error { return nil }
