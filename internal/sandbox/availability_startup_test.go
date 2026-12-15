package sandbox

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/luispabon/steiner/internal/config"
	"github.com/luispabon/steiner/internal/filelock"
)

const (
	startupTestRoot     = `C:\Users\me\AppData\Local\steiner\mxc`
	startupTestLauncher = `C:\tools\mxc\wxc-exec.exe`
)

// startupTestHeldFile is a fake protected hold of the verified launch files.
type startupTestHeldFile struct{ path string }

func (f *startupTestHeldFile) Path() string { return f.path }
func (f *startupTestHeldFile) Close() error { return nil }

// startupTestCloser is a fake session desktop that counts its closes.
type startupTestCloser struct {
	closes int
	err    error
}

func (c *startupTestCloser) Close() error {
	c.closes++
	return c.err
}

// startupTestHandle stands in for the held tmp dir liveness lock.
type startupTestHandle struct{ released int }

func (h *startupTestHandle) Release() error    { h.released++; return nil }
func (h *startupTestHandle) Unsupported() bool { return false }
func (h *startupTestHandle) Warning() string   { return "" }

// startupTestSweep records one orphan sweep.
type startupTestSweep struct {
	parentDir string
	locksDir  string
	maxAge    time.Duration
}

// startupTestRun drives the startup composition with fake platform steps and
// records their order.
type startupTestRun struct {
	t    *testing.T
	opts WindowsStartupOptions
	deps windowsStartupDeps

	// locksDir is a real temporary directory: the Windows teardown locks a
	// coordination file there, so a nonexistent path would fail it.
	locksDir string

	calls       []string
	names       []string
	tmpDirs     []string
	createLocks []string
	adoptLocks  []string
	avs         []Availability
	closers     []*startupTestCloser
	platform    []AvailabilityOptions
	probed      []*Sandbox
	selfTested  []*Sandbox
	sweeps      []startupTestSweep

	createErr   func(attempt int) error
	checkErr    error
	adoptErr    error
	attachErr   error
	probeErr    error
	selftestErr error
	cleanupErr  error
	validateErr error
	onCheck     func()
	onValidate  func(*Sandbox)
}

func startupTestNew(t *testing.T) *startupTestRun {
	t.Helper()
	root := t.TempDir()
	r := &startupTestRun{t: t, locksDir: t.TempDir()}
	r.opts = WindowsStartupOptions{
		Sandbox:     config.SandboxConfig{Enabled: true, WindowsLauncherPath: startupTestLauncher},
		ProjectRoot: root,
		WorkDir:     root,
		BashPath:    `C:\Program Files\Git\bin\bash.exe`,
		GitRoot:     `C:\Program Files\Git`,
	}
	counter := 0
	r.deps = windowsStartupDeps{
		CacheDir: func() (string, error) { return filepath.Join(root, "cache"), nil },
		RandHex: func() (string, error) {
			counter++
			name := fmt.Sprintf("%016x", counter)
			r.names = append(r.names, name)
			return name, nil
		},
		CheckPlatform: r.checkPlatform,
		CreateTmpDir:  r.createTmpDir,
		AdoptTmpDir:   r.adoptTmpDir,
		RemoveTmpDir:  r.removeTmpDir,
		Attach:        r.attach,
		Cleanup:       r.cleanup,
		ProbeBash:     r.probeBash,
		SelfTest:      r.selfTest,
		SweepOrphans:  r.sweepOrphans,
		Validate:      r.validate,
	}
	return r
}

func (r *startupTestRun) parentDir() string {
	return filepath.Join(r.opts.ProjectRoot, ".steiner", "tmp", "sandbox-tmp")
}

func (r *startupTestRun) checkPlatform(_ context.Context, o AvailabilityOptions) (Availability, error) {
	r.calls = append(r.calls, "check")
	r.platform = append(r.platform, o)
	if r.onCheck != nil {
		r.onCheck()
	}
	if r.checkErr != nil {
		return Availability{}, r.checkErr
	}
	closer := &startupTestCloser{}
	files := mxcLaunchFiles{
		Dir:      startupTestRoot,
		RunDir:   startupTestRoot + `\run\0123456789abcdef`,
		LocksDir: r.locksDir,
		Launcher: &startupTestHeldFile{path: startupTestRoot + `\1.2.0\wxc-exec.exe`},
		Helper:   &startupTestHeldFile{path: startupTestRoot + `\helper\0123456789ab\steiner.exe`},
	}
	av := Availability{rt: &mxcRuntime{
		files:         files,
		desktop:       `WinSta0\steiner-sbx-4242`,
		desktopCloser: closer,
		gitRoot:       r.opts.GitRoot,
		parentPID:     4242,
		parentCreated: 99,
	}}
	r.closers = append(r.closers, closer)
	r.avs = append(r.avs, av)
	return av, nil
}

