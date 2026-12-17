package sandbox

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/luispabon/steiner/internal/config"
	"github.com/luispabon/steiner/internal/filelock"
)

// windowsStartupMaxAttempts bounds the startup attempts: one, plus two retries
// after a tmp dir name collision.
const windowsStartupMaxAttempts = 3

// windowsStartupOrphanMaxAge is the age after which the startup sweep removes a
// stale sandbox tmp directory. It matches the age the runtime build sweeps
// with, so both routes prune on one policy;
// WindowsStartupOptions.OrphanMaxAge overrides it.
const windowsStartupOrphanMaxAge = 48 * time.Hour

// errWindowsStartupIncompleteDeps reports a platform selection that is missing
// a startup step. It is a wiring bug, never platform absence.
var errWindowsStartupIncompleteDeps = errors.New("start windows sandbox: platform dependencies are incomplete")

// WindowsStartupOptions are the caller-resolved inputs of the Windows startup.
// The caller owns discovery: it passes the resolved Git Bash path and the Git
// for Windows root, so startup never guesses either. Paths that name this
// project must be absolute.
type WindowsStartupOptions struct {
	Sandbox     config.SandboxConfig
	Permissions config.PermissionsConfig
	// ProjectRoot is the absolute project root the sandbox binds and the
	// session tmp directory lives under.
	ProjectRoot string
	// WorkDir is the absolute working directory the policies use.
	WorkDir string
	// UserHome is the host user home, or empty.
	UserHome string
	// Scope restricts writes to a worktree and its Git metadata directories. It
	// is authoritative for the write root. Startup stages it in memory for the
	// policy preflight and prepares the Git common logs directory a scoped
	// session needs once the platform is available, as every scoped sandbox does.
	Scope *WriteScope
	// ExtraWritableRoots are additional host directories the session may write.
	// Startup validates them with SetExtraWritableRoots before scoping or
	// policy validation, so an invalid root, or one overlapping a protected
	// path, BlockedPaths or the staged Scope, fails before any platform step.
	// MXC grants each normalized root writable in build mode and read-only in
	// plan mode, like the Linux binds.
	ExtraWritableRoots []string
	// BlockedPaths are the configured blocked paths used to reject an extra root
	// that overlaps one. Relative entries are anchored to ProjectRoot. Startup
	// ignores them when ExtraWritableRoots is empty, matching the setter.
	BlockedPaths []string
	// BashPath is the resolved Git Bash launch path, or empty when default
	// discovery found nothing. The probe reports an empty path as platform
	// absence.
	BashPath string
	// GitRoot is the resolved Git for Windows root, or empty.
	GitRoot string
	// ValidateOnly runs the policy validation of both modes and stops before any
	// platform step, returning (nil, nil) on success. It is the enabled
	// forwarded-unavailable phase: nothing is created, locked, probed or swept.
	ValidateOnly bool
	// OrphanMaxAge overrides the age after which the successful-startup sweep
	// removes stale sandbox tmp directories. Zero selects
	// windowsStartupOrphanMaxAge.
	OrphanMaxAge time.Duration
}

// windowsStartupDeps are the ordered side effects of the startup sequence. The
// core runs and is tested on every host; availability_startup_windows.go
// supplies the Windows implementations of the platform steps and the untagged
// defaults cover the rest.
type windowsStartupDeps struct {
	// Unsupported is set by a platform without the verified Windows startup, so
	// StartWindows fails closed instead of falling back to the Linux backend.
	Unsupported error

	CacheDir      func() (string, error)
	CheckPlatform func(context.Context, AvailabilityOptions) (Availability, error)
	CreateTmpDir  func(context.Context, string, string) (*os.File, filelock.Handle, error)
	AdoptTmpDir   func(*Sandbox, *os.File, filelock.Handle, string) error
	RemoveTmpDir  func(*os.File, filelock.Handle, string, string) error
	SweepOrphans  func(parentDir, locksDir string, maxAge time.Duration) int

	RandHex   func() (string, error)
	Validate  func(*Sandbox, string, string) error
	Attach    func(*Sandbox, Availability) error
	Cleanup   func(*Sandbox) error
	ProbeBash func(context.Context, *Sandbox) error
	SelfTest  func(context.Context, *Sandbox) error
}

