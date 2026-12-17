package tui

import (
	"errors"
	"io"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/luispabon/steiner/internal/agent"
	"github.com/luispabon/steiner/internal/config"
	"github.com/luispabon/steiner/internal/interactive"
	"github.com/luispabon/steiner/internal/oneshot"
	"github.com/luispabon/steiner/internal/provider"
	"github.com/luispabon/steiner/internal/quota"
	"github.com/luispabon/steiner/internal/sandbox"
	"github.com/luispabon/steiner/internal/update"
	"github.com/luispabon/steiner/internal/usagestats"
)

func appConfigTestConfig(alias string) config.Config {
	return config.Config{
		Providers: map[string]config.ProviderConfig{
			"local": {Type: config.ProviderTypeOpenAICompat, BaseURL: "http://localhost:11434/v1"},
		},
		Models: config.ModelsConfig{
			Effective: config.EffectiveModelAssignments{
				DefaultModel:            alias,
				ActiveOrchestratorModel: alias,
			},
			Definitions: map[string]config.ModelConfig{alias: {Provider: "local", ID: alias}},
		},
	}
}

func TestStartupTUIModelConfigUsesAliasForDisplayModel(t *testing.T) {
	t.Parallel()
	cfg := config.Config{Models: config.ModelsConfig{
		Definitions: map[string]config.ModelConfig{
			"luna": {Provider: "codex", ID: "gpt-5.6-luna"},
		},
		Effective: config.EffectiveModelAssignments{
			DefaultModel:            "luna",
			ActiveOrchestratorModel: "luna",
		},
	}}

	tuiCfg, selected := startupTUIModelConfig(cfg)
	if got, want := tuiCfg.Model, "luna"; got != want {
		t.Fatalf("startup TUI model = %q, want alias %q", got, want)
	}
	if got, want := tuiCfg.CurrentModelAlias, "luna"; got != want {
		t.Fatalf("startup TUI current model alias = %q, want %q", got, want)
	}
	if selected.ID != "gpt-5.6-luna" {
		t.Fatalf("selected backend model ID = %q, want gpt-5.6-luna", selected.ID)
	}
}