func (r *startupTestRun) createTmpDir(_ context.Context, tmpDir, locksDir string) (*os.File, filelock.Handle, error) {
	r.calls = append(r.calls, "create")
	r.tmpDirs = append(r.tmpDirs, tmpDir)
	r.createLocks = append(r.createLocks, locksDir)
	if r.createErr != nil {
		if err := r.createErr(len(r.tmpDirs)); err != nil {
			return nil, nil, err
		}
	}
	if err := os.MkdirAll(tmpDir, 0o700); err != nil {
		r.t.Fatalf("create fake sandbox tmp dir: %v", err)
	}
	owner, err := os.Open(tmpDir)
	if err != nil {
		r.t.Fatalf("open fake sandbox tmp dir: %v", err)
	}
	r.t.Cleanup(func() { _ = owner.Close() })
	return owner, &startupTestHandle{}, nil
}

func (r *startupTestRun) adoptTmpDir(sb *Sandbox, owner *os.File, liveness filelock.Handle, locksDir string) error {
	r.calls = append(r.calls, "adopt")
	r.adoptLocks = append(r.adoptLocks, locksDir)
	if r.adoptErr != nil {
		return r.adoptErr
	}
	// Record the ownership the Windows adoption stores, so the later cleanup
	// runs the real teardown over the fake handles.
	sb.tmpLock, sb.tmpLiveness, sb.tmpLocksDir = owner, liveness, locksDir
	return nil
}

func (r *startupTestRun) removeTmpDir(owner *os.File, liveness filelock.Handle, tmpDir, _ string) error {
	r.calls = append(r.calls, "remove")
	if owner != nil {
		_ = owner.Close()
	}
	if liveness != nil {
		_ = liveness.Release()
	}
	return os.RemoveAll(tmpDir)
}

func (r *startupTestRun) attach(sb *Sandbox, av Availability) error {
	r.calls = append(r.calls, "attach")
	if r.attachErr != nil {
		return r.attachErr
	}
	return sb.AttachAvailability(av)
}

func (r *startupTestRun) cleanup(sb *Sandbox) error {
	r.calls = append(r.calls, "cleanup")
	err := sb.Cleanup()
	if r.cleanupErr != nil {
		return r.cleanupErr
	}
	return err
}

func (r *startupTestRun) probeBash(_ context.Context, sb *Sandbox) error {
	r.calls = append(r.calls, "probe")
	r.probed = append(r.probed, sb)
	return r.probeErr
}

func (r *startupTestRun) selfTest(_ context.Context, sb *Sandbox) error {
	r.calls = append(r.calls, "selftest")
	r.selfTested = append(r.selfTested, sb)
	return r.selftestErr
}

func (r *startupTestRun) sweepOrphans(parentDir, locksDir string, maxAge time.Duration) int {
	r.calls = append(r.calls, "sweep")
	r.sweeps = append(r.sweeps, startupTestSweep{parentDir: parentDir, locksDir: locksDir, maxAge: maxAge})
	return 0
}

func (r *startupTestRun) validate(sb *Sandbox, _, _ string) error {
	r.calls = append(r.calls, "validate")
	if r.onValidate != nil {
		r.onValidate(sb)
	}
	return r.validateErr
}

// validateWith replaces the policy preflight with check while keeping it in the
// recorded call order.
func (r *startupTestRun) validateWith(check func(*Sandbox, string, string) error) {
	r.deps.Validate = func(sb *Sandbox, protectedDir, gitRoot string) error {
		r.calls = append(r.calls, "validate")
		return check(sb, protectedDir, gitRoot)
	}
}

func (r *startupTestRun) start() (*Sandbox, error) {
	r.t.Helper()
	return startWindows(r.t.Context(), r.opts, r.deps)
}

func (r *startupTestRun) assertCalls(t *testing.T, want ...string) {
	t.Helper()
	if !slices.Equal(r.calls, want) {
		t.Errorf("startup calls = %v, want %v", r.calls, want)
	}
}

func (r *startupTestRun) assertParentExists(t *testing.T, want bool) {
	t.Helper()
	info, err := os.Lstat(r.parentDir())
	if want {
		if err != nil || !info.IsDir() {
			t.Errorf("sandbox tmp parent missing after startup: %v", err)
		}
		return
	}
	if !os.IsNotExist(err) {
		t.Errorf("sandbox tmp parent exists after startup: %v", err)
	}
}

func (r *startupTestRun) assertTmpDirsGone(t *testing.T) {
	t.Helper()
	for _, tmpDir := range r.tmpDirs {
		if _, err := os.Lstat(tmpDir); !os.IsNotExist(err) {
			t.Errorf("sandbox tmp dir %s survived startup: %v", tmpDir, err)
		}
	}
}

func (r *startupTestRun) assertCloserCloses(t *testing.T, want ...int) {
	t.Helper()
	if len(r.closers) != len(want) {
		t.Fatalf("closers = %d, want %d", len(r.closers), len(want))
	}
	for i, closes := range want {
		if r.closers[i].closes != closes {
			t.Errorf("launch context %d closed %d times, want %d", i, r.closers[i].closes, closes)
		}
	}
}

