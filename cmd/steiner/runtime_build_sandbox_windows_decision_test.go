package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/luispabon/steiner/internal/config"
	"github.com/luispabon/steiner/internal/sandbox"
	"github.com/luispabon/steiner/internal/tool/builtin"
)

// fakeWindowsStartup records the CLI's Windows startup seam calls.
type fakeWindowsStartup struct {
	bashInfo      builtin.BashLaunchInfo
	bashErr       error
	override      string
	startCalls    int
	lastOptions   sandbox.WindowsStartupOptions
	sandbox       *sandbox.Sandbox
	startErr      error
	ensureHomeErr error
	cleanupErr    error
	homeCalls     int
	cleanupCalls  int
}

func (f *fakeWindowsStartup) seam() windowsSandboxStartupSeam {
	return windowsSandboxStartupSeam{
		ResolveBashLaunchInfo: func(override string) (builtin.BashLaunchInfo, error) {
			f.override = override
			return f.bashInfo, f.bashErr
		},
		StartWindows: func(_ context.Context, opts sandbox.WindowsStartupOptions) (*sandbox.Sandbox, error) {
			f.startCalls++
			f.lastOptions = opts
			return f.sandbox, f.startErr
		},
		EnsureHome: func(sb *sandbox.Sandbox) error {
			f.homeCalls++
			if f.ensureHomeErr != nil {
				return f.ensureHomeErr
			}
			return sb.EnsureHome()
		},
		Cleanup: func(sb *sandbox.Sandbox) error {
			f.cleanupCalls++
			if f.cleanupErr != nil {
				return f.cleanupErr
			}
			return sb.Cleanup()
		},
	}
}

// stubWindowsSandboxHost forces the platform dispatch for one test.
func stubWindowsSandboxHost(t *testing.T, windows bool) func() {
	t.Helper()
	prev := windowsSandboxHost
	windowsSandboxHost = func() bool { return windows }
	return func() { windowsSandboxHost = prev }
}

// stubWindowsSandboxStartup replaces the production Windows seam for one test.
func stubWindowsSandboxStartup(t *testing.T, seam windowsSandboxStartupSeam) func() {
	t.Helper()
	prev := windowsSandboxStartup
	windowsSandboxStartup = seam
	return func() { windowsSandboxStartup = prev }
}

func windowsTestSandbox(t *testing.T, projectRoot string) *sandbox.Sandbox {
	t.Helper()
	tmpDir := filepath.Join(projectRoot, ".steiner", "tmp", "sandbox-tmp", "0123456789abcdef")
	return sandbox.New(config.SandboxConfig{Enabled: true}, config.PermissionsConfig{}, projectRoot, projectRoot, t.TempDir(), tmpDir)
}

func TestBuildRuntimeSandboxWindowsDefaultBashStillValidates(t *testing.T) {
	root := t.TempDir()
	scope := &sandbox.WriteScope{WorkTree: root, GitDir: filepath.Join(root, ".git"), CommonDir: filepath.Join(root, ".git")}
	fake := &fakeWindowsStartup{
		bashErr:  errors.New("Git for Windows not found"),
		startErr: fmt.Errorf("%w: Git for Windows not found", sandbox.ErrSandboxPlatformUnavailable),
	}
	cfg := config.Config{Sandbox: config.SandboxConfig{Enabled: true}}

	decision, err := buildRuntimeSandboxWindows(context.Background(), &cfg, root, root, t.TempDir(), runtimeBuildOptions{SandboxScope: scope}, fake.seam())
	if err != nil {
		t.Fatalf("buildRuntimeSandboxWindows() error = %v", err)
	}
	if decision.Status != "unavailable" {
		t.Errorf("status = %q, want unavailable", decision.Status)
	}
	if !strings.Contains(decision.Detail, "Git for Windows not found") {
		t.Errorf("detail = %q, want the platform reason", decision.Detail)
	}
	if fake.startCalls != 1 {
		t.Fatalf("StartWindows calls = %d, want validation to run once", fake.startCalls)
	}
	if fake.lastOptions.ValidateOnly {
		t.Error("ValidateOnly = true for ordinary startup, want false")
	}
	if fake.lastOptions.BashPath != "" || fake.lastOptions.GitRoot != "" {
		t.Errorf("bash path, git root = %q, %q; want empty after failed default discovery", fake.lastOptions.BashPath, fake.lastOptions.GitRoot)
	}
	if fake.lastOptions.Scope != scope {
		t.Error("startup did not receive the caller's scope")
	}
}

