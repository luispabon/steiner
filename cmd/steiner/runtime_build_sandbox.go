package main

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/luispabon/steiner/internal/config"
	"github.com/luispabon/steiner/internal/output"
	"github.com/luispabon/steiner/internal/sandbox"
	"github.com/luispabon/steiner/internal/tool/builtin"
)

// sandboxTmpMaxAttempts bounds createSandboxTmpDir ID collision retries.
const sandboxTmpMaxAttempts = 8

// errSandboxTmpCollision reports that a generated sandbox tmp dir ID is already
// in use, so a fresh ID must be generated.
var errSandboxTmpCollision = errors.New("sandbox tmp dir id collision")

// sandboxTmpRandRead reads random bytes for sandbox tmp dir IDs; tests replace it.
var sandboxTmpRandRead = rand.Read

// cleanupSandboxTmpOrphans removes stale per-session sandbox tmp directories
// older than maxAge from parentDir and returns how many it removed.
// Best-effort: never fails the caller. Directories still locked by a live
// steiner runtime are kept.
func cleanupSandboxTmpOrphans(parentDir string, maxAge time.Duration) int {
	return sandbox.CleanupOrphans(parentDir, maxAge)
}

// pruneSandboxHomeCache trims stale entries from the private cache bound over
// the host cache for sandboxed commands. It returns how many files it removed,
// their total size in bytes, and whether the prune was skipped because the host
// cache is bound instead. Best-effort: a prune error is logged and never fails
// startup.
func pruneSandboxHomeCache(projectRoot string, bindHostCache bool) (removed int, freed int64, skipped bool) {
	if bindHostCache {
		return 0, 0, true
	}
	removed, freed, err := sandbox.PruneHomeCache(projectRoot)
	if err != nil {
		slog.Warn("prune sandbox home cache", "error", err)
	}
	return removed, freed, false
}

// cacheCleanupDetail renders the completed cache cleanup line. Removed files
// carry their freed bytes; removed sandbox tmp directories are reported
// separately because their size is unknown. With nothing removed it names the
// host-cache skip or reports "up to date".
func cacheCleanupDetail(removedFiles int, freed int64, removedTmpDirs int, pruneSkipped bool) string {
	var parts []string
	if removedFiles > 0 {
		noun := "files"
		if removedFiles == 1 {
			noun = "file"
		}
		parts = append(parts, fmt.Sprintf("%d %s, %s freed", removedFiles, noun, formatCacheBytes(freed)))
	}
	if removedTmpDirs > 0 {
		noun := "tmp dirs"
		if removedTmpDirs == 1 {
			noun = "tmp dir"
		}
		parts = append(parts, fmt.Sprintf("%d %s removed", removedTmpDirs, noun))
	}
	if len(parts) > 0 {
		return strings.Join(parts, ", ")
	}
	if pruneSkipped {
		return "host cache bound"
	}
	return "up to date"
}

// runSandboxCacheCleanups brackets the two best-effort startup cleanups with
// the checklist logger and records their results.
func runSandboxCacheCleanups(sl *startupLogger, projectRoot, parentDir string, bindHostCache bool) {
	sl.pending("Clearing caches")
	removedTmpDirs := cleanupSandboxTmpOrphans(parentDir, 48*time.Hour)
	removedFiles, freed, pruneSkipped := pruneSandboxHomeCache(projectRoot, bindHostCache)
	slog.Info("sandbox cache cleanup",
		"removed_files", removedFiles,
		"freed_bytes", freed,
		"removed_tmp_dirs", removedTmpDirs,
		"prune_skipped", pruneSkipped,
	)
	sl.step("Clearing caches", cacheCleanupDetail(removedFiles, freed, removedTmpDirs, pruneSkipped))
}

// formatCacheBytes renders a byte count for the cache cleanup detail line.
func formatCacheBytes(n int64) string {
	const (
		gib = 1 << 30
		mib = 1 << 20
		kib = 1 << 10
	)
	switch {
	case n >= gib:
		return fmt.Sprintf("%.1f GiB", float64(n)/gib)
	case n >= mib:
		return fmt.Sprintf("%.1f MiB", float64(n)/mib)
	default:
		return fmt.Sprintf("%.1f KiB", float64(n)/kib)
	}
}

