//go:build windows

package sandbox

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	"golang.org/x/sys/windows"
)

// invalidWinSta0DesktopNames are helper --desktop values that must never open a
// desktop: an empty or foreign station, a missing or empty desktop component,
// and extra path segments.
var invalidWinSta0DesktopNames = []string{
	"",
	"steiner-sbx-7",
	"WinSta0",
	`WinSta0\`,
	`\steiner-sbx-7`,
	`WinSta0\steiner-sbx-7\`,
	`WinSta0\one\two`,
	`Private\steiner-sbx-7`,
	`WinSta0 \steiner-sbx-7`,
	`WinSta0\ steiner-sbx-7\`,
}

// requireWinSta0 skips a test that needs an interactive session when the host
// has no WinSta0 window station, as a WinRM or service session does. The
// non-WinSta0 branch is covered without one.
func requireWinSta0(t *testing.T) {
	t.Helper()
	station, err := currentWindowStationName()
	if err != nil {
		t.Fatalf("read current window station: %v", err)
	}
	if !strings.EqualFold(station, winSta0Name) {
		t.Skipf("process window station is %q, not %s: the session desktop path is unreachable here", station, winSta0Name)
	}
}

// skipNoDesktopSession skips when Windows refuses desktop creation because the
// host session has no interactive desktop. Every other creation failure is a
// real failure and fails the test.
func skipNoDesktopSession(t *testing.T, err error) {
	t.Helper()
	if errors.Is(err, windows.ERROR_ACCESS_DENIED) {
		t.Skipf("host session cannot create a desktop: %v", err)
	}
}

func TestParseWinSta0Desktop(t *testing.T) {
	valid := []struct {
		name string
		want string
	}{
		{`WinSta0\steiner-sbx-7`, "steiner-sbx-7"},
		{`winsta0\steiner-sbx-7`, "steiner-sbx-7"},
		{`WINSTA0\MixedCase`, "MixedCase"},
	}
	for _, tc := range valid {
		got, err := parseWinSta0Desktop(tc.name)
		if err != nil {
			t.Errorf("parseWinSta0Desktop(%q): %v", tc.name, err)
			continue
		}
		if got != tc.want {
			t.Errorf("parseWinSta0Desktop(%q) = %q, want %q", tc.name, got, tc.want)
		}
	}
	for _, name := range invalidWinSta0DesktopNames {
		if got, err := parseWinSta0Desktop(name); err == nil {
			t.Errorf("parseWinSta0Desktop(%q) = %q, want an error", name, got)
		}
	}
}

func TestCreateSessionDesktopOnOtherStation(t *testing.T) {
	stations := []string{
		"",
		"Service-0x0-3e7$",
		"steiner-sbx",
		"WinSta00",
		`WinSta0\Default`,
	}
	for _, station := range stations {
		t.Run(fmt.Sprintf("station %q", station), func(t *testing.T) {
			name, closer, err := createSessionDesktopOn(station)
			if err != nil {
				t.Fatalf("createSessionDesktopOn(%q): %v", station, err)
			}
			if name != "" {
				t.Errorf("createSessionDesktopOn(%q) name = %q, want empty", station, name)
			}
			if closer == nil {
				t.Fatal("createSessionDesktopOn returned no closer")
			}
			if err := closer.Close(); err != nil {
				t.Errorf("close the no-op closer: %v", err)
			}
		})
	}
}

func TestOpenMXCLaunchDesktopRejectsInvalidName(t *testing.T) {
	for _, name := range invalidWinSta0DesktopNames {
		closer, err := openMXCLaunchDesktop(name)
		if err != nil {
			continue
		}
		_ = closer.Close()
		t.Errorf("openMXCLaunchDesktop(%q) accepted an invalid name", name)
	}
}

func TestOpenMXCLaunchDesktopRequiresWinSta0(t *testing.T) {
	station, err := currentWindowStationName()
	if err != nil {
		t.Fatalf("read current window station: %v", err)
	}
	if strings.EqualFold(station, winSta0Name) {
		t.Skipf("process window station is %s, so the wrong-station branch is unreachable here", winSta0Name)
	}
	closer, err := openMXCLaunchDesktop(`WinSta0\steiner-sbx-7`)
	if err == nil {
		_ = closer.Close()
		t.Fatalf("openMXCLaunchDesktop succeeded on window station %q", station)
	}
}

func TestCreateSessionDesktopOnWinSta0(t *testing.T) {
	requireWinSta0(t)
	name, created, err := createSessionDesktop()
	if err != nil {
		skipNoDesktopSession(t, err)
		t.Fatalf("create session desktop: %v", err)
	}
	if created == nil {
		t.Fatal("createSessionDesktop returned no closer")
	}
	t.Cleanup(func() { _ = created.Close() })
	want := fmt.Sprintf(`%s\steiner-sbx-%d`, winSta0Name, windows.GetCurrentProcessId())
	if name != want {
		t.Fatalf("createSessionDesktop name = %q, want %q", name, want)
	}

	held, err := openMXCLaunchDesktop(name)
	if err != nil {
		t.Fatalf("open the created session desktop: %v", err)
	}
	if held == nil {
		t.Fatal("openMXCLaunchDesktop returned no closer")
	}
	t.Cleanup(func() { _ = held.Close() })
	if err := created.Close(); err != nil {
		t.Errorf("close the created desktop: %v", err)
	}
	if err := created.Close(); err != nil {
		t.Errorf("close the created desktop a second time: %v", err)
	}
	if err := held.Close(); err != nil {
		t.Errorf("close the held desktop: %v", err)
	}
	if _, err := openMXCLaunchDesktop(name); !errors.Is(err, windows.ERROR_FILE_NOT_FOUND) {
		t.Fatalf("desktop %q still opens after every handle closed: %v", name, err)
	}
}
