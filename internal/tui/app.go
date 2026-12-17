package tui

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/luispabon/steiner/internal/agent"
	"github.com/luispabon/steiner/internal/evt"
	"github.com/luispabon/steiner/internal/interactive"
	"github.com/luispabon/steiner/internal/notify"
	"github.com/luispabon/steiner/internal/oneshot"
	"github.com/luispabon/steiner/internal/output"
	"github.com/luispabon/steiner/internal/provider"
	"github.com/luispabon/steiner/internal/quota"
	"github.com/luispabon/steiner/internal/tui/prefs"
	"github.com/luispabon/steiner/internal/tui/theme"
	"github.com/luispabon/steiner/internal/update"
	"github.com/luispabon/steiner/internal/usagestats"
)

// notifier delivers desktop notifications on blocking TUI states.
type notifier interface {
	Notify(ctx context.Context, n notify.Notification) error
	Availability() (bool, string)
}

// ApprovalDecision is the selected outcome from an approval prompt.
type ApprovalDecision string

const (
	// ApprovalDecisionAllowOnce approves the tool call once.
	ApprovalDecisionAllowOnce ApprovalDecision = "allow_once"
	// ApprovalDecisionAlwaysAllow approves the tool call and persists the choice.
	ApprovalDecisionAlwaysAllow ApprovalDecision = "always_allow"
	// ApprovalDecisionDeny rejects the tool call.
	ApprovalDecisionDeny ApprovalDecision = "deny"
)

// ApprovalSubmission describes a submitted approval response.
type ApprovalSubmission struct {
	Tool     string
	Mode     string
	Decision ApprovalDecision
}