func TestStartWindowsComposesOrderedStartup(t *testing.T) {
	r := startupTestNew(t)
	r.onCheck = func() {
		r.assertParentExists(t, false)
	}
	sb, err := r.start()
	if err != nil {
		t.Fatalf("start windows sandbox: %v", err)
	}
	r.assertCalls(t, "validate", "check", "create", "adopt", "attach", "probe", "selftest", "sweep")
	if len(r.names) != 1 || len(r.names[0]) != 16 {
		t.Fatalf("tmp dir names = %v, want one 16 hex name", r.names)
	}
	wantTmpDir := filepath.Join(r.parentDir(), r.names[0])
	if len(r.tmpDirs) != 1 || r.tmpDirs[0] != wantTmpDir {
		t.Fatalf("create tmp dirs = %v, want %s", r.tmpDirs, wantTmpDir)
	}
	if sb == nil || sb.TmpDir() != wantTmpDir {
		t.Fatalf("startup sandbox = %v, want tmp dir %s", sb, wantTmpDir)
	}
	wantPlatform := AvailabilityOptions{
		BashPath:           r.opts.BashPath,
		GitRoot:            r.opts.GitRoot,
		LauncherConfigPath: startupTestLauncher,
		ProtectedDir:       filepath.Join(r.opts.ProjectRoot, "cache", "steiner", "mxc"),
	}
	if len(r.platform) != 1 || r.platform[0] != wantPlatform {
		t.Errorf("platform options = %+v, want %+v", r.platform, wantPlatform)
	}
	if r.createLocks[0] != r.locksDir || r.adoptLocks[0] != r.locksDir {
		t.Errorf("tmp lock dirs = create %v, adopt %v; want %s", r.createLocks, r.adoptLocks, r.locksDir)
	}
	if len(r.probed) != 1 || r.probed[0] != sb || len(r.selfTested) != 1 || r.selfTested[0] != sb {
		t.Errorf("probe and self-test sandboxes = %v, %v; want the returned sandbox", r.probed, r.selfTested)
	}
	wantSweep := startupTestSweep{parentDir: r.parentDir(), locksDir: r.locksDir, maxAge: windowsStartupOrphanMaxAge}
	if len(r.sweeps) != 1 || r.sweeps[0] != wantSweep {
		t.Errorf("sweeps = %+v, want %+v", r.sweeps, wantSweep)
	}
	r.assertCloserCloses(t, 0)
	if info, err := os.Stat(wantTmpDir); err != nil || !info.IsDir() {
		t.Errorf("session tmp dir is not a directory: %v", err)
	}
	if err := sb.Cleanup(); err != nil {
		t.Fatalf("cleanup startup sandbox: %v", err)
	}
	if _, err := os.Lstat(wantTmpDir); !os.IsNotExist(err) {
		t.Errorf("cleanup left the session tmp dir: %v", err)
	}
	r.assertCloserCloses(t, 1)
}

func TestStartWindowsValidateOnlyStopsAfterValidation(t *testing.T) {
	r := startupTestNew(t)
	r.opts.ValidateOnly = true
	sb, err := r.start()
	if sb != nil || err != nil {
		t.Fatalf("validate-only startup = (%v, %v), want (nil, nil)", sb, err)
	}
	r.assertCalls(t, "validate")
	r.assertParentExists(t, false)
}

func TestStartWindowsValidationRunsBeforeStaging(t *testing.T) {
	r := startupTestNew(t)
	// The real validation runs here: this host cannot resolve Windows grants, so
	// it must fail before any platform step.
	r.deps.Validate = nil
	sb, err := r.start()
	if sb != nil || err == nil {
		t.Fatalf("invalid configuration startup = (%v, %v), want an error", sb, err)
	}
	if !errors.Is(err, ErrSandboxConfigConflict) {
		t.Errorf("error = %v, want ErrSandboxConfigConflict", err)
	}
	if len(r.calls) != 0 {
		t.Errorf("platform steps ran after a validation failure: %v", r.calls)
	}
	r.assertParentExists(t, false)
}

func TestStartWindowsValidatesExtraWritableRootsBeforePlatform(t *testing.T) {
	base := t.TempDir()
	project := filepath.Join(base, "project")
	if err := os.MkdirAll(project, 0o755); err != nil {
		t.Fatal(err)
	}
	extra := filepath.Join(base, "extra")
	if err := os.MkdirAll(extra, 0o755); err != nil {
		t.Fatal(err)
	}
	want := mustEvalSymlinks(t, extra)
	for _, validateOnly := range []bool{false, true} {
		t.Run(fmt.Sprintf("validate-only=%t", validateOnly), func(t *testing.T) {
			r := startupTestNew(t)
			r.opts.ProjectRoot = project
			r.opts.WorkDir = project
			r.opts.ExtraWritableRoots = []string{extra}
			r.opts.ValidateOnly = validateOnly
			var atValidate []string
			r.onValidate = func(sb *Sandbox) {
				atValidate = append([]string(nil), sb.extraWritableRoots...)
			}
			sb, err := r.start()
			switch {
			case validateOnly:
				if sb != nil || err != nil {
					t.Fatalf("validate-only startup = (%v, %v), want (nil, nil)", sb, err)
				}
			case err != nil:
				t.Fatalf("start windows sandbox: %v", err)
			default:
				if !slices.Equal(sb.extraWritableRoots, []string{want}) {
					t.Errorf("sandbox extra roots = %v, want [%s]", sb.extraWritableRoots, want)
				}
				if cleanupErr := sb.Cleanup(); cleanupErr != nil {
					t.Errorf("cleanup startup sandbox: %v", cleanupErr)
				}
			}
			if !slices.Equal(atValidate, []string{want}) {
				t.Errorf("extra roots at validation = %v, want [%s]", atValidate, want)
			}
		})
	}
}

