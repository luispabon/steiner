package delegation

import (
	"sync"

	"github.com/luispabon/steiner/internal/agent"
	"github.com/luispabon/steiner/internal/config"
	"github.com/luispabon/steiner/internal/diagnostics"
	"github.com/luispabon/steiner/internal/evt"
	"github.com/luispabon/steiner/internal/prompt"
	"github.com/luispabon/steiner/internal/provider"
	"github.com/luispabon/steiner/internal/tool"
	"github.com/luispabon/steiner/internal/usagestats"
)

// SubAgentHandlerDeps holds dependencies shared by sub-agent tool handlers
// (specialized tools, vision, and follow_up).
type SubAgentHandlerDeps struct {
	Provider             provider.Provider
	ParentReg            *tool.Registry
	SubAgentCfg          config.SubAgentConfig
	Events               evt.EventSink
	Runner               AgentRunner
	WorkDir              string
	HostGitOptions       HostGitOptions
	RecordWorktreeBranch func(string)
	HomeDir              string
	SessionID            string
	ProjectContextConfig config.ProjectContextConfig
	// ResolvedModel is the parent's config-resolved model, used as the fallback
	// for sub-agents without a per-type alias. It must not carry session-time
	// runtime overrides.
	ResolvedModel      provider.ResolvedModel
	MaxTokens          *int
	StreamingPreferred bool
	TraceLogger        *TraceLogger
	// Diagnostics is the process diagnostics writer, threaded to child runs and
	// child executors so delegated work lands in the same streams as the
	// parent. Emission is added by stages 2-4 of the unified-diagnostics plan
	// (issue #707); a nil writer is a no-op.
	Diagnostics      *diagnostics.Writer
	SessionStore     *SessionStore
	ActiveController *ActiveController
	// Supervisor runs every child. When nil, handlers default a private one
	// sized from SubAgentCfg.MaxParallel over ActiveController.
	Supervisor *Supervisor
	// GroupScope is captured by every delegation handler and ChildJob.
	GroupScope string
	// AsyncSubAgents makes sub_agent and follow_up return an ack immediately
	// and deliver the result later through the supervisor's completion sink.
	// False keeps the blocking behaviour.
	AsyncSubAgents bool
	// ExtraAllowedTools provides per-agent-type extra tool names included in
	// child registries beyond the built-in allowlists. Nil or empty map grants
	// no extra tools.
	ExtraAllowedTools map[AgentType][]string
	// SandboxTmpDir is the path to the sandbox temporary directory inside the
	// project root. When non-empty, child executors inherit it so that /tmp
	// path rewriting works for tools like mutate.
	SandboxTmpDir string
	// SandboxEnabled reports whether the parent sandbox is active. Forwarded as
	// a plain value into child prompts so their system preamble renders the same
	// sandbox section as the parent.
	SandboxEnabled bool
	// SandboxWritableMounts lists host paths mounted writable in the sandbox,
	// forwarded to child prompts so their system preamble renders the same
	// sandbox section as the parent.
	SandboxWritableMounts []string
	// SessionDate is the parent's session date, forwarded to child prompts so
	// they inherit the same session start time as the parent.
	SessionDate prompt.SessionDate
	// Sandbox is the parent's sandbox wrapper, threaded to child executors so
	// they sandbox commands identically to the parent. Must not be nil
	// (tool.Unsandboxed{} when sandboxing is off).
	Sandbox tool.SandboxWrapper
	// ModeGetter returns the current execution mode. When non-nil, threaded to
	// child executors so they inherit the parent's live execution mode for
	// plan-mode restrictions (path policy and sandbox readOnlyProject).
	ModeGetter func() config.ExecutionMode
	// UsageRecorder is the singleton recorder shared across the process for cache-hit-rate tracking.
	UsageRecorder *usagestats.Recorder
	// CacheKeyStore is the process-lifetime store reused across all agent-type
	// delegations in this session for prompt-cache key reuse. Nil disables key
	// reuse: each delegation mints a fresh key, matching pre-Fix-3 behavior.
	// Like SessionStore, this store is process-lifetime, not conversation-scoped:
	// it is NOT reset on /new. A stale shard hint costs at most a cache miss,
	// never a correctness issue, so this is a deliberate scope choice, not a bug.
	CacheKeyStore *CacheKeyStore
	// CacheBaseline is the parent session's cache baseline store, threaded onto
	// each child run request. Shared pointers are safe because baseline entries
	// are keyed by prompt cache key, delegation agent ID, and model identity:
	// same-type siblings intentionally share one prompt cache key (see
	// CacheKeyStore.KeyFor) but each still gets its own baseline entry via its
	// distinct agent ID. Nil disables child baseline tracking.
	CacheBaseline *agent.CacheBaselineStore
	// MaxParallelTools bounds how many parallel-safe tool calls a child may
	// run concurrently within its own turn. Distinct from SubAgentCfg.MaxParallel,
	// which bounds concurrent delegation spawns from the parent.
	MaxParallelTools int
	// ExecutorConfig configures each child's tool executor (tool_output_max_bytes
	// cap and path policy) so children respect the parent's settings. It is the
	// value projected once at the composition root and forwarded unchanged.
	ExecutorConfig tool.ExecutorConfig
	// ContextManagement is forwarded to the child's ContextStateManager so it
	// respects the same context_management settings as the parent.
	ContextManagement config.ContextManagementConfig
	// AdvisorForChild, when non-nil, provides a per-child advisor tool definition
	// with a budget state keyed by agent ID. Called during child bootstrap to
	// register advisor for code, documentor, review, and evaluate agent types.
	AdvisorForChild func(agentID string) (tool.ToolDef, bool)
	// LSPEnabled is forwarded so child suffixes include LSP guidance when the parent LSP is enabled.
	LSPEnabled bool
	// AdvisorSubAgentBudget is the configured per-child advisor budget, from
	// config.AdvisorConfig.MaxUsesPerSubAgent. Used to populate Result.AdvisorBudget.
	AdvisorSubAgentBudget int
	// Config supplies the cold-cache delay and, when CurrentEffective is nil, the
	// compaction fallback ref for child runs.
	Config config.Config
	// CurrentEffective, when non-nil, supplies the live effective assignments read
	// when each child run is built, so a profile switch changes the child's
	// compaction fallback ref. Nil uses Config.Models.Effective.
	CurrentEffective func() config.EffectiveModelAssignments
	// ResolveModel and ProviderFactory build the lazy compaction fallback target
	// for child runs; see NewCompactionFallback. A nil ResolveModel,
	// ProviderFactory, or CompactionTargets disables the fallback for child runs.
	ResolveModel    func(string) (provider.ResolvedModel, error)
	ProviderFactory func(provider.ResolvedModel, string) (provider.Provider, error)
	// CompactionTargets memoizes compaction fallback targets for the registry that
	// owns these deps.
	CompactionTargets *CompactionFallbackTargets
}