// createSandboxTmpDir generates a random 8-byte hex ID and creates a fresh
// session-scoped directory at parentDir/<id>. A generated ID that already
// exists belongs to another session, so a collision draws a new ID instead of
// removing the existing directory.
func createSandboxTmpDir(parentDir string) (string, error) {
	if err := sandbox.EnsureDirectoryPath(filepath.Dir(filepath.Dir(filepath.Dir(parentDir))), parentDir); err != nil {
		return "", fmt.Errorf("unsafe sandbox tmp parent: %w", err)
	}
	for attempt := 0; attempt < sandboxTmpMaxAttempts; attempt++ {
		tmpDir, err := createSandboxTmpDirAttempt(parentDir)
		if err == nil {
			return tmpDir, nil
		}
		if !errors.Is(err, errSandboxTmpCollision) {
			return "", err
		}
	}
	return "", fmt.Errorf("create sandbox tmp dir: no unique id after %d attempts", sandboxTmpMaxAttempts)
}

// createSandboxTmpDirAttempt creates one random candidate directory, returning
// errSandboxTmpCollision when that ID is already taken.
func createSandboxTmpDirAttempt(parentDir string) (string, error) {
	var idBuf [8]byte
	if _, err := sandboxTmpRandRead(idBuf[:]); err != nil {
		return "", fmt.Errorf("generate sandbox tmp id: %w", err)
	}
	tmpDir := filepath.Join(parentDir, fmt.Sprintf("%x", idBuf[:]))
	if info, err := os.Lstat(tmpDir); err == nil {
		if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
			return "", fmt.Errorf("unsafe sandbox tmp dir: %s is not a real directory", tmpDir)
		}
		return "", errSandboxTmpCollision
	} else if !os.IsNotExist(err) {
		return "", fmt.Errorf("inspect sandbox tmp dir: %w", err)
	}
	if err := os.Mkdir(tmpDir, 0o755); err != nil {
		if os.IsExist(err) {
			return "", errSandboxTmpCollision
		}
		return "", fmt.Errorf("create sandbox tmp dir: %w", err)
	}
	return tmpDir, nil
}

// windowsSandboxStartupSeam is the platform seam of the Windows startup. Tests
// replace it to decide the CLI's Windows sandbox state without MXC.
type windowsSandboxStartupSeam struct {
	ResolveBashLaunchInfo func(override string) (builtin.BashLaunchInfo, error)
	StartWindows          func(context.Context, sandbox.WindowsStartupOptions) (*sandbox.Sandbox, error)
	EnsureHome            func(*sandbox.Sandbox) error
	Cleanup               func(*sandbox.Sandbox) error
}

// windowsSandboxStartup is the production Windows seam: the shared Bash
// resolver, the MXC-owned startup sequence, and the post-start home and
// teardown steps the CLI still owns.
var windowsSandboxStartup = windowsSandboxStartupSeam{
	ResolveBashLaunchInfo: builtin.ResolveBashLaunchInfo,
	StartWindows:          sandbox.StartWindows,
	EnsureHome:            (*sandbox.Sandbox).EnsureHome,
	Cleanup:               (*sandbox.Sandbox).Cleanup,
}

// windowsSandboxHost reports whether this build must use the Windows startup.
// Tests replace it to exercise that branch on any host.
var windowsSandboxHost = func() bool { return runtime.GOOS == "windows" }

// windowsSandboxDecision is the Windows sandbox state the runtime build applies.
// A hard error produces no decision.
type windowsSandboxDecision struct {
	Sandbox *sandbox.Sandbox
	Status  string
	Detail  string
	// BashPath is the Git Bash the active sandbox validated. It is empty for a
	// bypassed or unavailable decision.
	BashPath string
}