func TestBuildRuntimeSandboxWindowsOverrideFailureIsHard(t *testing.T) {
	override := `C:\missing\bash.exe`
	fake := &fakeWindowsStartup{bashErr: fmt.Errorf("bash not found at %q (shell.bash_path)", override)}
	cfg := config.Config{
		Sandbox: config.SandboxConfig{Enabled: true},
		Shell:   config.ShellConfig{BashPath: override},
	}

	decision, err := buildRuntimeSandboxWindows(context.Background(), &cfg, t.TempDir(), t.TempDir(), t.TempDir(), runtimeBuildOptions{}, fake.seam())
	if err == nil {
		t.Fatal("expected a hard error for an invalid shell.bash_path override")
	}
	if !strings.Contains(err.Error(), "shell.bash_path") {
		t.Errorf("error = %v, want it to name shell.bash_path", err)
	}
	if fake.startCalls != 0 {
		t.Errorf("StartWindows calls = %d, want none", fake.startCalls)
	}
	if decision != (windowsSandboxDecision{}) {
		t.Errorf("decision = %#v, want none", decision)
	}
}

func TestBuildRuntimeSandboxWindowsActiveAppliesResolvedBash(t *testing.T) {
	root := t.TempDir()
	sb := windowsTestSandbox(t, root)
	bashPath := `C:\Git\usr\bin\bash.exe`
	fake := &fakeWindowsStartup{
		bashInfo: builtin.BashLaunchInfo{Path: bashPath, GitRoot: `C:\Git`},
		sandbox:  sb,
	}
	defer stubWindowsSandboxHost(t, true)()
	defer stubWindowsSandboxStartup(t, fake.seam())()
	cfg := config.Config{Sandbox: config.SandboxConfig{Enabled: true}}

	got, status, detail, err := buildRuntimeSandbox(&cfg, root, root, t.TempDir(), nil, runtimeBuildOptions{})
	if err != nil {
		t.Fatalf("buildRuntimeSandbox() error = %v", err)
	}
	if got != sb {
		t.Error("buildRuntimeSandbox() did not return the constructed sandbox")
	}
	if status != "active" || detail != "" {
		t.Errorf("status, detail = %q, %q; want active, empty", status, detail)
	}
	if cfg.Shell.BashPath != bashPath {
		t.Errorf("cfg.Shell.BashPath = %q, want the startup-resolved %q", cfg.Shell.BashPath, bashPath)
	}
	if fake.lastOptions.BashPath != bashPath || fake.lastOptions.GitRoot != `C:\Git` {
		t.Errorf("startup bash path, git root = %q, %q; want the resolved values", fake.lastOptions.BashPath, fake.lastOptions.GitRoot)
	}
	if _, err := os.Stat(filepath.Join(root, ".steiner", "home")); err != nil {
		t.Errorf("sandbox home was not created: %v", err)
	}
}

func TestBuildRuntimeSandboxWindowsForwardedUnavailableValidates(t *testing.T) {
	fake := &fakeWindowsStartup{bashInfo: builtin.BashLaunchInfo{Path: `C:\Git\usr\bin\bash.exe`, GitRoot: `C:\Git`}}
	cfg := config.Config{Sandbox: config.SandboxConfig{Enabled: true}}

	decision, err := buildRuntimeSandboxWindows(context.Background(), &cfg, t.TempDir(), t.TempDir(), t.TempDir(), runtimeBuildOptions{
		SandboxStatus: "unavailable",
		SandboxDetail: "launcher --probe reported tier low",
	}, fake.seam())
	if err != nil {
		t.Fatalf("buildRuntimeSandboxWindows() error = %v", err)
	}
	if decision.Status != "unavailable" {
		t.Errorf("status = %q, want unavailable", decision.Status)
	}
	if decision.Detail != "launcher --probe reported tier low" {
		t.Errorf("detail = %q, want the forwarded reason after successful validation", decision.Detail)
	}
	if decision.Sandbox != nil {
		t.Error("forwarded unavailable returned a sandbox")
	}
	if fake.startCalls != 1 || !fake.lastOptions.ValidateOnly {
		t.Errorf("StartWindows calls, ValidateOnly = %d, %t; want one validate-only call", fake.startCalls, fake.lastOptions.ValidateOnly)
	}
	if fake.lastOptions.BashPath != `C:\Git\usr\bin\bash.exe` || fake.lastOptions.GitRoot != `C:\Git` {
		t.Errorf("startup bash path, git root = %q, %q; want the resolved values", fake.lastOptions.BashPath, fake.lastOptions.GitRoot)
	}
}

