package sandbox

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"

	"github.com/luispabon/steiner/internal/config"
	"github.com/luispabon/steiner/internal/filelock"
)

var (
	lookupBwrap       = exec.LookPath
	prepareSSHOverlay = prepareSSHOverlayFromPath
)

// Sandbox wraps bubblewrap invocation for tool execution.
type Sandbox struct {
	cfg                config.SandboxConfig
	perms              config.PermissionsConfig
	root               string // absolute project root
	writeRoot          string // scoped write root, defaults to root
	scope              *WriteScope
	extraWritableRoots []string // canonicalized, validated host directories
	workDir            string   // absolute agent workDir
	userHome           string   // host user home
	tmpDir             string   // session-scoped temp directory
	envPolicy          EnvPolicy

	// goFlagsRunner reads the effective host GOFLAGS for worktree builds; nil
	// means `go env GOFLAGS`. Tests inject one so they never run go. goFlagsMu
	// owns the probe state below: a successful lookup is kept for the session,
	// a failed one is retried up to goFlagsProbeAttempts times.
	goFlagsRunner   func(ctx context.Context, env []string) (string, error)
	goFlagsMu       sync.Mutex
	goFlagsAttempts int
	goFlagsValue    string
	goFlagsKnown    bool

	bwrapPath string // absolute bwrap path resolved at construction
	bwrapErr  error  // non-nil when bwrap could not be resolved

	// mxc is the verified Windows launch context. It is nil until startup
	// attaches one, so the unwired backend keeps the legacy behaviour. tmpMu
	// guards the pointer; it stays attached after Cleanup so a later wrap keeps
	// the MXC route and fails closed.
	mxc *mxcRuntime

	resourceMu       sync.Mutex
	commandResources map[*exec.Cmd]*sshOverlay

	// tmpMu owns the session tmp dir and the MXC lifecycle: admission, the
	// registered policy releases, the MXC owner count and the one final
	// teardown. No wrap, release, hook or teardown work runs with it held.
	tmpMu                 sync.Mutex
	tmpLock               *os.File        // held dir lock: flock on Linux, owner handle on Windows
	tmpLiveness           filelock.Handle // separate liveness lock file on Windows, nil elsewhere
	tmpLocksDir           string          // protected dir holding the Windows lock files, empty when unwired
	tmpLockUnsupported    bool            // platform has no advisory directory lock
	tmpReleaseErr         error           // terminal recovery error after an uncertain tmp ownership release
	tmpClosed             bool            // Cleanup closed admission
	tmpWarned             bool            // reprovision handler already fired
	tmpReprovisionHandler func(string)
	mxcPolicyReleases     map[*exec.Cmd]func() error // releases a wrapped command still owns
	mxcOwners             int                        // admitted wraps, registered policies and releases in progress
	mxcTeardown           mxcTeardownState           // final teardown progress
	mxcTeardownErr        error                      // result of the completed final teardown
}

// New creates a Sandbox. rootDir, workDir, userHome, and tmpDir must be absolute paths.
func New(cfg config.SandboxConfig, perms config.PermissionsConfig, rootDir, workDir, userHome, tmpDir string) *Sandbox {
	s := &Sandbox{
		cfg:       cfg,
		perms:     perms,
		root:      rootDir,
		writeRoot: rootDir,
		workDir:   workDir,
		userHome:  userHome,
		tmpDir:    tmpDir,
		envPolicy: newEnvPolicy(cfg.EnvPassthroughAll, cfg.EnvPassthrough),
	}
	if cfg.Enabled {
		s.bwrapPath, s.bwrapErr = resolveBwrap()
	}
	return s
}

func resolveBwrap() (string, error) {
	path, err := lookupBwrap("bwrap")
	if err != nil {
		return "", fmt.Errorf("locate bwrap: %w", err)
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		return "", fmt.Errorf("resolve bwrap path: %w", err)
	}
	return abs, nil
}

// Enabled reports whether sandboxing is active.
func (s *Sandbox) Enabled() bool {
	return s.cfg.Enabled
}

// TmpDir returns the session-scoped temporary directory.
func (s *Sandbox) TmpDir() string {
	return s.tmpDir
}

// ensurePlanModeDirs best-effort creates the plan-mode writable directories.
// It never follows symlinks while creating .steiner or its leaf directories.
func ensurePlanModeDirs(root string) {
	rootInfo, err := os.Stat(root)
	if err != nil || !rootInfo.IsDir() {
		return
	}

	steinerPath := filepath.Join(root, ".steiner")
	if !ensurePlanModeDir(steinerPath, os.Mkdir) {
		return
	}
	for _, dir := range config.PlanModeWritableDirs() {
		path := filepath.Join(root, filepath.FromSlash(dir))
		if filepath.Dir(path) != steinerPath {
			continue
		}
		_ = ensurePlanModeDir(path, os.Mkdir)
	}
}

