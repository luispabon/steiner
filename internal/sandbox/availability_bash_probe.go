package sandbox

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"time"
)

// The probe payload is a fixed shell program. bash gets an absolute path and
// two arguments only, so nothing from the caller's command line reaches it.
const (
	bashProbeShellFlag = "-c"
	bashProbeShellExpr = ":"
	bashProbeGitFlag   = "--version"
	// bashProbeDLLInitFailed is STATUS_DLL_INIT_FAILED, which the first launch
	// in a fresh session desktop can report. The startup probe and the
	// self-test's bash launches each retry only this exact status, once; every
	// other failure is final.
	bashProbeDLLInitFailed = 0xC0000142
	bashProbeMaxAttempts   = 2
)

// bashProbeDeadline bounds one sandboxed launch, so a helper that never
// settles cannot hold startup. Tests shorten it to check the timeout
// classification without waiting.
var bashProbeDeadline = 20 * time.Second

// bashDLLInitFailedExit reports whether err is a payload that ran and exited
// with STATUS_DLL_INIT_FAILED, the only retryable startup failure.
func bashDLLInitFailedExit(err error) bool {
	var exited interface{ ExitCode() int }
	return errors.As(err, &exited) && uint32(exited.ExitCode()) == bashProbeDLLInitFailed
}

// errBashProbeIncompleteDeps reports a partial dependency seam. It is a wiring
// bug, never platform absence.
var errBashProbeIncompleteDeps = errors.New("sandboxed bash probe: platform dependencies are incomplete")

// bashProbeDeps are the operations the probe needs. The platform selection is
// mxcPlatformDeps; tests inject fakes so the whole probe runs on every host
// without executing a helper or touching the real filesystem resolvers.
type bashProbeDeps struct {
	Resolve   func(string) (string, error)
	Seal      func(string, []byte) (path, digest string, release func() error, err error)
	SystemEnv func() ([]string, error)
	Launch    func(context.Context, *exec.Cmd) error
}

func (d bashProbeDeps) complete() bool {
	return d.Resolve != nil && d.Seal != nil && d.SystemEnv != nil && d.Launch != nil
}

// probeBash proves that the attached runtime can run the session's Bash inside
// the minimal probe policy, so a broken Bash is reported at startup instead of
// failing the first tool call. bashPath is the path the caller already resolved
// and validated; the probe never discovers one itself.
func (s *Sandbox) probeBash(ctx context.Context, bashPath string) error {
	d := mxcPlatformDeps()
	return s.probeBashWith(ctx, bashPath, bashProbeDeps{
		Resolve:   d.Resolve,
		Seal:      d.Seal,
		SystemEnv: d.SystemEnv,
		Launch:    execBashProbeLaunch,
	})
}

// probeBashWith is probeBash with injected operations.
func (s *Sandbox) probeBashWith(ctx context.Context, bashPath string, d bashProbeDeps) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if !d.complete() {
		return errBashProbeIncompleteDeps
	}
	if !s.cfg.Enabled {
		return errors.New("sandboxed bash probe: sandbox is disabled")
	}
	// The runtime check runs first so a broken attachment is a hard startup
	// error even when Bash is also missing. The per-launch commands are built
	// later, one per attempt.
	rt, err := s.mxcWrapRuntime(&exec.Cmd{Path: bashPath})
	if err != nil {
		return err
	}
	bindable, err := s.ensureTmpDir()
	if err != nil {
		return fmt.Errorf("sandboxed bash probe: %w", err)
	}
	if !bindable {
		return fmt.Errorf("sandboxed bash probe: sandbox tmp dir %s: %w", s.tmpDir, errTmpDirNotOwned)
	}
	// A missing resolved path is absence of the capability, not a wiring bug:
	// validation and CheckPlatform already reported a bad configured path.
	if bashPath == "" {
		return unavailableReason(errors.New("sandboxed bash probe: the session has no bash launch path"))
	}
	// The Bash launch path is a Windows path the caller already resolved, so
	// the policy's absolute-path rule is the check; a relative path is a wiring
	// bug, not absence.
	if err := validateWindowsAbsPath(bashPath); err != nil {
		return fmt.Errorf("sandboxed bash probe: bash path %q is not absolute: %w", bashPath, err)
	}
	if rt.gitRoot == "" {
		return unavailableReason(errors.New("sandboxed bash probe: the session has no Git for Windows root"))
	}
	probeDir, err := os.MkdirTemp(s.tmpDir, "bash-probe-")
	if err != nil {
		return fmt.Errorf("sandboxed bash probe: create probe dir: %w", err)
	}
	cause := s.runBashProbeInPolicy(ctx, rt, probeDir, bashPath, d)
	return combineBashProbeCleanup(cause, removeBashProbeDir(probeDir))
}