func TestBuildRuntimeSandboxWindowsForwardedUnavailableValidationFailureIsHard(t *testing.T) {
	fake := &fakeWindowsStartup{
		bashInfo: builtin.BashLaunchInfo{Path: `C:\Git\usr\bin\bash.exe`},
		startErr: fmt.Errorf("%w: project root overlaps the protected directory", sandbox.ErrSandboxConfigConflict),
	}
	cfg := config.Config{Sandbox: config.SandboxConfig{Enabled: true}}

	decision, err := buildRuntimeSandboxWindows(context.Background(), &cfg, t.TempDir(), t.TempDir(), t.TempDir(), runtimeBuildOptions{
		SandboxStatus: "unavailable",
		SandboxDetail: "old reason that must not hide the conflict",
	}, fake.seam())
	if err == nil {
		t.Fatal("expected a hard error for a configuration conflict")
	}
	if !errors.Is(err, sandbox.ErrSandboxConfigConflict) {
		t.Errorf("error = %v, want ErrSandboxConfigConflict", err)
	}
	if decision != (windowsSandboxDecision{}) {
		t.Errorf("decision = %#v, want none", decision)
	}
}

func TestBuildRuntimeSandboxWindowsForwardedStatusesWithoutEnabledSandbox(t *testing.T) {
	tests := []struct {
		name       string
		status     string
		detail     string
		disabledBy string
		wantStatus string
		wantDetail string
		wantErr    bool
	}{
		{name: "forwarded unavailable keeps status", status: "unavailable", detail: "old reason", wantStatus: "unavailable", wantDetail: "old reason"},
		{name: "forwarded bypassed keeps source", status: "bypassed", detail: config.SandboxDisabledByCLIUnsafe, wantStatus: "bypassed", wantDetail: config.SandboxDisabledByCLIUnsafe},
		{name: "local bypass", disabledBy: config.SandboxDisabledByProjectConfig, wantStatus: "bypassed", wantDetail: config.SandboxDisabledByProjectConfig},
		{name: "forwarded active cannot bypass", status: "active", disabledBy: config.SandboxDisabledByCLIUnsafe, wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			fake := &fakeWindowsStartup{}
			cfg := config.Config{Sandbox: config.SandboxConfig{Enabled: false, DisabledBy: tt.disabledBy}}

			decision, err := buildRuntimeSandboxWindows(context.Background(), &cfg, t.TempDir(), t.TempDir(), t.TempDir(), runtimeBuildOptions{
				SandboxStatus: tt.status,
				SandboxDetail: tt.detail,
			}, fake.seam())
			if tt.wantErr {
				if err == nil {
					t.Fatal("expected a hard error")
				}
				if !strings.Contains(err.Error(), "sandbox was active for this run but is not available in this phase") {
					t.Errorf("error = %v, want the forwarded-active wording", err)
				}
				if decision != (windowsSandboxDecision{}) {
					t.Errorf("decision = %#v, want none", decision)
				}
				return
			}
			if err != nil {
				t.Fatalf("buildRuntimeSandboxWindows() error = %v", err)
			}
			if decision.Status != tt.wantStatus || decision.Detail != tt.wantDetail {
				t.Errorf("status, detail = %q, %q; want %q, %q", decision.Status, decision.Detail, tt.wantStatus, tt.wantDetail)
			}
			if fake.startCalls != 0 {
				t.Errorf("StartWindows calls = %d, want none while the sandbox is disabled", fake.startCalls)
			}
		})
	}
}