func TestStartWindowsRejectsInvalidAndBlockedExtraWritableRoots(t *testing.T) {
	base := t.TempDir()
	project := filepath.Join(base, "project")
	if err := os.MkdirAll(project, 0o755); err != nil {
		t.Fatal(err)
	}
	extra := filepath.Join(base, "extra")
	if err := os.MkdirAll(extra, 0o755); err != nil {
		t.Fatal(err)
	}
	tests := []struct {
		name    string
		roots   []string
		blocked []string
		want    string
	}{
		{name: "relative root", roots: []string{"relative/root"}, want: "path is not absolute"},
		{name: "missing root", roots: []string{filepath.Join(base, "missing")}, want: "resolve path"},
		{name: "project overlap", roots: []string{project}, want: "overlaps project root"},
		{name: "blocked absolute overlap", roots: []string{extra}, blocked: []string{extra}, want: "overlaps blocked path"},
		{name: "blocked relative overlap", roots: []string{extra}, blocked: []string{"../extra"}, want: "overlaps blocked path"},
	}
	for _, tc := range tests {
		for _, validateOnly := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/validate-only=%t", tc.name, validateOnly), func(t *testing.T) {
				r := startupTestNew(t)
				r.opts.ProjectRoot = project
				r.opts.WorkDir = project
				r.opts.ExtraWritableRoots = tc.roots
				r.opts.BlockedPaths = tc.blocked
				r.opts.ValidateOnly = validateOnly
				sb, err := r.start()
				if sb != nil || err == nil {
					t.Fatalf("startup = (%v, %v), want a rejection", sb, err)
				}
				if !strings.Contains(err.Error(), tc.want) {
					t.Errorf("error = %v, want substring %q", err, tc.want)
				}
				if len(r.calls) != 0 {
					t.Errorf("platform steps ran after an extra-root rejection: %v", r.calls)
				}
				r.assertParentExists(t, false)
			})
		}
	}
}

func TestStartWindowsScopedExtraRootOverlapRejectedBeforeValidation(t *testing.T) {
	base := t.TempDir()
	mainRepo := filepath.Join(base, "main")
	if err := os.MkdirAll(mainRepo, 0o755); err != nil {
		t.Fatal(err)
	}
	runGitTest(t, mainRepo, "init", "-b", "main")
	project := filepath.Join(base, "project")
	if err := os.MkdirAll(project, 0o755); err != nil {
		t.Fatal(err)
	}
	wt := filepath.Join(project, "wt")
	runGitTest(t, mainRepo, "worktree", "add", "-b", "oneshot/x", wt)
	gitDir := strings.TrimSpace(runGitTest(t, wt, "rev-parse", "--path-format=absolute", "--git-dir"))
	commonDir := strings.TrimSpace(runGitTest(t, wt, "rev-parse", "--path-format=absolute", "--git-common-dir"))
	scope := WriteScope{WorkTree: wt, GitDir: gitDir, CommonDir: commonDir}
	r := startupTestNew(t)
	r.opts.ProjectRoot = project
	r.opts.WorkDir = project
	r.opts.Scope = &scope
	r.opts.ExtraWritableRoots = []string{gitDir}
	sb, err := r.start()
	if sb != nil || err == nil {
		t.Fatalf("startup = (%v, %v), want a scope overlap rejection", sb, err)
	}
	if !strings.Contains(err.Error(), "overlaps git directory") {
		t.Errorf("error = %v, want the scoped git directory overlap", err)
	}
	if len(r.calls) != 0 {
		t.Errorf("platform steps ran after a scope overlap: %v", r.calls)
	}
	r.assertParentExists(t, false)
}