// runBashProbeInPolicy seals the minimal policy, runs the payloads and releases
// the seal. The seal is held until every launch has completed or setup failed.
func (s *Sandbox) runBashProbeInPolicy(ctx context.Context, rt *mxcRuntime, probeDir, bashPath string, d bashProbeDeps) error {
	policy, err := s.bashProbePolicy(rt, probeDir, d.Resolve)
	if err != nil {
		return err
	}
	policyPath, digest, release, err := d.Seal(rt.files.RunDir, policy)
	if err != nil {
		return fmt.Errorf("sandboxed bash probe: seal policy: %w", err)
	}
	if release == nil {
		return errors.New("sandboxed bash probe: sealed policy has no release")
	}
	helperEnv, err := d.SystemEnv()
	var cause error
	switch {
	case err != nil:
		cause = fmt.Errorf("sandboxed bash probe: %w", err)
	case len(helperEnv) == 0:
		cause = errors.New("sandboxed bash probe: helper environment is empty")
	default:
		cause = s.runBashProbeAttempts(ctx, rt, bashPath, policyPath, digest, helperEnv, d.Launch)
	}
	return combineBashProbeCleanup(cause, release())
}

// bashProbePolicy renders the minimal probe policy from canonical paths: the
// probe directory is the only write grant, the Git root and the volume roots
// the payload needs are read-only, and nothing from the project is writable.
func (s *Sandbox) bashProbePolicy(rt *mxcRuntime, probeDir string, resolve func(string) (string, error)) ([]byte, error) {
	canonicalDir, err := resolveMXCFinalPath("bash probe", probeDir, resolve)
	if err != nil {
		return nil, fmt.Errorf("sandboxed bash probe: %w", err)
	}
	canonicalGit, err := resolveMXCFinalPath("git root", rt.gitRoot, resolve)
	if err != nil {
		return nil, fmt.Errorf("sandboxed bash probe: %w", err)
	}
	volumes, err := resolveMXCFinalPaths("volume root", bashProbeVolumeRoots(canonicalDir, canonicalGit), resolve)
	if err != nil {
		return nil, fmt.Errorf("sandboxed bash probe: %w", err)
	}
	policy, err := buildMXCPolicy(mxcPolicyInput{
		Cwd:       canonicalDir,
		Env:       s.mxcPolicyEnv(nil, nil),
		ReadWrite: []string{canonicalDir},
		ReadOnly:  append([]string{canonicalGit}, volumes...),
	})
	if err != nil {
		return nil, fmt.Errorf("sandboxed bash probe: %w", err)
	}
	return policy, nil
}

// bashProbeVolumeRoots lists the read-only volume roots of the granted paths.
// Windows and MSYS tools resolve their own drive through them, as the wrap
// grants do; they are non-cascading and never writable.
func bashProbeVolumeRoots(paths ...string) []string {
	var roots []string
	for _, path := range paths {
		if root, ok := windowsVolumeRoot(path); ok {
			roots = append(roots, root)
		}
	}
	return roots
}

// runBashProbeAttempts runs the payload and, when the session has a Git root,
// diagnoses a failure with the same sealed policy. Caller cancellation and
// hard launch failures are returned unchanged.
func (s *Sandbox) runBashProbeAttempts(ctx context.Context, rt *mxcRuntime, bashPath, policyPath, digest string, helperEnv []string, launch func(context.Context, *exec.Cmd) error) error {
	attempts := 0
	var result bashProbeResult
	for attempts < bashProbeMaxAttempts {
		attempts++
		// Only the first line is reported, so the capture keeps a bounded
		// prefix; selftestBuffer still accepts every byte, which keeps the
		// helper's stderr draining to EOF instead of wedging the attempt.
		stderr := &selftestBuffer{limit: selftestOutputLimit}
		payload := bashProbePayload(bashPath, []string{bashProbeShellFlag, bashProbeShellExpr}, io.Discard, stderr)
		result = runBashProbeLaunch(ctx, launch, mxcLaunchCommand(rt, payload, policyPath, digest, helperEnv), stderr)
		if result.err != nil || result.timedOut || result.code != bashProbeDLLInitFailed {
			break
		}
	}
	if result.err != nil {
		return result.err
	}
	if !result.timedOut && result.code == 0 {
		return nil
	}
	reason := bashProbeFailure("sandboxed bash probe", result)
	if attempts > 1 {
		reason = fmt.Errorf("%w (after one retry of exit status 0x%08X)", reason, uint32(bashProbeDLLInitFailed))
	}
	return s.bashProbeGitDiagnosis(ctx, rt, policyPath, digest, helperEnv, launch, reason)
}