// buildRuntimeSandboxWindows decides the sandbox state on Windows. Forwarded
// oneshot statuses keep the launching phase's explicit bypass, still validate
// the policies for a forwarded unavailable phase, and can never turn a
// forwarded active phase into an unsandboxed run.
func buildRuntimeSandboxWindows(ctx context.Context, cfg *config.Config, projectRoot, workDir, userHome string, options runtimeBuildOptions, startup windowsSandboxStartupSeam) (windowsSandboxDecision, error) {
	switch options.SandboxStatus {
	case "bypassed":
		return windowsSandboxDecision{Status: "bypassed", Detail: options.SandboxDetail}, nil
	case "unavailable":
		if !cfg.Sandbox.Enabled {
			return windowsSandboxDecision{Status: "unavailable", Detail: options.SandboxDetail}, nil
		}
		decision, err := startWindowsRuntimeSandbox(ctx, cfg, projectRoot, workDir, userHome, options, true, startup)
		if err != nil {
			return windowsSandboxDecision{}, err
		}
		// The validated phase keeps the launching phase's reason.
		decision.Detail = options.SandboxDetail
		return decision, nil
	case "active":
		if !cfg.Sandbox.Enabled {
			return windowsSandboxDecision{}, forwardedActiveError(cfg, nil)
		}
		decision, err := startWindowsRuntimeSandbox(ctx, cfg, projectRoot, workDir, userHome, options, false, startup)
		if err != nil {
			return windowsSandboxDecision{}, forwardedActiveError(cfg, err)
		}
		if decision.Status != "active" {
			return windowsSandboxDecision{}, forwardedActiveError(cfg, errors.New(decision.Detail))
		}
		return decision, nil
	default:
		if !cfg.Sandbox.Enabled {
			return windowsSandboxDecision{Status: "bypassed", Detail: cfg.Sandbox.DisabledBy}, nil
		}
		return startWindowsRuntimeSandbox(ctx, cfg, projectRoot, workDir, userHome, options, false, startup)
	}
}

// startWindowsRuntimeSandbox resolves the Git Bash the startup will use and
// runs Sandbox.StartWindows. A failed default discovery passes an empty path and
// Git root so policy validation and platform verification still run; a failed
// configured override is a hard shell.bash_path error.
func startWindowsRuntimeSandbox(ctx context.Context, cfg *config.Config, projectRoot, workDir, userHome string, options runtimeBuildOptions, validateOnly bool, startup windowsSandboxStartupSeam) (windowsSandboxDecision, error) {
	bash, err := startup.ResolveBashLaunchInfo(cfg.Shell.BashPath)
	if err != nil {
		if cfg.Shell.BashPath != "" {
			return windowsSandboxDecision{}, fmt.Errorf("shell.bash_path: %w", err)
		}
		bash = builtin.BashLaunchInfo{}
	}
	sb, err := startup.StartWindows(ctx, sandbox.WindowsStartupOptions{
		Sandbox:            cfg.Sandbox,
		Permissions:        cfg.Permissions,
		ProjectRoot:        projectRoot,
		WorkDir:            workDir,
		UserHome:           userHome,
		Scope:              options.SandboxScope,
		ExtraWritableRoots: options.ExtraRoots,
		BlockedPaths:       cfg.Paths.BlockedPaths,
		BashPath:           bash.Path,
		GitRoot:            bash.GitRoot,
		ValidateOnly:       validateOnly,
	})
	if err != nil {
		if windowsStartupUnavailable(ctx, err) {
			return windowsSandboxDecision{Status: "unavailable", Detail: err.Error()}, nil
		}
		return windowsSandboxDecision{}, err
	}
	if validateOnly {
		return windowsSandboxDecision{Status: "unavailable"}, nil
	}
	if sb == nil {
		return windowsSandboxDecision{}, errors.New("start windows sandbox: no sandbox was constructed")
	}
	// MXC grants the sandbox home, so it must exist before the first wrap, as on
	// Linux.
	if err := startup.EnsureHome(sb); err != nil {
		setupErr := fmt.Errorf("sandbox setup: %w", err)
		cleanupErr := startup.Cleanup(sb)
		if cleanupErr == nil {
			return windowsSandboxDecision{}, setupErr
		}
		// A failed release is hard even when Cleanup did not classify it, so it
		// can never pass for a clean teardown of the started sandbox.
		if !errors.Is(cleanupErr, sandbox.ErrSandboxCleanup) {
			cleanupErr = fmt.Errorf("%w: %w", sandbox.ErrSandboxCleanup, cleanupErr)
		}
		return windowsSandboxDecision{}, errors.Join(setupErr, cleanupErr)
	}
	return windowsSandboxDecision{Sandbox: sb, Status: "active", BashPath: bash.Path}, nil
}

