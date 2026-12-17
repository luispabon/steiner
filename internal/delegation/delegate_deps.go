package delegation

import (
	"github.com/deepnoodle-ai/wonton/web"

	"github.com/luispabon/steiner/internal/advisor"
	"github.com/luispabon/steiner/internal/agent"
	"github.com/luispabon/steiner/internal/config"
	"github.com/luispabon/steiner/internal/diagnostics"
	"github.com/luispabon/steiner/internal/output"
	"github.com/luispabon/steiner/internal/prompt"
	"github.com/luispabon/steiner/internal/provider"
	"github.com/luispabon/steiner/internal/tool"
	"github.com/luispabon/steiner/internal/usagestats"
)

// DelegateDeps holds the dependencies needed to assemble the active delegate registry.
type DelegateDeps struct {
	// BaseRegistry is the starting registry to clone before registering delegation tools.
	BaseRegistry *tool.Registry
	// SubAgentCfg controls delegate and specialized sub-agent registration.
	SubAgentCfg config.SubAgentConfig
	// AdvisorCfg controls advisor tool registration.
	AdvisorCfg config.AdvisorConfig
	// Provider is the active provider used for child delegation runs.
	Provider provider.Provider
	// Events receives run and tool events emitted while building delegation handlers.
	Events output.EventSink
	// WorkDir is the working directory passed to delegated child agents.
	WorkDir string
	// HomeDir is the home directory passed to delegated child agents.
	HomeDir string
	// SessionID identifies the parent session or oneshot run, used to group this
	// run's tool-call trace files under .steiner/traces/<SessionID>/. Empty means
	// no real session ID is available; the trace writer falls back to a random
	// process-scoped stand-in.
	SessionID string
	// ResolvedModel is the parent's config-resolved model metadata for the current
	// run, used as the fallback model for sub-agents without their own per-type
	// model alias. It must not carry session-time runtime overrides such as
	// reasoning-effort choices (issue #543).
	ResolvedModel provider.ResolvedModel
	// MaxTokens is the maximum completion token budget for delegated child runs.
	MaxTokens int
	// StreamingPreferred reports whether child runs should prefer streaming.
	StreamingPreferred bool
	// TraceLogger receives delegation trace output.
	TraceLogger *TraceLogger
	// Diagnostics is the process diagnostics writer, threaded to child runs and
	// child executors so delegated work lands in the same streams as the
	// parent. Emission is added by stages 2-4 of the unified-diagnostics plan
	// (issue #707); a nil writer is a no-op.
	Diagnostics *diagnostics.Writer
	// Config is the full runtime configuration used for child prompt and model resolution.
	Config config.Config
	// ExecutorConfig configures child tool executors (tool output cap, path
	// policy, and extra allowed roots). Callers project it once with
	// tool.ExecutorConfigFromConfig; the zero value applies the default output
	// cap and an empty path policy. The advisor path policy applies the same
	// extra roots against WorkDir.
	ExecutorConfig tool.ExecutorConfig
	// ResolveModel resolves a model alias to its provider and model metadata,
	// backed by the session's shared Resolver (memoized, single-flight). Required.
	ResolveModel func(string) (provider.ResolvedModel, error)
	// CurrentEffectiveModelAssignments returns the session's live effective model
	// assignments. When non-nil, specialized sub-agents spawned after the registry
	// is built resolve their per-type aliases and default model from it, so a
	// mid-run profile switch reaches later spawns. Nil falls back to the
	// build-time snapshot in Config.Models.Effective.
	CurrentEffectiveModelAssignments func() config.EffectiveModelAssignments
	// ProviderFactory builds providers for resolved child models when one is required.
	ProviderFactory func(provider.ResolvedModel, string) (provider.Provider, error)
	// Searcher provides the web search backend when available.
	Searcher web.Searcher
	// HostGitOptions controls environment and command-local policy for host-side delegation Git.
	HostGitOptions HostGitOptions
	// RecordWorktreeBranch records successfully provisioned code worktree branches.
	RecordWorktreeBranch func(string)
	// SandboxTmpDir is the path to the sandbox temporary directory inside the
	// project root. When non-empty, child executors inherit it so that /tmp
	// path rewriting works for tools like mutate. Derived from the parent's
	// runtime sandbox at the composition root in cmd/steiner.
	SandboxTmpDir string
	// SandboxEnabled reports whether the parent sandbox is active. Forwarded as
	// a plain value into child prompts so their system preamble renders the same
	// sandbox section as the parent. Derived from the parent's runtime sandbox
	// at the composition root in cmd/steiner.
	SandboxEnabled bool
	// SandboxWritableMounts lists host paths mounted writable in the sandbox,
	// forwarded to child prompts so their system preamble renders the same
	// sandbox section as the parent. Derived from the parent's config at the
	// composition root in cmd/steiner.
	SandboxWritableMounts []string
	// SessionDate is the parent's session date, forwarded to child prompts so
	// they inherit the same session start time as the parent.
	SessionDate prompt.SessionDate
	// Sandbox is the parent's sandbox wrapper, threaded to child executors so
	// they sandbox commands identically to the parent. Derived from the
	// parent's runtime sandbox at the composition root in cmd/steiner; must
	// not be nil (tool.Unsandboxed{} when sandboxing is off).
	Sandbox tool.SandboxWrapper
	// ModeGetter returns the current execution mode. When non-nil, threaded to
	// child executors so they inherit the parent's live execution mode for
	// plan-mode restrictions (path policy and sandbox readOnlyProject).
	ModeGetter func() config.ExecutionMode
	// UsageRecorder is the singleton recorder shared across the process for cache-hit-rate tracking.
	UsageRecorder *usagestats.Recorder
	// SessionStore holds child sessions across turns for follow_up resumption.
	// When nil, BuildDelegateRegistry creates a fresh per-call store (backward-compatible).
	// Callers that need cross-turn follow_up support should provide a long-lived store.
	SessionStore *SessionStore
	// ActiveController tracks and cancels active child delegations.
	ActiveController *ActiveController
	// Supervisor runs child delegations. When nil, a private one is created from
	// SubAgentCfg.MaxParallel over ActiveController.
	Supervisor *Supervisor
	// GroupScope identifies the runtime conversation's group-name ledger. When
	// empty, handlers create one empty scope once for this registry.
	GroupScope string
	// AsyncSubAgents switches sub_agent and follow_up to non-blocking spawns. It is
	// fixed for the session so tool definitions stay stable.
	AsyncSubAgents bool
	// ChildEvents receives child and Delegation* events. Children outlive the
	// run that spawned them, so callers pass a runtime-lifetime sink here rather
	// than a per-run one. When nil, Events is used.
	ChildEvents output.EventSink
	// ExtraAllowedTools provides per-agent-type extra tool names that should be
	// included in child registries beyond the built-in allowlists. Keys are agent
	// types; values are sorted, deduplicated registered tool names. Nil or empty
	// map grants no extra tools.
	ExtraAllowedTools map[AgentType][]string
	// ImageStore provides image lookup for the vision sub-agent tool.
	// When nil, the vision tool is not registered.
	ImageStore *agent.ImageStore
	// CacheKeyStore is the singleton store shared across the process for
	// cache-key reuse. Nil means no reuse: each delegation mints a fresh key.
	CacheKeyStore *CacheKeyStore
	// CacheBaseline is the parent session's cache baseline store, threaded to
	// child run requests so child runs can report shared-prefix diagnostics
	// against their own prior outbound requests. Sharing the parent's store is
	// safe: baseline entries are keyed by prompt cache key, delegation agent
	// ID, and model identity. Same-type siblings intentionally share one
	// prompt cache key (see CacheKeyStore.KeyFor) but each still gets its own
	// baseline entry via its distinct agent ID. Nil disables child baseline
	// tracking.
	CacheBaseline *agent.CacheBaselineStore
	// AdvisorState is the runtime's singleton advisor use counter. Handlers are
	// rebuilt each turn, so sharing it keeps MaxUsesPerRun from resetting every
	// turn. The interactive session resets it on a new conversation identity
	// (clear or a different-ID load); child agents use AdvisorBudgetStore
	// instead. Nil means no reuse: each call gets a private counter, so the cap
	// applies per BuildDelegateRegistry call only.
	AdvisorState *advisor.SharedState
	// AdvisorBudgetStore provides per-child advisor budgets, keyed by agent ID.
	// When non-nil and advisor is enabled, each code/documentor/review/evaluate child gets
	// its own SharedState from the store, surviving follow_up resumptions under
	// the same agent ID. Nil means no child advisor access.
	AdvisorBudgetStore *AdvisorBudgetStore
}
