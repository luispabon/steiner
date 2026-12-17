package tui

import (
	"context"
	"fmt"
	"os"
	"runtime"
	"sort"
	"time"

	"github.com/luispabon/steiner/internal/agent"
	"github.com/luispabon/steiner/internal/config"
	"github.com/luispabon/steiner/internal/interactive"
	"github.com/luispabon/steiner/internal/notify"
	"github.com/luispabon/steiner/internal/provider"
	"github.com/luispabon/steiner/internal/quota"
	"github.com/luispabon/steiner/internal/sandbox"
	"github.com/luispabon/steiner/internal/tool"
	"github.com/luispabon/steiner/internal/update"
	"github.com/luispabon/steiner/internal/usagestats"
)

// AppConfigParams carries the plain runtime values and callbacks the
// composition root hands to BuildAppConfig. Callbacks cover work the TUI
// cannot do itself, such as resolving models or polling live manager state.
type AppConfigParams struct {
	Config config.Config

	ModelEntries        []ModelEntry
	ModelEntriesUpdates <-chan []ModelEntry

	InitialMode        string
	OrchestrationLevel string
	HomeDir            string
	WorkingDir         string
	Version            string
	// Channel is the release channel the binary was built for.
	Channel           string
	SkillNames        []string
	SkillDescriptions map[string]string
	SkillSources      map[string]string
	Controller        interactive.Controller
	SteerQueue        *agent.SteerQueue
	SessionStore      SessionLister
	WorktreeCleanup   *WorktreeCleanupPlan

	SandboxStatus  string
	SandboxDetail  string
	ConfigWarnings []string

	MCPEnabled     bool
	MCPServers     []MCPServerStatus
	MCPToolOrigins map[string]MCPToolOrigin
	// PollLSPStates supplies the live LSP snapshot for each ticker frame.
	PollLSPStates func() []LSPServerStatus

	Recorder           *usagestats.Recorder
	Quota              *quota.Service
	FrameStats         FrameStatsSink
	Diagnostics        DiagnosticsSink
	ImageStore         *agent.ImageStore
	VisionCapabilities *agent.VisionCapabilities

	OneshotRunnerFactory OneshotRunnerFactoryBuilder
	SessionResetCleanup  func()

	// ResolveModel resolves a model alias for the reasoning projections.
	ResolveModel          func(alias string) (provider.ResolvedModel, error)
	FetchReleaseNotesFunc func() (update.ReleaseNotes, error)
	AutoReleaseNotes      bool
}

