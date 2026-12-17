package main

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/spf13/cobra"

	"github.com/luispabon/steiner/internal/config"
	"github.com/luispabon/steiner/internal/evt"
	"github.com/luispabon/steiner/internal/output"
	"github.com/luispabon/steiner/internal/provider"
	"github.com/luispabon/steiner/internal/tool"
	"github.com/luispabon/steiner/internal/tool/builtin"
)

func stubRuntimeOptionsWarmup(t *testing.T) {
	t.Helper()
	oldWarm := warmModelsDevIndex
	t.Cleanup(func() { warmModelsDevIndex = oldWarm })
	warmModelsDevIndex = func(*provider.Resolver, context.Context) <-chan struct{} {
		done := make(chan struct{})
		close(done)
		return done
	}
}

func prepareRuntimeOptionsIsolation(t *testing.T) {
	t.Helper()
	setUserHome(t, t.TempDir())
	useSeededModelsDevCache(t)
	stubRuntimeOptionsWarmup(t)
}

func newRuntimeOptionsCommand(t *testing.T) (*cobra.Command, *bytes.Buffer, *bytes.Buffer) {
	t.Helper()
	cmd := &cobra.Command{}
	cmd.SetContext(context.Background())
	cmd.SetIn(strings.NewReader(""))
	var stdout, stderr bytes.Buffer
	cmd.SetOut(&stdout)
	cmd.SetErr(&stderr)
	return cmd, &stdout, &stderr
}

func writeRuntimeProjectConfig(t *testing.T, root, contents string) {
	t.Helper()
	dir := filepath.Join(root, ".steiner")
	mustMkdirAll(t, dir)
	writeFile(t, filepath.Join(dir, "config.yaml"), contents)
}

func TestBuildRuntimeFromOptionsConfigTrustOverride(t *testing.T) {
	t.Run("injected trust skips resolution and loads project config at the runtime root", func(t *testing.T) {
		prepareRuntimeOptionsIsolation(t)
		oldInspect := inspectProject
		t.Cleanup(func() { inspectProject = oldInspect })
		inspectProject = func(config.LoadOptions) (config.ProjectInspection, error) {
			t.Fatal("inspectProject must not be called when ConfigTrust is supplied")
			return config.ProjectInspection{}, nil
		}

		projectRoot := t.TempDir()
		writeRuntimeProjectConfig(t, projectRoot, "limits:\n  max_turns: 17\n")
		cmd, _, _ := newRuntimeOptionsCommand(t)
		trust := config.ProjectTrustTrusted
		flags := &cliFlags{}
		rt, err := buildRuntimeFromOptions(context.Background(), cmd, flags, runtimeOptions{
			ProjectRoot:           projectRoot,
			WorkDir:               projectRoot,
			ConfigTrust:           &trust,
			Events:                evt.NoopSink{},
			ConfigureGlobalLogger: false,
		})
		if err != nil {
			t.Fatalf("buildRuntimeFromOptions() error = %v", err)
		}
		defer closeRuntime(&rt)

		if got := rt.cfg.Limits.MaxTurns; got != 17 {
			t.Errorf("limits.max_turns = %d, want 17 from the project config", got)
		}
		if flags.trustResolved || flags.projectTrust != config.ProjectTrustUntrusted {
			t.Fatalf("flags trust state = resolved %v / trust %v, want untouched", flags.trustResolved, flags.projectTrust)
		}
	})

	t.Run("ProjectTrustIgnore skips a malformed project layer", func(t *testing.T) {
		prepareRuntimeOptionsIsolation(t)
		projectRoot := t.TempDir()
		writeRuntimeProjectConfig(t, projectRoot, "limits: [unterminated\n")
		cmd, _, _ := newRuntimeOptionsCommand(t)
		trust := config.ProjectTrustIgnore
		rt, err := buildRuntimeFromOptions(context.Background(), cmd, &cliFlags{}, runtimeOptions{
			ProjectRoot:           projectRoot,
			WorkDir:               projectRoot,
			ConfigTrust:           &trust,
			Events:                evt.NoopSink{},
			ConfigureGlobalLogger: false,
		})
		if err != nil {
			t.Fatalf("buildRuntimeFromOptions() error = %v, want nil", err)
		}
		closeRuntime(&rt)
	})

	t.Run("untrusted refuses an existing project layer", func(t *testing.T) {
		prepareRuntimeOptionsIsolation(t)
		projectRoot := t.TempDir()
		writeRuntimeProjectConfig(t, projectRoot, "limits:\n  max_turns: 17\n")
		cmd, _, _ := newRuntimeOptionsCommand(t)
		trust := config.ProjectTrustUntrusted
		_, err := buildRuntimeFromOptions(context.Background(), cmd, &cliFlags{}, runtimeOptions{
			ProjectRoot:           projectRoot,
			WorkDir:               projectRoot,
			ConfigTrust:           &trust,
			Events:                evt.NoopSink{},
			ConfigureGlobalLogger: false,
		})
		if !errors.Is(err, config.ErrProjectUntrusted) {
			t.Fatalf("buildRuntimeFromOptions() error = %v, want %v", err, config.ErrProjectUntrusted)
		}
	})
}