func ensurePlanModeDir(path string, mkdir func(string, fs.FileMode) error) bool {
	info, err := os.Lstat(path)
	if err == nil {
		return info.IsDir() && info.Mode()&os.ModeSymlink == 0
	}
	if !os.IsNotExist(err) {
		return false
	}
	if err := mkdir(path, 0o755); err != nil {
		if errors.Is(err, fs.ErrExist) {
			info, statErr := os.Lstat(path)
			return statErr == nil && info.IsDir() && info.Mode()&os.ModeSymlink == 0
		}
		slog.Warn("cannot create plan mode directory", "path", path, "error", err)
		return false
	}
	return true
}

// EnsureDirectoryPath verifies or creates path below root without following
// symlinks. The root itself may be a symlink, but no child component may be.
func EnsureDirectoryPath(root, path string) error {
	resolvedRoot, rel, err := prepareDirectoryPath(root, path)
	if err != nil {
		return err
	}
	if err := ensureDirectoryComponents(root, rel); err != nil {
		return err
	}
	resolvedPath, err := filepath.EvalSymlinks(path)
	if err != nil || !pathWithin(resolvedRoot, resolvedPath) {
		return fmt.Errorf("path %q resolves outside root %q", path, root)
	}
	return nil
}

func prepareDirectoryPath(root, path string) (string, string, error) {
	resolvedRoot, err := filepath.EvalSymlinks(root)
	if err != nil {
		return "", "", fmt.Errorf("resolve sandbox root: %w", err)
	}
	rootInfo, err := os.Stat(root)
	if err != nil || !rootInfo.IsDir() {
		if err == nil {
			err = errors.New("not a directory")
		}
		return "", "", fmt.Errorf("invalid sandbox root: %w", err)
	}
	rel, err := filepath.Rel(root, path)
	if err != nil || filepath.IsAbs(rel) || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", "", fmt.Errorf("path %q is outside root %q", path, root)
	}
	return resolvedRoot, rel, nil
}

func ensureDirectoryComponents(root, rel string) error {
	current := root
	for _, part := range strings.Split(rel, string(filepath.Separator)) {
		if part == "." || part == "" {
			continue
		}
		current = filepath.Join(current, part)
		if err := ensureDirectoryComponent(current); err != nil {
			return err
		}
	}
	return nil
}

func ensureDirectoryComponent(path string) error {
	info, err := os.Lstat(path)
	if err == nil {
		if info.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("path component %q is a symlink", path)
		}
		if !info.IsDir() {
			return fmt.Errorf("path component %q is not a directory", path)
		}
		return nil
	}
	if !os.IsNotExist(err) {
		return fmt.Errorf("inspect path component %q: %w", path, err)
	}
	if err := os.Mkdir(path, 0o755); err != nil {
		return fmt.Errorf("create path component %q: %w", path, err)
	}
	return nil
}

func (s *Sandbox) commandTmpDir(readOnlyProject bool) (string, error) {
	tmpDir := s.tmpDir
	if tmpDir == "" {
		return "", nil
	}
	bindable, err := s.ensureTmpDir()
	if err != nil {
		if errors.Is(err, errSandboxClosed) || !readOnlyProject {
			return "", err
		}
		slog.Warn("sandbox tmp dir unavailable, using tmpfs /tmp", "path", s.tmpDir, "error", err)
		return "", nil
	}
	if bindable {
		return tmpDir, nil
	}
	if !readOnlyProject {
		return "", fmt.Errorf("sandbox tmp dir %s: %w", s.tmpDir, errTmpDirNotOwned)
	}
	slog.Warn("sandbox tmp dir not owned by this session, using tmpfs /tmp", "path", s.tmpDir)
	return "", nil
}

func (s *Sandbox) commandArgs(tmpDir string, readOnlyProject bool, overlay *sshOverlay) ([]string, error) {
	sandboxHome := filepath.Join(s.root, ".steiner", "home")
	if s.scope != nil {
		if err := EnsureDirectoryPath(s.root, sandboxHome); err != nil {
			return nil, fmt.Errorf("create scoped sandbox home: %w", err)
		}
	}
	if err := s.prepareCache(sandboxHome, readOnlyProject); err != nil {
		return nil, err
	}
	var overlayArgs []string
	if overlay != nil {
		overlayArgs = overlay.bwrapArgs
	}
	if s.scope != nil {
		return buildScopedArgs(scopedArgsInput{
			Root:               s.root,
			WriteRoot:          s.writeRoot,
			WorkDir:            s.workDir,
			SandboxHome:        sandboxHome,
			UserHome:           s.userHome,
			HostMounts:         s.cfg.HostMounts,
			OverlayArgs:        overlayArgs,
			TmpDir:             tmpDir,
			ReadOnlyProject:    readOnlyProject,
			Perms:              s.perms,
			BindHostCache:      s.cfg.BindHostCache,
			Scope:              *s.scope,
			ExtraWritableRoots: s.extraWritableRoots,
		})
	}
	return buildArgsWithExtraRoots(s.root, s.workDir, sandboxHome, s.userHome, s.cfg.HostMounts, overlayArgs, tmpDir, readOnlyProject, s.perms, s.cfg.BindHostCache, s.extraWritableRoots), nil
}