// BuildAppConfig derives the TUI startup Config from the runtime values and
// callbacks in p. It returns a nil error; the error result is reserved for
// callers that expect a fallible build.
func BuildAppConfig(p AppConfigParams) (Config, error) {
	cfg := p.Config
	startupCfg, selected := startupTUIModelConfig(cfg)
	selectedProviderBaseURL := ""
	selectedProviderName := ""
	if providerCfg, ok := cfg.Providers[selected.Provider]; ok {
		selectedProviderBaseURL = providerCfg.BaseURL
		selectedProviderName = selected.Provider
	}
	projection := interactive.BuildModelProjection(cfg)
	tuiCfg := Config{
		Model:                startupCfg.Model,
		Entries:              p.ModelEntries,
		ModelEntriesUpdates:  p.ModelEntriesUpdates,
		ModelNames:           projection.AliasNames,
		ModelBackendAlias:    projection.BackendAliases,
		ModelContexts:        projection.ContextSizes,
		ModelBaseURLs:        projection.BaseURLs,
		ModelProviderNames:   projection.ProviderNames,
		CurrentModelAlias:    startupCfg.CurrentModelAlias,
		ProfileName:          cfg.Models.Effective.ProfileName,
		ProfileNames:         interactive.SortedProfileNames(cfg.Models.Profiles),
		ProfilePreviews:      interactive.BuildProfilePreviews(cfg.Models.Profiles),
		InitialMode:          p.InitialMode,
		ProviderBaseURL:      selectedProviderBaseURL,
		ProviderName:         selectedProviderName,
		HomeDir:              p.HomeDir,
		WorkingDir:           p.WorkingDir,
		Version:              p.Version,
		SkillNames:           p.SkillNames,
		SkillDescriptions:    p.SkillDescriptions,
		SkillSources:         p.SkillSources,
		Controller:           p.Controller,
		SteerQueue:           p.SteerQueue,
		SandboxStatus:        p.SandboxStatus,
		SandboxDetail:        p.SandboxDetail,
		SandboxActiveNotice:  sandbox.ActiveStatusNotice(runtime.GOOS, cfg.Permissions.Docker, p.SandboxStatus),
		SandboxDisabledBy:    cfg.Sandbox.DisabledBy,
		ConfigWarnings:       p.ConfigWarnings,
		DevLogWarnings:       excludePatternDevLogWarnings(cfg.Paths.ExcludePatterns),
		WorktreeCleanup:      p.WorktreeCleanup,
		SubAgentsEnabled:     cfg.SubAgent.Enabled,
		OrchestrationLevel:   p.OrchestrationLevel,
		MCPEnabled:           p.MCPEnabled,
		MCPServers:           p.MCPServers,
		MCPToolOrigins:       p.MCPToolOrigins,
		LSPEnabled:           cfg.LSP.Enabled,
		PollLSPStatesFunc:    p.PollLSPStates,
		Recorder:             p.Recorder,
		Quota:                p.Quota,
		QuotaRefreshInterval: time.Duration(cfg.TUI.QuotaRefreshInterval.Duration()),
		FrameStats:           p.FrameStats,
		Diagnostics:          p.Diagnostics,
		ImageStore:           p.ImageStore,
		VisionCapabilities:   p.VisionCapabilities,
		OneshotRunnerFactory: p.OneshotRunnerFactory,
		SessionResetCleanup:  p.SessionResetCleanup,
	}
	if p.SessionStore != nil {
		tuiCfg.SessionStore = p.SessionStore
	}
	tuiCfg.Notifier = notify.New(notify.Options{
		Enabled:  cfg.DesktopNotifications.Enabled,
		Duration: time.Duration(cfg.DesktopNotifications.Duration) * time.Second,
		AppName:  "steiner",
	})
	tuiCfg.ResolveReasoningFunc = func() (map[string]provider.ReasoningCapabilities, map[string]string) {
		if len(cfg.Models.Definitions) == 0 {
			return nil, nil
		}
		if p.ResolveModel == nil {
			return nil, map[string]string{}
		}
		aliases := make([]string, 0, len(cfg.Models.Definitions))
		for alias := range cfg.Models.Definitions {
			aliases = append(aliases, alias)
		}
		sort.Strings(aliases)
		caps := make(map[string]provider.ReasoningCapabilities)
		efforts := make(map[string]string)
		for _, alias := range aliases {
			rm, err := p.ResolveModel(alias)
			if err != nil {
				continue
			}
			caps[alias] = rm.Reasoning
			efforts[alias] = rm.ReasoningConfiguredEffort
		}
		return caps, efforts
	}
	tuiCfg.ResolveReasoningForAliasFunc = func(alias string) (provider.ReasoningCapabilities, string) {
		if p.ResolveModel == nil {
			return provider.ReasoningCapabilities{}, ""
		}
		rm, err := p.ResolveModel(alias)
		if err != nil {
			return provider.ReasoningCapabilities{}, ""
		}
		return rm.Reasoning, rm.ReasoningEffectiveEffort
	}
	if cfg.UpdateCheck.Enabled {
		tuiCfg.CheckUpdateFunc = func() (latestVersion string, needsUpdate bool) {
			interval := time.Duration(cfg.UpdateCheck.IntervalHours) * time.Hour
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			latest, needs, err := update.CheckCached(ctx, update.DefaultCachePath(), interval, p.Version, "luispabon", "steiner", os.Getenv("STEINER_GITHUB_TOKEN"), p.Channel)
			if err != nil {
				return "", false
			}
			return latest, needs
		}
	}
	tuiCfg.FetchReleaseNotesFunc = p.FetchReleaseNotesFunc
	tuiCfg.AutoReleaseNotes = p.AutoReleaseNotes
	return tuiCfg, nil
}

// startupTUIModelConfig seeds the display model and returns the selected
// backend model config.
func startupTUIModelConfig(cfg config.Config) (Config, config.ModelConfig) {
	activeModel := config.SelectedModelRef(cfg.Models.Effective)
	return Config{Model: activeModel, CurrentModelAlias: activeModel}, interactive.SelectedModelConfig(cfg)
}

// excludePatternDevLogWarnings formats the malformed paths.exclude_patterns
// entries for the TUI developer error log. Positions are one-based and reasons
// are the fixed strings from internal/tool, so no configured pattern text
// appears; reports are capped and the overflow becomes a count. The warnings go
// only to the error log: they are not emitted as events, so they never reach
// the conversation, stdout, or a tool result.
func excludePatternDevLogWarnings(patterns []string) []string {
	invalid, total := tool.InvalidWorkspaceExcludePatterns(patterns)
	if total == 0 {
		return nil
	}
	warnings := make([]string, 0, len(invalid)+1)
	for _, entry := range invalid {
		warnings = append(warnings, fmt.Sprintf("paths.exclude_patterns entry %d: %s; the entry is ignored", entry.Index+1, entry.Reason))
	}
	if remaining := total - len(invalid); remaining > 0 {
		warnings = append(warnings, fmt.Sprintf("paths.exclude_patterns: %d more invalid entries not listed", remaining))
	}
	return warnings
}