func TestBuildRuntimeSandboxWindowsForwardedActiveCannotDegrade(t *testing.T) {
	tests := []struct {
		name     string
		startErr error
	}{
		{name: "platform absence", startErr: fmt.Errorf("%w: windows build too old", sandbox.ErrSandboxPlatformUnavailable)},
		{name: "lock unsupported", startErr: fmt.Errorf("create locked tmp dir: %w", sandbox.ErrTmpDirLockUnsupported)},
		{name: "integrity", startErr: fmt.Errorf("%w: launcher digest mismatch", sandbox.ErrSandboxIntegrity)},
		{name: "integrity over absence", startErr: fmt.Errorf("%w: launcher missing: %w", sandbox.ErrSandboxPlatformUnavailable, sandbox.ErrSandboxIntegrity)},
		{name: "self-test", startErr: fmt.Errorf("%w: enforcement not observed", sandbox.ErrSandboxSelfTest)},
		{name: "config conflict", startErr: fmt.Errorf("%w: scope overlaps", sandbox.ErrSandboxConfigConflict)},
		{name: "cleanup over absence", startErr: fmt.Errorf("%w: probe failed: %w", sandbox.ErrSandboxPlatformUnavailable, sandbox.ErrSandboxCleanup)},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			fake := &fakeWindowsStartup{
				bashInfo: builtin.BashLaunchInfo{Path: `C:\Git\usr\bin\bash.exe`},
				startErr: tt.startErr,
			}
			cfg := config.Config{Sandbox: config.SandboxConfig{Enabled: true}}

			decision, err := buildRuntimeSandboxWindows(context.Background(), &cfg, t.TempDir(), t.TempDir(), t.TempDir(), runtimeBuildOptions{
				SandboxStatus: "active",
			}, fake.seam())
			if err == nil {
				t.Fatal("expected a hard error for a forwarded active phase")
			}
			if !strings.Contains(err.Error(), "sandbox was active for this run but is not available in this phase") {
				t.Errorf("error = %v, want the forwarded-active wording", err)
			}
			if decision != (windowsSandboxDecision{}) {
				t.Errorf("decision = %#v, want none", decision)
			}
		})
	}
}

func TestBuildRuntimeSandboxWindowsActiveWithoutSandboxIsFatal(t *testing.T) {
	tests := []struct {
		name    string
		forward string
	}{
		{name: "ordinary startup"},
		{name: "forwarded active", forward: "active"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			fake := &fakeWindowsStartup{bashInfo: builtin.BashLaunchInfo{Path: `C:\Git\usr\bin\bash.exe`}}
			cfg := config.Config{Sandbox: config.SandboxConfig{Enabled: true}}

			decision, err := buildRuntimeSandboxWindows(context.Background(), &cfg, t.TempDir(), t.TempDir(), t.TempDir(), runtimeBuildOptions{
				SandboxStatus: tt.forward,
			}, fake.seam())
			if err == nil {
				t.Fatal("expected a hard error when startup returns no sandbox")
			}
			if decision != (windowsSandboxDecision{}) {
				t.Errorf("decision = %#v, want none", decision)
			}
		})
	}
}

func TestBuildRuntimeSandboxWindowsForwardedActiveSucceeds(t *testing.T) {
	root := t.TempDir()
	sb := windowsTestSandbox(t, root)
	fake := &fakeWindowsStartup{
		bashInfo: builtin.BashLaunchInfo{Path: `C:\Git\usr\bin\bash.exe`, GitRoot: `C:\Git`},
		sandbox:  sb,
	}
	cfg := config.Config{Sandbox: config.SandboxConfig{Enabled: true}}

	decision, err := buildRuntimeSandboxWindows(context.Background(), &cfg, root, root, t.TempDir(), runtimeBuildOptions{
		SandboxStatus: "active",
	}, fake.seam())
	if err != nil {
		t.Fatalf("buildRuntimeSandboxWindows() error = %v", err)
	}
	if decision.Sandbox != sb || decision.Status != "active" {
		t.Errorf("decision = %#v, want the active sandbox", decision)
	}
	if fake.lastOptions.ValidateOnly {
		t.Error("forwarded active ran validate-only, want the full startup")
	}
}