// Config holds the runtime configuration for the TUI application.
type Config struct {
	// Diagnostics receives developer error log entries for the internal stream.
	// Nil disables the stream.
	Diagnostics DiagnosticsSink

	Model      string
	ModelNames []string
	// Entries seeds the model picker with display metadata before async updates arrive.
	Entries []ModelEntry
	// ModelEntriesUpdates supplies later model picker completions. A closed channel
	// stops model update receives.
	ModelEntriesUpdates <-chan []ModelEntry
	ModelBackendAlias   map[string]string
	ModelContexts       map[string]int
	ModelBaseURLs       map[string]string
	ModelProviderNames  map[string]string
	// ModelReasoningCapabilities maps model alias to its resolved reasoning
	// effort capabilities, used by the /model picker's reasoning step. Models
	// absent from this map, or with no SupportedEfforts, are treated as
	// having no configurable reasoning effort.
	ModelReasoningCapabilities map[string]provider.ReasoningCapabilities
	// ModelReasoningEfforts maps model alias to its config-declared effective
	// reasoning effort (empty when the model uses the default).
	ModelReasoningEfforts map[string]string
	// ResolveReasoningFunc, when non-nil, is invoked asynchronously after the TUI
	// has rendered to resolve reasoning capabilities/efforts for all configured
	// models without blocking startup. When set, ModelReasoningCapabilities and
	// ModelReasoningEfforts may be left unpopulated at Config construction time;
	// the result of this func populates them once resolution completes.
	ResolveReasoningFunc func() (map[string]provider.ReasoningCapabilities, map[string]string)
	// ResolveReasoningForAliasFunc, when non-nil, synchronously resolves reasoning
	// capabilities/effort for a single model alias. Used as an on-demand fallback
	// when the user opens the /model picker and selects a model before
	// ResolveReasoningFunc's batch resolution has completed, so the reasoning
	// picker step isn't silently skipped during that startup window.
	ResolveReasoningForAliasFunc func(alias string) (provider.ReasoningCapabilities, string)
	// CheckUpdateFunc, when non-nil, is invoked asynchronously after the TUI
	// has rendered to check for a newer steiner release without blocking
	// startup. It returns the latest available version string and whether an
	// update is available; a nil/zero result (empty version) means no update
	// check result is available for this run.
	CheckUpdateFunc func() (latestVersion string, needsUpdate bool)
	// FetchReleaseNotesFunc, when non-nil, fetches the release notes of the
	// exact version the binary is running. The TUI invokes it from a tea.Cmd
	// for both the `/release-notes` command and the optional startup display,
	// so neither startup nor the composer blocks on GitHub. A nil func means
	// release notes are unavailable, as on dev builds.
	FetchReleaseNotesFunc func() (update.ReleaseNotes, error)
	// AutoReleaseNotes requests one automatic display at startup. The
	// composition root sets it only for a fresh stable start that the hide
	// preference and the persisted release-notes state allow.
	AutoReleaseNotes bool
	// HideReleaseNotes seeds the automatic-display preference. NewApp also
	// reads it from prefs, so an explicit false does not override a hidden
	// preference.
	HideReleaseNotes bool
	// PollLSPStatesFunc, when non-nil, is polled on every ticker frame while the
	// ticker is running (see needsTicking) to refresh the LSP sidebar row and
	// /lsp overlay from internal/lsp.Manager's live state without importing it.
	PollLSPStatesFunc func() []LSPServerStatus
	// CurrentModelAlias is the alias (not the backend model ID) of the model
	// active at startup, e.g. cfg.Models.Effective.ActiveOrchestratorModel.
	CurrentModelAlias string
	ProfileName       string
	// ProfileNames lists all configured profile names, used to seed the /profile picker.
	ProfileNames []string
	// ProfilePreviews projects each configured profile keyed by its name. Nil
	// or empty means names-only, as for configs without profiles.
	ProfilePreviews map[string]interactive.ProfilePreview
	// InitialMode is the execution mode ("plan" or "build") active at startup,
	// e.g. string(sess.Mode()). Seeds the footer badge and sidebar row before
	// any mode_changed event arrives.
	InitialMode string
	// InitialEnabledSkills lists the skill names enabled at startup (e.g. from a
	// resumed session), matching InitialMode's seeding pattern.
	InitialEnabledSkills []string
	ProviderBaseURL      string
	ProviderName         string
	HomeDir              string
	WorkingDir           string
	MaxTurns             int
	SkillNames           []string
	SkillDescriptions    map[string]string // skill name -> short summary
	SkillSources         map[string]string // skill name -> "project"/"user"/"global"
	Theme                string
	AccentPreset         string
	ShowThinking         bool
	SidebarPosition      string
	SidebarBG            string
	ContentBG            string
	Version              string
	Controller           interactive.Controller
	SteerQueue           *agent.SteerQueue
	SessionStore         SessionLister
	OneshotRunnerFactory OneshotRunnerFactoryBuilder
	// Recorder is the process-wide usage stats recorder; nil when not wired.
	Recorder *usagestats.Recorder
	// Notifier delivers desktop notifications on blocking states; nil disables notifications.
	Notifier notifier
	// ImageStore tracks pasted images saved to disk; nil disables disk persistence.
	ImageStore *agent.ImageStore
	// VisionCapabilities tracks per-model vision capability for the session; nil disables the paste gate.
	VisionCapabilities *agent.VisionCapabilities
	// SessionResetCleanup is called before the session is reset (clear, resume, fork, handoff).
	// Must reset session-scoped sandbox state (e.g., empty /tmp contents) without
	// tearing down the sandbox itself. May be nil.
	SessionResetCleanup func()
	// ClearConversationHooks is called by /clear after it discards the current conversation.
	// It is not called by other state resets, such as workflow handoff. May be nil.
	ClearConversationHooks func()
	// WorktreeCleanup coordinates counting worktrees and recording cleanup intent on exit.
	WorktreeCleanup *WorktreeCleanupPlan
	// SandboxStatus seeds the initial sandbox status at startup.
	SandboxStatus string
	// SandboxDetail is the sandbox's unavailable reason, so the startup notice
	// names the real cause instead of a platform guess.
	SandboxDetail string
	// SandboxActiveNotice is the resolved notice for an active sandbox; empty
	// when there is nothing to disclose.
	SandboxActiveNotice string
	// SandboxDisabledBy names the config layer that disabled the sandbox
	// (a config.SandboxDisabledBy* value), so the startup notice can name it.
	SandboxDisabledBy string
	// SubAgentsEnabled seeds whether sub-agents are enabled at startup.
	SubAgentsEnabled bool
	// OrchestrationLevel seeds the initial orchestration level at startup.
	OrchestrationLevel string
	// ConfigWarnings are user-facing configuration warnings shown once at
	// startup in the content view (for example, deprecated config keys).
	ConfigWarnings []string
	// DevLogWarnings are recorded once in the developer error log at startup.
	// They appear nowhere else: not in the content view, stdout, or tool
	// results.
	DevLogWarnings []string
	// MCPEnabled reports whether MCP is switched on in config, distinguishing
	// "MCP off" from "MCP on but nothing configured".
	MCPEnabled bool
	// MCPServers is the display-only snapshot of every configured MCP server.
	MCPServers []MCPServerStatus
	// MCPToolOrigins maps a registry tool name (e.g. "mcp__server__tool") to
	// the MCP server and tool it originated from.
	MCPToolOrigins map[string]MCPToolOrigin
	// LSPEnabled reports whether LSP is switched on in config, distinguishing
	// "off" from "on with zero configured servers" for the /lsp overlay.
	LSPEnabled bool
	// FrameStats receives per-message Update/View cost records; nil disables
	// frame stats.
	FrameStats FrameStatsSink
	// Quota is the subscription usage service behind the /usage overlay; nil
	// disables the overlay.
	Quota *quota.Service
	// QuotaRefreshInterval is the snapshot age after which a finished run
	// refetches used accounts. Zero or negative disables that refresh.
	QuotaRefreshInterval time.Duration
}

