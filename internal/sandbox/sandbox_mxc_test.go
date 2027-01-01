package sandbox

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/luispabon/steiner/internal/config"
)

const (
	mxcWrapTestRoot         = `C:\work\proj`
	mxcWrapTestWorkTree     = `C:\work\proj\.steiner\worktrees\wt`
	mxcWrapTestGitDir       = `C:\work\proj\.git\worktrees\wt`
	mxcWrapTestCommonDir    = `C:\work\proj\.git`
	mxcWrapTestGitRoot      = `C:\Program Files\Git`
	mxcWrapTestTmpDir       = `C:\work\proj\.steiner\tmp\sandbox-tmp\0123456789abcdef`
	mxcWrapTestHomeDir      = `C:\work\proj\.steiner\home`
	mxcWrapTestPrivateCache = `C:\work\proj\.steiner\home\cache`
	mxcWrapTestProtectedDir = `C:\Users\me\AppData\Local\steiner\mxc`
	mxcWrapTestRunDir       = `C:\Users\me\AppData\Local\steiner\mxc\run\0123456789abcdef`
	mxcWrapTestVolume       = `C:\`
	mxcWrapTestPlans        = `C:\work\proj\.steiner\plans`
	mxcWrapTestSecurity     = `C:\work\proj\.steiner\security`
	mxcWrapTestWorkPlans    = mxcWrapTestWorkTree + `\.steiner\plans`
	mxcWrapTestWorkSecurity = mxcWrapTestWorkTree + `\.steiner\security`
	mxcWrapTestGitFile      = mxcWrapTestRoot + `\.git`
)

func mxcTestSandbox() *Sandbox {
	return &Sandbox{
		cfg:       config.SandboxConfig{Enabled: true},
		root:      mxcWrapTestRoot,
		writeRoot: mxcWrapTestRoot,
		workDir:   mxcWrapTestRoot + `\sub`,
		userHome:  `C:\Users\me`,
		tmpDir:    mxcWrapTestTmpDir,
		envPolicy: newEnvPolicy(false, nil),
	}
}

func mxcTestScope() WriteScope {
	return WriteScope{WorkTree: mxcWrapTestWorkTree, GitDir: mxcWrapTestGitDir, CommonDir: mxcWrapTestCommonDir}
}

func mxcTestRuntime() *mxcRuntime {
	return &mxcRuntime{
		files: mxcLaunchFiles{
			Dir:      mxcWrapTestProtectedDir,
			RunDir:   mxcWrapTestRunDir,
			Helper:   &mxcTestHeldFile{path: mxcWrapTestProtectedDir + `\helper\0123456789ab\steiner.exe`},
			Launcher: &mxcTestHeldFile{path: mxcWrapTestProtectedDir + `\1.2.0\wxc-exec.exe`},
		},
		desktop:       `WinSta0\steiner-sbx-1234`,
		gitRoot:       mxcWrapTestGitRoot,
		parentPID:     4242,
		parentCreated: 9876543210,
	}
}

type mxcTestHeldFile struct{ path string }

func (f *mxcTestHeldFile) Path() string { return f.path }
func (f *mxcTestHeldFile) Close() error { return nil }

type mxcTestDeps struct {
	deps mxcWrapDeps

	sealCalls  int
	sealRunDir string
	sealPolicy []byte
	sealPath   string
	sealDigest string
	sealErr    error
	releases   int

	systemEnv    []string
	systemEnvErr error

	prepareCalls   int
	prepareErr     error
	ensureTmpCalls int
	ensureTmpErr   error
	bindable       bool

	resolveErrs map[string]error
	planDirs    []string
	gitWritable []string
	commonDirs  []string
	hostCaches  []string
}

func newMXCTestDeps() *mxcTestDeps {
	d := &mxcTestDeps{
		sealPath:   mxcWrapTestRunDir + `\0123456789abcdef.json`,
		sealDigest: strings.Repeat("ab", 32),
		systemEnv: []string{
			`SystemRoot=C:\Windows`,
			`windir=C:\Windows`,
			`SystemDrive=C:`,
			`ComSpec=C:\Windows\System32\cmd.exe`,
			`PATH=C:\Windows\System32`,
		},
		bindable: true,
	}
	d.deps = mxcWrapDeps{
		Resolve: func(path string) (string, error) {
			if err := d.resolveErrs[path]; err != nil {
				return "", err
			}
			return cleanWindowsPath(path), nil
		},
		Seal: func(runDir string, policy []byte) (string, string, func() error, error) {
			d.sealCalls++
			d.sealRunDir = runDir
			d.sealPolicy = append([]byte(nil), policy...)
			if d.sealErr != nil {
				return "", "", nil, d.sealErr
			}
			return d.sealPath, d.sealDigest, func() error { d.releases++; return nil }, nil
		},
		SystemEnv: func() ([]string, error) {
			if d.systemEnvErr != nil {
				return nil, d.systemEnvErr
			}
			return d.systemEnv, nil
		},
		PlanDirs:        func(string) []string { return d.planDirs },
		GitWritable:     func(string) []string { return d.gitWritable },
		ScopeCommonDirs: func(WriteScope) ([]string, error) { return d.commonDirs, nil },
		HostCacheDirs:   func(string) []string { return d.hostCaches },
		Prepare: func(*Sandbox, bool) error {
			d.prepareCalls++
			return d.prepareErr
		},
		EnsureTmp: func(*Sandbox) (bool, error) {
			d.ensureTmpCalls++
			return d.bindable, d.ensureTmpErr
		},
	}
	return d
}

type mxcModeCase struct {
	name          string
	readOnly      bool
	scoped        bool
	bindHostCache bool
	planDirs      []string
	wantRW        []string
	wantRO        []string
}

func mxcModeCases() []mxcModeCase {
	scopedCommon := []string{
		mxcWrapTestCommonDir + `\logs`,
		mxcWrapTestCommonDir + `\objects`,
		mxcWrapTestCommonDir + `\refs`,
	}
	return []mxcModeCase{
		{
			name:   "unscoped readwrite",
			wantRW: []string{mxcWrapTestRoot, mxcWrapTestHomeDir, mxcWrapTestPrivateCache, mxcWrapTestTmpDir},
			wantRO: []string{mxcWrapTestVolume, mxcWrapTestGitRoot},
		},
		{
			name:     "unscoped readonly",
			readOnly: true,
			planDirs: []string{mxcWrapTestPlans, mxcWrapTestSecurity},
			wantRW:   []string{mxcWrapTestPlans, mxcWrapTestSecurity, mxcWrapTestGitFile, mxcWrapTestHomeDir, mxcWrapTestPrivateCache, mxcWrapTestTmpDir},
			wantRO:   []string{mxcWrapTestVolume, mxcWrapTestGitRoot, mxcWrapTestRoot},
		},
		{
			name:   "scoped readwrite",
			scoped: true,
			wantRW: append([]string{mxcWrapTestWorkTree, mxcWrapTestGitDir, mxcWrapTestHomeDir, mxcWrapTestPrivateCache, mxcWrapTestTmpDir}, scopedCommon...),
			wantRO: []string{mxcWrapTestVolume, mxcWrapTestGitRoot, mxcWrapTestWorkTree + `\.git`, mxcWrapTestGitDir + `\commondir`},
		},
		{
			name:     "scoped readonly",
			readOnly: true,
			scoped:   true,
			planDirs: []string{mxcWrapTestWorkPlans, mxcWrapTestWorkSecurity},
			wantRW:   append([]string{mxcWrapTestWorkPlans, mxcWrapTestWorkSecurity, mxcWrapTestGitDir, mxcWrapTestHomeDir, mxcWrapTestPrivateCache, mxcWrapTestTmpDir}, scopedCommon...),
			wantRO:   []string{mxcWrapTestVolume, mxcWrapTestGitRoot, mxcWrapTestWorkTree, mxcWrapTestWorkTree + `\.git`, mxcWrapTestGitDir + `\commondir`},
		},
		{
			name:          "unscoped readwrite with host cache",
			bindHostCache: true,
			wantRW:        []string{mxcWrapTestRoot, mxcWrapTestHomeDir, `C:\Users\me\.cache`, `C:\Users\me\AppData\Local\go-build`, mxcWrapTestTmpDir},
			wantRO:        []string{mxcWrapTestVolume, mxcWrapTestGitRoot},
		},
	}
}

func mxcTestModeSandbox(t *testing.T, tc mxcModeCase) *Sandbox {
	t.Helper()
	s := mxcTestSandbox()
	s.cfg.BindHostCache = tc.bindHostCache
	if tc.scoped {
		scope := mxcTestScope()
		s.scope = &scope
		s.writeRoot = scope.WorkTree
	}
	return s
}

func mxcTestModeDeps(tc mxcModeCase) *mxcTestDeps {
	d := newMXCTestDeps()
	d.planDirs = tc.planDirs
	d.gitWritable = []string{mxcWrapTestGitFile}
	d.commonDirs = []string{mxcWrapTestCommonDir + `\objects`, mxcWrapTestCommonDir + `\refs`, mxcWrapTestCommonDir + `\logs`}
	d.hostCaches = []string{`C:\Users\me\.cache`, `C:\Users\me\AppData\Local\go-build`}
	return d
}

func mxcPathKeys(paths []string) []string {
	keys := make([]string, len(paths))
	for i, path := range paths {
		keys[i] = windowsPathKey(path)
	}
	slices.Sort(keys)
	return keys
}

func assertMXCPathSet(t *testing.T, label string, got []string, want ...string) {
	t.Helper()
	if !slices.Equal(mxcPathKeys(got), mxcPathKeys(want)) {
		t.Errorf("%s = %q, want %q", label, got, want)
	}
}

func TestMXCGrantsForPerMode(t *testing.T) {
	for _, tc := range mxcModeCases() {
		t.Run(tc.name, func(t *testing.T) {
			s := mxcTestModeSandbox(t, tc)
			grants, err := s.mxcGrantsForWith(tc.readOnly, mxcWrapTestProtectedDir, mxcWrapTestGitRoot, mxcTestModeDeps(tc).deps)
			if err != nil {
				t.Fatalf("mxcGrantsForWith: %v", err)
			}
			assertMXCPathSet(t, "readwrite", grants.RW, tc.wantRW...)
			assertMXCPathSet(t, "readonly", grants.RO, tc.wantRO...)
			if windowsPathKey(grants.GitRoot) != windowsPathKey(mxcWrapTestGitRoot) {
				t.Errorf("GitRoot = %q, want %q", grants.GitRoot, mxcWrapTestGitRoot)
			}
		})
	}
}

func TestMXCGrantsForErrors(t *testing.T) {
	tests := []struct {
		name      string
		scoped    bool
		emptyDir  bool
		protected string
		mutate    func(*Sandbox, *mxcTestDeps)
		want      string
	}{
		{
			name:     "empty protected dir",
			emptyDir: true,
			want:     "protected directory is empty",
		},
		{
			name: "resolution failure",
			mutate: func(_ *Sandbox, d *mxcTestDeps) {
				d.resolveErrs = map[string]error{mxcWrapTestGitRoot: errors.New("unreachable")}
			},
			want: "unreachable",
		},
		{
			name:      "protected directory inside write grant",
			protected: mxcWrapTestRoot + `\.cache\steiner\mxc`,
			want:      "equals or contains the protected directory",
		},
		{
			name: "same path in both lists",
			mutate: func(s *Sandbox, _ *mxcTestDeps) {
				s.cfg.HostMounts = []config.HostMount{{Path: mxcWrapTestRoot, Mode: "ro"}}
			},
			want: "both readwrite and readonly",
		},
		{
			name:   "scoped host mount overlaps worktree",
			scoped: true,
			mutate: func(s *Sandbox, _ *mxcTestDeps) {
				s.cfg.HostMounts = []config.HostMount{{Path: mxcWrapTestWorkTree, Mode: "rw"}}
			},
			want: "overlaps sandbox scope path",
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			s := mxcTestSandbox()
			if tc.scoped {
				scope := mxcTestScope()
				s.scope = &scope
				s.writeRoot = scope.WorkTree
			}
			d := mxcTestModeDeps(mxcModeCase{})
			if tc.mutate != nil {
				tc.mutate(s, d)
			}
			protected := mxcWrapTestProtectedDir
			if tc.emptyDir {
				protected = ""
			}
			if tc.protected != "" {
				protected = tc.protected
			}
			_, err := s.mxcGrantsForWith(false, protected, mxcWrapTestGitRoot, d.deps)
			if err == nil {
				t.Fatal("mxcGrantsForWith succeeded, want error")
			}
			if !strings.Contains(err.Error(), tc.want) {
				t.Errorf("error = %v, want substring %q", err, tc.want)
			}
		})
	}
}

func mxcTestPolicy(t *testing.T, d *mxcTestDeps) mxcPolicy {
	t.Helper()
	var policy mxcPolicy
	if err := json.Unmarshal(d.sealPolicy, &policy); err != nil {
		t.Fatalf("decode policy: %v", err)
	}
	return policy
}

func TestWrapMXCCommandPerMode(t *testing.T) {
	for _, tc := range mxcModeCases() {
		t.Run(tc.name, func(t *testing.T) {
			s := mxcTestModeSandbox(t, tc)
			s.mxc = mxcTestRuntime()
			d := mxcTestModeDeps(tc)
			cmd := exec.CommandContext(context.Background(), "/bin/sh", "-c", "true")
			cmd.Dir = `C:\ignored`
			var stdout strings.Builder
			cmd.Stdout = &stdout

			wrapped, err := s.wrapMXCWith(cmd, tc.readOnly, []string{"EXTRA=1"}, d.deps)
			if err != nil {
				t.Fatalf("wrapMXCWith: %v", err)
			}
			helper := s.mxc.files.Helper.Path()
			launcher := s.mxc.files.Launcher.Path()
			if wrapped.Path != helper {
				t.Errorf("Path = %q, want helper %q", wrapped.Path, helper)
			}
			if len(wrapped.Args) < 2 || wrapped.Args[0] != helper || wrapped.Args[1] != mxcHelperCommand {
				t.Fatalf("Args prefix = %q, want [%q %q]", wrapped.Args, helper, mxcHelperCommand)
			}
			parsed, err := parseLaunchArgs(wrapped.Args[2:])
			if err != nil {
				t.Fatalf("parse helper args: %v", err)
			}
			if parsed.Desktop != s.mxc.desktop || parsed.PrivateStation {
				t.Errorf("desktop = %q private = %v, want %q", parsed.Desktop, parsed.PrivateStation, s.mxc.desktop)
			}
			if parsed.ParentPID != s.mxc.parentPID || parsed.ParentCreated != s.mxc.parentCreated {
				t.Errorf("parent = %d:%d, want %d:%d", parsed.ParentPID, parsed.ParentCreated, s.mxc.parentPID, s.mxc.parentCreated)
			}
			if parsed.PolicySHA256 != d.sealDigest {
				t.Errorf("policy sha256 = %q, want %q", parsed.PolicySHA256, d.sealDigest)
			}
			wantArgv := []string{launcher, d.sealPath, "--", "/bin/sh", "-c", "true"}
			if !slices.Equal(parsed.Argv, wantArgv) {
				t.Errorf("Argv = %q, want %q", parsed.Argv, wantArgv)
			}
			if wrapped.Dir != s.mxc.files.Dir {
				t.Errorf("Dir = %q, want %q", wrapped.Dir, s.mxc.files.Dir)
			}
			if !slices.Equal(wrapped.Env, d.systemEnv) {
				t.Errorf("Env = %q, want the fixed helper environment", wrapped.Env)
			}
			if len(wrapped.ExtraFiles) != 0 {
				t.Errorf("ExtraFiles = %v, want none", wrapped.ExtraFiles)
			}
			if wrapped.Stdout != cmd.Stdout {
				t.Error("Stdout was not carried over")
			}
			if d.sealRunDir != s.mxc.files.RunDir {
				t.Errorf("seal run dir = %q, want %q", d.sealRunDir, s.mxc.files.RunDir)
			}
			if d.prepareCalls != 1 || d.ensureTmpCalls != 1 {
				t.Errorf("prepare/tmp checks = %d/%d, want one each", d.prepareCalls, d.ensureTmpCalls)
			}
			policy := mxcTestPolicy(t, d)
			if policy.Process.Cwd != s.workDir {
				t.Errorf("policy cwd = %q, want %q", policy.Process.Cwd, s.workDir)
			}
			if policy.Process.InheritDefaultEnv {
				t.Error("policy inherited the default environment")
			}
			assertMXCPathSet(t, "policy readwrite", policy.Filesystem.ReadWrite, tc.wantRW...)
			assertMXCPathSet(t, "policy readonly", policy.Filesystem.ReadOnly, tc.wantRO...)
			if !slices.Contains(policy.Process.Env, "EXTRA=1") {
				t.Error("policy env is missing the caller entry")
			}

			s.ReleaseCommandResources(wrapped)
			s.ReleaseCommandResources(wrapped)
			if d.releases != 1 {
				t.Errorf("policy releases = %d, want 1", d.releases)
			}
		})
	}
}

func TestWrapMXCPolicyGrantsExtraWritableRoots(t *testing.T) {
	const extra = `C:\work\extra`
	tests := []struct {
		name     string
		readOnly bool
	}{
		{name: "build"},
		{name: "plan", readOnly: true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			s := mxcTestModeSandbox(t, mxcModeCase{readOnly: tc.readOnly})
			s.extraWritableRoots = []string{extra}
			s.mxc = mxcTestRuntime()
			d := mxcTestModeDeps(mxcModeCase{readOnly: tc.readOnly})
			cmd := exec.CommandContext(context.Background(), "/bin/sh", "-c", "true")
			wrapped, err := s.wrapMXCWith(cmd, tc.readOnly, nil, d.deps)
			if err != nil {
				t.Fatalf("wrapMXCWith: %v", err)
			}
			policy := mxcTestPolicy(t, d)
			if got := containsWindowsPath(policy.Filesystem.ReadWrite, extra); got != !tc.readOnly {
				t.Errorf("policy readwrite = %v, contains extra root = %v, want %v", policy.Filesystem.ReadWrite, got, !tc.readOnly)
			}
			if got := containsWindowsPath(policy.Filesystem.ReadOnly, extra); got != tc.readOnly {
				t.Errorf("policy readonly = %v, contains extra root = %v, want %v", policy.Filesystem.ReadOnly, got, tc.readOnly)
			}
			s.ReleaseCommandResources(wrapped)
		})
	}
}

func TestWrapMXCEnv(t *testing.T) {
	s := mxcTestSandbox()
	s.mxc = mxcTestRuntime()
	d := mxcTestModeDeps(mxcModeCase{})
	cmd := exec.CommandContext(context.Background(), "bash", "-c", ":")
	cmd.Env = []string{
		`PATH=C:\bin`,
		`SECRET=host-secret`,
		`GOCACHE=C:\host\go-build`,
		`GIT_TERMINAL_PROMPT=1`,
	}
	extra := []string{"MCP_TOKEN=server", "GIT_TERMINAL_PROMPT=0"}
	if _, err := s.wrapMXCWith(cmd, false, extra, d.deps); err != nil {
		t.Fatalf("wrapMXCWith: %v", err)
	}
	env := mxcTestPolicy(t, d).Process.Env
	if slices.Contains(env, `SECRET=host-secret`) {
		t.Error("filtered host variable leaked into the policy env")
	}
	if !slices.Contains(env, `PATH=C:\bin`) {
		t.Error("allowlisted PATH is missing")
	}
	if !slices.Contains(env, `GOCACHE=C:\host\go-build`) {
		t.Error("existing GOCACHE was replaced")
	}
	if !slices.Contains(env, `TEMP=`+s.tmpDir) || !slices.Contains(env, `TMP=`+s.tmpDir) {
		t.Errorf("TEMP/TMP are not the session tmp dir: %q", env)
	}
	if !slices.Contains(env, `XDG_CACHE_HOME=`+privateCacheDir(filepath.Join(s.root, ".steiner", "home"))+`\xdg`) {
		t.Error("private XDG cache default is missing")
	}
	if got := env[len(env)-len(extra):]; !slices.Equal(got, extra) {
		t.Errorf("caller entries are not last: %q, want %q", got, extra)
	}
	if !slices.Contains(env, "MCP_TOKEN=server") {
		t.Error("caller entry bypassing the allowlist is missing")
	}
}

func TestMXCPolicyEnv_ScopedGitConfigWindows(t *testing.T) {
	s := mxcTestSandbox()
	scope := mxcTestScope()
	s.scope = &scope
	inherited := []string{
		`PATH=C:\Windows`,
		`Git_Config_Count=1`,
		`git_config_key_0=user.name`,
		`Git_Config_Value_0=me`,
	}
	extra := []string{
		`GIT_CONFIG_COUNT=2`,
		`GIT_CONFIG_KEY_0=alias.name`,
		`git_config_value_1=checkout`,
		`GIT_CONFIG_KEY_1=alias.co`,
	}
	env := s.mxcPolicyEnv(inherited, extra)
	privateCache := privateCacheDir(filepath.Join(s.root, ".steiner", "home"))
	for name, count := range envFoldCounts(env) {
		if count != 1 {
			t.Errorf("%s is set %d times, want 1 in %q", name, count, env)
		}
	}
	for name, want := range map[string]string{
		// The caller's later entry wins the case-insensitive name over both the
		// recovered count and the generated one.
		"GIT_CONFIG_COUNT": "2",
		"GIT_CONFIG_KEY_0": "alias.name",
		// A recovered value keeps its inherited spelling and text.
		"GIT_CONFIG_VALUE_0": "me",
		// The caller's later value overrides the generated default at the same
		// index, and the generated defaults start above the recovered count.
		"GIT_CONFIG_KEY_1":   "alias.co",
		"GIT_CONFIG_VALUE_1": "checkout",
		"GIT_CONFIG_KEY_2":   "maintenance.auto",
		"GIT_CONFIG_VALUE_2": "false",
		"TEMP":               mxcWrapTestTmpDir,
		"TMP":                mxcWrapTestTmpDir,
		"XDG_CACHE_HOME":     privateCache + `\xdg`,
		"GOCACHE":            privateCache + `\go-build`,
	} {
		if got, count := lookupEnvFold(env, name); count != 1 || got != want {
			t.Errorf("%s = %q (count %d), want %q in %q", name, got, count, want, env)
		}
	}
	if got := env[len(env)-len(extra):]; !slices.Equal(got, extra) {
		t.Errorf("caller entries are not last: %q, want %q", got, extra)
	}
}

func TestMXCPolicyEnv_UsesLastEffectiveCount(t *testing.T) {
	s := mxcTestSandbox()
	scope := mxcTestScope()
	s.scope = &scope
	inherited := []string{`PATH=C:\Windows`, `GIT_CONFIG_COUNT=5`, `git_config_count=1`}
	env := s.mxcPolicyEnv(inherited, nil)
	if got, count := lookupEnvFold(env, "GIT_CONFIG_COUNT"); count != 1 || got != "3" {
		t.Fatalf("GIT_CONFIG_COUNT = %q (count %d), want 3 once in %q", got, count, env)
	}
	for name, want := range map[string]string{
		"GIT_CONFIG_KEY_1":   "gc.auto",
		"GIT_CONFIG_VALUE_1": "0",
		"GIT_CONFIG_KEY_2":   "maintenance.auto",
		"GIT_CONFIG_VALUE_2": "false",
	} {
		if got, count := lookupEnvFold(env, name); count != 1 || got != want {
			t.Errorf("%s = %q (count %d), want %q in %q", name, got, count, want, env)
		}
	}
	for _, name := range []string{"GIT_CONFIG_KEY_5", "GIT_CONFIG_VALUE_5", "GIT_CONFIG_KEY_6", "GIT_CONFIG_VALUE_6"} {
		if _, count := lookupEnvFold(env, name); count != 0 {
			t.Errorf("stale %s survived in %q", name, env)
		}
	}
}

func TestMXCPolicyEnv_UnscopedNormalizesCase(t *testing.T) {
	s := mxcTestSandbox()
	inherited := []string{`Path=C:\bin`, `PATH=C:\Windows`, `TEMP=C:\host\temp`, `temp=C:\host\temp2`}
	extra := []string{`GIT_TERMINAL_PROMPT=1`, `git_terminal_prompt=0`}
	env := s.mxcPolicyEnv(inherited, extra)
	for name, count := range envFoldCounts(env) {
		if count != 1 {
			t.Errorf("%s is set %d times, want 1 in %q", name, count, env)
		}
	}
	if _, count := lookupEnvFold(env, "GIT_CONFIG_COUNT"); count != 0 {
		t.Errorf("unscoped environment gained Git config entries: %q", env)
	}
	for name, want := range map[string]string{
		"PATH":                `C:\Windows`,
		"GIT_TERMINAL_PROMPT": "0",
		"TEMP":                mxcWrapTestTmpDir,
		"TMP":                 mxcWrapTestTmpDir,
	} {
		if got, count := lookupEnvFold(env, name); count != 1 || got != want {
			t.Errorf("%s = %q (count %d), want %q in %q", name, got, count, want, env)
		}
	}
	if slices.Contains(env, `GIT_TERMINAL_PROMPT=1`) {
		t.Errorf("the earlier caller entry survived normalization: %q", env)
	}
}

func TestWrapMXCNilEnvDoesNotInheritUnfiltered(t *testing.T) {
	t.Setenv("MXC_TEST_SECRET", "leak")
	s := mxcTestSandbox()
	s.mxc = mxcTestRuntime()
	d := mxcTestModeDeps(mxcModeCase{})
	cmd := exec.CommandContext(context.Background(), "bash", "-c", ":")
	cmd.Env = nil
	if _, err := s.wrapMXCWith(cmd, false, nil, d.deps); err != nil {
		t.Fatalf("wrapMXCWith: %v", err)
	}
	if slices.Contains(mxcTestPolicy(t, d).Process.Env, "MXC_TEST_SECRET=leak") {
		t.Error("nil cmd.Env inherited an unfiltered host variable")
	}
}

func TestWrapMXCRefusesBeforeSeal(t *testing.T) {
	tests := []struct {
		name   string
		mutate func(*Sandbox, *mxcTestDeps)
	}{
		{name: "no runtime", mutate: func(s *Sandbox, _ *mxcTestDeps) { s.mxc = nil }},
		{name: "disabled", mutate: func(s *Sandbox, _ *mxcTestDeps) { s.cfg.Enabled = false }},
		{name: "extra files", mutate: func(*Sandbox, *mxcTestDeps) {}},
		{name: "missing helper", mutate: func(s *Sandbox, _ *mxcTestDeps) { s.mxc.files.Helper = nil }},
		{name: "empty run dir", mutate: func(s *Sandbox, _ *mxcTestDeps) { s.mxc.files.RunDir = "" }},
		{name: "empty tmp dir", mutate: func(s *Sandbox, _ *mxcTestDeps) { s.tmpDir = "" }},
		{name: "invalid desktop", mutate: func(s *Sandbox, _ *mxcTestDeps) { s.mxc.desktop = "Default" }},
		{name: "prepare failure", mutate: func(_ *Sandbox, d *mxcTestDeps) { d.prepareErr = errors.New("scope invalid") }},
		{name: "tmp recovery failure", mutate: func(_ *Sandbox, d *mxcTestDeps) { d.ensureTmpErr = errors.New("tmp lost") }},
		{name: "tmp not owned", mutate: func(_ *Sandbox, d *mxcTestDeps) { d.bindable = false }},
		{name: "grant conflict", mutate: func(s *Sandbox, _ *mxcTestDeps) {
			s.cfg.HostMounts = []config.HostMount{{Path: mxcWrapTestRoot, Mode: "ro"}}
		}},
		{name: "relative work dir", mutate: func(s *Sandbox, _ *mxcTestDeps) { s.workDir = "relative" }},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			s := mxcTestSandbox()
			s.mxc = mxcTestRuntime()
			d := mxcTestModeDeps(mxcModeCase{})
			tc.mutate(s, d)
			cmd := exec.CommandContext(context.Background(), "bash", "-c", ":")
			if tc.name == "extra files" {
				f, err := os.CreateTemp(t.TempDir(), "extra-*")
				if err != nil {
					t.Fatalf("create extra file: %v", err)
				}
				t.Cleanup(func() { _ = f.Close() })
				cmd.ExtraFiles = []*os.File{f}
			}
			wrapped, err := s.wrapMXCWith(cmd, false, nil, d.deps)
			if err == nil || wrapped != nil {
				t.Fatalf("wrapMXCWith = (%v, %v), want nil and an error", wrapped, err)
			}
			if d.sealCalls != 0 {
				t.Errorf("seal calls = %d, want 0 before a refusal", d.sealCalls)
			}
		})
	}
}

func TestWrapMXCSealFailurePropagates(t *testing.T) {
	s := mxcTestSandbox()
	s.mxc = mxcTestRuntime()
	d := mxcTestModeDeps(mxcModeCase{})
	d.sealErr = errors.New("seal boom")
	wrapped, err := s.wrapMXCWith(exec.CommandContext(context.Background(), "bash"), false, nil, d.deps)
	if err == nil || wrapped != nil {
		t.Fatalf("wrapMXCWith = (%v, %v), want nil and the seal error", wrapped, err)
	}
	if d.releases != 0 {
		t.Errorf("releases = %d, want 0 when sealing failed", d.releases)
	}
}

func TestWrapMXCReleasesSealedPolicyOnceOnFailure(t *testing.T) {
	s := mxcTestSandbox()
	s.mxc = mxcTestRuntime()
	d := mxcTestModeDeps(mxcModeCase{})
	d.systemEnvErr = errors.New("env boom")
	wrapped, err := s.wrapMXCWith(exec.CommandContext(context.Background(), "bash"), false, nil, d.deps)
	if err == nil || wrapped != nil {
		t.Fatalf("wrapMXCWith = (%v, %v), want nil and the environment error", wrapped, err)
	}
	if d.sealCalls != 1 {
		t.Errorf("seal calls = %d, want 1", d.sealCalls)
	}
	if d.releases != 1 {
		t.Errorf("releases = %d, want 1 after a post-seal failure", d.releases)
	}
	if len(s.mxcPolicyReleases) != 0 {
		t.Errorf("tracked releases = %d, want none after a failed wrap", len(s.mxcPolicyReleases))
	}
}

func TestMXCScopeCommonDirs(t *testing.T) {
	common := t.TempDir()
	for _, name := range []string{"objects", "refs", "logs"} {
		if err := os.Mkdir(filepath.Join(common, name), 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", name, err)
		}
	}
	dirs, err := mxcScopeCommonDirs(WriteScope{CommonDir: common})
	if err != nil {
		t.Fatalf("mxcScopeCommonDirs: %v", err)
	}
	if len(dirs) != 3 {
		t.Fatalf("dirs = %q, want the three existing directories", dirs)
	}
	if err := os.Mkdir(filepath.Join(common, "reftable"), 0o755); err != nil {
		t.Fatalf("mkdir reftable: %v", err)
	}
	dirs, err = mxcScopeCommonDirs(WriteScope{CommonDir: common})
	if err != nil || len(dirs) != 4 {
		t.Fatalf("mxcScopeCommonDirs with reftable = (%q, %v), want four directories", dirs, err)
	}
	if err := os.Remove(filepath.Join(common, "objects")); err != nil {
		t.Fatalf("remove objects: %v", err)
	}
	if err := os.WriteFile(filepath.Join(common, "objects"), []byte("not a directory"), 0o644); err != nil {
		t.Fatalf("write objects file: %v", err)
	}
	if _, err := mxcScopeCommonDirs(WriteScope{CommonDir: common}); err == nil {
		t.Fatal("mxcScopeCommonDirs accepted a non-directory common dir entry")
	}
}

// TestMXCHostCacheDirs covers the grants sandbox.bind_host_cache adds on
// Windows: the host cache always, the Go build cache only while the user cache
// directory resolves.
func TestMXCHostCacheDirs(t *testing.T) {
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatalf("resolve temp home: %v", err)
	}
	cacheDir := filepath.Join(home, ".cache")
	if err := os.MkdirAll(cacheDir, 0o755); err != nil {
		t.Fatalf("mkdir host cache: %v", err)
	}
	userCache := filepath.Join(home, "usercache")
	tests := []struct {
		name    string
		env     map[string]string
		wantDir string
	}{
		{
			name:    "Go build cache joins the host cache",
			env:     map[string]string{"XDG_CACHE_HOME": userCache, "LocalAppData": userCache},
			wantDir: filepath.Join(userCache, "go-build"),
		},
		{
			name: "unresolvable user cache dir only drops the Go build cache",
			env: map[string]string{
				"HOME": "", "XDG_CACHE_HOME": "", "LocalAppData": "", "AppData": "",
			},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			for name, value := range tc.env {
				t.Setenv(name, value)
			}
			want := []string{cacheDir}
			if tc.wantDir != "" {
				want = append(want, tc.wantDir)
			}
			if got := mxcHostCacheDirs(home); !slices.Equal(got, want) {
				t.Errorf("mxcHostCacheDirs() = %q, want %q", got, want)
			}
			if got := mxcHostCacheDirs(""); got != nil {
				t.Errorf("mxcHostCacheDirs(\"\") = %q, want nil", got)
			}
		})
	}
}
