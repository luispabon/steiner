package sandbox

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/luispabon/steiner/internal/config"
)

const (
	bashProbeTestRoot      = `C:\work\proj`
	bashProbeTestGitRoot   = `C:\Program Files\Git`
	bashProbeTestLauncher  = `C:\Users\me\AppData\Local\steiner\mxc\1.2.0\wxc-exec.exe`
	bashProbeTestHelper    = `C:\Users\me\AppData\Local\steiner\mxc\helper\0123456789ab\steiner.exe`
	bashProbeTestLaunchDir = `C:\Users\me\AppData\Local\steiner\mxc`
	bashProbeTestRunDir    = `C:\Users\me\AppData\Local\steiner\mxc\run\0123456789abcdef`
	bashProbeTestSealPath  = bashProbeTestRunDir + `\fedcba9876543210.json`
	bashProbeTestBash      = bashProbeTestGitRoot + `\usr\bin\bash.exe`
	bashProbeTestVolume    = `C:\`
	bashProbeTestProbeRoot = `C:\probe`
	bashProbeTestDesktop   = `WinSta0\steiner-sbx-1234`
)

var bashProbeTestSealDigest = strings.Repeat("ab", 32)

// bashProbeTestSandbox is an attached runtime over a real session tmp dir.
func bashProbeTestSandbox(t *testing.T) *Sandbox {
	t.Helper()
	root := t.TempDir()
	tmpDir := filepath.Join(root, "tmp")
	if err := os.Mkdir(tmpDir, 0o700); err != nil {
		t.Fatalf("create session tmp dir: %v", err)
	}
	return &Sandbox{
		cfg:       config.SandboxConfig{Enabled: true},
		root:      root,
		writeRoot: root,
		workDir:   root,
		userHome:  root,
		tmpDir:    tmpDir,
		envPolicy: newEnvPolicy(false, nil),
		mxc: &mxcRuntime{
			files: mxcLaunchFiles{
				Dir:      bashProbeTestLaunchDir,
				RunDir:   bashProbeTestRunDir,
				Launcher: bashProbeTestHeldFile{path: bashProbeTestLauncher},
				Helper:   bashProbeTestHeldFile{path: bashProbeTestHelper},
			},
			desktop:       bashProbeTestDesktop,
			gitRoot:       bashProbeTestGitRoot,
			parentPID:     4242,
			parentCreated: 9876543210,
		},
	}
}

type bashProbeTestHeldFile struct{ path string }

func (f bashProbeTestHeldFile) Path() string { return f.path }
func (f bashProbeTestHeldFile) Close() error { return nil }

// bashProbeTestLaunch is one scripted launch result. code is the payload's exit
// status, stderr its captured stderr line, err a launch failure and before runs
// first, so a test can cancel the caller context mid-launch.
type bashProbeTestLaunch struct {
	code         int
	stderr       string
	err          error
	before       func()
	waitDeadline bool
}

// bashProbeTestDeps is the injected seam: no helper, resolver or filesystem
// outside the session tmp dir is touched.
type bashProbeTestDeps struct {
	probePrefix string
	resolveErr  error

	sealCalls  int
	sealRunDir string
	sealPolicy []byte
	sealErr    error
	sealPath   string
	sealDigest string

	releaseCalls  int
	releaseErr    error
	releasedEarly bool

	systemEnv    []string
	systemEnvErr error

	results    []bashProbeTestLaunch
	launches   []*exec.Cmd
	deadlines  []time.Duration
	incomplete bool
}

func bashProbeTestDepsFor(s *Sandbox) *bashProbeTestDeps {
	return &bashProbeTestDeps{
		probePrefix: s.tmpDir,
		sealPath:    bashProbeTestSealPath,
		sealDigest:  bashProbeTestSealDigest,
		systemEnv: []string{
			`SystemRoot=C:\Windows`,
			`ComSpec=C:\Windows\System32\cmd.exe`,
		},
	}
}

func (d *bashProbeTestDeps) deps() bashProbeDeps {
	seam := bashProbeDeps{
		Resolve:   d.resolve,
		Seal:      d.seal,
		SystemEnv: d.systemEnvFn,
		Launch:    d.launch,
	}
	if d.incomplete {
		seam.Resolve = nil
	}
	return seam
}

func (d *bashProbeTestDeps) resolve(path string) (string, error) {
	if d.resolveErr != nil {
		return "", d.resolveErr
	}
	prefix := d.probePrefix + string(filepath.Separator)
	if strings.HasPrefix(path, prefix) {
		return bashProbeTestProbeRoot + `\` + strings.TrimPrefix(path, prefix), nil
	}
	return cleanWindowsPath(path), nil
}

func (d *bashProbeTestDeps) seal(runDir string, policy []byte) (string, string, func() error, error) {
	d.sealCalls++
	d.sealRunDir = runDir
	d.sealPolicy = append([]byte(nil), policy...)
	if d.sealErr != nil {
		return "", "", nil, d.sealErr
	}
	return d.sealPath, d.sealDigest, func() error {
		d.releaseCalls++
		return d.releaseErr
	}, nil
}

func (d *bashProbeTestDeps) systemEnvFn() ([]string, error) {
	if d.systemEnvErr != nil {
		return nil, d.systemEnvErr
	}
	return d.systemEnv, nil
}

func (d *bashProbeTestDeps) launch(ctx context.Context, template *exec.Cmd) error {
	d.launches = append(d.launches, template)
	if deadline, ok := ctx.Deadline(); ok {
		d.deadlines = append(d.deadlines, time.Until(deadline))
	} else {
		d.deadlines = append(d.deadlines, 0)
	}
	if d.releaseCalls > 0 {
		d.releasedEarly = true
	}
	if len(d.results) == 0 {
		return nil
	}
	result := d.results[0]
	d.results = d.results[1:]
	if result.before != nil {
		result.before()
	}
	if result.waitDeadline {
		<-ctx.Done()
	}
	if result.err != nil {
		return result.err
	}
	if result.code != 0 {
		if result.stderr != "" {
			_, _ = io.WriteString(template.Stderr, result.stderr)
		}
		return bashProbeTestExitError{code: result.code}
	}
	return nil
}

type bashProbeTestExitError struct{ code int }

func (e bashProbeTestExitError) Error() string { return fmt.Sprintf("exit status %d", e.code) }
func (e bashProbeTestExitError) ExitCode() int { return e.code }

// bashProbeTestLaunchArgs parses one recorded helper command with the
// production grammar and returns its structured arguments.
func bashProbeTestLaunchArgs(t *testing.T, cmd *exec.Cmd) launchArgs {
	t.Helper()
	if len(cmd.Args) < 2 || cmd.Args[1] != mxcHelperCommand {
		t.Fatalf("helper args = %q, want the %q command", cmd.Args, mxcHelperCommand)
	}
	args, err := parseLaunchArgs(cmd.Args[2:])
	if err != nil {
		t.Fatalf("parseLaunchArgs(%q): %v", cmd.Args[2:], err)
	}
	return args
}

func bashProbeTestAssertTmpEmpty(t *testing.T, s *Sandbox) {
	t.Helper()
	entries, err := os.ReadDir(s.tmpDir)
	if err != nil {
		t.Fatalf("read session tmp dir: %v", err)
	}
	if len(entries) != 0 {
		t.Errorf("session tmp dir entries = %v, want none", entries)
	}
}

// bashProbeTestOversizedStderr is one stderr line far beyond the capture bound,
// followed by a marker line, so a test can see whether anything past the bound
// reaches the startup reason.
func bashProbeTestOversizedStderr() string {
	return strings.Repeat("E", 4*selftestOutputLimit) + "TAIL\npast the capture bound\n"
}

// bashProbeTestAssertBoundedDetail checks that an oversized capture is reported
// as one bounded first-line prefix.
func bashProbeTestAssertBoundedDetail(t *testing.T, err error) {
	t.Helper()
	text := err.Error()
	if !strings.Contains(text, strings.Repeat("E", mxcProbeDetailLimit)+"...") {
		t.Error("error does not carry the bounded first-line prefix")
	}
	if strings.Contains(text, strings.Repeat("E", mxcProbeDetailLimit+1)) {
		t.Errorf("error carries more than %d captured characters", mxcProbeDetailLimit)
	}
	for _, absent := range []string{"TAIL", "past the capture bound"} {
		if strings.Contains(text, absent) {
			t.Errorf("error carries %q, output past the capture bound", absent)
		}
	}
}

func TestBashProbePolicyIsMinimalAndCanonical(t *testing.T) {
	s := bashProbeTestSandbox(t)
	d := bashProbeTestDepsFor(s)
	if err := s.probeBashWith(context.Background(), bashProbeTestBash, d.deps()); err != nil {
		t.Fatalf("probeBashWith() error = %v", err)
	}
	if d.sealCalls != 1 {
		t.Fatalf("seal calls = %d, want 1", d.sealCalls)
	}
	if d.sealRunDir != bashProbeTestRunDir {
		t.Errorf("seal run dir = %q, want %q", d.sealRunDir, bashProbeTestRunDir)
	}
	var policy mxcPolicy
	if err := json.Unmarshal(d.sealPolicy, &policy); err != nil {
		t.Fatalf("decode sealed policy: %v", err)
	}
	probeDir := policy.Process.Cwd
	if !strings.HasPrefix(probeDir, bashProbeTestProbeRoot+`\bash-probe-`) {
		t.Fatalf("policy cwd = %q, want the canonical probe directory", probeDir)
	}
	if !slices.Equal(policy.Filesystem.ReadWrite, []string{probeDir}) {
		t.Errorf("readwrite paths = %v, want only the probe directory", policy.Filesystem.ReadWrite)
	}
	wantReadOnly := dedupeWindowsPaths([]string{bashProbeTestGitRoot, bashProbeTestVolume})
	if !slices.Equal(policy.Filesystem.ReadOnly, wantReadOnly) {
		t.Errorf("readonly paths = %v, want %v", policy.Filesystem.ReadOnly, wantReadOnly)
	}
	for _, path := range append(append([]string{}, policy.Filesystem.ReadWrite...), policy.Filesystem.ReadOnly...) {
		key := windowsPathKey(path)
		if key == windowsPathKey(bashProbeTestRoot) || key == windowsPathKey(s.tmpDir) {
			t.Errorf("policy grants %q, which is the project root or the whole session tmp dir", path)
		}
	}
	if policy.Process.InheritDefaultEnv {
		t.Error("policy inherits the default environment, want an explicit environment")
	}
	if len(policy.Process.Env) == 0 {
		t.Error("policy environment is empty")
	}
	if policy.Containment != mxcPolicyContainment {
		t.Errorf("containment = %q, want %q", policy.Containment, mxcPolicyContainment)
	}
	if d.releaseCalls != 1 {
		t.Errorf("seal releases = %d, want 1", d.releaseCalls)
	}
	bashProbeTestAssertTmpEmpty(t, s)
}

func TestBashProbeCommandChain(t *testing.T) {
	s := bashProbeTestSandbox(t)
	d := bashProbeTestDepsFor(s)
	if err := s.probeBashWith(context.Background(), bashProbeTestBash, d.deps()); err != nil {
		t.Fatalf("probeBashWith() error = %v", err)
	}
	if len(d.launches) != 1 {
		t.Fatalf("launches = %d, want 1", len(d.launches))
	}
	cmd := d.launches[0]
	if cmd.Path != bashProbeTestHelper {
		t.Errorf("launched %q, want the helper %q", cmd.Path, bashProbeTestHelper)
	}
	if cmd.Dir != bashProbeTestLaunchDir {
		t.Errorf("helper dir = %q, want %q", cmd.Dir, bashProbeTestLaunchDir)
	}
	if !slices.Equal(cmd.Env, d.systemEnv) {
		t.Errorf("helper env = %v, want the fixed system env %v", cmd.Env, d.systemEnv)
	}
	args := bashProbeTestLaunchArgs(t, cmd)
	if args.PolicySHA256 != d.sealDigest {
		t.Errorf("policy digest = %q, want %q", args.PolicySHA256, d.sealDigest)
	}
	wantPrefix := []string{bashProbeTestLauncher, d.sealPath, launchSeparator}
	if len(args.Argv) < len(wantPrefix) || !slices.Equal(args.Argv[:len(wantPrefix)], wantPrefix) {
		t.Errorf("launcher argv = %v, want prefix %v", args.Argv, wantPrefix)
	}
	wantPayload := []string{bashProbeTestBash, bashProbeShellFlag, bashProbeShellExpr}
	if !slices.Equal(args.Argv[len(wantPrefix):], wantPayload) {
		t.Errorf("payload = %v, want %v", args.Argv[len(wantPrefix):], wantPayload)
	}
	if d.deadlines[0] <= 0 || d.deadlines[0] > bashProbeDeadline {
		t.Errorf("launch bound = %s, want (0, %s]", d.deadlines[0], bashProbeDeadline)
	}
	if d.releasedEarly {
		t.Error("seal released before the launch completed")
	}
	if d.releaseCalls != 1 {
		t.Errorf("seal releases = %d, want 1", d.releaseCalls)
	}
}

func TestBashProbeRetriesDLLInitFailureOnce(t *testing.T) {
	s := bashProbeTestSandbox(t)
	d := bashProbeTestDepsFor(s)
	d.results = []bashProbeTestLaunch{{code: bashProbeDLLInitFailed}}
	if err := s.probeBashWith(context.Background(), bashProbeTestBash, d.deps()); err != nil {
		t.Fatalf("probeBashWith() error = %v", err)
	}
	if len(d.launches) != 2 {
		t.Fatalf("launches = %d, want 2 (one retry)", len(d.launches))
	}
	for i, cmd := range d.launches {
		if cmd.Path != bashProbeTestHelper {
			t.Errorf("launch %d executed %q, want the helper", i, cmd.Path)
		}
		if d.deadlines[i] <= 0 || d.deadlines[i] > bashProbeDeadline {
			t.Errorf("launch %d bound = %s, want (0, %s]", i, d.deadlines[i], bashProbeDeadline)
		}
	}
	if d.releaseCalls != 1 {
		t.Errorf("seal releases = %d, want 1", d.releaseCalls)
	}
	bashProbeTestAssertTmpEmpty(t, s)
}

func TestBashProbeSecondDLLInitFailureIsFinal(t *testing.T) {
	s := bashProbeTestSandbox(t)
	d := bashProbeTestDepsFor(s)
	d.results = []bashProbeTestLaunch{{code: bashProbeDLLInitFailed}, {code: bashProbeDLLInitFailed}}
	err := s.probeBashWith(context.Background(), bashProbeTestBash, d.deps())
	if !errors.Is(err, ErrSandboxPlatformUnavailable) {
		t.Fatalf("error = %v, want platform absence", err)
	}
	if !strings.Contains(err.Error(), "after one retry") {
		t.Errorf("error = %v, want the retry named", err)
	}
	if len(d.launches) != 3 {
		t.Fatalf("launches = %d, want two bash attempts and one Git diagnosis", len(d.launches))
	}
	gitArgs := bashProbeTestLaunchArgs(t, d.launches[2])
	if tail := gitArgs.Argv[len(gitArgs.Argv)-1]; tail != bashProbeGitFlag {
		t.Errorf("diagnosis payload = %v, want %q", gitArgs.Argv, bashProbeGitFlag)
	}
}

func TestBashProbeOtherExitStatusIsNotRetried(t *testing.T) {
	s := bashProbeTestSandbox(t)
	d := bashProbeTestDepsFor(s)
	d.results = []bashProbeTestLaunch{{code: 5, stderr: "boom\n0xC0000142\nignored"}}
	err := s.probeBashWith(context.Background(), bashProbeTestBash, d.deps())
	if !errors.Is(err, ErrSandboxPlatformUnavailable) {
		t.Fatalf("error = %v, want platform absence", err)
	}
	for _, want := range []string{"0x00000005", "boom", "works", "git.exe"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error = %v, want it to contain %q", err, want)
		}
	}
	if strings.Contains(err.Error(), "ignored") {
		t.Errorf("error = %v, want only the first stderr line", err)
	}
	if len(d.launches) != 2 {
		t.Fatalf("launches = %d, want one bash attempt and one Git diagnosis", len(d.launches))
	}
	gitArgs := bashProbeTestLaunchArgs(t, d.launches[1])
	wantGit := filepath.Join(bashProbeTestGitRoot, "cmd", "git.exe")
	if !slices.Equal(gitArgs.Argv[3:], []string{wantGit, bashProbeGitFlag}) {
		t.Errorf("diagnosis payload = %v, want [%s %s]", gitArgs.Argv[3:], wantGit, bashProbeGitFlag)
	}
	if d.launches[1].Path != bashProbeTestHelper {
		t.Errorf("diagnosis executed %q, want the helper", d.launches[1].Path)
	}
	if d.releasedEarly {
		t.Error("seal released before the diagnosis completed")
	}
	if d.releaseCalls != 1 {
		t.Errorf("seal releases = %d, want 1", d.releaseCalls)
	}
}

func TestBashProbeLaunchBoundsAndDrainsStderr(t *testing.T) {
	output := bashProbeTestOversizedStderr()
	stderr := &selftestBuffer{limit: selftestOutputLimit}
	cmd := bashProbePayload(bashProbeTestBash, []string{bashProbeShellFlag, bashProbeShellExpr}, io.Discard, stderr)
	var written int
	launch := func(context.Context, *exec.Cmd) error {
		n, err := io.WriteString(stderr, output)
		if err != nil {
			t.Errorf("write payload stderr: %v", err)
		}
		written = n
		return bashProbeTestExitError{code: 5}
	}
	result := runBashProbeLaunch(context.Background(), launch, cmd, stderr)
	if written != len(output) {
		t.Fatalf("capture accepted %d of %d bytes, want every byte so the stream drains", written, len(output))
	}
	if result.err != nil || result.timedOut || result.code != 5 {
		t.Fatalf("result = %+v, want exit status 5", result)
	}
	if want := strings.Repeat("E", mxcProbeDetailLimit) + "..."; result.detail != want {
		t.Errorf("detail = %d bytes, want the %d-byte bounded first-line prefix", len(result.detail), len(want))
	}
}

func TestBashProbeBashStderrIsBounded(t *testing.T) {
	s := bashProbeTestSandbox(t)
	d := bashProbeTestDepsFor(s)
	d.results = []bashProbeTestLaunch{{code: 5, stderr: bashProbeTestOversizedStderr()}}
	err := s.probeBashWith(context.Background(), bashProbeTestBash, d.deps())
	if !errors.Is(err, ErrSandboxPlatformUnavailable) {
		t.Fatalf("error = %v, want platform absence", err)
	}
	bashProbeTestAssertBoundedDetail(t, err)
	if len(d.launches) != 2 {
		t.Fatalf("launches = %d, want one bash attempt and one Git diagnosis", len(d.launches))
	}
}

func TestBashProbeGitDiagnosisUsesSamePolicy(t *testing.T) {
	s := bashProbeTestSandbox(t)
	d := bashProbeTestDepsFor(s)
	d.results = []bashProbeTestLaunch{{code: 7}, {code: 1, stderr: "fatal: nope\n"}}
	err := s.probeBashWith(context.Background(), bashProbeTestBash, d.deps())
	if !errors.Is(err, ErrSandboxPlatformUnavailable) {
		t.Fatalf("error = %v, want platform absence", err)
	}
	for _, want := range []string{"0x00000007", "also failed", "0x00000001", "fatal: nope"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error = %v, want it to contain %q", err, want)
		}
	}
	if len(d.launches) != 2 {
		t.Fatalf("launches = %d, want two", len(d.launches))
	}
	bashArgs := bashProbeTestLaunchArgs(t, d.launches[0])
	gitArgs := bashProbeTestLaunchArgs(t, d.launches[1])
	if bashArgs.Argv[1] != gitArgs.Argv[1] || bashArgs.PolicySHA256 != gitArgs.PolicySHA256 {
		t.Errorf("diagnosis policy = %q/%q, want the sealed policy %q/%q", gitArgs.Argv[1], gitArgs.PolicySHA256, bashArgs.Argv[1], bashArgs.PolicySHA256)
	}
	if d.sealCalls != 1 {
		t.Errorf("seal calls = %d, want the diagnosis to reuse the seal", d.sealCalls)
	}
	if d.releaseCalls != 1 {
		t.Errorf("seal releases = %d, want 1", d.releaseCalls)
	}
	bashProbeTestAssertTmpEmpty(t, s)
}

func TestBashProbeGitDiagnosisStderrIsBounded(t *testing.T) {
	s := bashProbeTestSandbox(t)
	d := bashProbeTestDepsFor(s)
	d.results = []bashProbeTestLaunch{{code: 7}, {code: 1, stderr: bashProbeTestOversizedStderr()}}
	err := s.probeBashWith(context.Background(), bashProbeTestBash, d.deps())
	if !errors.Is(err, ErrSandboxPlatformUnavailable) {
		t.Fatalf("error = %v, want platform absence", err)
	}
	bashProbeTestAssertBoundedDetail(t, err)
	if !strings.Contains(err.Error(), "also failed") {
		t.Errorf("error = %v, want the diagnosis failure named", err)
	}
}

func TestBashProbeMissingCapabilityInputsIsAbsence(t *testing.T) {
	tests := []struct {
		name     string
		bashPath string
		setup    func(*Sandbox)
		want     string
	}{
		{name: "no bash launch path", want: "no bash launch path"},
		{
			name:     "no git root",
			bashPath: bashProbeTestBash,
			setup:    func(s *Sandbox) { s.mxc.gitRoot = "" },
			want:     "no Git for Windows root",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := bashProbeTestSandbox(t)
			if tt.setup != nil {
				tt.setup(s)
			}
			d := bashProbeTestDepsFor(s)
			err := s.probeBashWith(context.Background(), tt.bashPath, d.deps())
			if !errors.Is(err, ErrSandboxPlatformUnavailable) {
				t.Fatalf("error = %v, want platform absence", err)
			}
			if !strings.Contains(err.Error(), tt.want) {
				t.Errorf("error = %v, want it to contain %q", err, tt.want)
			}
			if d.sealCalls != 0 || len(d.launches) != 0 {
				t.Errorf("seal calls = %d, launches = %d, want no sandboxed work", d.sealCalls, len(d.launches))
			}
			bashProbeTestAssertTmpEmpty(t, s)
		})
	}
}

func TestBashProbeHardErrorsPrecedeAbsence(t *testing.T) {
	tests := []struct {
		name        string
		bashPath    string
		setup       func(t *testing.T, s *Sandbox, d *bashProbeTestDeps)
		wantErr     error
		wantText    string
		wantSeals   int
		wantRelease int
	}{
		{
			name:    "no attached runtime",
			setup:   func(_ *testing.T, s *Sandbox, _ *bashProbeTestDeps) { s.mxc = nil },
			wantErr: errMXCRuntimeMissing,
		},
		{
			name:     "disabled sandbox",
			bashPath: bashProbeTestBash,
			setup: func(_ *testing.T, s *Sandbox, _ *bashProbeTestDeps) {
				s.cfg.Enabled = false
			},
			wantText: "sandbox is disabled",
		},
		{
			name:     "tmp dir not owned",
			bashPath: bashProbeTestBash,
			setup: func(t *testing.T, s *Sandbox, _ *bashProbeTestDeps) {
				path := filepath.Join(s.root, "not-a-dir")
				if err := os.WriteFile(path, nil, 0o600); err != nil {
					t.Fatalf("create tmp dir impostor: %v", err)
				}
				s.tmpDir = path
			},
			wantErr: errTmpDirNotOwned,
		},
		{
			name:     "relative bash path",
			bashPath: "bash.exe",
			setup:    func(*testing.T, *Sandbox, *bashProbeTestDeps) {},
			wantText: "not absolute",
		},
		{
			name:     "incomplete deps",
			bashPath: bashProbeTestBash,
			setup: func(_ *testing.T, _ *Sandbox, d *bashProbeTestDeps) {
				d.incomplete = true
			},
			wantErr: errBashProbeIncompleteDeps,
		},
		{
			name:     "policy resolution fails",
			bashPath: bashProbeTestBash,
			setup: func(_ *testing.T, _ *Sandbox, d *bashProbeTestDeps) {
				d.resolveErr = errors.New("resolve failed")
			},
			wantText: "resolve failed",
		},
		{
			name:     "seal fails",
			bashPath: bashProbeTestBash,
			setup: func(_ *testing.T, _ *Sandbox, d *bashProbeTestDeps) {
				d.sealErr = errors.New("seal failed")
			},
			wantText:    "seal policy: seal failed",
			wantSeals:   1,
			wantRelease: 0,
		},
		{
			name:     "system environment fails",
			bashPath: bashProbeTestBash,
			setup: func(_ *testing.T, _ *Sandbox, d *bashProbeTestDeps) {
				d.systemEnvErr = errors.New("system env failed")
			},
			wantText:    "system env failed",
			wantSeals:   1,
			wantRelease: 1,
		},
		{
			name:     "helper environment empty",
			bashPath: bashProbeTestBash,
			setup: func(_ *testing.T, _ *Sandbox, d *bashProbeTestDeps) {
				d.systemEnv = nil
			},
			wantText:    "helper environment is empty",
			wantSeals:   1,
			wantRelease: 1,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := bashProbeTestSandbox(t)
			d := bashProbeTestDepsFor(s)
			if tt.setup != nil {
				tt.setup(t, s, d)
			}
			err := s.probeBashWith(context.Background(), tt.bashPath, d.deps())
			if err == nil {
				t.Fatal("probeBashWith() error = nil, want a hard failure")
			}
			if errors.Is(err, ErrSandboxPlatformUnavailable) {
				t.Fatalf("error = %v, want a hard failure, not platform absence", err)
			}
			if tt.wantErr != nil && !errors.Is(err, tt.wantErr) {
				t.Errorf("error = %v, want %v", err, tt.wantErr)
			}
			if tt.wantText != "" && !strings.Contains(err.Error(), tt.wantText) {
				t.Errorf("error = %v, want it to contain %q", err, tt.wantText)
			}
			if len(d.launches) != 0 {
				t.Errorf("launches = %d, want none before the failure", len(d.launches))
			}
			if d.sealCalls != tt.wantSeals {
				t.Errorf("seal calls = %d, want %d", d.sealCalls, tt.wantSeals)
			}
			if d.releaseCalls != tt.wantRelease {
				t.Errorf("seal releases = %d, want %d", d.releaseCalls, tt.wantRelease)
			}
		})
	}
}

func TestBashProbeCancelledByCaller(t *testing.T) {
	t.Run("before start", func(t *testing.T) {
		s := bashProbeTestSandbox(t)
		d := bashProbeTestDepsFor(s)
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		err := s.probeBashWith(ctx, bashProbeTestBash, d.deps())
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("error = %v, want context.Canceled", err)
		}
		if errors.Is(err, ErrSandboxPlatformUnavailable) {
			t.Fatalf("error = %v, want cancellation unchanged", err)
		}
		if d.sealCalls != 0 || len(d.launches) != 0 {
			t.Errorf("seal calls = %d, launches = %d, want no sandboxed work", d.sealCalls, len(d.launches))
		}
	})
	t.Run("during launch", func(t *testing.T) {
		s := bashProbeTestSandbox(t)
		d := bashProbeTestDepsFor(s)
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		d.results = []bashProbeTestLaunch{{err: errors.New("helper killed"), before: cancel}}
		err := s.probeBashWith(ctx, bashProbeTestBash, d.deps())
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("error = %v, want context.Canceled", err)
		}
		if errors.Is(err, ErrSandboxPlatformUnavailable) {
			t.Fatalf("error = %v, want cancellation unchanged", err)
		}
		if len(d.launches) != 1 {
			t.Errorf("launches = %d, want no retry and no diagnosis", len(d.launches))
		}
		if d.releaseCalls != 1 {
			t.Errorf("seal releases = %d, want 1", d.releaseCalls)
		}
		bashProbeTestAssertTmpEmpty(t, s)
	})
}

func TestBashProbeTimeoutIsAbsence(t *testing.T) {
	saved := bashProbeDeadline
	bashProbeDeadline = 20 * time.Millisecond
	t.Cleanup(func() { bashProbeDeadline = saved })
	s := bashProbeTestSandbox(t)
	d := bashProbeTestDepsFor(s)
	d.results = []bashProbeTestLaunch{{err: context.DeadlineExceeded, waitDeadline: true}}
	err := s.probeBashWith(context.Background(), bashProbeTestBash, d.deps())
	if !errors.Is(err, ErrSandboxPlatformUnavailable) {
		t.Fatalf("error = %v, want platform absence", err)
	}
	if !strings.Contains(err.Error(), "timed out") {
		t.Errorf("error = %v, want the timeout named", err)
	}
	if len(d.launches) != 2 {
		t.Errorf("launches = %d, want one bash attempt and one Git diagnosis", len(d.launches))
	}
}

func TestBashProbeGitDiagnosisTimeoutIsFailure(t *testing.T) {
	saved := bashProbeDeadline
	bashProbeDeadline = 20 * time.Millisecond
	t.Cleanup(func() { bashProbeDeadline = saved })
	s := bashProbeTestSandbox(t)
	d := bashProbeTestDepsFor(s)
	d.results = []bashProbeTestLaunch{
		{code: 12},
		{err: context.DeadlineExceeded, waitDeadline: true},
	}
	err := s.probeBashWith(context.Background(), bashProbeTestBash, d.deps())
	if !errors.Is(err, ErrSandboxPlatformUnavailable) {
		t.Fatalf("error = %v, want platform absence", err)
	}
	if strings.Contains(err.Error(), "works") {
		t.Errorf("error = %v, want a timed-out diagnosis reported as a failure", err)
	}
	if !strings.Contains(err.Error(), "also failed: timed out") {
		t.Errorf("error = %v, want the diagnosis timeout named", err)
	}
}

func TestBashProbeCleanupFailureIsHard(t *testing.T) {
	tests := []struct {
		name    string
		results []bashProbeTestLaunch
	}{
		{name: "after success"},
		{name: "after absence", results: []bashProbeTestLaunch{{code: 3}}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := bashProbeTestSandbox(t)
			d := bashProbeTestDepsFor(s)
			d.results = tt.results
			d.releaseErr = errors.New("release failed")
			err := s.probeBashWith(context.Background(), bashProbeTestBash, d.deps())
			if !errors.Is(err, ErrSandboxCleanup) {
				t.Fatalf("error = %v, want ErrSandboxCleanup", err)
			}
			if errors.Is(err, ErrSandboxPlatformUnavailable) {
				t.Fatalf("error = %v, want a hard failure, not platform absence", err)
			}
			if !strings.Contains(err.Error(), "release failed") {
				t.Errorf("error = %v, want the release failure", err)
			}
			if d.releaseCalls != 1 {
				t.Errorf("seal releases = %d, want 1", d.releaseCalls)
			}
			bashProbeTestAssertTmpEmpty(t, s)
		})
	}
}