// ChildSession tracks persisted state for a delegated child session.
type ChildSession struct {
	Spec          Spec
	Request       agent.RunRequest
	Conversation  []agent.Message
	TurnCount     int
	TokenCount    int
	ToolCallCount int
	TokenUsage    TokenUsage
	// Remediation is set only for worktree-isolated sessions (see UsesWorktree)
	// with a successfully provisioned worktree.
	Remediation   *RemediationConfig
	FollowUpCount int
	// RunSeq is the last run sequence allocated for this session. Runs are
	// numbered from 1 at actual start, independent of FollowUpCount, so a gap
	// marks a run that started but never finished on this branch of a session
	// shared by live forks.
	RunSeq uint64
	// LastMainRequest is the child's last successful main request. Follow-ups and
	// remediation seed their runs with it so compaction fallback sees the prior
	// cache warmth.
	LastMainRequest agent.LastMainRequest
	// worktreeFromEnd is the borrowed-worktree baseline recorded when the last
	// delegation targeting this session ended, so a follow-up handler can report
	// worktree changes made outside delegation. It is transient process state
	// owned by SessionStore.SetWorktreeFromEnd and read through
	// SessionStore.WorktreeFromEnd; the zero value means no borrowed run has
	// ended on this session.
	worktreeFromEnd worktreeFromBaseline
	// inheritedSeen is the context_from cursor for this recipient: per source
	// agent ID, the runs and cancelled-before-start count it has already been
	// shown. It is transient process state, so a restart re-sends full
	// histories.
	inheritedSeen inheritedCursor
}

// SessionStore provides concurrent-safe access to child sessions by agent ID.
type SessionStore struct {
	mu         sync.Mutex
	sessions   map[string]*ChildSession
	tombstones map[string]struct{}
}

// NewSessionStore returns an initialized SessionStore.
func NewSessionStore() *SessionStore {
	return &SessionStore{
		sessions:   make(map[string]*ChildSession),
		tombstones: make(map[string]struct{}),
	}
}

// Save stores a full child session keyed by session.Spec.AgentID.
func (s *SessionStore) Save(session *ChildSession) bool {
	s.mu.Lock()
	defer s.mu.Unlock()

	if _, ok := s.tombstones[session.Spec.AgentID]; ok {
		return false
	}
	s.sessions[session.Spec.AgentID] = session
	return true
}

// Get returns the stored child session for id.
func (s *SessionStore) Get(id string) (*ChildSession, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if _, ok := s.tombstones[id]; ok {
		return nil, false
	}
	session, ok := s.sessions[id]
	return session, ok
}

// snapshotConversation returns the stored conversation and the context_from
// cursor for id in one lock, so a follow-up renders its delta and builds its
// continuation from the same base. The returned cursor is a copy the caller
// may union with new deliveries without touching stored state.
func (s *SessionStore) snapshotConversation(id string) ([]agent.Message, inheritedCursor, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if _, ok := s.tombstones[id]; ok {
		return nil, nil, false
	}
	session, ok := s.sessions[id]
	if !ok {
		return nil, nil, false
	}
	return session.Conversation, session.inheritedSeen.clone(), true
}