func TestMergeRuntimeMCPServers(t *testing.T) {
	cfg := config.Config{MCP: config.MCPConfig{Enabled: true, Servers: map[string]config.MCPServerConfig{
		"shared": {
			Enabled: true,
			Command: "config-command",
			Args:    []string{"config-arg"},
			Env:     map[string]string{"CONFIG_SECRET": "config-secret"},
		},
	}}}
	extra := map[string]config.MCPServerConfig{
		"shared": {
			Enabled: true,
			Command: "extra-command",
			Args:    []string{"extra-secret-arg"},
			Env:     map[string]string{"EXTRA_SECRET": "extra-secret"},
			Headers: map[string]string{"Authorization": "Bearer extra-secret-token"},
		},
		"custom": {
			Enabled: true,
			Command: "custom-command",
			Args:    []string{"custom-arg"},
			Env:     map[string]string{"CUSTOM_SECRET": "custom-secret"},
		},
	}

	var stderr bytes.Buffer
	merged := mergeRuntimeMCPServers(cfg, extra, &stderr)
	if got := merged.MCP.Servers["shared"].Command; got != "config-command" {
		t.Fatalf("shared server command = %q, want the config server", got)
	}
	if got := merged.MCP.Servers["custom"].Command; got != "custom-command" {
		t.Fatalf("custom server command = %q, want the extra server", got)
	}
	if _, ok := cfg.MCP.Servers["custom"]; ok {
		t.Fatal("merge mutated the source config server map")
	}
	if _, ok := extra["shared"]; !ok || extra["shared"].Command != "extra-command" {
		t.Fatal("merge mutated the extra server map")
	}
	if !strings.Contains(stderr.String(), "shared") {
		t.Fatalf("stderr = %q, want the colliding server name", stderr.String())
	}
	for _, secret := range []string{
		"extra-secret-arg", "extra-secret", "extra-secret-token", "EXTRA_SECRET",
		"Authorization", "Bearer", "config-secret", "CONFIG_SECRET", "custom-secret", "CUSTOM_SECRET",
	} {
		if strings.Contains(stderr.String(), secret) {
			t.Errorf("stderr = %q, must not contain %q", stderr.String(), secret)
		}
	}

	merged.MCP.Servers["custom"].Env["CUSTOM_SECRET"] = "mutated"
	if got := extra["custom"].Env["CUSTOM_SECRET"]; got != "custom-secret" {
		t.Errorf("extra env = %q after merged map mutation, want custom-secret", got)
	}
}