func TestWindowsStartupUnavailableClassification(t *testing.T) {
	tests := []struct {
		name     string
		err      error
		canceled bool
		want     bool
	}{
		{name: "platform sentinel", err: fmt.Errorf("%w: build too old", sandbox.ErrSandboxPlatformUnavailable), want: true},
		{name: "lock unsupported", err: fmt.Errorf("create tmp dir: %w", sandbox.ErrTmpDirLockUnsupported), want: true},
		{name: "integrity takes precedence", err: fmt.Errorf("%w: %w", sandbox.ErrSandboxPlatformUnavailable, sandbox.ErrSandboxIntegrity)},
		{name: "config takes precedence", err: fmt.Errorf("%w: %w", sandbox.ErrSandboxPlatformUnavailable, sandbox.ErrSandboxConfigConflict)},
		{name: "self-test takes precedence", err: fmt.Errorf("%w: %w", sandbox.ErrSandboxPlatformUnavailable, sandbox.ErrSandboxSelfTest)},
		{name: "cleanup takes precedence", err: fmt.Errorf("%w: %w", sandbox.ErrSandboxPlatformUnavailable, sandbox.ErrSandboxCleanup)},
		{name: "canceled error", err: fmt.Errorf("%w: %w", sandbox.ErrSandboxPlatformUnavailable, context.Canceled)},
		{name: "canceled context", err: fmt.Errorf("%w: probe", sandbox.ErrSandboxPlatformUnavailable), canceled: true},
		{name: "plain failure stays hard", err: errors.New("wire a sandbox tmp dir")},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctx := context.Background()
			if tt.canceled {
				var cancel context.CancelFunc
				ctx, cancel = context.WithCancel(ctx)
				cancel()
			}
			if got := windowsStartupUnavailable(ctx, tt.err); got != tt.want {
				t.Errorf("windowsStartupUnavailable() = %t, want %t", got, tt.want)
			}
		})
	}
}

func TestApplySandboxBuildOptionsWindowsOwnsDecision(t *testing.T) {
	defer stubWindowsSandboxHost(t, true)()

	status, detail, err := applySandboxBuildOptions(nil, "active", "", runtimeBuildOptions{
		SandboxStatus: "unavailable",
		SandboxDetail: "does not exist for this phase",
		SandboxScope:  &sandbox.WriteScope{},
	})
	if err != nil {
		t.Fatalf("applySandboxBuildOptions() error = %v, want the Windows decision untouched", err)
	}
	if status != "active" || detail != "" {
		t.Errorf("status, detail = %q, %q; want the Windows startup decision", status, detail)
	}
}

func TestApplySandboxBuildOptionsLinuxKeepsForwardingAndScope(t *testing.T) {
	defer stubWindowsSandboxHost(t, false)()

	status, detail, err := applySandboxBuildOptions(nil, "active", "", runtimeBuildOptions{
		SandboxStatus: "unavailable",
		SandboxDetail: "bwrap missing",
	})
	if err != nil {
		t.Fatalf("applySandboxBuildOptions() error = %v", err)
	}
	if status != "unavailable" || detail != "bwrap missing" {
		t.Errorf("status, detail = %q, %q; want the forwarded decision", status, detail)
	}

	root := t.TempDir()
	sb := sandbox.New(config.SandboxConfig{Enabled: true}, config.PermissionsConfig{}, root, root, "", "")
	if _, _, err := applySandboxBuildOptions(sb, "active", "", runtimeBuildOptions{SandboxScope: &sandbox.WriteScope{}}); err == nil {
		t.Fatal("expected the Linux path to reapply the scope")
	}
}

func TestStartWindowsRuntimeSandboxFailedHomeKeepsCleanup(t *testing.T) {
	setupErr := errors.New("create sandbox home dir: access denied")
	plainCleanupErr := errors.New("remove sandbox tmp dir: directory busy")
	markedCleanupErr := fmt.Errorf("%w: %w", sandbox.ErrSandboxCleanup, errors.New("release launch holds"))
	tests := []struct {
		name            string
		cleanupErr      error
		wantCleanup     error
		wantCleanupMark bool
	}{
		{name: "unclassified cleanup failure is classified", cleanupErr: plainCleanupErr, wantCleanup: plainCleanupErr, wantCleanupMark: true},
		{name: "classified cleanup failure keeps its marker", cleanupErr: markedCleanupErr, wantCleanup: markedCleanupErr, wantCleanupMark: true},
		{name: "successful rollback keeps the setup error alone"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			root := t.TempDir()
			fake := &fakeWindowsStartup{
				bashInfo:      builtin.BashLaunchInfo{Path: `C:\Git\usr\bin\bash.exe`},
				sandbox:       windowsTestSandbox(t, root),
				ensureHomeErr: setupErr,
				cleanupErr:    tt.cleanupErr,
			}
			cfg := config.Config{Sandbox: config.SandboxConfig{Enabled: true}}

			decision, err := startWindowsRuntimeSandbox(context.Background(), &cfg, root, root, t.TempDir(), runtimeBuildOptions{}, false, fake.seam())
			if err == nil {
				t.Fatal("startWindowsRuntimeSandbox() error = nil, want a hard setup error")
			}
			if decision != (windowsSandboxDecision{}) {
				t.Errorf("decision = %#v, want none on a failed sandbox home", decision)
			}
			if !errors.Is(err, setupErr) {
				t.Errorf("error = %v, want it to carry the setup failure", err)
			}
			if !strings.Contains(err.Error(), "sandbox setup") {
				t.Errorf("error = %v, want the sandbox setup wording", err)
			}
			if got := errors.Is(err, sandbox.ErrSandboxCleanup); got != tt.wantCleanupMark {
				t.Errorf("errors.Is(error, ErrSandboxCleanup) = %t, want %t", got, tt.wantCleanupMark)
			}
			if tt.wantCleanup != nil && !errors.Is(err, tt.wantCleanup) {
				t.Errorf("error = %v, want it to carry the cleanup failure", err)
			}
			if fake.homeCalls != 1 {
				t.Errorf("EnsureHome calls = %d, want one", fake.homeCalls)
			}
			if fake.cleanupCalls != 1 {
				t.Errorf("Cleanup calls = %d, want one after a failed home", fake.cleanupCalls)
			}
		})
	}
}