// windowsStartupUnavailable reports whether a StartWindows failure is platform
// absence. A hard sentinel or caller cancellation takes precedence, so a
// failure that also holds launch resources or invalidated configuration never
// reads as absence.
func windowsStartupUnavailable(ctx context.Context, err error) bool {
	switch {
	case ctx.Err() != nil:
		return false
	case errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded):
		return false
	case errors.Is(err, sandbox.ErrSandboxCleanup):
		return false
	case errors.Is(err, sandbox.ErrSandboxIntegrity):
		return false
	case errors.Is(err, sandbox.ErrSandboxConfigConflict):
		return false
	case errors.Is(err, sandbox.ErrSandboxSelfTest):
		return false
	default:
		return errors.Is(err, sandbox.ErrSandboxPlatformUnavailable) || errors.Is(err, sandbox.ErrTmpDirLockUnsupported)
	}
}

// forwardedActiveError keeps a phase that launched with an active sandbox from
// silently running unsandboxed when its own startup cannot reproduce it.
func forwardedActiveError(cfg *config.Config, cause error) error {
	const prefix = "sandbox was active for this run but is not available in this phase"
	if cause != nil {
		return fmt.Errorf("%s: %w", prefix, cause)
	}
	reason := cfg.Sandbox.DisabledBy
	if reason == "" {
		reason = "sandbox.enabled=false"
	}
	return fmt.Errorf("%s: sandbox disabled by %s", prefix, reason)
}

// buildRuntimeSandbox creates a Sandbox when sandboxing is enabled. Returns nil
// when cfg.Sandbox.Enabled is false (e.g. --unsafe flag was set). Returns nil
// when the platform sandbox is unavailable. The returned status is "bypassed",
// "unavailable", or "active" respectively. sl receives the Linux cache cleanup
// progress lines; Windows startup owns its own tmp lifecycle and cleanup.
func buildRuntimeSandbox(cfg *config.Config, projectRoot, workDir, userHome string, sl *startupLogger, options runtimeBuildOptions) (*sandbox.Sandbox, string, string, error) {
	ctx := options.ctx
	if ctx == nil {
		ctx = context.Background()
	}
	if windowsSandboxHost() {
		decision, err := buildRuntimeSandboxWindows(ctx, cfg, projectRoot, workDir, userHome, options, windowsSandboxStartup)
		if err != nil {
			return nil, "", "", err
		}
		// The built-in bash tool launches the path the active sandbox proved.
		// This is the runtime's configuration copy, never a persisted write.
		if decision.Status == "active" && decision.BashPath != "" {
			cfg.Shell.BashPath = decision.BashPath
		}
		return decision.Sandbox, decision.Status, decision.Detail, nil
	}
	if options.SandboxStatus == "bypassed" || options.SandboxStatus == "unavailable" {
		return nil, options.SandboxStatus, options.SandboxDetail, nil
	}
	if !cfg.Sandbox.Enabled {
		return nil, "bypassed", cfg.Sandbox.DisabledBy, nil
	}
	if options.SandboxStatus != "active" {
		if err := sandbox.PrereqCheck(); err != nil {
			return nil, "unavailable", err.Error(), nil
		}
	}

	// Session-scoped tmp directory.
	parentDir := filepath.Join(projectRoot, ".steiner", "tmp", "sandbox-tmp")

	if err := sandbox.EnsureDirectoryPath(projectRoot, parentDir); err != nil {
		return nil, "", "", fmt.Errorf("sandbox setup: unsafe temporary directory: %w", err)
	}
	tmpDir, err := createSandboxTmpDir(parentDir)
	if err != nil {
		return nil, "", "", err
	}

	s := sandbox.New(cfg.Sandbox, cfg.Permissions, projectRoot, workDir, userHome, tmpDir)
	if err := prepareRuntimeSandbox(s, cfg, options); err != nil {
		return nil, "", "", err
	}
	runSandboxCacheCleanups(sl, projectRoot, parentDir, cfg.Sandbox.BindHostCache)
	return s, "active", "", nil
}

// prepareRuntimeSandbox installs extra roots, locks the tmp dir and creates the
// sandbox home, cleaning up the sandbox if any step fails.
func prepareRuntimeSandbox(s *sandbox.Sandbox, cfg *config.Config, options runtimeBuildOptions) error {
	if err := s.SetExtraWritableRoots(options.ExtraRoots, cfg.Paths.BlockedPaths); err != nil {
		_ = s.Cleanup()
		return fmt.Errorf("sandbox setup: %w", err)
	}
	if err := s.LockTmpDir(); err != nil {
		_ = s.Cleanup()
		return fmt.Errorf("sandbox setup: %w", err)
	}
	if err := s.EnsureHome(); err != nil {
		_ = s.Cleanup()
		return fmt.Errorf("sandbox setup: %w", err)
	}
	return nil
}

