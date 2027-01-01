package sandbox

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
)

// mxcHelperCommand is the hidden subcommand that performs one verified MXC
// launch. The helper owns its argument grammar; this package only names it.
const mxcHelperCommand = "sandbox-launch"

var (
	errMXCRuntimeMissing = errors.New("mxc wrap: no verified runtime is attached")
	errMXCIncompleteDeps = errors.New("mxc wrap: platform dependencies are incomplete")
)

// mxcRuntime is the one verified Windows launch context for a session. Startup
// stages and verifies the launch files, creates the session desktop and records
// Steiner's identity; every later wrap reads its paths and identity from here
// and never from a caller.
type mxcRuntime struct {
	files          mxcLaunchFiles
	desktop        string
	privateStation bool
	desktopCloser  io.Closer
	gitRoot        string
	parentPID      uint32
	parentCreated  uint64
	// bashPath is the sandboxed Git Bash launch path the startup probe runs
	// once the runtime is attached.
	bashPath string

	// mu guards the ownership state below, which copies of one runtime share
	// so the held resources close exactly once and a consumed runtime never
	// closes twice.
	mu       sync.Mutex
	attached bool  // a Sandbox took the runtime over
	closed   bool  // the protected holds and desktop were released
	closeErr error // outcome every later close reports
}

// mxcWrapDeps are the platform operations and test seams of the wrapper core.
// The platform selection lives in mxcPlatformDeps, so the core runs and is
// testable on every host while production uses the Windows implementations.
type mxcWrapDeps struct {
	Resolve   func(string) (string, error)
	Seal      func(runDir string, policy []byte) (path, digest string, release func() error, err error)
	SystemEnv func() ([]string, error)

	PlanDirs        func(root string) []string
	GitWritable     func(root string) []string
	ScopeCommonDirs func(scope WriteScope) ([]string, error)
	HostCacheDirs   func(userHome string) []string

	Prepare   func(*Sandbox, bool) error
	EnsureTmp func(*Sandbox) (bool, error)
}

func (d mxcWrapDeps) grantsComplete() bool {
	return d.Resolve != nil && d.PlanDirs != nil && d.GitWritable != nil &&
		d.ScopeCommonDirs != nil && d.HostCacheDirs != nil
}

func (d mxcWrapDeps) wrapComplete() bool {
	return d.grantsComplete() && d.Seal != nil && d.SystemEnv != nil &&
		d.Prepare != nil && d.EnsureTmp != nil
}

// mxcGrantsForWith computes and validates the MXC grants for one wrap with
// injected path operations. It needs no attached runtime: startup validation
// projects the same grants before staging, and wrapMXC calls it with the
// runtime's held protected directory and Git root. It creates nothing on disk.
func (s *Sandbox) mxcGrantsForWith(readOnly bool, protectedDir, gitRoot string, d mxcWrapDeps) (mxcGrants, error) {
	if !d.grantsComplete() {
		return mxcGrants{}, errMXCIncompleteDeps
	}
	in, err := s.mxcGrantInputFor(readOnly, gitRoot, d)
	if err != nil {
		return mxcGrants{}, err
	}
	grants, err := computeMXCGrants(in)
	if err != nil {
		return mxcGrants{}, err
	}
	var scopeProtected []string
	if s.scope != nil {
		scopeProtected = scopedProtectedPaths(s.root, *s.scope)
	}
	return validateCanonicalGrants(grants, protectedDir, s.scope != nil, scopeProtected, d.Resolve)
}