func TestBuildRuntimeFromOptionsMergesExtraMCPServers(t *testing.T) {
	prepareRuntimeOptionsIsolation(t)
	projectRoot := t.TempDir()
	writeRuntimeProjectConfig(t, projectRoot, `mcp:
  enabled: false
  servers:
    shared:
      enabled: false
      command: config-command
      args: [config-arg]
      env:
        CONFIG_SECRET: config-secret
`)
	cmd, stdout, stderr := newRuntimeOptionsCommand(t)
	var notice bytes.Buffer
	extra := map[string]config.MCPServerConfig{
		"shared": {
			Enabled: true,
			Command: "extra-command",
			Args:    []string{"extra-secret-arg"},
			Env:     map[string]string{"EXTRA_SECRET": "extra-secret"},
			Headers: map[string]string{"Authorization": "Bearer extra-secret-token"},
		},
		"custom": {
			Enabled: false,
			Command: "custom-command",
			Args:    []string{"custom-arg"},
			Env:     map[string]string{"CUSTOM_ENV": "custom-env"},
		},
	}
	trust := config.ProjectTrustTrusted
	logFile := filepath.Join(t.TempDir(), "session.log")
	rt, err := buildRuntimeFromOptions(context.Background(), cmd, &cliFlags{logFile: logFile}, runtimeOptions{
		ProjectRoot:           projectRoot,
		WorkDir:               projectRoot,
		ConfigTrust:           &trust,
		ExtraMCPServers:       extra,
		MCPNoticeWriter:       &notice,
		Events:                evt.NoopSink{},
		ConfigureGlobalLogger: false,
	})
	if err != nil {
		t.Fatalf("buildRuntimeFromOptions() error = %v", err)
	}
	defer closeRuntime(&rt)

	shared, ok := rt.cfg.MCP.Servers["shared"]
	if !ok || shared.Command != "config-command" {
		t.Fatalf("merged shared server = %#v (present %v), want the config server", shared, ok)
	}
	custom, ok := rt.cfg.MCP.Servers["custom"]
	if !ok || custom.Command != "custom-command" {
		t.Fatalf("merged custom server = %#v (present %v), want the extra server", custom, ok)
	}
	if got, want := notice.String(), `mcp server "shared": configured server takes precedence; extra server skipped
`; got != want {
		t.Fatalf("notice = %q, want %q", got, want)
	}
	if stderr.Len() != 0 {
		t.Errorf("command stderr = %q, want the notice on MCPNoticeWriter only", stderr.String())
	}
	if stdout.Len() != 0 {
		t.Errorf("stdout = %q, want empty", stdout.String())
	}
	for _, secret := range []string{"extra-secret-arg", "extra-secret", "extra-secret-token", "EXTRA_SECRET", "Authorization", "Bearer", "config-secret", "CONFIG_SECRET"} {
		if strings.Contains(notice.String(), secret) {
			t.Errorf("notice = %q, must not contain %q", notice.String(), secret)
		}
	}

	extra["custom"] = config.MCPServerConfig{Enabled: true, Command: "mutated-command"}
	sharedExtra := extra["shared"]
	sharedExtra.Args[0] = "mutated-arg"
	sharedExtra.Env["EXTRA_SECRET"] = "mutated"
	extra["shared"] = sharedExtra
	if got := rt.cfg.MCP.Servers["custom"]; got.Command != "custom-command" || !slices.Equal(got.Args, []string{"custom-arg"}) {
		t.Fatalf("runtime custom server changed with caller mutation: %#v", got)
	}
}

