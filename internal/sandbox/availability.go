package sandbox

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"strings"
	"time"
)

// MXC launcher --probe contract: the launcher reports the isolation tier it
// selected, and this backend only runs on the base-container tier.
const (
	mxcProbeFlag         = "--probe"
	mxcProbeRequiredTier = "base-container"
	mxcProbeDetailLimit  = 200
)

// mxcProbeDeadline bounds one launcher --probe run. Tests shorten it to check
// the timeout classification without waiting.
var mxcProbeDeadline = 20 * time.Second

// MXC needs session isolation and in-container listeners from the Windows
// servicing builds 26100.9278 (24H2) and 26200.9278 (25H2). A build newer than
// 25H2 passes; anything older is platform absence.
const (
	mxcFirstWindowsBuild  = 26100
	mxcStableWindowsBuild = 26200
	mxcRequiredUBR        = 9278
)

// ErrSandboxPlatformUnavailable reports that this host cannot run the sandbox:
// the Windows build is too old, the MXC launcher is not installed, launcher
// --probe does not report the base-container tier, or the hidden session
// desktop cannot be created. Callers report the sandbox as unavailable with the
// reason carried by the error text.
//
// It is never a hard startup error and never a verification failure. Integrity
// errors (ErrSandboxIntegrity), configuration errors, and staging write, lock
// or storage failures are returned unchanged, and callers must not turn any of
// them into platform absence. A failure that also leaves launch resources open
// is reported as ErrSandboxCleanup instead.
var ErrSandboxPlatformUnavailable = errors.New("sandbox is unavailable on this platform")

// ErrSandboxCleanup reports that the availability check failed and releasing
// the resources it had already opened also failed. It is always a hard startup
// error: the coordinator must not report the sandbox as unavailable while a
// staged hold or the session desktop may still be open.
var ErrSandboxCleanup = errors.New("releasing sandbox launch resources failed")

// errIncompleteAvailabilityDeps reports a platform that supplied a partial
// availability step set. It is a wiring bug, never platform absence.
var errIncompleteAvailabilityDeps = errors.New("check sandbox platform: platform dependencies are incomplete")

// AvailabilityOptions are the caller-resolved inputs of the platform check.
// The caller validates every write grant against ProtectedDir before calling
// CheckPlatform, and the launch files are staged under exactly that path.
type AvailabilityOptions struct {
	// BashPath is the resolved Git Bash launch path, retained for the startup
	// probe that runs after the runtime is attached.
	BashPath string
	// GitRoot is the resolved Git for Windows root, retained for the runtime.
	GitRoot string
	// LauncherConfigPath is sandbox.windows_launcher_path, or empty.
	LauncherConfigPath string
	// ProtectedDir is the caller-validated protected MXC launch directory.
	ProtectedDir string
}

// Availability is the verified launch context of one session: the staged and
// held launch files plus the hidden session desktop. It owns those resources
// until a startup attaches the runtime to a Sandbox, which takes the ownership
// over. Close releases resources that were not transferred; it must not be
// called once the runtime is attached.
type Availability struct {
	rt *mxcRuntime
	// bashPath is retained for the attached runtime. It moves into mxcRuntime
	// when the runtime carries the sandboxed bash launch path.
	bashPath string
}

// Close releases the staged launch files and the session desktop. It is
// idempotent and safe to call through a copy: the underlying ownership is
// shared, so each resource closes exactly once and every call reports the same
// close error.
func (a Availability) Close() error {
	if a.rt == nil {
		return nil
	}
	var errs []error
	if err := a.rt.files.Close(); err != nil {
		errs = append(errs, err)
	}
	if a.rt.desktopCloser != nil {
		if err := a.rt.desktopCloser.Close(); err != nil {
			errs = append(errs, fmt.Errorf("close session desktop %q: %w", a.rt.desktop, err))
		}
	}
	return errors.Join(errs...)
}

// availabilityDeps are the ordered platform steps CheckPlatform runs. The core
// is platform-neutral so its order, classification and cleanup run and are
// tested on every host; availability_windows.go supplies the Windows
// implementations.
type availabilityDeps struct {
	// CheckBuild reports whether the host OS build can run the backend.
	CheckBuild func() error
	// Stage stages and holds the protected launch files under
	// AvailabilityOptions.ProtectedDir.
	Stage func(context.Context, AvailabilityOptions) (mxcLaunchFiles, error)
	// Probe runs the verified launcher's --probe and returns its stdout.
	Probe func(context.Context, mxcLaunchFiles) ([]byte, error)
	// Desktop creates the hidden session desktop. An empty name selects the
	// private-station launch path.
	Desktop func() (string, io.Closer, error)
	// Identity returns the owning process id and its creation FILETIME.
	Identity func() (uint32, uint64, error)
}