func TestBuildAppConfigProjectsStartupState(t *testing.T) {
	t.Parallel()
	sess, err := interactive.NewSession(interactive.Dependencies{})
	if err != nil {
		t.Fatalf("NewSession: %v", err)
	}
	cfg := config.Config{
		Providers: map[string]config.ProviderConfig{
			"local": {Type: config.ProviderTypeOpenAICompat, BaseURL: "http://localhost:11434/v1"},
		},
		Models: config.ModelsConfig{
			Definitions: map[string]config.ModelConfig{
				"alpha": {Provider: "local", ID: "alpha-id", Advanced: config.AdvancedConfig{Limits: config.AdvancedLimitsConfig{ContextWindow: 4096}}},
				"beta":  {Provider: "local", ID: "beta-id"},
			},
			Effective: config.EffectiveModelAssignments{
				ProfileName:             "work",
				DefaultModel:            "alpha",
				ActiveOrchestratorModel: "alpha",
			},
			Profiles: map[string]config.ModelProfile{
				"work": {DefaultModel: "alpha"},
			},
		},
		Sandbox:     config.SandboxConfig{Enabled: false, DisabledBy: config.SandboxDisabledByProjectConfig},
		SubAgent:    config.SubAgentConfig{Enabled: true},
		LSP:         config.LSPConfig{Enabled: true},
		Paths:       config.PathsConfig{ExcludePatterns: []string{"ok.txt", "aa{"}},
		UpdateCheck: config.UpdateCheckConfig{Enabled: true, IntervalHours: 1},
		TUI:         config.TUIConfig{QuotaRefreshInterval: config.MustDuration("2m")},
	}
	var resolved []string
	entries := []ModelEntry{{Ref: "alpha", Current: true}}
	updates := make(chan []ModelEntry, 1)
	store := &tuiTestSessionStore{}
	cleanup := NewWorktreeCleanupPlan(nil, nil)
	steers := sess.ActiveRunController().SteerQueue()
	recorder := new(usagestats.Recorder)
	imageStore := agent.NewImageStore(t.TempDir())
	vision := agent.NewVisionCapabilities(false)
	quotaSvc := quota.NewService(quota.ServiceOptions{})
	t.Cleanup(quotaSvc.Close)
	diagnosticsSink := &fakeDevLogSink{enabled: true}
	frameStatsSink := &fakeDevLogSink{enabled: true}
	cleanupCalls := 0
	var factoryIdentity oneshot.RunIdentity
	params := AppConfigParams{
		Config:              cfg,
		ModelEntries:        entries,
		ModelEntriesUpdates: updates,
		InitialMode:         string(sess.Mode()),
		OrchestrationLevel:  string(sess.OrchestrationLevel()),
		HomeDir:             "/home/test",
		WorkingDir:          "/work",
		Version:             "v1.2.3",
		Channel:             "stable",
		SkillNames:          []string{"review"},
		SkillDescriptions:   map[string]string{"review": "review code"},
		SkillSources:        map[string]string{"review": "project"},
		Controller:          sess,
		SteerQueue:          steers,
		SessionStore:        store,
		WorktreeCleanup:     cleanup,
		SandboxStatus:       "bypassed",
		SandboxDetail:       "docker unavailable",
		ConfigWarnings:      []string{"config warning"},
		MCPEnabled:          true,
		MCPServers:          []MCPServerStatus{{Name: "srv"}},
		MCPToolOrigins:      map[string]MCPToolOrigin{"mcp__srv__t": {Server: "srv", Tool: "t"}},
		PollLSPStates:       func() []LSPServerStatus { return []LSPServerStatus{{Name: "gopls"}} },
		Recorder:            recorder,
		Quota:               quotaSvc,
		FrameStats:          frameStatsSink,
		Diagnostics:         diagnosticsSink,
		ImageStore:          imageStore,
		VisionCapabilities:  vision,
		OneshotRunnerFactory: func(identity oneshot.RunIdentity) oneshot.PhaseRunnerFactory {
			factoryIdentity = identity
			return nil
		},
		SessionResetCleanup: func() { cleanupCalls++ },
		FetchReleaseNotesFunc: func() (update.ReleaseNotes, error) {
			return update.ReleaseNotes{TagName: "v1.2.3"}, nil
		},
		AutoReleaseNotes: true,
		ResolveModel: func(alias string) (provider.ResolvedModel, error) {
			resolved = append(resolved, alias)
			if alias == "beta" {
				return provider.ResolvedModel{}, errors.New("unknown alias")
			}
			return provider.ResolvedModel{
				Reasoning:                 provider.ReasoningCapabilities{SupportedEfforts: []string{"low", "high"}},
				ReasoningConfiguredEffort: "high",
				ReasoningEffectiveEffort:  "low",
			}, nil
		},
	}
	got, err := BuildAppConfig(params)
	if err != nil {
		t.Fatalf("BuildAppConfig() error = %v", err)
	}

	if got.Model != "alpha" || got.CurrentModelAlias != "alpha" {
		t.Fatalf("model = %q, current alias = %q, want alpha", got.Model, got.CurrentModelAlias)
	}
	if !slices.Equal(got.ModelNames, []string{"alpha", "beta"}) {
		t.Fatalf("model names = %v, want sorted aliases", got.ModelNames)
	}
	if got.ModelBackendAlias["alpha-id"] != "alpha" || got.ModelContexts["alpha"] != 4096 {
		t.Fatalf("backend aliases = %v, contexts = %v", got.ModelBackendAlias, got.ModelContexts)
	}
	if got.ModelBaseURLs["alpha"] != "http://localhost:11434/v1" || got.ModelProviderNames["alpha"] != "local" {
		t.Fatalf("base urls = %v, provider names = %v", got.ModelBaseURLs, got.ModelProviderNames)
	}
	if got.ProviderBaseURL != "http://localhost:11434/v1" || got.ProviderName != "local" {
		t.Fatalf("provider = %q (%q), want local provider", got.ProviderName, got.ProviderBaseURL)
	}
	if got.ProfileName != "work" || !slices.Equal(got.ProfileNames, []string{"work"}) {
		t.Fatalf("profile = %q, names = %v", got.ProfileName, got.ProfileNames)
	}
	if _, ok := got.ProfilePreviews["work"]; !ok {
		t.Fatalf("profile previews = %v, want work", got.ProfilePreviews)
	}
	if got.InitialMode != string(sess.Mode()) || got.OrchestrationLevel != string(sess.OrchestrationLevel()) {
		t.Fatalf("mode = %q, orchestration = %q", got.InitialMode, got.OrchestrationLevel)
	}
	if got.HomeDir != "/home/test" || got.WorkingDir != "/work" || got.Version != "v1.2.3" || got.MaxTurns != 0 {
		t.Fatalf("paths/version = %q %q %q %d", got.HomeDir, got.WorkingDir, got.Version, got.MaxTurns)
	}
	if !slices.Equal(got.SkillNames, []string{"review"}) || got.SkillDescriptions["review"] != "review code" || got.SkillSources["review"] != "project" {
		t.Fatalf("skills = %v %v %v", got.SkillNames, got.SkillDescriptions, got.SkillSources)
	}
	if got.Controller != sess || got.SteerQueue != steers {
		t.Fatalf("controller/steer queue not carried through")
	}
	if got.SessionStore != store || got.WorktreeCleanup != cleanup {
		t.Fatalf("session store/worktree cleanup not carried through")
	}
	if got.SandboxStatus != "bypassed" || got.SandboxDetail != "docker unavailable" || got.SandboxActiveNotice != "" || got.SandboxDisabledBy != config.SandboxDisabledByProjectConfig {
		t.Fatalf("sandbox = %q %q %q %q", got.SandboxStatus, got.SandboxDetail, got.SandboxActiveNotice, got.SandboxDisabledBy)
	}
	if !slices.Equal(got.ConfigWarnings, []string{"config warning"}) {
		t.Fatalf("config warnings = %v", got.ConfigWarnings)
	}
	if len(got.DevLogWarnings) != 1 || !strings.Contains(got.DevLogWarnings[0], "entry 2") {
		t.Fatalf("dev log warnings = %v, want one entry 2 warning", got.DevLogWarnings)
	}
	if !got.SubAgentsEnabled || !got.LSPEnabled {
		t.Fatalf("sub-agents = %v, LSP = %v, want both enabled", got.SubAgentsEnabled, got.LSPEnabled)
	}
	if !got.MCPEnabled || len(got.MCPServers) != 1 || got.MCPToolOrigins["mcp__srv__t"].Tool != "t" {
		t.Fatalf("MCP = %v %v %v", got.MCPEnabled, got.MCPServers, got.MCPToolOrigins)
	}
	if got.PollLSPStatesFunc == nil || len(got.PollLSPStatesFunc()) != 1 {
		t.Fatal("poll LSP states callback not carried through")
	}
	if got.QuotaRefreshInterval != 2*time.Minute {
		t.Fatalf("quota refresh interval = %v, want 2m", got.QuotaRefreshInterval)
	}
	if got.Recorder != recorder || got.ImageStore != imageStore || got.VisionCapabilities != vision || got.Quota != quotaSvc {
		t.Fatalf("runtime services not carried through: recorder=%p image=%p vision=%p quota=%p", got.Recorder, got.ImageStore, got.VisionCapabilities, got.Quota)
	}
	if got.Diagnostics != diagnosticsSink || got.FrameStats != frameStatsSink {
		t.Fatalf("sinks = %v %v, want diagnostics and frame stats sinks", got.Diagnostics, got.FrameStats)
	}
	if got.OneshotRunnerFactory == nil {
		t.Fatal("OneshotRunnerFactory = nil, want carried builder")
	}
	got.OneshotRunnerFactory(oneshot.RunIdentity{ID: "factory-run"})
	if factoryIdentity.ID != "factory-run" {
		t.Fatalf("factory identity = %q, want factory-run", factoryIdentity.ID)
	}
	if got.SessionResetCleanup == nil {
		t.Fatal("SessionResetCleanup = nil, want carried cleanup")
	}
	got.SessionResetCleanup()
	if cleanupCalls != 1 {
		t.Fatalf("SessionResetCleanup calls = %d, want 1", cleanupCalls)
	}
	if got.ModelEntriesUpdates != updates || !reflect.DeepEqual(got.Entries, entries) {
		t.Fatalf("model entries = %v, updates = %p", got.Entries, got.ModelEntriesUpdates)
	}
	if got.FetchReleaseNotesFunc == nil || !got.AutoReleaseNotes {
		t.Fatal("release notes config not carried through")
	}
	if notes, err := got.FetchReleaseNotesFunc(); err != nil || notes.TagName != "v1.2.3" {
		t.Fatalf("release notes = %+v, err = %v", notes, err)
	}
	if got.Notifier == nil {
		t.Fatal("notifier = nil, want service")
	}
	if available, reason := got.Notifier.Availability(); available || !strings.Contains(reason, "disabled") {
		t.Fatalf("notifier availability = %v (%q), want disabled", available, reason)
	}
	if got.CheckUpdateFunc == nil {
		t.Fatal("CheckUpdateFunc = nil, want closure when update_check is enabled")
	}

	caps, efforts := got.ResolveReasoningFunc()
	if !slices.Equal(resolved, []string{"alpha", "beta"}) {
		t.Fatalf("resolved aliases = %v, want sorted definitions", resolved)
	}
	if _, ok := caps["beta"]; ok {
		t.Fatalf("caps for failed alias beta = %v, want absent", caps["beta"])
	}
	if !slices.Equal(caps["alpha"].SupportedEfforts, []string{"low", "high"}) || efforts["alpha"] != "high" {
		t.Fatalf("resolved reasoning = %v, efforts = %v", caps, efforts)
	}
	if caps, effort := got.ResolveReasoningForAliasFunc("alpha"); !slices.Equal(caps.SupportedEfforts, []string{"low", "high"}) || effort != "low" {
		t.Fatalf("alias reasoning = %v, effort = %q", caps, effort)
	}
	if caps, effort := got.ResolveReasoningForAliasFunc("beta"); len(caps.SupportedEfforts) != 0 || effort != "" {
		t.Fatalf("failed alias reasoning = %v, effort = %q, want empty", caps, effort)
	}
}