// WrapCommandMode wraps cmd with the active sandbox backend, optionally with
// project read-only mode. Returns cmd unchanged when sandbox is disabled. When
// enabled but the backend could not be resolved, it fails closed with an error
// instead of returning cmd.
func (s *Sandbox) WrapCommandMode(cmd *exec.Cmd, readOnlyProject bool) (*exec.Cmd, error) {
	return s.WrapCommandModeEnv(cmd, readOnlyProject, nil)
}

// WrapCommandModeEnv is WrapCommandMode with caller-supplied environment
// entries that bypass the allowlist and are appended last, including when the
// sandbox is disabled. An attached MXC runtime routes the call to the Windows
// wrapper; it never falls back to the Linux backend or to running unsandboxed.
func (s *Sandbox) WrapCommandModeEnv(cmd *exec.Cmd, readOnlyProject bool, extraEnv []string) (*exec.Cmd, error) {
	if s.attachedRuntime() != nil {
		return s.wrapMXC(cmd, readOnlyProject, extraEnv)
	}
	if err := s.validateWrap(readOnlyProject); err != nil {
		return nil, err
	}
	if !s.cfg.Enabled {
		appendExtraEnv(cmd, extraEnv)
		return cmd, nil
	}
	tmpDir, err := s.commandTmpDir(readOnlyProject)
	if err != nil {
		return nil, err
	}
	overlay := s.prepareOverlay(cmd)
	bwrapArgs, err := s.commandArgs(tmpDir, readOnlyProject, overlay)
	if err != nil {
		if overlay != nil {
			_ = overlay.Close()
		}
		return nil, err
	}

	return s.buildBwrapCmd(cmd, bwrapArgs, extraEnv, overlay), nil
}

// appendExtraEnv appends caller-supplied environment entries after cmd's own
// environment. The copy leaves the caller's Env backing array untouched;
// extras stay unfiltered and last, and os/exec's env dedupe lets them win.
func appendExtraEnv(cmd *exec.Cmd, extraEnv []string) {
	if len(extraEnv) == 0 {
		return
	}
	base := cmd.Env
	if base == nil {
		// cmd.Environ keeps os/exec's Dir-derived PWD for a nil Env.
		base = cmd.Environ()
	}
	cmd.Env = append(append(make([]string, 0, len(base)+len(extraEnv)), base...), extraEnv...)
}

// buildBwrapCmd builds the bwrap invocation for cmd from bwrapArgs and carries
// over its streams, extra files and SSH overlay resources.
func (s *Sandbox) buildBwrapCmd(cmd *exec.Cmd, bwrapArgs, extraEnv []string, overlay *sshOverlay) *exec.Cmd {
	// Build the new Args slice: [bwrap, ...bwrap-args..., "--", original-cmd, original-args...]
	args := make([]string, 0, 1+len(bwrapArgs)+1+len(cmd.Args))
	args = append(args, "bwrap")
	args = append(args, bwrapArgs...)
	args = append(args, "--")
	args = append(args, cmd.Args...)

	// A nil cmd.Env is not "no environment" — os/exec treats it as "inherit
	// the full host environment". Treating nil as already-filtered is the bug
	// that let every built-in tool run with steiner's complete environment,
	// credentials included, regardless of the allowlist.
	inherited := cmd.Env
	if inherited == nil {
		inherited = os.Environ()
	}
	env := s.goTrimpathEnv(sandboxEnv(FilterEnv(inherited, s.envPolicy), inherited, s.scope != nil), extraEnv, cmd.Dir, false)
	wrapped := &exec.Cmd{
		Path:   s.bwrapPath,
		Args:   args,
		Stdin:  cmd.Stdin,
		Stdout: cmd.Stdout,
		Stderr: cmd.Stderr,
		Env:    append(env, extraEnv...),
	}
	if len(cmd.ExtraFiles) > 0 {
		wrapped.ExtraFiles = append(wrapped.ExtraFiles, cmd.ExtraFiles...)
	}
	if overlay != nil {
		wrapped.ExtraFiles = append(wrapped.ExtraFiles, overlay.memfds...)
		s.trackCommandResources(wrapped, overlay)
	}
	return wrapped
}