// bashProbeGitDiagnosis runs Git from the session's Git root inside the same
// sealed policy, so the reported reason says whether only Bash or the whole
// payload chain is broken. It never runs anything outside the sandbox.
func (s *Sandbox) bashProbeGitDiagnosis(ctx context.Context, rt *mxcRuntime, policyPath, digest string, helperEnv []string, launch func(context.Context, *exec.Cmd) error, reason error) error {
	gitPath := filepath.Join(rt.gitRoot, "cmd", "git.exe")
	stderr := &selftestBuffer{limit: selftestOutputLimit}
	payload := bashProbePayload(gitPath, []string{bashProbeGitFlag}, io.Discard, stderr)
	result := runBashProbeLaunch(ctx, launch, mxcLaunchCommand(rt, payload, policyPath, digest, helperEnv), stderr)
	if result.err != nil {
		return result.err
	}
	if !result.timedOut && result.code == 0 {
		return fmt.Errorf("%w (sandboxed %s works, so the Bash launch path is the problem)", reason, gitPath)
	}
	return fmt.Errorf("%w (sandboxed %s also failed: %s)", reason, gitPath, bashProbeFailureText(result))
}

// bashProbePayload builds the payload the helper launches, with no caller
// handles and no working directory of its own: the sealed policy owns the cwd.
func bashProbePayload(path string, args []string, stdout, stderr io.Writer) *exec.Cmd {
	argv := make([]string, 0, 1+len(args))
	argv = append(argv, path)
	argv = append(argv, args...)
	return &exec.Cmd{Path: path, Args: argv, Stdout: stdout, Stderr: stderr}
}

// execBashProbeLaunch runs one prepared helper command under the launch bound.
// The template carries the helper path, its arguments and the fixed helper
// environment; the context kills the helper when the bound expires.
func execBashProbeLaunch(ctx context.Context, template *exec.Cmd) error {
	args := template.Args
	if len(args) > 0 {
		args = args[1:]
	}
	cmd := exec.CommandContext(ctx, template.Path, args...)
	cmd.Dir = template.Dir
	cmd.Env = template.Env
	cmd.Stdin = template.Stdin
	cmd.Stdout = template.Stdout
	cmd.Stderr = template.Stderr
	return cmd.Run()
}

// bashProbeResult is how one sandboxed launch ended. err is a hard failure of
// this host, including caller cancellation; otherwise code is the payload's
// exit status and detail the bounded stderr line.
type bashProbeResult struct {
	code     uint32
	timedOut bool
	detail   string
	err      error
}

// runBashProbeLaunch runs one launch under its own bound and classifies how it
// ended. stderr is the bounded capture of the payload's stderr. Caller
// cancellation is returned as is; an expired bound and a payload that ran and
// exited non-zero are capability failures; a helper that never started stays a
// hard error.
func runBashProbeLaunch(ctx context.Context, launch func(context.Context, *exec.Cmd) error, template *exec.Cmd, stderr *selftestBuffer) bashProbeResult {
	runCtx, cancel := context.WithTimeout(ctx, bashProbeDeadline)
	defer cancel()
	err := launch(runCtx, template)
	if err == nil {
		return bashProbeResult{}
	}
	if ctxErr := ctx.Err(); ctxErr != nil {
		return bashProbeResult{err: ctxErr}
	}
	detail := mxcProbeDetail([]byte(stderr.String()))
	if runCtx.Err() != nil {
		return bashProbeResult{timedOut: true, detail: detail}
	}
	// Production returns *exec.ExitError; the seam only needs the exit status.
	var exited interface{ ExitCode() int }
	if errors.As(err, &exited) {
		return bashProbeResult{code: uint32(exited.ExitCode()), detail: detail}
	}
	return bashProbeResult{err: fmt.Errorf("sandboxed bash probe: helper could not run: %w", err)}
}

// bashProbeFailure labels a payload failure as platform absence and carries a
// bounded reason.
func bashProbeFailure(what string, r bashProbeResult) error {
	return unavailableReason(fmt.Errorf("%s failed: %s", what, bashProbeFailureText(r)))
}

// bashProbeFailureText renders the bounded reason text of a payload failure.
func bashProbeFailureText(r bashProbeResult) string {
	if r.timedOut {
		return "timed out after " + bashProbeDeadline.String()
	}
	if r.detail != "" {
		return fmt.Sprintf("exit status 0x%08X: %s", r.code, r.detail)
	}
	return fmt.Sprintf("exit status 0x%08X", r.code)
}

// removeBashProbeDir removes the probe directory this call created. A leftover
// directory is a hard failure, never absence.
func removeBashProbeDir(probeDir string) error {
	if err := os.RemoveAll(probeDir); err != nil {
		return fmt.Errorf("sandboxed bash probe: remove probe dir: %w", err)
	}
	return nil
}

// combineBashProbeCleanup keeps a probe failure and its cleanup failure. A
// failed cleanup upgrades the result to ErrSandboxCleanup and never reads as
// platform absence.
func combineBashProbeCleanup(cause error, cleanups ...error) error {
	cleanupErr := errors.Join(cleanups...)
	if cleanupErr == nil {
		return cause
	}
	if cause == nil {
		return fmt.Errorf("%w: %w", ErrSandboxCleanup, cleanupErr)
	}
	return &availabilityCleanupError{cause: cause, cleanup: cleanupErr}
}