// SessionUpdateParams carries the deltas applied by SessionStore.Update.
type SessionUpdateParams struct {
	Conversation    []agent.Message
	TurnCount       int
	TokenCount      int
	ToolCallCount   int
	TokenUsage      TokenUsage
	LastMainRequest agent.LastMainRequest
	// inherited is the cursor the run's own base implies, not the storage's
	// current cursor: a run prepared from an older conversation replaces both
	// together.
	inherited inheritedCursor
}

// Invalidate permanently prevents saving or updating a session for id in this store.
func (s *SessionStore) Invalidate(id string) {
	s.mu.Lock()
	defer s.mu.Unlock()

	delete(s.sessions, id)
	s.tombstones[id] = struct{}{}
}

// Update replaces the conversation and last main request and accumulates session usage counters.
func (s *SessionStore) Update(id string, params SessionUpdateParams) bool {
	s.mu.Lock()
	defer s.mu.Unlock()

	if _, ok := s.tombstones[id]; ok {
		return false
	}
	session, ok := s.sessions[id]
	if !ok {
		return false
	}

	session.Conversation = params.Conversation
	session.LastMainRequest = params.LastMainRequest
	session.inheritedSeen = params.inherited
	session.TurnCount += params.TurnCount
	session.TokenCount += params.TokenCount
	session.ToolCallCount += params.ToolCallCount
	session.TokenUsage = session.TokenUsage.Add(params.TokenUsage)
	session.FollowUpCount++
	// worktreeFromEnd is owned by SetWorktreeFromEnd and preserved here.
	return true
}

// SetWorktreeFromEnd records the borrowed-worktree baseline for id when its
// last borrowed delegation ended: a captured fingerprint, or an unknown
// baseline when the end read failed (fp nil). It is the sole writer of the
// field. Only an existing, non-tombstoned session is updated; a missing or
// invalidated session keeps no state, so a later Save cannot resurrect the
// baseline.
func (s *SessionStore) SetWorktreeFromEnd(agentID string, fp *worktreeFingerprint) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if _, ok := s.tombstones[agentID]; ok {
		return
	}
	session, ok := s.sessions[agentID]
	if !ok {
		return
	}
	if fp == nil {
		session.worktreeFromEnd = worktreeFromBaseline{state: worktreeFromEndUnknown}
		return
	}
	session.worktreeFromEnd = worktreeFromBaseline{fp: *fp, state: worktreeFromEndKnown}
}

// WorktreeFromEnd returns a value copy of the borrowed-worktree baseline
// recorded for id, readable without holding the store lock. The zero value
// means the session is missing or invalidated, or no borrowed run has ended
// on it yet.
func (s *SessionStore) WorktreeFromEnd(agentID string) worktreeFromBaseline {
	s.mu.Lock()
	defer s.mu.Unlock()

	session, ok := s.sessions[agentID]
	if !ok {
		return worktreeFromBaseline{}
	}
	return session.worktreeFromEnd
}

// StartRun allocates the next run sequence for id at actual start and reports
// false when no session is stored. Sequences only grow, so a session shared by
// live forks gives every started run a distinct number.
func (s *SessionStore) StartRun(id string) (uint64, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if _, ok := s.tombstones[id]; ok {
		return 0, false
	}
	session, ok := s.sessions[id]
	if !ok {
		return 0, false
	}
	session.RunSeq++
	return session.RunSeq, true
}

// Count returns the number of stored sessions.
func (s *SessionStore) Count() int {
	s.mu.Lock()
	defer s.mu.Unlock()

	return len(s.sessions)
}

func saveChildSession(store *SessionStore, spec Spec, req agent.RunRequest, state agent.RunState, cache TokenUsage, remediation *RemediationConfig) bool {
	// The dispatch message is the composed task user message this first run
	// injected; its base conversation is empty, so only that prompt can match.
	dispatch := spec.inherited
	dispatch.dispatch = initialDispatchMessage(req)
	// The stored spec keeps no transient cursor maps.
	saved := spec
	saved.inherited = inheritedDispatch{}
	return store.Save(&ChildSession{
		Spec:            saved,
		Request:         req,
		Conversation:    state.Conversation,
		TurnCount:       state.TurnCount,
		TokenCount:      state.TokenCount,
		ToolCallCount:   countToolCalls(state.Conversation),
		TokenUsage:      cache,
		Remediation:     remediation,
		LastMainRequest: state.LastMainRequest,
		// A first save follows the initial run's start, which took sequence 1.
		RunSeq: 1,
		// Only a retained delivery can advance the cursor; a cancelled or
		// rejected dispatch never reaches this save.
		inheritedSeen: dispatch.cursorAfter(spec.InheritedContext, state.Conversation),
	})
}