func TestStartWindowsScopeRunsBeforeValidation(t *testing.T) {
	root, scope := scopedFixture(t)
	logs := filepath.Join(scope.CommonDir, "logs")
	if err := os.RemoveAll(logs); err != nil {
		t.Fatalf("remove fixture git logs: %v", err)
	}
	r := startupTestNew(t)
	r.opts.ProjectRoot = root
	r.opts.WorkDir = root
	r.opts.Scope = &scope
	wantWriteRoot := mustEvalSymlinks(t, scope.WorkTree)
	r.onValidate = func(sb *Sandbox) {
		if sb.writeRoot != wantWriteRoot {
			t.Errorf("write root at validation = %q, want %q", sb.writeRoot, wantWriteRoot)
		}
		if sb.scope == nil || sb.scope.CommonDir != mustEvalSymlinks(t, scope.CommonDir) {
			t.Errorf("staged scope at validation = %+v, want canonical common dir", sb.scope)
		}
	}
	if _, err := r.start(); err != nil {
		t.Fatalf("start windows sandbox: %v", err)
	}
	// The scoped refresh revalidates the staged scope after the platform check
	// and before the logs directory is prepared.
	r.assertCalls(t, "validate", "check", "validate", "create", "adopt", "attach", "probe", "selftest", "sweep")
	if !realDirectory(logs) {
		t.Errorf("startup did not prepare %s", logs)
	}
	if _, err := os.Lstat(filepath.Join(root, ".steiner", "plans")); !os.IsNotExist(err) {
		t.Errorf("scoped startup created a plan directory: %v", err)
	}
}

// startupConflictValidate runs the real policy wrapper over a grants function
// that reports the protected-path overlap a conflicting projection produces.
func startupConflictValidate(sb *Sandbox, protectedDir, gitRoot string) error {
	return sb.validateWindowsPolicies(protectedDir, gitRoot, func(bool, string, string) (mxcGrants, error) {
		return mxcGrants{}, errors.New("readwrite path equals or contains the protected directory")
	})
}

func TestStartWindowsPreflightConflictLeavesNoSideEffects(t *testing.T) {
	t.Parallel()
	for _, validateOnly := range []bool{false, true} {
		t.Run(fmt.Sprintf("validate-only=%t", validateOnly), func(t *testing.T) {
			t.Parallel()
			root, scope := scopedFixture(t)
			logs := filepath.Join(scope.CommonDir, "logs")
			if err := os.RemoveAll(logs); err != nil {
				t.Fatalf("remove fixture git logs: %v", err)
			}
			r := startupTestNew(t)
			r.opts.ProjectRoot = root
			r.opts.WorkDir = root
			r.opts.Scope = &scope
			r.opts.ValidateOnly = validateOnly
			r.validateWith(startupConflictValidate)
			sb, err := r.start()
			if sb != nil || !errors.Is(err, ErrSandboxConfigConflict) {
				t.Fatalf("conflicting startup = (%v, %v), want ErrSandboxConfigConflict", sb, err)
			}
			r.assertCalls(t, "validate")
			if _, statErr := os.Lstat(logs); !os.IsNotExist(statErr) {
				t.Errorf("preflight created the scoped git logs directory: %v", statErr)
			}
			r.assertParentExists(t, false)
		})
	}
}

func TestStartWindowsValidateOnlyScopedCreatesNothing(t *testing.T) {
	root, scope := scopedFixture(t)
	logs := filepath.Join(scope.CommonDir, "logs")
	if err := os.RemoveAll(logs); err != nil {
		t.Fatalf("remove fixture git logs: %v", err)
	}
	r := startupTestNew(t)
	r.opts.ProjectRoot = root
	r.opts.WorkDir = root
	r.opts.Scope = &scope
	r.opts.ValidateOnly = true
	wantWriteRoot := mustEvalSymlinks(t, scope.WorkTree)
	r.onValidate = func(sb *Sandbox) {
		if sb.writeRoot != wantWriteRoot {
			t.Errorf("write root at validation = %q, want %q", sb.writeRoot, wantWriteRoot)
		}
	}
	sb, err := r.start()
	if sb != nil || err != nil {
		t.Fatalf("scoped validate-only startup = (%v, %v), want (nil, nil)", sb, err)
	}
	r.assertCalls(t, "validate")
	if _, statErr := os.Lstat(logs); !os.IsNotExist(statErr) {
		t.Errorf("validate-only startup created the scoped git logs directory: %v", statErr)
	}
	r.assertParentExists(t, false)
}

func TestStartWindowsRefreshPrecedesScopeLogs(t *testing.T) {
	root, scope := scopedFixture(t)
	logs := filepath.Join(scope.CommonDir, "logs")
	if err := os.RemoveAll(logs); err != nil {
		t.Fatalf("remove fixture git logs: %v", err)
	}
	r := startupTestNew(t)
	r.opts.ProjectRoot = root
	r.opts.WorkDir = root
	r.opts.Scope = &scope
	validations := 0
	r.validateWith(func(_ *Sandbox, _ string, _ string) error {
		validations++
		if _, statErr := os.Lstat(logs); !os.IsNotExist(statErr) {
			t.Errorf("validation %d ran after the logs directory was prepared: %v", validations, statErr)
		}
		return nil
	})
	if _, err := r.start(); err != nil {
		t.Fatalf("start windows sandbox: %v", err)
	}
	if validations != 2 {
		t.Errorf("validations = %d, want a preflight and a refresh", validations)
	}
	r.assertCalls(t, "validate", "check", "validate", "create", "adopt", "attach", "probe", "selftest", "sweep")
	if !realDirectory(logs) {
		t.Errorf("startup did not prepare %s", logs)
	}
}