func TestBuildAppConfigProjectsQuotaRefreshInterval(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name     string
		interval string
		want     time.Duration
	}{
		{name: "configured interval", interval: "2m", want: 2 * time.Minute},
		{name: "zero disables refresh", interval: "0s", want: 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := appConfigTestConfig("test-model")
			cfg.TUI.QuotaRefreshInterval = config.MustDuration(tt.interval)
			got, err := BuildAppConfig(AppConfigParams{Config: cfg})
			if err != nil {
				t.Fatalf("BuildAppConfig() error = %v", err)
			}
			if got.QuotaRefreshInterval != tt.want {
				t.Fatalf("quota refresh interval = %v, want %v", got.QuotaRefreshInterval, tt.want)
			}
		})
	}
}

func TestBuildAppConfigProjectsSandboxActiveNotice(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name   string
		status string
		docker bool
	}{
		{name: "active status projects host notice", status: "active"},
		{name: "active status with docker restricted", status: "active", docker: true},
		{name: "bypassed status has no notice", status: "bypassed"},
		{name: "unavailable status has no notice", status: "unavailable"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := appConfigTestConfig("test-model")
			cfg.Sandbox.Enabled = tt.status == "active"
			cfg.Permissions.Docker = tt.docker
			got, err := BuildAppConfig(AppConfigParams{Config: cfg, SandboxStatus: tt.status})
			if err != nil {
				t.Fatalf("BuildAppConfig() error = %v", err)
			}
			want := sandbox.ActiveStatusNotice(runtime.GOOS, tt.docker, tt.status)
			if got.SandboxActiveNotice != want {
				t.Fatalf("SandboxActiveNotice = %q, want %q", got.SandboxActiveNotice, want)
			}
			if tt.status != "active" && got.SandboxActiveNotice != "" {
				t.Fatalf("inactive status notice = %q, want empty", got.SandboxActiveNotice)
			}
		})
	}
}