func (s *Sandbox) validateWrap(readOnlyProject bool) error {
	if !s.cfg.Enabled {
		return nil
	}
	// An attached MXC runtime owns the Windows backend, where bwrap is never
	// resolved. Any other state keeps the Linux fail-closed check.
	if s.attachedRuntime() == nil && s.bwrapErr != nil {
		return fmt.Errorf("sandbox enabled but unavailable: %w", s.bwrapErr)
	}
	if s.scope != nil {
		if err := validateWriteScope(s.root, *s.scope); err != nil {
			return fmt.Errorf("invalid sandbox write scope: %w", err)
		}
		if err := validateWritableMounts(s.root, *s.scope, s.cfg.HostMounts); err != nil {
			return err
		}
	}
	if readOnlyProject {
		ensurePlanModeDirs(s.root)
		if err := EnsureDirectoryPath(s.root, filepath.Join(s.root, ".steiner", "home")); err != nil {
			return fmt.Errorf("unsafe plan sandbox home: %w", err)
		}
	}
	return nil
}

func (s *Sandbox) prepareOverlay(cmd *exec.Cmd) *sshOverlay {
	overlay, err := prepareSSHOverlay(sshSystemConfigPath, 3+len(cmd.ExtraFiles))
	if err != nil {
		if overlay != nil {
			_ = overlay.Close()
		}
		return nil
	}
	return overlay
}

func (s *Sandbox) prepareCache(sandboxHome string, readOnlyProject bool) error {
	if s.cfg.BindHostCache || s.userHome == "" || cacheMountPath(s.userHome) == "" {
		return nil
	}
	cacheRoot := s.root
	if readOnlyProject {
		cacheRoot = sandboxHome
	}
	if err := EnsureDirectoryPath(cacheRoot, privateCacheDir(sandboxHome)); err != nil {
		return fmt.Errorf("create sandbox cache dir: %w", err)
	}
	return nil
}

func (s *Sandbox) trackCommandResources(cmd *exec.Cmd, overlay *sshOverlay) {
	if overlay == nil {
		return
	}
	s.resourceMu.Lock()
	defer s.resourceMu.Unlock()
	if s.commandResources == nil {
		s.commandResources = make(map[*exec.Cmd]*sshOverlay)
	}
	s.commandResources[cmd] = overlay
}

// ReleaseCommandResources closes files owned by a wrapped command. The wrapped
// command is the tracking key, so callers must pass it rather than a rebuilt
// copy. Each resource is released once; later calls are no-ops. An MXC policy
// release keeps its owner counted until it returns, so cleanup cannot tear the
// held runtime down under it; the last owner after cleanup performs the
// deferred teardown, and its failures are logged because this call cannot
// return them.
func (s *Sandbox) ReleaseCommandResources(cmd *exec.Cmd) {
	if cmd == nil {
		return
	}
	s.resourceMu.Lock()
	overlay := s.commandResources[cmd]
	delete(s.commandResources, cmd)
	s.resourceMu.Unlock()

	s.tmpMu.Lock()
	release := s.mxcPolicyReleases[cmd]
	delete(s.mxcPolicyReleases, cmd)
	s.tmpMu.Unlock()

	if overlay != nil {
		_ = overlay.Close()
	}
	if release == nil {
		return
	}
	if err := release(); err != nil {
		slog.Warn("sandbox: release sealed mxc policy failed", "error", err)
	}
	if err := s.mxcOwnerFinished(); err != nil {
		slog.Warn("sandbox: deferred mxc teardown failed", "error", err)
	}
}

// trackMXCRelease records the release function of an admitted wrap. The caller
// transfers the MXC owner it already holds to the registered policy, so the
// owner count does not change here.
func (s *Sandbox) trackMXCRelease(cmd *exec.Cmd, release func() error) {
	if release == nil {
		return
	}
	s.tmpMu.Lock()
	defer s.tmpMu.Unlock()
	if s.mxcPolicyReleases == nil {
		s.mxcPolicyReleases = make(map[*exec.Cmd]func() error)
	}
	s.mxcPolicyReleases[cmd] = release
}

// WrapCommand wraps cmd with the active sandbox backend. Returns cmd unchanged
// when sandbox disabled.
func (s *Sandbox) WrapCommand(cmd *exec.Cmd) (*exec.Cmd, error) {
	return s.WrapCommandMode(cmd, false)
}

// EnsureHome creates .steiner/home/ inside workspaceDir.
func (s *Sandbox) EnsureHome() error {
	sandboxHome := filepath.Join(s.root, ".steiner", "home")
	if err := EnsureDirectoryPath(s.root, sandboxHome); err != nil {
		return fmt.Errorf("create sandbox home dir: %w", err)
	}
	return nil
}