func TestStartWindowsRefreshFailureReleasesAvailability(t *testing.T) {
	root, scope := scopedFixture(t)
	logs := filepath.Join(scope.CommonDir, "logs")
	if err := os.RemoveAll(logs); err != nil {
		t.Fatalf("remove fixture git logs: %v", err)
	}
	r := startupTestNew(t)
	r.opts.ProjectRoot = root
	r.opts.WorkDir = root
	r.opts.Scope = &scope
	validations := 0
	r.validateWith(func(*Sandbox, string, string) error {
		validations++
		if validations == 2 {
			return fmt.Errorf("%w: refresh conflict", ErrSandboxConfigConflict)
		}
		return nil
	})
	sb, err := r.start()
	if sb != nil || !errors.Is(err, ErrSandboxConfigConflict) {
		t.Fatalf("refresh failure = (%v, %v), want ErrSandboxConfigConflict", sb, err)
	}
	r.assertCalls(t, "validate", "check", "validate")
	r.assertCloserCloses(t, 1)
	if _, statErr := os.Lstat(logs); !os.IsNotExist(statErr) {
		t.Errorf("failed refresh prepared the scoped git logs directory: %v", statErr)
	}
	r.assertParentExists(t, false)
}

func TestStartWindowsRefreshRejectsScopeChangedAfterPreflight(t *testing.T) {
	root, scope := scopedFixture(t)
	r := startupTestNew(t)
	r.opts.ProjectRoot = root
	r.opts.WorkDir = root
	r.opts.Scope = &scope
	r.onCheck = func() {
		if err := os.WriteFile(filepath.Join(scope.WorkTree, ".git"), []byte("gitdir: /tmp/not-the-gitdir\n"), 0o600); err != nil {
			t.Fatalf("tamper with the worktree pointer: %v", err)
		}
	}
	sb, err := r.start()
	if sb != nil || err == nil {
		t.Fatalf("changed scope startup = (%v, %v), want a hard error", sb, err)
	}
	if !strings.Contains(err.Error(), "worktree .git pointer") {
		t.Errorf("error = %v, want the changed pointer", err)
	}
	r.assertCalls(t, "validate", "check")
	r.assertCloserCloses(t, 1)
	r.assertParentExists(t, false)
}

func TestStartWindowsCollisionRetriesFreshNameAndValidation(t *testing.T) {
	r := startupTestNew(t)
	r.createErr = func(attempt int) error {
		if attempt == 1 {
			return fmt.Errorf("%w: taken", ErrTmpDirExists)
		}
		return nil
	}
	sb, err := r.start()
	if err != nil {
		t.Fatalf("start windows sandbox: %v", err)
	}
	r.assertCalls(t, "validate", "check", "create", "validate", "check", "create", "adopt", "attach", "probe", "selftest", "sweep")
	if len(r.names) != 2 || r.names[0] == r.names[1] {
		t.Fatalf("proposed names = %v, want two fresh names", r.names)
	}
	if r.tmpDirs[0] == r.tmpDirs[1] || r.tmpDirs[1] != filepath.Join(r.parentDir(), r.names[1]) {
		t.Errorf("tmp dirs = %v, want the fresh validated name", r.tmpDirs)
	}
	if _, err := os.Lstat(r.tmpDirs[0]); !os.IsNotExist(err) {
		t.Errorf("colliding tmp dir was created: %v", err)
	}
	r.assertCloserCloses(t, 1, 0)
	if sb == nil || sb.TmpDir() != r.tmpDirs[1] {
		t.Errorf("startup sandbox = %v, want the second tmp dir %s", sb, r.tmpDirs[1])
	}
	if len(r.probed) != 1 || r.probed[0] != sb {
		t.Errorf("probe ran on %v, want the retried sandbox", r.probed)
	}
}

func TestStartWindowsCollisionExhaustsAttempts(t *testing.T) {
	r := startupTestNew(t)
	r.createErr = func(int) error { return ErrTmpDirExists }
	sb, err := r.start()
	if sb != nil || !errors.Is(err, ErrTmpDirExists) {
		t.Fatalf("collision-only startup = (%v, %v), want ErrTmpDirExists", sb, err)
	}
	if len(r.names) != windowsStartupMaxAttempts {
		t.Errorf("attempts = %d, want %d", len(r.names), windowsStartupMaxAttempts)
	}
	r.assertCalls(t,
		"validate", "check", "create",
		"validate", "check", "create",
		"validate", "check", "create")
	closes := make([]int, windowsStartupMaxAttempts)
	for i := range closes {
		closes[i] = 1
	}
	r.assertCloserCloses(t, closes...)
	r.assertTmpDirsGone(t)
}