// mxcGrantInputFor gathers the inputs one wrap's grants need from the sandbox
// and its filesystem layout, resolving scope, plan and host cache directories
// through the injected operations. It creates nothing on disk.
func (s *Sandbox) mxcGrantInputFor(readOnly bool, gitRoot string, d mxcWrapDeps) (mxcGrantInput, error) {
	sandboxHome := filepath.Join(s.root, ".steiner", "home")
	in := mxcGrantInput{
		Root:            s.root,
		WriteRoot:       s.writeRoot,
		Scope:           s.scope,
		ReadOnlyProject: readOnly,
		TmpDir:          s.tmpDir,
		HomeDir:         sandboxHome,
		PrivateCacheDir: privateCacheDir(sandboxHome),
		BindHostCache:   s.cfg.BindHostCache,
		HostMounts:      s.cfg.HostMounts,
		GitRoot:         gitRoot,

		ExtraWritableRoots: s.extraWritableRoots,
	}
	if s.scope != nil {
		if readOnly {
			in.PlanDirs = d.PlanDirs(s.writeRoot)
		}
		commonDirs, err := d.ScopeCommonDirs(*s.scope)
		if err != nil {
			return mxcGrantInput{}, err
		}
		in.ScopeCommonDirs = commonDirs
	} else if readOnly {
		in.PlanDirs = d.PlanDirs(s.root)
		in.GitWritable = d.GitWritable(s.root)
	}
	if s.cfg.BindHostCache {
		in.HostCacheDirs = d.HostCacheDirs(s.userHome)
	}
	return in, nil
}

// wrapMXC rewrites cmd to the verified MXC helper chain under the attached
// runtime. Every error is returned; once a runtime is attached there is no
// unwrapped or Linux fallback.
func (s *Sandbox) wrapMXC(cmd *exec.Cmd, readOnlyProject bool, extraEnv []string) (*exec.Cmd, error) {
	d := mxcPlatformDeps()
	d.Prepare = (*Sandbox).validateWrap
	d.EnsureTmp = (*Sandbox).ensureTmpDir
	return s.wrapMXCWith(cmd, readOnlyProject, extraEnv, d)
}

// wrapMXCWith is wrapMXC with injected operations.
func (s *Sandbox) wrapMXCWith(cmd *exec.Cmd, readOnlyProject bool, extraEnv []string, d mxcWrapDeps) (*exec.Cmd, error) {
	if !d.wrapComplete() {
		return nil, errMXCIncompleteDeps
	}
	if !s.cfg.Enabled {
		return nil, errors.New("mxc wrap: sandbox is disabled")
	}
	rt, err := s.admitMXC()
	if err != nil {
		return nil, err
	}
	wrapped, err := s.wrapAdmittedMXC(rt, cmd, readOnlyProject, extraEnv, d)
	if err != nil {
		if teardownErr := s.mxcOwnerFinished(); teardownErr != nil {
			err = errors.Join(err, teardownErr)
		}
		return nil, err
	}
	return wrapped, nil
}

// admitMXC reserves one MXC owner before any wrap work starts. Cleanup closes
// admission first, so an admitted wrap keeps the runtime and tmp dir alive
// until the policy it seals is released, and a wrap that starts after cleanup
// fails closed instead of sealing against a released runtime. The caller must
// transfer the owner to a registered policy or finish it.
func (s *Sandbox) admitMXC() (*mxcRuntime, error) {
	s.tmpMu.Lock()
	defer s.tmpMu.Unlock()
	if s.tmpClosed {
		return nil, errSandboxClosed
	}
	rt := s.mxc
	if rt == nil {
		return nil, errMXCRuntimeMissing
	}
	s.mxcOwners++
	return rt, nil
}

// mxcOwnerFinished drops one MXC owner and performs the deferred teardown when
// it was the last owner after Cleanup. A successful wrap transfers its owner to
// the registered policy instead, so the count never reaches zero in between.
func (s *Sandbox) mxcOwnerFinished() error {
	s.tmpMu.Lock()
	if s.mxcOwners > 0 {
		s.mxcOwners--
	}
	claim := s.mxcOwners == 0 && s.mxcTeardown == mxcTeardownPending
	var plan mxcTeardown
	if claim {
		plan = s.claimTeardownLocked()
	}
	s.tmpMu.Unlock()
	if !claim {
		return nil
	}
	err := s.runTeardown(plan)
	s.completeTeardown(err)
	return err
}