func TestBuildAppConfigHandlesNilResolveModel(t *testing.T) {
	t.Parallel()
	got, err := BuildAppConfig(AppConfigParams{Config: appConfigTestConfig("alpha")})
	if err != nil {
		t.Fatalf("BuildAppConfig() error = %v", err)
	}
	caps, efforts := got.ResolveReasoningFunc()
	if caps != nil || len(efforts) != 0 {
		t.Fatalf("nil resolver reasoning = %v, efforts = %v, want nil and empty", caps, efforts)
	}
	aliasCaps, effort := got.ResolveReasoningForAliasFunc("alpha")
	if len(aliasCaps.SupportedEfforts) != 0 || effort != "" {
		t.Fatalf("nil resolver alias reasoning = %v, effort = %q, want empty", aliasCaps, effort)
	}
}

func TestBuildAppConfigUpdateCheckFollowsConfig(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		enabled bool
	}{
		{name: "disabled", enabled: false},
		{name: "enabled", enabled: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := appConfigTestConfig("test-model")
			cfg.UpdateCheck.Enabled = tt.enabled
			got, err := BuildAppConfig(AppConfigParams{Config: cfg})
			if err != nil {
				t.Fatalf("BuildAppConfig() error = %v", err)
			}
			if (got.CheckUpdateFunc != nil) != tt.enabled {
				t.Fatalf("CheckUpdateFunc non-nil = %v, want %v", got.CheckUpdateFunc != nil, tt.enabled)
			}
		})
	}
}