// checkPlatform runs the platform steps in order and stops at the first
// failure. Every resource opened before a failure is closed exactly once; the
// first failure stays the cause and cleanup errors are joined after it.
func checkPlatform(ctx context.Context, opts AvailabilityOptions, d availabilityDeps) (Availability, error) {
	if err := ctx.Err(); err != nil {
		return Availability{}, fmt.Errorf("check sandbox platform: %w", err)
	}
	if d.CheckBuild == nil || d.Stage == nil || d.Probe == nil || d.Desktop == nil || d.Identity == nil {
		return Availability{}, errIncompleteAvailabilityDeps
	}
	if opts.ProtectedDir == "" {
		return Availability{}, errors.New("check sandbox platform: protected MXC directory is required")
	}
	if err := d.CheckBuild(); err != nil {
		return Availability{}, err
	}
	var a Availability
	if err := a.checkContext(ctx); err != nil {
		return Availability{}, err
	}
	files, err := d.Stage(ctx, opts)
	if err != nil {
		return Availability{}, err
	}
	a = Availability{rt: &mxcRuntime{files: files, gitRoot: opts.GitRoot}, bashPath: opts.BashPath}
	return a.finish(ctx, d)
}

// finish runs the availability checks that need the staged launch files and
// closes them when one fails.
func (a Availability) finish(ctx context.Context, d availabilityDeps) (Availability, error) {
	if err := a.checkContext(ctx); err != nil {
		return Availability{}, err
	}
	stdout, err := d.Probe(ctx, a.rt.files)
	if err != nil {
		return Availability{}, a.abandon(err)
	}
	if _, err := mxcProbeTier(stdout); err != nil {
		return Availability{}, a.abandon(unavailableReason(err))
	}
	if err := a.checkContext(ctx); err != nil {
		return Availability{}, err
	}
	desktop, closer, err := d.Desktop()
	if err != nil {
		return Availability{}, a.abandon(err)
	}
	a.rt.desktop = desktop
	a.rt.privateStation = desktop == ""
	a.rt.desktopCloser = closer
	pid, created, err := d.Identity()
	if err != nil {
		return Availability{}, a.abandon(err)
	}
	a.rt.parentPID = pid
	a.rt.parentCreated = created
	return a, nil
}

// checkContext abandons an availability whose caller cancelled or whose
// deadline passed, closing everything it opened so far.
func (a Availability) checkContext(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return a.abandon(fmt.Errorf("check sandbox platform: %w", err))
	}
	return nil
}

// abandon closes the resources of an availability that will not be returned.
// The original failure stays the primary diagnostic; a failed teardown upgrades
// the result to ErrSandboxCleanup so it can never read as a clean absence.
func (a Availability) abandon(cause error) error {
	cleanupErr := a.Close()
	if cleanupErr == nil {
		return cause
	}
	return &availabilityCleanupError{cause: cause, cleanup: cleanupErr}
}

// availabilityCleanupError pairs a failed availability check with a failed
// teardown. It keeps both diagnostics and every non-absence classification of
// the cause, but never reports platform absence: the coordinator must surface a
// hard error while launch resources may still be open.
type availabilityCleanupError struct {
	cause   error
	cleanup error
}

func (e *availabilityCleanupError) Error() string {
	return fmt.Sprintf("%v; releasing sandbox launch resources also failed: %v", e.cause, e.cleanup)
}

// Unwrap exposes the cleanup failure to the error chain.
func (e *availabilityCleanupError) Unwrap() []error { return []error{e.cleanup} }

// Is drops the platform-absence classification of the cause and re-exposes
// every other one, so integrity and cancellation keep their identity.
func (e *availabilityCleanupError) Is(target error) bool {
	switch target {
	case ErrSandboxPlatformUnavailable:
		return false
	case ErrSandboxCleanup:
		return true
	}
	return errors.Is(e.cause, target)
}

// unavailableReason labels cause as platform absence. An integrity failure is
// returned unchanged: a launcher or helper that fails verification is a hard
// startup error even when the same failure also reports missing data.
func unavailableReason(cause error) error {
	if errors.Is(cause, ErrSandboxIntegrity) {
		return cause
	}
	return fmt.Errorf("%w: %w", ErrSandboxPlatformUnavailable, cause)
}