// complete reports whether the platform selection supplied every step startup
// cannot default: the cache directory and the platform-only operations.
func (d windowsStartupDeps) complete() bool {
	return d.CacheDir != nil && d.CheckPlatform != nil && d.CreateTmpDir != nil &&
		d.AdoptTmpDir != nil && d.RemoveTmpDir != nil && d.SweepOrphans != nil
}

// withDefaults fills the platform-independent steps, so a test replaces only
// the steps it observes.
func (d windowsStartupDeps) withDefaults() windowsStartupDeps {
	if d.RandHex == nil {
		d.RandHex = func() (string, error) { return randomHex(8) }
	}
	if d.Validate == nil {
		d.Validate = (*Sandbox).ValidateWindowsPolicies
	}
	if d.Attach == nil {
		d.Attach = (*Sandbox).AttachAvailability
	}
	if d.Cleanup == nil {
		d.Cleanup = (*Sandbox).Cleanup
	}
	if d.ProbeBash == nil {
		d.ProbeBash = func(ctx context.Context, s *Sandbox) error { return s.ProbeBash(ctx) }
	}
	if d.SelfTest == nil {
		d.SelfTest = func(ctx context.Context, s *Sandbox) error { return s.SelfTest(ctx) }
	}
	return d
}

// StartWindows prepares the Windows sandbox for one session. The caller keeps
// discovery and status interpretation; this function only composes the steps in
// the order the ownership contracts require and preserves every error
// classification it receives.
//
// It runs, in order:
//
//  1. resolve the protected launch directory as mxcProtectedDir of the user
//     cache directory, and propose
//     `<ProjectRoot>/.steiner/tmp/sandbox-tmp/<16 hex>` without creating it;
//  2. build the Sandbox, stage Scope in memory, and validate the read-write and
//     read-only policies, including the grants startup and a read-only wrap
//     would prepare. ValidateOnly stops here with (nil, nil) and no directory
//     creation;
//  3. CheckPlatform with the exact protected directory and the configured
//     launcher path;
//  4. refresh the staged scope, revalidate both policies, and prepare the
//     scoped Git logs directory, so a change while the platform was checked
//     fails closed with the platform assets released;
//  5. create the sandbox tmp parent, then CreateLockedTmpDir for exactly the
//     validated path under the verified lock directory it must use;
//  6. AdoptLockedTmpDir and AttachAvailability;
//  7. ProbeBash and SelfTest through the attached runtime;
//  8. sweep old protected tmp orphans under the held lock directory.
//
// Only a tmp dir name collision retries: that attempt closes its untransferred
// launch context and the next of three total attempts re-validates a fresh name
// from a fresh Sandbox. Every other failure is final. Cleanup distinguishes the
// pre-adoption owner handles from the adopted lock and the untransferred launch
// context from the attached runtime, and reports ErrSandboxCleanup when the
// release also failed, so a leaked hold can never be read as platform absence.
func StartWindows(ctx context.Context, opts WindowsStartupOptions) (*Sandbox, error) {
	return startWindows(ctx, opts, newWindowsStartupDeps())
}

// startWindows is StartWindows with the platform selection injected.
func startWindows(ctx context.Context, opts WindowsStartupOptions, platform windowsStartupDeps) (*Sandbox, error) {
	if platform.Unsupported != nil {
		return nil, platform.Unsupported
	}
	d := platform.withDefaults()
	if !d.complete() {
		return nil, errWindowsStartupIncompleteDeps
	}
	if err := ctx.Err(); err != nil {
		return nil, fmt.Errorf("start windows sandbox: %w", err)
	}
	if !filepath.IsAbs(opts.ProjectRoot) {
		return nil, fmt.Errorf("start windows sandbox: project root %q is not absolute", opts.ProjectRoot)
	}
	cacheDir, err := d.CacheDir()
	if err != nil {
		return nil, fmt.Errorf("start windows sandbox: %w", err)
	}
	if !filepath.IsAbs(cacheDir) {
		return nil, fmt.Errorf("start windows sandbox: user cache directory %q is not absolute", cacheDir)
	}
	protectedDir := mxcProtectedDir(filepath.Clean(cacheDir))
	parentDir := filepath.Join(opts.ProjectRoot, ".steiner", "tmp", "sandbox-tmp")
	maxAge := opts.OrphanMaxAge
	if maxAge <= 0 {
		maxAge = windowsStartupOrphanMaxAge
	}
	for attempt := 1; ; attempt++ {
		sb, retry, err := d.windowsStartupAttempt(ctx, opts, parentDir, protectedDir, maxAge)
		if err == nil {
			return sb, nil
		}
		if !retry || attempt == windowsStartupMaxAttempts {
			return nil, err
		}
	}
}