func TestBuildRuntimeFromOptionsEventsAndLoggerOwnership(t *testing.T) {
	originalDefault := slog.Default()
	t.Cleanup(func() { slog.SetDefault(originalDefault) })

	t.Run("injected events become the base sink", func(t *testing.T) {
		prepareRuntimeOptionsIsolation(t)
		projectRoot := t.TempDir()
		cmd, stdout, _ := newRuntimeOptionsCommand(t)
		var captured []evt.Event
		base := evt.SinkFunc(func(event evt.Event) { captured = append(captured, event) })
		trust := config.ProjectTrustIgnore
		rt, err := buildRuntimeFromOptions(context.Background(), cmd, &cliFlags{exec: true}, runtimeOptions{
			ProjectRoot:           projectRoot,
			WorkDir:               projectRoot,
			ConfigTrust:           &trust,
			Events:                base,
			ConfigureGlobalLogger: false,
		})
		if err != nil {
			t.Fatalf("buildRuntimeFromOptions() error = %v", err)
		}
		defer closeRuntime(&rt)

		captured = nil
		rt.events.Emit(evt.NewUserInputEvent("hello", "test", nil))
		if len(captured) != 1 || captured[0].Type != evt.EventTypeUserInput {
			t.Fatalf("captured events = %#v, want one user_input event", captured)
		}
		if stdout.Len() != 0 {
			t.Fatalf("stdout = %q, want the injected sink to replace the exec stream", stdout.String())
		}
	})

	t.Run("ConfigureGlobalLogger false leaves slog untouched and creates no slog writer", func(t *testing.T) {
		prepareRuntimeOptionsIsolation(t)
		slog.SetDefault(originalDefault)
		before := slog.Default()
		projectRoot := t.TempDir()
		cmd, _, _ := newRuntimeOptionsCommand(t)
		logFile := filepath.Join(t.TempDir(), "session.log")
		trust := config.ProjectTrustIgnore
		rt, err := buildRuntimeFromOptions(context.Background(), cmd, &cliFlags{logFile: logFile}, runtimeOptions{
			ProjectRoot:           projectRoot,
			WorkDir:               projectRoot,
			ConfigTrust:           &trust,
			Events:                evt.NoopSink{},
			ConfigureGlobalLogger: false,
		})
		if err != nil {
			t.Fatalf("buildRuntimeFromOptions() error = %v", err)
		}
		defer closeRuntime(&rt)

		if slog.Default() != before {
			t.Fatal("ConfigureGlobalLogger false replaced slog.Default")
		}
		if _, statErr := os.Stat(output.SlogPath(logFile)); !os.IsNotExist(statErr) {
			t.Fatalf("slog file stat error = %v, want no slog writer", statErr)
		}
	})

	t.Run("ConfigureGlobalLogger true replaces the process logger", func(t *testing.T) {
		prepareRuntimeOptionsIsolation(t)
		slog.SetDefault(originalDefault)
		before := slog.Default()
		projectRoot := t.TempDir()
		cmd, _, _ := newRuntimeOptionsCommand(t)
		trust := config.ProjectTrustIgnore
		rt, err := buildRuntimeFromOptions(context.Background(), cmd, &cliFlags{}, runtimeOptions{
			ProjectRoot:           projectRoot,
			WorkDir:               projectRoot,
			ConfigTrust:           &trust,
			Events:                evt.NoopSink{},
			ConfigureGlobalLogger: true,
		})
		if err != nil {
			t.Fatalf("buildRuntimeFromOptions() error = %v", err)
		}
		defer closeRuntime(&rt)

		if slog.Default() == before {
			t.Fatal("ConfigureGlobalLogger true left slog.Default unchanged")
		}
	})
}