func startupViewContent(t *testing.T, app *App) string {
	t.Helper()
	prog := app.NewProgram(
		tea.WithInput(strings.NewReader("")),
		tea.WithOutput(io.Discard),
		tea.WithoutRenderer(),
		tea.WithoutSignalHandler(),
		tea.WithWindowSize(80, 24),
	)
	done := make(chan tea.Model, 1)
	go func() {
		final, _ := prog.Run()
		done <- final
	}()
	prog.Quit()

	select {
	case final := <-done:
		model, ok := final.(*Model)
		if !ok {
			t.Fatalf("final model type = %T, want *Model", final)
		}
		// Apply the window size directly so the render is deterministic
		// regardless of message ordering inside the program's event loop.
		sized, _ := model.Update(tea.WindowSizeMsg{Width: 80, Height: 24})
		model, ok = sized.(*Model)
		if !ok {
			t.Fatalf("sized model type = %T, want *Model", sized)
		}
		return model.View().Content
	case <-time.After(5 * time.Second):
		t.Fatal("TUI program did not exit after Quit")
		return ""
	}
}

// TestBuildAppConfigSeedsSandboxDisabledBy pins the wiring behind the
// --set-specific startup notice. Interactive runs emit emitSandboxWarning
// before the TUI event sink exists, so the TUI startup notice is the only
// place the disabling source reaches the user.
func TestBuildAppConfigSeedsSandboxDisabledBy(t *testing.T) {
	sess, err := interactive.NewSession(interactive.Dependencies{})
	if err != nil {
		t.Fatalf("NewSession: %v", err)
	}
	cfg := appConfigTestConfig("test-model")
	cfg.Sandbox.Enabled = false
	cfg.Sandbox.DisabledBy = config.SandboxDisabledByCLISet

	tuiCfg, err := BuildAppConfig(AppConfigParams{
		Config:             cfg,
		InitialMode:        string(sess.Mode()),
		OrchestrationLevel: string(sess.OrchestrationLevel()),
		Controller:         sess,
		SteerQueue:         sess.ActiveRunController().SteerQueue(),
		SandboxStatus:      "bypassed",
	})
	if err != nil {
		t.Fatalf("BuildAppConfig() error = %v", err)
	}
	if tuiCfg.SandboxDisabledBy != config.SandboxDisabledByCLISet {
		t.Fatalf("SandboxDisabledBy = %q, want %q", tuiCfg.SandboxDisabledBy, config.SandboxDisabledByCLISet)
	}
	app, err := NewApp(tuiCfg)
	if err != nil {
		t.Fatal(err)
	}
	if got := startupViewContent(t, app); !strings.Contains(got, "sandbox bypassed by --set sandbox.enabled=false") {
		t.Fatalf("TUI view does not name --set as the sandbox bypass source:\n%s", got)
	}
}