func TestBuildRuntimeSandboxWindowsForwardsExtraRoots(t *testing.T) {
	root := t.TempDir()
	extra := t.TempDir()
	blocked := filepath.Join(root, "blocked")
	tests := []struct {
		name        string
		extraRoots  []string
		wantExtra   []string
		wantBlocked []string
	}{
		{
			name:        "extra roots forwarded with blocked paths",
			extraRoots:  []string{extra},
			wantExtra:   []string{extra},
			wantBlocked: []string{blocked},
		},
		{
			name:        "nil extra roots keep defaults",
			wantBlocked: []string{blocked},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			fake := &fakeWindowsStartup{
				bashInfo: builtin.BashLaunchInfo{Path: `C:\Git\usr\bin\bash.exe`},
				sandbox:  windowsTestSandbox(t, root),
			}
			cfg := config.Config{
				Sandbox: config.SandboxConfig{Enabled: true},
				Paths:   config.PathsConfig{BlockedPaths: []string{blocked}},
			}

			decision, err := buildRuntimeSandboxWindows(context.Background(), &cfg, root, root, t.TempDir(), runtimeBuildOptions{
				ExtraRoots: tt.extraRoots,
			}, fake.seam())
			if err != nil {
				t.Fatalf("buildRuntimeSandboxWindows() error = %v", err)
			}
			if decision.Status != "active" {
				t.Errorf("status = %q, want active", decision.Status)
			}
			if !slices.Equal(fake.lastOptions.ExtraWritableRoots, tt.wantExtra) {
				t.Errorf("ExtraWritableRoots = %q, want %q", fake.lastOptions.ExtraWritableRoots, tt.wantExtra)
			}
			if !slices.Equal(fake.lastOptions.BlockedPaths, tt.wantBlocked) {
				t.Errorf("BlockedPaths = %q, want %q", fake.lastOptions.BlockedPaths, tt.wantBlocked)
			}
		})
	}
}

func TestBuildRuntimeSandboxWindowsFailedHomeCannotDegrade(t *testing.T) {
	root := t.TempDir()
	setupErr := errors.New("create sandbox home dir: access denied")
	cleanupErr := errors.New("release session desktop")
	fake := &fakeWindowsStartup{
		bashInfo:      builtin.BashLaunchInfo{Path: `C:\Git\usr\bin\bash.exe`},
		sandbox:       windowsTestSandbox(t, root),
		ensureHomeErr: setupErr,
		cleanupErr:    cleanupErr,
	}
	cfg := config.Config{Sandbox: config.SandboxConfig{Enabled: true}}

	decision, err := buildRuntimeSandboxWindows(context.Background(), &cfg, root, root, t.TempDir(), runtimeBuildOptions{
		SandboxStatus: "active",
	}, fake.seam())
	if err == nil {
		t.Fatal("expected a hard error after a failed sandbox home")
	}
	if decision != (windowsSandboxDecision{}) {
		t.Errorf("decision = %#v, want none", decision)
	}
	if !strings.Contains(err.Error(), "sandbox was active for this run but is not available in this phase") {
		t.Errorf("error = %v, want the forwarded-active wording", err)
	}
	if !errors.Is(err, setupErr) || !errors.Is(err, cleanupErr) {
		t.Errorf("error = %v, want both the setup and cleanup failures", err)
	}
	if !errors.Is(err, sandbox.ErrSandboxCleanup) {
		t.Errorf("error = %v, want ErrSandboxCleanup", err)
	}
}
