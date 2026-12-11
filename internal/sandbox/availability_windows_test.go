//go:build windows

package sandbox

import (
	"errors"
	"testing"

	"golang.org/x/sys/windows"
)

func TestMXCWindowsAvailabilityDeps(t *testing.T) {
	d := mxcAvailabilityDeps()
	if d.CheckBuild == nil {
		t.Error("CheckBuild is nil")
	}
	if d.Stage == nil {
		t.Error("Stage is nil")
	}
	if d.Probe == nil {
		t.Error("Probe is nil")
	}
	if d.Desktop == nil {
		t.Error("Desktop is nil")
	}
	if d.Identity == nil {
		t.Error("Identity is nil")
	}
}

// TestMXCWindowsBuildCheck checks the real host: it may report platform absence
// for an old build, but never a hard or integrity error.
func TestMXCWindowsBuildCheck(t *testing.T) {
	err := mxcCheckWindowsBuild()
	if err == nil {
		return
	}
	if !errors.Is(err, ErrSandboxPlatformUnavailable) {
		t.Errorf("mxcCheckWindowsBuild() = %v, want nil or platform absence", err)
	}
	if errors.Is(err, ErrSandboxIntegrity) {
		t.Errorf("mxcCheckWindowsBuild() = %v, want no integrity classification", err)
	}
}

func TestMXCWindowsUBR(t *testing.T) {
	if _, err := mxcWindowsUBR(); err != nil {
		t.Fatalf("mxcWindowsUBR() error: %v", err)
	}
}

func TestMXCOwningProcessIdentity(t *testing.T) {
	pid, created, err := mxcOwningProcessIdentity()
	if err != nil {
		t.Fatalf("mxcOwningProcessIdentity() error: %v", err)
	}
	if pid != windows.GetCurrentProcessId() {
		t.Errorf("pid = %d, want %d", pid, windows.GetCurrentProcessId())
	}
	if created == 0 {
		t.Error("creation FILETIME is zero")
	}
}