func TestBuildRuntimeFromOptionsAppliesRootsAndToolEnvOptions(t *testing.T) {
	prepareRuntimeOptionsIsolation(t)
	projectRoot := t.TempDir()
	extraRoot := t.TempDir()
	cmd, _, _ := newRuntimeOptionsCommand(t)

	var captured [][]string
	calls := 0
	options := runtimeOptions{
		ProjectRoot:           projectRoot,
		WorkDir:               projectRoot,
		ExtraRoots:            []string{extraRoot},
		Events:                evt.NoopSink{},
		ConfigureGlobalLogger: false,
		ThreadID:              "thread-1",
		ResumeSessionID:       "resume-1",
		ToolEnvOptions: []func(*builtin.Env){func(env *builtin.Env) {
			calls++
			if env.PathPolicy != nil {
				captured = append(captured, env.PathPolicy.ExtraRoots())
			}
		}},
	}
	trust := config.ProjectTrustIgnore
	options.ConfigTrust = &trust

	rt, err := buildRuntimeFromOptions(context.Background(), cmd, &cliFlags{}, options)
	if err != nil {
		t.Fatalf("buildRuntimeFromOptions() error = %v", err)
	}
	defer closeRuntime(&rt)

	if calls < 2 {
		t.Fatalf("tool env option calls = %d, want the initial and post-sandbox registry builds", calls)
	}
	if len(captured) != calls {
		t.Fatalf("captured path policies = %d, want one per option call (%d)", len(captured), calls)
	}
	for i, roots := range captured {
		if len(roots) != 1 {
			t.Fatalf("registry build %d PathPolicy.ExtraRoots() = %q, want one root", i, roots)
		}
		if !slices.Equal(roots, captured[0]) {
			t.Fatalf("registry build %d roots = %q, want parity with the first build %q", i, roots, captured[0])
		}
	}
	if !slices.Equal(rt.extraRoots, []string{extraRoot}) {
		t.Fatalf("cliRuntime.extraRoots = %q, want [%q]", rt.extraRoots, extraRoot)
	}
	if !rt.skipRunSignals || !rt.skipGlobalResume {
		t.Fatalf("skip flags = run %v / resume %v, want both true for literal false options", rt.skipRunSignals, rt.skipGlobalResume)
	}
	if rt.threadID != "thread-1" || rt.resumeSessionID != "resume-1" {
		t.Fatalf("stored thread/resume = %q/%q, want thread-1/resume-1", rt.threadID, rt.resumeSessionID)
	}

	options.ExtraRoots[0] = t.TempDir()
	mutatedHookCalled := false
	options.ToolEnvOptions[0] = func(*builtin.Env) { mutatedHookCalled = true }
	if !slices.Equal(rt.extraRoots, []string{extraRoot}) {
		t.Fatalf("cliRuntime.extraRoots = %q after caller mutation, want [%q]", rt.extraRoots, extraRoot)
	}

	beforeCalls := calls
	policy := tool.NewPathPolicy(t.TempDir(), config.PathsConfig{})
	probe := &builtin.Env{PathPolicy: &policy}
	for _, opt := range rt.registryEnvOptions() {
		opt(probe)
	}
	if calls != beforeCalls+1 || mutatedHookCalled {
		t.Fatalf("stored hook calls = %d (mutated called %v), want only the original hook", calls-beforeCalls, mutatedHookCalled)
	}
	if got := policy.ExtraRoots(); len(got) != 1 {
		t.Fatalf("registryEnvOptions PathPolicy.ExtraRoots() = %q, want one root", got)
	}
}

func TestLegacyRuntimeConstructorsKeepDefaults(t *testing.T) {
	prepareRuntimeOptionsIsolation(t)
	projectRoot := t.TempDir()
	extraRoot := t.TempDir()
	configPath := filepath.Join(projectRoot, "config.yaml")
	writeFile(t, configPath, "")
	cmd, _, _ := newRuntimeOptionsCommand(t)

	originalDefault := slog.Default()
	t.Cleanup(func() { slog.SetDefault(originalDefault) })

	flags := &cliFlags{configPath: configPath, trustProjectConfig: true}
	rt, err := buildRuntimeWithOptions(context.Background(), cmd, flags, projectRoot, projectRoot, "", runtimeBuildOptions{
		ExtraRoots: []string{extraRoot},
	})
	if err != nil {
		t.Fatalf("buildRuntimeWithOptions() error = %v", err)
	}
	defer closeRuntime(&rt)

	if rt.skipRunSignals || rt.skipGlobalResume {
		t.Fatalf("legacy skip flags = run %v / resume %v, want both false", rt.skipRunSignals, rt.skipGlobalResume)
	}
	if !slices.Equal(rt.extraRoots, []string{extraRoot}) {
		t.Fatalf("legacy cliRuntime.extraRoots = %q, want [%q]", rt.extraRoots, extraRoot)
	}
}

func TestBuildRuntimeFromOptionsZeroValueKeepsLegacyFlags(t *testing.T) {
	// A zero-value cliRuntime literal keeps legacy behavior; only the
	// options-driven constructor records explicit opt-outs.
	var rt cliRuntime
	if rt.skipRunSignals || rt.skipGlobalResume {
		t.Fatal("zero-value cliRuntime must keep legacy signal and resume behavior")
	}
}