// wrapAdmittedMXC runs the wrap work of one admitted owner. A failure keeps the
// owner until the sealed policy it may have written is released; the caller
// finishes the owner afterwards.
func (s *Sandbox) wrapAdmittedMXC(rt *mxcRuntime, cmd *exec.Cmd, readOnlyProject bool, extraEnv []string, d mxcWrapDeps) (*exec.Cmd, error) {
	if err := validateMXCRuntime(rt, s.tmpDir, cmd); err != nil {
		return nil, err
	}
	if err := d.Prepare(s, readOnlyProject); err != nil {
		return nil, err
	}
	bindable, err := d.EnsureTmp(s)
	if err != nil {
		return nil, err
	}
	if !bindable {
		return nil, fmt.Errorf("sandbox tmp dir %s: %w", s.tmpDir, errTmpDirNotOwned)
	}
	grants, err := s.mxcGrantsForWith(readOnlyProject, rt.files.Dir, rt.gitRoot, d)
	if err != nil {
		return nil, err
	}
	policy, err := buildMXCPolicy(mxcPolicyInput{
		Cwd:       s.workDir,
		Env:       s.mxcPolicyEnvForDir(cmd.Env, extraEnv, cmd.Dir),
		ReadWrite: grants.RW,
		ReadOnly:  grants.RO,
	})
	if err != nil {
		return nil, err
	}
	policyPath, digest, release, err := d.Seal(rt.files.RunDir, policy)
	if err != nil {
		return nil, err
	}
	if release == nil {
		return nil, errors.New("mxc wrap: sealed policy has no release")
	}
	helperEnv, err := d.SystemEnv()
	if err != nil {
		return nil, joinMXCRelease(err, release())
	}
	if len(helperEnv) == 0 {
		return nil, joinMXCRelease(errors.New("mxc wrap: helper environment is empty"), release())
	}
	wrapped := mxcLaunchCommand(rt, cmd, policyPath, digest, helperEnv)
	s.trackMXCRelease(wrapped, release)
	return wrapped, nil
}

// joinMXCRelease joins a failed wrap with the error from releasing the sealed
// policy it opened, so neither failure is hidden. A nil release error leaves
// the cause unchanged.
func joinMXCRelease(cause, releaseErr error) error {
	if releaseErr == nil {
		return cause
	}
	return errors.Join(cause, fmt.Errorf("mxc wrap: release sealed policy: %w", releaseErr))
}

// mxcWrapRuntime returns the attached runtime after checking that the call can
// use it. It is the synchronous startup probe path, which owns no MXC slot.
func (s *Sandbox) mxcWrapRuntime(cmd *exec.Cmd) (*mxcRuntime, error) {
	rt := s.attachedRuntime()
	if err := validateMXCRuntime(rt, s.tmpDir, cmd); err != nil {
		return nil, err
	}
	return rt, nil
}

// validateMXCRuntime checks one runtime and command before any policy is
// written. A nil runtime means no verified runtime is attached.
func validateMXCRuntime(rt *mxcRuntime, tmpDir string, cmd *exec.Cmd) error {
	if rt == nil {
		return errMXCRuntimeMissing
	}
	if cmd == nil {
		return errors.New("mxc wrap: command is nil")
	}
	if len(cmd.ExtraFiles) > 0 {
		return errors.New("mxc wrap: extra files are not supported")
	}
	if rt.files.Helper == nil || rt.files.Launcher == nil {
		return errors.New("mxc wrap: runtime has no verified launch files")
	}
	if rt.files.Dir == "" || rt.files.RunDir == "" {
		return errors.New("mxc wrap: runtime launch directories are empty")
	}
	if tmpDir == "" {
		return errors.New("mxc wrap: session tmp dir is not configured")
	}
	if !rt.privateStation {
		if _, err := parseLaunchDesktop(rt.desktop); err != nil {
			return fmt.Errorf("mxc wrap: %w", err)
		}
	}
	return nil
}

// mxcPolicyEnv builds the child environment for the policy: the Windows
// allowlist filter, scoped Git additions with case-insensitive names, the
// Windows TEMP/TMP/cache overrides, then the caller's entries last so they
// win. The result is normalized to one entry per case-insensitive name, which
// is how Windows resolves the environment, so the caller's spelling wins over
// a default or recovered entry of the same name. Callers that build a policy
// without a command pass an empty dir to mxcPolicyEnvForDir.
func (s *Sandbox) mxcPolicyEnv(inherited, extraEnv []string) []string {
	return s.mxcPolicyEnvForDir(inherited, extraEnv, "")
}