// windowsStartupAttempt runs one attempt: validation, then the platform steps.
// retry reports the one retryable failure, a tmp dir name collision whose launch
// context was released cleanly.
func (d windowsStartupDeps) windowsStartupAttempt(ctx context.Context, opts WindowsStartupOptions, parentDir, protectedDir string, maxAge time.Duration) (*Sandbox, bool, error) {
	sb, tmpDir, err := d.validatedSandbox(opts, parentDir, protectedDir)
	if err != nil {
		return nil, false, err
	}
	if sb == nil {
		return nil, false, nil
	}
	av, err := d.CheckPlatform(ctx, AvailabilityOptions{
		BashPath:           opts.BashPath,
		GitRoot:            opts.GitRoot,
		LauncherConfigPath: opts.Sandbox.WindowsLauncherPath,
		ProtectedDir:       protectedDir,
	})
	if err != nil {
		return nil, false, fmt.Errorf("start windows sandbox: %w", err)
	}
	locksDir, err := startupLocksDir(av)
	if err != nil {
		return nil, false, closeAvailabilityOnError(av, err)
	}
	if err := d.refreshScope(sb, opts, protectedDir); err != nil {
		return nil, false, closeAvailabilityOnError(av, err)
	}
	if err := EnsureDirectoryPath(opts.ProjectRoot, parentDir); err != nil {
		cause := fmt.Errorf("prepare sandbox tmp parent: %w", err)
		return nil, false, closeAvailabilityOnError(av, cause)
	}
	owner, liveness, err := d.CreateTmpDir(ctx, tmpDir, locksDir)
	if err != nil {
		cleanupErr := av.Close()
		// Cleanup uncertainty outranks the collision: a failed release may have
		// left handles open, so the attempt is final even when the collision is
		// still joined into the error.
		retry := errors.Is(err, ErrTmpDirExists) && !errors.Is(err, ErrSandboxCleanup) && cleanupErr == nil
		return nil, retry, startupAttemptCleanupError(err, cleanupErr)
	}
	if err := d.AdoptTmpDir(sb, owner, liveness, locksDir); err != nil {
		return nil, false, startupAttemptCleanupError(err, errors.Join(d.RemoveTmpDir(owner, liveness, tmpDir, locksDir), av.Close()))
	}
	if err := d.Attach(sb, av); err != nil {
		return nil, false, startupAttemptCleanupError(err, errors.Join(d.Cleanup(sb), av.Close()))
	}
	if err := d.verifyAttached(ctx, sb); err != nil {
		return nil, false, err
	}
	d.SweepOrphans(parentDir, locksDir, maxAge)
	return sb, false, nil
}

// verifyAttached runs the startup probes through the attached runtime. A
// failure cleans the sandbox before reporting the startup error.
func (d windowsStartupDeps) verifyAttached(ctx context.Context, sb *Sandbox) error {
	if err := d.ProbeBash(ctx, sb); err != nil {
		return startupAttemptCleanupError(err, d.Cleanup(sb))
	}
	if err := d.SelfTest(ctx, sb); err != nil {
		return startupAttemptCleanupError(err, d.Cleanup(sb))
	}
	return nil
}

