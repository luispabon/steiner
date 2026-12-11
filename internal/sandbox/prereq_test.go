package sandbox

import (
	"fmt"
	"os/exec"
	"runtime"
	"strings"
	"testing"
)

func TestPrereqCheck_WhenBwrapInstalled(t *testing.T) {
	if runtime.GOOS != "linux" {
		assertUnsupportedPlatform(t)
		return
	}
	prevLookup := lookupBwrap
	lookupBwrap = func(_ string) (string, error) {
		return "/usr/bin/bwrap", nil
	}
	t.Cleanup(func() { lookupBwrap = prevLookup })

	prevProbe := bwrapProbe
	bwrapProbe = func(string) error { return nil }
	t.Cleanup(func() { bwrapProbe = prevProbe })
	t.Cleanup(resetProbeCache)

	if err := PrereqCheck(); err != nil {
		t.Errorf("expected PrereqCheck to return nil when bwrap is installed, got: %v", err)
	}
}

func TestPrereqCheck_BwrapExistsButUnusable(t *testing.T) {
	if runtime.GOOS != "linux" {
		assertUnsupportedPlatform(t)
		return
	}
	prevLookup := lookupBwrap
	lookupBwrap = func(_ string) (string, error) {
		return "/usr/bin/bwrap", nil
	}
	t.Cleanup(func() { lookupBwrap = prevLookup })

	prevProbe := bwrapProbe
	bwrapProbe = func(string) error {
		return fmt.Errorf("bwrap cannot create a namespace here")
	}
	t.Cleanup(func() { bwrapProbe = prevProbe })
	t.Cleanup(resetProbeCache)

	err := PrereqCheck()
	if err == nil {
		t.Fatal("expected non-nil error when bwrap exists but cannot create a namespace")
	}
	if !strings.Contains(err.Error(), "bwrap found but unusable") {
		t.Errorf("error message missing 'bwrap found but unusable': %q", err.Error())
	}
}

func TestPrereqCheck_BwrapUsable(t *testing.T) {
	if runtime.GOOS != "linux" {
		assertUnsupportedPlatform(t)
		return
	}
	prevLookup := lookupBwrap
	lookupBwrap = func(_ string) (string, error) {
		return "/usr/bin/bwrap", nil
	}
	t.Cleanup(func() { lookupBwrap = prevLookup })

	prevProbe := bwrapProbe
	bwrapProbe = func(string) error { return nil }
	t.Cleanup(func() { bwrapProbe = prevProbe })
	t.Cleanup(resetProbeCache)

	if err := PrereqCheck(); err != nil {
		t.Errorf("expected PrereqCheck to return nil when bwrap is usable, got: %v", err)
	}
}

func TestPrereqCheck_ErrorMessage(t *testing.T) {
	if runtime.GOOS != "linux" {
		assertUnsupportedPlatform(t)
		return
	}
	prevLookup := lookupBwrap
	lookupBwrap = func(_ string) (string, error) {
		return "", exec.ErrNotFound
	}
	t.Cleanup(func() { lookupBwrap = prevLookup })

	checkErr := PrereqCheck()
	if checkErr == nil {
		t.Fatal("expected non-nil error when bwrap is not on PATH")
	}

	msg := checkErr.Error()
	if !strings.Contains(msg, "bwrap not found on PATH") {
		t.Errorf("error message missing 'bwrap not found on PATH': %q", msg)
	}
	if !strings.Contains(msg, "install bubblewrap") {
		t.Errorf("error message missing 'install bubblewrap': %q", msg)
	}
	if !strings.Contains(msg, "apt install bubblewrap") {
		t.Errorf("error message missing 'apt install bubblewrap': %q", msg)
	}
	if !strings.Contains(msg, "dnf install bubblewrap") {
		t.Errorf("error message missing 'dnf install bubblewrap': %q", msg)
	}
}

// assertUnsupportedPlatform checks the branch PrereqCheck takes off Linux,
// where it rejects the host before consulting the bwrap lookup and probe.
func assertUnsupportedPlatform(t *testing.T) {
	t.Helper()
	want := fmt.Sprintf("unsupported platform: the sandbox supports Linux (bubblewrap) and Windows (MXC), current OS is %s", runtime.GOOS)
	if err := PrereqCheck(); err == nil || err.Error() != want {
		t.Fatalf("PrereqCheck() = %v, want %q", err, want)
	}
}

// requireLinuxSandbox skips tests that assert Linux sandbox wrapping and
// mount behaviour, which no other platform provides.
func requireLinuxSandbox(t *testing.T) {
	t.Helper()
	if runtime.GOOS != "linux" {
		t.Skipf("sandbox wrapping and mounts are linux-only, current OS is %s", runtime.GOOS)
	}
}

func TestIsSupportedPlatform(t *testing.T) {
	supported := runtime.GOOS == "linux" || runtime.GOOS == "windows"
	got := IsSupportedPlatform()
	if got != supported {
		t.Errorf("IsSupportedPlatform() = %v on %s, want %v", got, runtime.GOOS, supported)
	}
}

// TestPrereqCheckStaysBubblewrapOnly checks that the platform predicate widening
// did not change the bubblewrap prerequisite: only Linux can pass it.
func TestPrereqCheckStaysBubblewrapOnly(t *testing.T) {
	if runtime.GOOS == "linux" {
		t.Skip("Linux runs the bwrap lookup and probe")
	}
	assertUnsupportedPlatform(t)
}