// mxcPolicyEnvForDir is mxcPolicyEnv for a command whose working directory is
// dir, which selects the worktree GOFLAGS injection.
func (s *Sandbox) mxcPolicyEnvForDir(inherited, extraEnv []string, dir string) []string {
	if inherited == nil {
		inherited = os.Environ()
	}
	sandboxHome := filepath.Join(s.root, ".steiner", "home")
	filtered := filterEnvFor("windows", inherited, s.envPolicy)
	scoped := sandboxEnvFor(true, filtered, inherited, s.scope != nil)
	env := windowsSandboxEnv(scoped, s.tmpDir, privateCacheDir(sandboxHome), s.cfg.BindHostCache)
	env = s.goTrimpathEnv(env, extraEnv, dir, true)
	return normalizeWindowsEnv(append(env, extraEnv...))
}

// mxcLaunchCommand builds the helper command that starts the launcher with the
// sealed policy and the original payload. The helper environment is the fixed
// system block, the directory is the held protected directory and no caller
// handles are inherited.
func mxcLaunchCommand(rt *mxcRuntime, cmd *exec.Cmd, policyPath, digest string, helperEnv []string) *exec.Cmd {
	payload := make([]string, 0, len(cmd.Args))
	payload = append(payload, cmd.Path)
	if len(cmd.Args) > 1 {
		payload = append(payload, cmd.Args[1:]...)
	}
	argv := make([]string, 0, 3+len(payload))
	argv = append(argv, rt.files.Launcher.Path(), policyPath, launchSeparator)
	argv = append(argv, payload...)
	helper := rt.files.Helper.Path()
	args := make([]string, 0, 10+len(argv))
	args = append(args, helper, mxcHelperCommand)
	args = append(args, formatLaunchArgs(launchArgs{
		Desktop:        rt.desktop,
		PrivateStation: rt.privateStation,
		ParentPID:      rt.parentPID,
		ParentCreated:  rt.parentCreated,
		PolicySHA256:   digest,
		Argv:           argv,
	})...)
	return &exec.Cmd{
		Path:   helper,
		Args:   args,
		Dir:    rt.files.Dir,
		Env:    helperEnv,
		Stdin:  cmd.Stdin,
		Stdout: cmd.Stdout,
		Stderr: cmd.Stderr,
	}
}

// mxcScopeCommonDirs lists the Git common directories granted writable in a
// scoped session: the existing real objects, refs, logs and reftable entries.
// Worktrees are deliberately excluded so only this worktree's admin directory
// is writable.
func mxcScopeCommonDirs(scope WriteScope) ([]string, error) {
	return scopeGitCommonDirs(scope, false)
}

// scopeGitCommonDirs lists the writable Git common entries. prepareLogs adds a
// missing logs directory to the list, so startup can validate the grant
// ScopeWritesTo prepares before it creates anything.
func scopeGitCommonDirs(scope WriteScope, prepareLogs bool) ([]string, error) {
	var dirs []string
	for _, name := range []string{"objects", "refs", "logs", "reftable"} {
		path := filepath.Join(scope.CommonDir, name)
		info, err := os.Lstat(path)
		if errors.Is(err, fs.ErrNotExist) {
			if prepareLogs && name == "logs" {
				dirs = append(dirs, path)
			}
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("inspect git common dir %q: %w", path, err)
		}
		if !info.IsDir() || info.Mode()&fs.ModeSymlink != 0 {
			return nil, fmt.Errorf("git common dir %q is not a real directory", path)
		}
		dirs = append(dirs, path)
	}
	return dirs, nil
}

// mxcHostCacheDirs lists the host caches granted writable when
// sandbox.bind_host_cache is set: the host ~/.cache when it exists and the Go
// build cache under the user cache directory. Each entry is granted only when
// it resolves, so an unavailable user cache directory drops the Go build cache
// grant instead of failing the wrap.
func mxcHostCacheDirs(userHome string) []string {
	if userHome == "" {
		return nil
	}
	var dirs []string
	if cacheDir := cacheMountPath(userHome); cacheDir != "" {
		dirs = append(dirs, cacheDir)
	}
	cacheRoot, err := os.UserCacheDir()
	if err != nil {
		slog.Warn("skipping Go build cache grant", "error", err)
		return dirs
	}
	return append(dirs, filepath.Join(cacheRoot, "go-build"))
}