func TestStartWindowsCleansUpEveryFailure(t *testing.T) {
	probeAbsence := unavailableReason(errors.New("sandboxed bash probe failed: exit status 0xC0000142"))
	cases := []struct {
		name        string
		setup       func(t *testing.T, r *startupTestRun)
		wantCalls   []string
		wantIs      []error
		wantNotIs   []error
		wantContext []string
		wantParent  bool
		wantCloses  []int
	}{
		{
			name: "platform check",
			setup: func(_ *testing.T, r *startupTestRun) {
				r.checkErr = errors.New("launcher --probe could not run")
			},
			wantCalls:   []string{"validate", "check"},
			wantContext: []string{"launcher --probe could not run"},
		},
		{
			name: "tmp parent",
			setup: func(t *testing.T, r *startupTestRun) {
				r.opts.ProjectRoot = filepath.Join(t.TempDir(), "missing-root")
			},
			wantCalls:   []string{"validate", "check"},
			wantContext: []string{"prepare sandbox tmp parent"},
			wantCloses:  []int{1},
		},
		{
			name: "create",
			setup: func(_ *testing.T, r *startupTestRun) {
				r.createErr = func(int) error { return errors.New("disk full") }
			},
			wantCalls:   []string{"validate", "check", "create"},
			wantContext: []string{"disk full"},
			wantParent:  true,
			wantCloses:  []int{1},
		},
		{
			name: "tmp locking unsupported",
			setup: func(_ *testing.T, r *startupTestRun) {
				r.createErr = func(int) error {
					return fmt.Errorf("create locked tmp dir: %w", ErrTmpDirLockUnsupported)
				}
			},
			wantCalls:   []string{"validate", "check", "create"},
			wantIs:      []error{ErrTmpDirLockUnsupported},
			wantNotIs:   []error{ErrTmpDirExists},
			wantContext: []string{"tmp dir locking is unsupported"},
			wantParent:  true,
			wantCloses:  []int{1},
		},
		{
			name: "adopt",
			setup: func(_ *testing.T, r *startupTestRun) {
				r.adoptErr = errors.New("adoption refused")
			},
			wantCalls:   []string{"validate", "check", "create", "adopt", "remove"},
			wantContext: []string{"adoption refused"},
			wantParent:  true,
			wantCloses:  []int{1},
		},
		{
			name: "attach",
			setup: func(_ *testing.T, r *startupTestRun) {
				r.attachErr = errors.New("attach refused")
			},
			wantCalls:   []string{"validate", "check", "create", "adopt", "attach", "cleanup"},
			wantContext: []string{"attach refused"},
			wantParent:  true,
			wantCloses:  []int{1},
		},
		{
			name: "probe",
			setup: func(_ *testing.T, r *startupTestRun) {
				r.probeErr = probeAbsence
			},
			wantCalls:   []string{"validate", "check", "create", "adopt", "attach", "probe", "cleanup"},
			wantIs:      []error{ErrSandboxPlatformUnavailable},
			wantContext: []string{"exit status 0xC0000142"},
			wantParent:  true,
			wantCloses:  []int{1},
		},
		{
			name: "self-test",
			setup: func(_ *testing.T, r *startupTestRun) {
				r.selftestErr = fmt.Errorf("%w: read-only run created the probe", ErrSandboxSelfTest)
			},
			wantCalls:   []string{"validate", "check", "create", "adopt", "attach", "probe", "selftest", "cleanup"},
			wantIs:      []error{ErrSandboxSelfTest},
			wantNotIs:   []error{ErrSandboxPlatformUnavailable},
			wantContext: []string{"read-only run created the probe"},
			wantParent:  true,
			wantCloses:  []int{1},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r := startupTestNew(t)
			tc.setup(t, r)
			sb, err := r.start()
			if sb != nil || err == nil {
				t.Fatalf("failed startup = (%v, %v), want an error", sb, err)
			}
			r.assertCalls(t, tc.wantCalls...)
			r.assertParentExists(t, tc.wantParent)
			r.assertTmpDirsGone(t)
			r.assertCloserCloses(t, tc.wantCloses...)
			for _, want := range tc.wantIs {
				if !errors.Is(err, want) {
					t.Errorf("error = %v, want %v", err, want)
				}
			}
			for _, unwanted := range tc.wantNotIs {
				if errors.Is(err, unwanted) {
					t.Errorf("error = %v, must not be %v", err, unwanted)
				}
			}
			for _, text := range tc.wantContext {
				if !strings.Contains(err.Error(), text) {
					t.Errorf("error %q does not carry %q", err, text)
				}
			}
		})
	}
}