// wireSandboxTmpWarning points the sandbox tmp warning handler at events so a
// lost /tmp reaches the sink of the run that is actually live: the TUI and
// oneshot phase runtimes swap in their own sink after the runtime is built.
func wireSandboxTmpWarning(sb *sandbox.Sandbox, events output.EventSink) {
	if sb == nil || events == nil {
		return
	}
	sb.SetTmpReprovisionHandler(sandboxTmpWarningHandler(events))
}

// sandboxTmpWarningHandler builds the callback a lost sandbox tmp dir reports
// through, split out from wireSandboxTmpWarning so the emitted diagnostic shape
// is testable without a Sandbox.
func sandboxTmpWarningHandler(events output.EventSink) func(string) {
	return func(message string) {
		events.Emit(output.NewContextDiagnosticsEvent(output.ContextDiagnosticsEvent{
			Kind:     "session_health",
			Scope:    output.SessionHealthScopeSandboxTmp,
			Severity: "warning",
			Notes:    []string{message},
		}))
	}
}

func emitSandboxEnvWarning(cfg config.Config, status string, events output.EventSink) {
	if cfg.Sandbox.Enabled && cfg.Sandbox.EnvPassthroughAll {
		events.Emit(output.NewSandboxStatusEvent(status, "sandbox env_passthrough_all is enabled: the credential barrier is disabled and the full host environment (including credentials) is passed to sandboxed processes unfiltered."))
	}
}

// activeSandboxNotice resolves the notice for a decided status. Only an active
// sandbox discloses anything, and only on Windows.
func activeSandboxNotice(cfg config.Config, status string) string {
	if status != "active" {
		return ""
	}
	return sandbox.ActiveNotice(runtime.GOOS, cfg.Permissions.Docker)
}

// emitSandboxWarning emits a SandboxStatusEvent when an active sandbox has a
// notice to disclose, when the sandbox is not active and
// WarningOnUnsupportedPlatform is enabled, and independently when the sandbox
// is active but env_passthrough_all disables the credential barrier.
func emitSandboxWarning(cfg config.Config, status, detail, activeNotice string, events output.EventSink) {
	emitSandboxEnvWarning(cfg, status, events)
	if status == "active" {
		if activeNotice != "" {
			events.Emit(output.NewSandboxStatusEvent(status, activeNotice))
		}
		return
	}
	if !cfg.Sandbox.WarningOnUnsupportedPlatform {
		return
	}
	var msg string
	switch status {
	case "unavailable":
		msg = fmt.Sprintf("sandbox unavailable: %s. Bash and subprocess tools run unsandboxed.", detail)
	case "bypassed":
		switch cfg.Sandbox.DisabledBy {
		case config.SandboxDisabledByCLIUnsafe:
			msg = "sandbox bypassed by --unsafe. Bash and subprocess tools run unsandboxed."
		case config.SandboxDisabledByCLISet:
			msg = "sandbox bypassed by --set sandbox.enabled=false. Bash and subprocess tools run unsandboxed."
		case config.SandboxDisabledByProjectConfig:
			msg = "sandbox bypassed by sandbox.enabled=false in the project config. Bash and subprocess tools run unsandboxed."
		case config.SandboxDisabledByGlobalConfig:
			msg = "sandbox bypassed by sandbox.enabled=false in the global config. Bash and subprocess tools run unsandboxed."
		default:
			msg = "sandbox bypassed: running with --unsafe or sandbox.enabled=false. Bash and subprocess tools run unsandboxed."
		}
	}
	if msg != "" {
		events.Emit(output.NewSandboxStatusEvent(status, msg))
	}
}

// emitProjectContextDeprecationWarning warns when the legacy
// project_context.max_tokens key is set. The event is advisory only and never
// carries sandbox status.
func emitProjectContextDeprecationWarning(cfg config.Config, events output.EventSink) {
	for _, msg := range projectContextConfigWarnings(cfg) {
		events.Emit(output.NewConfigWarningEvent(msg))
	}
}

// projectContextConfigWarnings returns the user-facing warnings for deprecated
// project_context config keys, empty when none apply.
func projectContextConfigWarnings(cfg config.Config) []string {
	if cfg.ProjectContext.MaxTokens == 0 {
		return nil
	}
	return []string{"project_context.max_tokens is deprecated; use max_bytes (converted as max_tokens x 4)"}
}