// TestBuildAppConfigSeedsConfigWarnings pins the startup delivery path for the
// project_context.max_tokens deprecation warning: BuildAppConfig copies the
// runtime's config warnings into the TUI config, and the TUI seeds those lines
// into the content view at startup.
func TestBuildAppConfigSeedsConfigWarnings(t *testing.T) {
	sess, err := interactive.NewSession(interactive.Dependencies{})
	if err != nil {
		t.Fatalf("NewSession: %v", err)
	}
	tuiCfg, err := BuildAppConfig(AppConfigParams{
		Config:             appConfigTestConfig("test-model"),
		InitialMode:        string(sess.Mode()),
		OrchestrationLevel: string(sess.OrchestrationLevel()),
		Controller:         sess,
		SteerQueue:         sess.ActiveRunController().SteerQueue(),
		ConfigWarnings:     config.ProjectContextWarnings(config.Config{ProjectContext: config.ProjectContextConfig{MaxTokens: 64}}),
	})
	if err != nil {
		t.Fatalf("BuildAppConfig() error = %v", err)
	}
	if !strings.Contains(strings.Join(tuiCfg.ConfigWarnings, "\n"), "max_tokens is deprecated") {
		t.Fatalf("ConfigWarnings = %v, want max_tokens deprecation", tuiCfg.ConfigWarnings)
	}
	app, err := NewApp(tuiCfg)
	if err != nil {
		t.Fatal(err)
	}
	if got := startupViewContent(t, app); !strings.Contains(got, "max_tokens is deprecated") {
		t.Fatalf("TUI view does not contain the config warning:\n%s", got)
	}
}

func TestExcludePatternDevLogWarningsReportsPositionAndReason(t *testing.T) {
	t.Parallel()
	patterns := []string{"ok.txt", "aa{", "src/{gen,out}", "[abc"}

	got := excludePatternDevLogWarnings(patterns)
	want := []string{
		"paths.exclude_patterns entry 2: unmatched brace; the entry is ignored",
		"paths.exclude_patterns entry 4: invalid pattern; the entry is ignored",
	}
	if !slices.Equal(got, want) {
		t.Fatalf("excludePatternDevLogWarnings() = %q, want %q", got, want)
	}
	for _, warning := range got {
		if strings.Contains(warning, "aa{") || strings.Contains(warning, "[abc") {
			t.Errorf("warning restates configured pattern text: %q", warning)
		}
	}
}

func TestExcludePatternDevLogWarningsSilentForValidPatterns(t *testing.T) {
	t.Parallel()
	for _, patterns := range [][]string{nil, {}, {"src/{gen,out}", "**/fixtures", "*.log", "build/"}} {
		if got := excludePatternDevLogWarnings(patterns); len(got) != 0 {
			t.Errorf("excludePatternDevLogWarnings(%v) = %q, want no warnings", patterns, got)
		}
	}
}

func TestExcludePatternDevLogWarningsBoundsReports(t *testing.T) {
	t.Parallel()
	patterns := make([]string, 11)
	for i := range patterns {
		patterns[i] = "a{"
	}

	got := excludePatternDevLogWarnings(patterns)
	if len(got) != 9 {
		t.Fatalf("warnings = %d, want 8 entries plus an overflow line: %q", len(got), got)
	}
	if want := "paths.exclude_patterns entry 1: unmatched brace; the entry is ignored"; got[0] != want {
		t.Errorf("first warning = %q, want %q", got[0], want)
	}
	if want := "paths.exclude_patterns: 3 more invalid entries not listed"; got[8] != want {
		t.Errorf("overflow warning = %q, want %q", got[8], want)
	}
}