// classifyLaunchFilesError maps a launch-files staging failure to platform
// absence. Only a missing launcher source is absence; an integrity failure is
// returned unchanged even when it also reports missing data, and every other
// staging failure (creation, lock, write, handle plumbing) stays a hard error.
func classifyLaunchFilesError(err error) error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, ErrSandboxIntegrity):
		return err
	case errors.Is(err, errMXCLauncherNotFound):
		return unavailableReason(err)
	default:
		return err
	}
}

// mxcProbeTier returns the isolation tier the launcher's --probe reported. The
// probe must report exactly the base-container tier; a missing, unparseable or
// lower tier is platform absence.
func mxcProbeTier(stdout []byte) (string, error) {
	var report struct {
		Tier string `json:"tier"`
	}
	if err := json.Unmarshal(stdout, &report); err != nil {
		return "", fmt.Errorf("launcher --probe output is not the expected JSON: %w", err)
	}
	if report.Tier != mxcProbeRequiredTier {
		return report.Tier, fmt.Errorf("launcher --probe reported tier %q, want %q", report.Tier, mxcProbeRequiredTier)
	}
	return report.Tier, nil
}

// mxcWindowsBuildSupported reports whether a Windows build number and UBR can
// host the MXC process container. A build older than 24H2, or 24H2 and 25H2
// without the servicing baseline, is platform absence.
func mxcWindowsBuildSupported(build, ubr uint32) error {
	switch {
	case build > mxcStableWindowsBuild:
		return nil
	case build < mxcFirstWindowsBuild:
		return unavailableReason(fmt.Errorf("windows build %d is older than the MXC minimum build %d", build, mxcFirstWindowsBuild))
	case ubr >= mxcRequiredUBR:
		return nil
	default:
		return unavailableReason(fmt.Errorf("windows build %d.%d is older than the MXC minimum build %d.%d", build, ubr, build, mxcRequiredUBR))
	}
}

// newMXCProbeCommand builds the launcher --probe command. The executable is the
// verified launcher's held path, the working directory is the held launcher
// version directory, and the environment is the fixed system block. exec.Cmd
// sets no ExtraFiles, so the launcher inherits only the three standard handles.
func newMXCProbeCommand(ctx context.Context, launcherPath, dir string, env []string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, launcherPath, mxcProbeFlag)
	cmd.Dir = dir
	cmd.Env = env
	return cmd
}

// runMXCProbe runs the launcher --probe within a bounded context and returns its
// stdout. Failure classification happens here, at the real run boundary:
//
//   - caller cancellation is returned as is;
//   - an expired probe deadline is platform absence: the launcher did not
//     report within the bound;
//   - a launcher that ran and exited non-zero is platform absence, carrying the
//     exit status and the first stderr line, never the full output;
//   - a probe that never started, a refused working directory, or a broken
//     stdout pipe is an unexpected failure of this host, so it stays hard with
//     its underlying error identity.
func runMXCProbe(ctx context.Context, launcherPath, dir string, env []string) ([]byte, error) {
	probeCtx, cancel := context.WithTimeout(ctx, mxcProbeDeadline)
	defer cancel()
	var stderr bytes.Buffer
	cmd := newMXCProbeCommand(probeCtx, launcherPath, dir, env)
	cmd.Stderr = &stderr
	stdout, err := cmd.Output()
	if err == nil {
		return stdout, nil
	}
	if ctxErr := ctx.Err(); ctxErr != nil {
		return nil, ctxErr
	}
	if probeCtx.Err() != nil {
		return nil, unavailableReason(fmt.Errorf("launcher --probe timed out after %s", mxcProbeDeadline))
	}
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) {
		if detail := mxcProbeDetail(stderr.Bytes()); detail != "" {
			return nil, unavailableReason(fmt.Errorf("launcher --probe failed: %w: %s", err, detail))
		}
		return nil, unavailableReason(fmt.Errorf("launcher --probe failed: %w", err))
	}
	return nil, fmt.Errorf("launcher --probe could not run: %w", err)
}

// mxcProbeDetail renders the first stderr line a probe failure reported, bounded
// so a chatty launcher cannot flood the unavailability reason.
func mxcProbeDetail(stderr []byte) string {
	line := strings.TrimSpace(string(stderr))
	if i := strings.IndexByte(line, '\n'); i >= 0 {
		line = strings.TrimSpace(line[:i])
	}
	if len(line) > mxcProbeDetailLimit {
		line = line[:mxcProbeDetailLimit] + "..."
	}
	return line
}