func TestStartWindowsCleanupFailureIsHard(t *testing.T) {
	r := startupTestNew(t)
	r.probeErr = unavailableReason(errors.New("sandboxed bash probe failed: bash is missing"))
	r.cleanupErr = errors.New("remove sandbox tmp dir: access denied")
	sb, err := r.start()
	if sb != nil || err == nil {
		t.Fatalf("failed startup = (%v, %v), want an error", sb, err)
	}
	if !errors.Is(err, ErrSandboxCleanup) {
		t.Fatalf("error = %v, want ErrSandboxCleanup", err)
	}
	if errors.Is(err, ErrSandboxPlatformUnavailable) {
		t.Fatalf("cleanup failure still reports platform absence: %v", err)
	}
	for _, text := range []string{"bash is missing", "remove sandbox tmp dir: access denied"} {
		if !strings.Contains(err.Error(), text) {
			t.Errorf("error %q does not carry %q", err, text)
		}
	}
	r.assertCloserCloses(t, 1)
}

func TestStartWindowsCollisionCleanupFailureIsFinal(t *testing.T) {
	r := startupTestNew(t)
	r.createErr = func(int) error { return ErrTmpDirExists }
	r.deps.CheckPlatform = func(ctx context.Context, o AvailabilityOptions) (Availability, error) {
		av, err := r.checkPlatform(ctx, o)
		if err == nil {
			av.rt.desktopCloser.(*startupTestCloser).err = errors.New("close session desktop: share violation")
		}
		return av, err
	}
	sb, err := r.start()
	if sb != nil || !errors.Is(err, ErrSandboxCleanup) {
		t.Fatalf("collision with a failed release = (%v, %v), want ErrSandboxCleanup", sb, err)
	}
	if len(r.names) != 1 {
		t.Errorf("attempts = %d, want no retry after a failed release", len(r.names))
	}
}

func TestStartWindowsCollisionWithCleanupFailureIsFinal(t *testing.T) {
	r := startupTestNew(t)
	releaseErr := errors.New("release sandbox tmp dir lock: access denied")
	r.createErr = func(int) error {
		return errors.Join(fmt.Errorf("%w: taken", ErrTmpDirExists), ErrSandboxCleanup, releaseErr)
	}
	sb, err := r.start()
	if sb != nil || err == nil {
		t.Fatalf("collision with a cleanup failure = (%v, %v), want a hard error", sb, err)
	}
	for _, want := range []error{ErrTmpDirExists, ErrSandboxCleanup, releaseErr} {
		if !errors.Is(err, want) {
			t.Errorf("error = %v, want %v", err, want)
		}
	}
	if len(r.names) != 1 {
		t.Errorf("attempts = %d, want no retry after a cleanup failure", len(r.names))
	}
	r.assertCloserCloses(t, 1)
}

// TestStartWindowsAdoptionCleanupFailureKeepsBothCauses proves a failed
// pre-adoption release stays a hard cleanup error while keeping the adoption
// failure that triggered it.
func TestStartWindowsAdoptionCleanupFailureKeepsBothCauses(t *testing.T) {
	r := startupTestNew(t)
	adoptErr := errors.New("adoption refused")
	releaseErr := errors.New("release sandbox tmp dir owner: access denied")
	r.adoptErr = adoptErr
	r.deps.RemoveTmpDir = func(*os.File, filelock.Handle, string, string) error {
		r.calls = append(r.calls, "remove")
		return releaseErr
	}
	sb, err := r.start()
	if sb != nil || err == nil {
		t.Fatalf("adoption with a failed release = (%v, %v), want a hard error", sb, err)
	}
	for _, want := range []error{adoptErr, releaseErr, ErrSandboxCleanup} {
		if !errors.Is(err, want) {
			t.Errorf("error = %v, want %v", err, want)
		}
	}
}

func TestStartWindowsOrphanMaxAgeOverride(t *testing.T) {
	r := startupTestNew(t)
	r.opts.OrphanMaxAge = 2 * time.Hour
	if _, err := r.start(); err != nil {
		t.Fatalf("start windows sandbox: %v", err)
	}
	if len(r.sweeps) != 1 || r.sweeps[0].maxAge != 2*time.Hour {
		t.Errorf("sweeps = %+v, want the caller age", r.sweeps)
	}
}

func TestStartWindowsRequiresEveryPlatformStep(t *testing.T) {
	r := startupTestNew(t)
	r.deps.CreateTmpDir = nil
	sb, err := r.start()
	if sb != nil || !errors.Is(err, errWindowsStartupIncompleteDeps) {
		t.Fatalf("incomplete platform startup = (%v, %v), want the wiring error", sb, err)
	}
}

func TestStartWindowsUnsupportedPlatform(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the Windows startup is supported here")
	}
	root := t.TempDir()
	sb, err := StartWindows(t.Context(), WindowsStartupOptions{ProjectRoot: root})
	if sb != nil || err == nil {
		t.Fatalf("startup off Windows = (%v, %v), want a hard error", sb, err)
	}
	if errors.Is(err, ErrSandboxPlatformUnavailable) {
		t.Errorf("unsupported platform reads as absence: %v", err)
	}
	if _, statErr := os.Lstat(filepath.Join(root, ".steiner")); !os.IsNotExist(statErr) {
		t.Errorf("unsupported platform created %s", filepath.Join(root, ".steiner"))
	}
}
