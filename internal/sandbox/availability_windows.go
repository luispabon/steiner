//go:build windows

package sandbox

import (
	"context"
	"errors"
	"fmt"
	"io"
	"math"
	"path/filepath"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
)

// CheckPlatform runs the ordered Windows availability checks: OS build,
// verified launch files, launcher --probe, session desktop, and Steiner's own
// process identity. Configuration validation runs before this call, and the
// sandboxed bash probe runs after the runtime is attached.
func CheckPlatform(ctx context.Context, opts AvailabilityOptions) (Availability, error) {
	return checkPlatform(ctx, opts, mxcAvailabilityDeps())
}

// mxcAvailabilityDeps returns the Windows implementations of the ordered
// availability steps.
func mxcAvailabilityDeps() availabilityDeps {
	return availabilityDeps{
		CheckBuild: mxcCheckWindowsBuild,
		Stage:      stageMXCLaunchFiles,
		Probe:      probeMXCLauncher,
		Desktop:    createAvailabilityDesktop,
		Identity:   mxcOwningProcessIdentity,
	}
}

// stageMXCLaunchFiles stages and holds the protected launch files under the
// exact protected directory the caller validated, then classifies the failure:
// a missing launcher source is platform absence, everything else keeps its own
// classification.
func stageMXCLaunchFiles(ctx context.Context, opts AvailabilityOptions) (mxcLaunchFiles, error) {
	d := mxcLauncherDeps()
	d.ProtectedDir = opts.ProtectedDir
	files, err := resolveMXCLaunchFiles(ctx, opts.LauncherConfigPath, d)
	if err != nil {
		return mxcLaunchFiles{}, classifyLaunchFilesError(err)
	}
	return files, nil
}

// probeMXCLauncher runs the held verified launcher's --probe from the held
// launcher version directory with the fixed system environment. Its stdout is
// returned for the tier check. runMXCProbe classifies the failure at the run
// boundary: a probe that ran and exited non-zero or exceeded its bound is
// platform absence, while a probe that could not start, a refused working
// directory or a broken pipe stays a hard error.
func probeMXCLauncher(ctx context.Context, files mxcLaunchFiles) ([]byte, error) {
	if files.Launcher == nil {
		return nil, errors.New("check sandbox platform: staged launch files have no verified launcher")
	}
	launcher := files.Launcher.Path()
	if !filepath.IsAbs(launcher) {
		return nil, fmt.Errorf("check sandbox platform: verified launcher path %q is not absolute", launcher)
	}
	env, err := mxcSystemEnv()
	if err != nil {
		return nil, fmt.Errorf("check sandbox platform: %w", err)
	}
	stdout, err := runMXCProbe(ctx, launcher, filepath.Dir(launcher), env)
	if err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return nil, fmt.Errorf("check sandbox platform: %w", ctxErr)
		}
		return nil, err
	}
	return stdout, nil
}

// createAvailabilityDesktop creates the hidden session desktop. Without a
// desktop that admits AppContainers no sandboxed launch can run, so a failure
// is platform absence. An empty name means the private-station launch path.
func createAvailabilityDesktop() (string, io.Closer, error) {
	name, closer, err := createSessionDesktop()
	if err != nil {
		return "", nil, unavailableReason(fmt.Errorf("create session desktop: %w", err))
	}
	return name, closer, nil
}

// mxcCheckWindowsBuild checks the running Windows build against the MXC
// servicing floor. A registry read failure is a hard error: an unreadable build
// is never reported as an old build.
func mxcCheckWindowsBuild() error {
	version := windows.RtlGetVersion()
	ubr, err := mxcWindowsUBR()
	if err != nil {
		return err
	}
	return mxcWindowsBuildSupported(version.BuildNumber, ubr)
}

// mxcWindowsUBR reads the revision suffix (UBR) of the installed Windows build
// from HKLM\SOFTWARE\Microsoft\Windows NT\CurrentVersion.
func mxcWindowsUBR() (uint32, error) {
	key, err := registry.OpenKey(registry.LOCAL_MACHINE,
		`SOFTWARE\Microsoft\Windows NT\CurrentVersion`, registry.QUERY_VALUE)
	if err != nil {
		return 0, fmt.Errorf("open Windows version registry key: %w", err)
	}
	defer func() { _ = key.Close() }()
	value, _, err := key.GetIntegerValue("UBR")
	if err != nil {
		return 0, fmt.Errorf("read Windows build revision: %w", err)
	}
	if value > math.MaxUint32 {
		return 0, fmt.Errorf("windows build revision %d is out of range", value)
	}
	return uint32(value), nil
}

// mxcOwningProcessIdentity captures Steiner's own process id and creation
// FILETIME, which the launch helper uses to tie a child to this process across
// PID reuse. A read failure is a hard error, never platform absence.
func mxcOwningProcessIdentity() (uint32, uint64, error) {
	var creation, exitTime, kernel, user windows.Filetime
	if err := windows.GetProcessTimes(windows.CurrentProcess(), &creation, &exitTime, &kernel, &user); err != nil {
		return 0, 0, fmt.Errorf("read Steiner process creation time: %w", err)
	}
	return windows.GetCurrentProcessId(), filetimeValue(creation), nil
}