// validatedSandbox builds the Sandbox for one proposed tmp dir, stages the
// write scope in memory and validates both policies. All of it runs before any
// platform step, so an invalid configuration never creates or sweeps anything.
// A nil Sandbox reports a validate-only run that must stop here.
func (d windowsStartupDeps) validatedSandbox(opts WindowsStartupOptions, parentDir, protectedDir string) (*Sandbox, string, error) {
	name, err := d.RandHex()
	if err != nil {
		return nil, "", fmt.Errorf("start windows sandbox: %w", err)
	}
	tmpDir := filepath.Join(parentDir, name)
	sb := New(opts.Sandbox, opts.Permissions, opts.ProjectRoot, opts.WorkDir, opts.UserHome, tmpDir)
	if err := sb.SetExtraWritableRoots(opts.ExtraWritableRoots, opts.BlockedPaths); err != nil {
		return nil, "", fmt.Errorf("start windows sandbox: %w", err)
	}
	if opts.Scope != nil {
		if err := sb.stageScope(*opts.Scope); err != nil {
			return nil, "", fmt.Errorf("start windows sandbox: %w", err)
		}
	}
	if err := d.Validate(sb, protectedDir, opts.GitRoot); err != nil {
		return nil, "", fmt.Errorf("start windows sandbox: %w", err)
	}
	if opts.ValidateOnly {
		return nil, "", nil
	}
	return sb, tmpDir, nil
}

// refreshScope re-stages the write scope and revalidates both policies against
// the platform availability that is now held, then prepares the Git logs
// directory a scoped session needs. The preflight ran before the platform check,
// so a scope or grant that changed in between fails closed here, with the
// availability released by the caller. An unscoped session creates nothing at
// startup, so there is nothing to refresh.
func (d windowsStartupDeps) refreshScope(sb *Sandbox, opts WindowsStartupOptions, protectedDir string) error {
	if opts.Scope == nil {
		return nil
	}
	if err := sb.stageScope(*opts.Scope); err != nil {
		return err
	}
	if err := d.Validate(sb, protectedDir, opts.GitRoot); err != nil {
		return err
	}
	return sb.prepareScopeLogs()
}

// startupLocksDir returns the held lock directory the verified launch files use
// for tmp dir coordination. Startup adopts the same directory so the attach
// contract, cleanup and the orphan sweep agree on a session's lock files.
func startupLocksDir(av Availability) (string, error) {
	if av.rt == nil {
		return "", errors.New("platform check returned an empty availability")
	}
	if av.rt.files.LocksDir == "" {
		return "", errors.New("verified launch files have no lock directory")
	}
	return av.rt.files.LocksDir, nil
}

// startupCleanupError pairs a failed startup step with a failed release. The
// cause keeps its diagnostics and every classification it carries, ErrSandboxCleanup
// is reported, and platform absence is dropped: a consumer must surface a hard
// error while a hold or the session desktop may still be open.
func startupCleanupError(cause, cleanup error) error {
	switch {
	case cleanup == nil:
		return cause
	case cause == nil:
		return fmt.Errorf("%w: %w", ErrSandboxCleanup, cleanup)
	default:
		return &availabilityCleanupError{cause: cause, cleanup: cleanup}
	}
}

// startupAttemptCleanupError wraps a failed startup step with the cleanup it
// triggered, as a startup error.
func startupAttemptCleanupError(cause, cleanup error) error {
	return fmt.Errorf("start windows sandbox: %w", startupCleanupError(cause, cleanup))
}

// closeAvailabilityOnError pairs a failed startup step with closing the held
// platform availability, wrapped as a startup error.
func closeAvailabilityOnError(av Availability, cause error) error {
	return startupAttemptCleanupError(cause, av.Close())
}

// ProbeBash runs the startup sandboxed Bash probe against the launch path the
// attached runtime carries. A hard failure keeps its own classification; a Bash
// that cannot run, or an undiscovered launch path, is reported as
// ErrSandboxPlatformUnavailable.
func (s *Sandbox) ProbeBash(ctx context.Context) error {
	return s.probeBash(ctx, s.attachedBashPath())
}

// SelfTest runs the startup enforcement self-test through the attached runtime,
// with the launch path it carries. It must run after ProbeBash, because it
// exercises the real read-write and read-only session policies.
func (s *Sandbox) SelfTest(ctx context.Context) error {
	return s.selfTest(ctx, s.attachedBashPath())
}

// attachedBashPath returns the launch path the attached runtime carries. An
// empty path means default discovery found nothing or no runtime is attached;
// the caller's checks decide which of those applies.
func (s *Sandbox) attachedBashPath() string {
	rt := s.mxc
	if rt == nil {
		return ""
	}
	rt.mu.Lock()
	defer rt.mu.Unlock()
	return rt.bashPath
}