// OneshotRunnerFactoryBuilder builds a phase runner factory bound to a specific
// run identity. The TUI mints a fresh identity for each launch or resume, so the
// factory must be constructed per run rather than once at startup.
type OneshotRunnerFactoryBuilder func(identity oneshot.RunIdentity) oneshot.PhaseRunnerFactory

// App wires the TUI runtime and event bridge.
type App struct {
	cfg    Config
	bridge *eventBridge
	frame  *frameStats
}

// NewApp creates a new TUI application with the given configuration.
func NewApp(cfg Config) (*App, error) {
	p, err := prefs.Load()
	if err != nil {
		return nil, fmt.Errorf("load TUI preferences: %w", err)
	}
	if cfg.AccentPreset == "" {
		cfg.AccentPreset = p.Accent
	}
	// ShowThinking defaults to true; only override if prefs explicitly sets false
	if !cfg.ShowThinking {
		cfg.ShowThinking = p.ShowThinking
	}
	cfg.HideReleaseNotes = cfg.HideReleaseNotes || p.HideReleaseNotes
	if cfg.SidebarPosition == "" {
		cfg.SidebarPosition = p.SidebarPosition
	}
	if cfg.SidebarBG == "" {
		cfg.SidebarBG = p.SidebarBG
	}
	if cfg.ContentBG == "" {
		cfg.ContentBG = p.ContentBG
	}
	if _, err := resolveTheme(cfg.Theme); err != nil {
		return nil, fmt.Errorf("validate TUI configuration: %w", err)
	}
	if _, err := theme.ResolvePalette(cfg.SidebarBG, cfg.ContentBG); err != nil {
		return nil, fmt.Errorf("validate TUI configuration: %w", err)
	}
	return &App{
		cfg:    cfg,
		bridge: newEventBridge(256),
	}, nil
}

// SetInitialMode overrides the execution mode used to seed the TUI model when
// the program is next created. Safe only before NewProgram and not
// concurrency-safe.
func (a *App) SetInitialMode(mode string) {
	a.cfg.InitialMode = mode
}

// SetInitialEnabledSkills overrides the set of skills enabled at startup used
// to seed the TUI model when the program is next created. Safe only before
// NewProgram and not concurrency-safe.
func (a *App) SetInitialEnabledSkills(names []string) {
	a.cfg.InitialEnabledSkills = names
}

// SetInitialModel overrides the model and provider shown at startup, so a
// resumed session seeds the TUI with the model it restored. Safe only before
// NewProgram and not concurrency-safe.
func (a *App) SetInitialModel(model, providerBaseURL, providerName string) {
	a.cfg.Model = model
	a.cfg.CurrentModelAlias = model
	a.cfg.ProviderBaseURL = providerBaseURL
	a.cfg.ProviderName = providerName
}

// Subscriber returns the event subscriber exposed to the runtime.
func (a *App) Subscriber() output.Subscriber {
	if a == nil {
		return noopSubscriber{}
	}
	return a.bridge
}

// EventSink returns the event sink used by the runtime and TUI bridge.
func (a *App) EventSink() evt.EventSink {
	return a.bridge
}

// NewProgram constructs the Bubble Tea program for the TUI.
func (a *App) NewProgram(options ...tea.ProgramOption) *tea.Program {
	a.bridge.start()
	options = append([]tea.ProgramOption{tea.WithFilter(filterMouseMotion)}, options...)
	if a.cfg.FrameStats != nil && a.frame == nil {
		a.frame = newFrameStats(a.cfg.FrameStats)
	}
	m := newModel(a.cfg, a.bridge.Messages())
	m.frame = a.frame
	return tea.NewProgram(m, options...)
}

// Run starts the TUI program and waits for it to exit.
func (a *App) Run(options ...tea.ProgramOption) error {
	defer a.Cleanup()
	_, err := a.NewProgram(options...).Run()
	return err
}

// Cleanup disables terminal mode 1000 (normal mouse tracking) which Init enables
// but bubbletea does not restore on exit (it only cleans up mode 1002/1003).
// Call this after the bubbletea program has fully exited.
func (a *App) Cleanup() {
	a.bridge.close()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	a.frame.Close(ctx)
	if _, err := os.Stdout.WriteString("\x1b[?1000l"); err != nil {
		slog.Error("reset terminal mouse tracking", "err", err)
	}
}

type runtimeEventMsg struct {
	Event evt.Event
}

type bridgeClosedMsg struct{}

type noopSubscriber struct{}

func (noopSubscriber) OnEvent(evt.Event) {}
