package interactive

import (
	"context"

	"github.com/luispabon/steiner/internal/agent"
	"github.com/luispabon/steiner/internal/config"
	"github.com/luispabon/steiner/internal/delegation"
	"github.com/luispabon/steiner/internal/output"
	"github.com/luispabon/steiner/internal/provider"
	"github.com/luispabon/steiner/internal/session"
	"github.com/luispabon/steiner/internal/skill"
	"github.com/luispabon/steiner/internal/tool"
)

// RunResult captures the outcome of an interactive session run.
type RunResult struct {
	Conversation    []agent.Message
	WorkflowHandoff *tool.WorkflowHandoffTransition
	// Lineage is the run's own lineage; it may be empty, in which case the
	// session derives one from Conversation.
	Lineage    agent.ConversationLineage
	TokenCount int
	StopReason agent.StopReason
	// ParentUsage is the run's last successful parent usage, in memory only.
	ParentUsage *agent.ParentUsage
	// LastMainRequest is the run's last main request. A failed run that returns
	// zero keeps the driver's seeded request (see driverRun).
	LastMainRequest agent.LastMainRequest
}

// RunInput is what the session hands a runExecutor for one turn sequence.
type RunInput struct {
	Conversation []agent.Message
	// Lineage is the conversation's lineage; the run resumes the latest
	// generation's backend state from it.
	Lineage agent.ConversationLineage
	// DrainInbox returns the next boundary delivery for the run.
	DrainInbox func() agent.InboxDrain
	// PendingSubAgents lists the sub-agents still running; nil when the session
	// has no sub-agents.
	PendingSubAgents func() []agent.PendingSubAgent
	// MaxTokens caps the run's tokens; 0 means the runner default.
	MaxTokens int
	// DelegationGroupScope identifies the run's delegation group-name ledger.
	DelegationGroupScope string
	// Delegation is the delegation epoch of the driver that started the run. A
	// run binds its sub-agent handlers, stores and ordered ID reservation to it,
	// so a run of a replaced driver never touches the epoch that replaced it.
	// Nil keeps the executor's own delegation binding.
	Delegation *DelegationRuntime
	// ParentUsage seeds the run's stateful compaction trigger; nil starts without one.
	ParentUsage *agent.ParentUsage
	// LastMainRequest seeds the run's last main request; zero starts without one.
	LastMainRequest agent.LastMainRequest
	// HistoryCompacted seeds the run's compaction signal after a manual
	// compaction applied; the next normal call reports a routine replay.
	HistoryCompacted bool
}

// runExecutor starts and manages model-in-the-loop runs. Consumer-defined to
// avoid coupling to internal/agent or cmd/steiner.
type runExecutor interface {
	// Run executes one model run over in.Conversation and returns the updated
	// conversation.
	Run(ctx context.Context, in RunInput) (RunResult, error)

	// CompactWithLineage reduces the conversation through the same runner seam
	// used by normal runs, against the run's lineage and last main request, so
	// the summary request carries the lineage's latest backend state.
	// lastMainRequest decides whether a compaction fallback applies. It reports
	// whether the summary cleared the backend state of the lineage's latest
	// generation, and whether a compaction stage applied. A returned error that
	// satisfies provider.BackendStateRetired overrides that clear report: the
	// provider retired the state, so it must be dropped even on failure.
	CompactWithLineage(ctx context.Context, conversation []agent.Message, lineage agent.ConversationLineage, lastMainRequest agent.LastMainRequest, tools []provider.ToolSpec, steering string) ([]agent.Message, bool, bool, error)
}

// skillLoader loads a skill document by name for submit-time injection.
// Consumer-defined to avoid coupling to internal/skill or cmd/steiner.
type skillLoader interface {
	// Load returns the skill document with the given name.
	Load(context.Context, string) (skill.Skill, error)
}

// historyWriter persists and loads prompt history for an interactive session.
// Consumer-defined to avoid coupling to cmd/steiner or internal/history.
type historyWriter interface {
	// Record persists a prompt string to history.
	Record(prompt string) error
	// Load returns all previously recorded prompts.
	Load() ([]string, error)
}

// sessionStore persists and loads conversation sessions with lineage metadata.
// Consumer-defined to avoid coupling to cmd/steiner or internal/history.
type sessionStore interface {
	// Save persists a session to disk.
	Save(session.Session) error
	// Load reads a session by ID from disk.
	Load(id string) (session.Session, error)
	// List returns all sessions sorted newest-first.
	List() ([]session.IndexEntry, error)
	// ReadHistory returns the history archive contents for session id. A
	// missing archive returns an error that matches os.ErrNotExist.
	ReadHistory(id string) (string, error)
}

// imageSessionStore scopes the image store to the active conversation.
type imageSessionStore interface {
	// BindSession switches the image store to sessionID's folder, with the
	// next img-N at least minNext.
	BindSession(sessionID string, minNext int) error
	// CopySession copies fromID's image folder to toID (used for forks).
	CopySession(fromID, toID string) error
}

// DelegationRuntime is one delegation epoch: the supervisor that tracks a
// conversation's sub-agents together with the child stores and controller it
// uses. An accepted clear installs a fresh set, so the cleared conversation
// numbers and tracks its children independently of the conversation before it.
// Loading a ledger from an earlier epoch restores its records and numbering
// floor, never its live child handles.
type DelegationRuntime struct {
	Supervisor         *delegation.Supervisor
	SessionStore       *delegation.SessionStore
	CacheKeyStore      *delegation.CacheKeyStore
	ActiveController   *delegation.ActiveController
	AdvisorBudgetStore *delegation.AdvisorBudgetStore
}

// supervisor returns the epoch's supervisor, or nil when the epoch has none.
func (rt *DelegationRuntime) supervisor() *delegation.Supervisor {
	if rt == nil {
		return nil
	}
	return rt.Supervisor
}

// DelegateCanceller cancels active delegated agents.
type DelegateCanceller interface {
	CancelAgent(agentID string, discard bool) error
	CancelAll() error
}

// Dependencies groups the external dependencies and initial configuration
// required by an interactive session. Each field uses a consumer-defined
// interface to avoid premature coupling to concrete implementations.
type Dependencies struct {
	BaseEvents    output.EventSink
	Runner        runExecutor
	HistoryWriter historyWriter
	SessionStore  sessionStore
	SkillNames    []string
	// SkillLoader loads skill documents so an enabled skill's content can be
	// injected into the next submitted user message. Nil disables delivery:
	// enable/disable still toggles the tracked set, but no content is injected.
	// cmd/steiner wires it.
	SkillLoader       skillLoader
	Config            config.Config
	HomeDir           string
	WorkDir           string
	CompactionLogPath string
	// ThreadID groups this session's records with an earlier thread, such as
	// the one a restarted front end is resuming. Empty starts a new thread whose
	// ID is the session's own ID.
	ThreadID string
	// OnResume runs after a successful LoadSessionByID replaces the live
	// conversation, in place of the default agent.NoteInteractiveResume resume
	// marker. It runs outside the session mutex. Nil keeps the default marker;
	// a no-op suppresses it.
	OnResume func()
	// RecordModelSwitch records a successful model switch for popularity stats.
	RecordModelSwitch func(providerAlias, modelID string) error
	// OnEffectiveAssignmentsChanged is called after a successful model or
	// profile switch with the new effective assignments.
	OnEffectiveAssignmentsChanged func(config.EffectiveModelAssignments)
	// ResetAdvisorUses resets the runtime-wide advisor use counter for a fresh
	// conversation budget. The session calls it once per accepted replacement
	// that starts a new budget: a clear, or a load whose session ID differs from
	// the current one. It runs under the session mutex after the replacement
	// guard passed, so the replaced driver admits no work and no parent advisor
	// handler can reserve a use across the reset. Nil skips the reset.
	ResetAdvisorUses  func()
	DelegateCanceller DelegateCanceller
	// Delegation is the session's initial delegation epoch. When set, every
	// driver of the session binds its supervisor for the background, group
	// scope, output snapshot and completion-sink hooks instead of the
	// individual delegation fields below. Nil keeps those fields.
	Delegation *DelegationRuntime
	// NewDelegation builds the epoch an accepted clear installs. The session
	// calls it once, under its mutex and after the replacement guard passed, and
	// binds the replacement driver to the result. Nil keeps the current epoch.
	NewDelegation func() *DelegationRuntime
	// ImageStore scopes image registrations to the active conversation. cmd/steiner
	// wires it; nil disables session-scoped image storage.
	ImageStore imageSessionStore
	// ResolveModel resolves a model alias to its provider and model metadata,
	// backed by the session's shared Resolver (memoized, single-flight).
	// Required wherever a resolved model's metadata (e.g. context window) is
	// needed outside the main run loop.
	ResolveModel func(alias string) (provider.ResolvedModel, error)
	// Background is the sub-agent supervisor the conversation driver consults.
	// Nil when the session has no sub-agents.
	Background agent.BackgroundAgents
	// ClearFinishedSubAgents atomically discards the supervisor's finished,
	// unacknowledged sub-agents when every pending job belongs to scope and is
	// finished. Clear consults it only while the live driver has held
	// completions and is not busy, so an in-flight completion cannot wake the
	// driver between the check and the swap. It runs under the driver lock and
	// must only touch supervisor state: it must not call driver methods, deliver
	// completions, or emit events. It returns zero on success and nonzero to
	// refuse the clear, leaving the jobs in place. cmd/steiner wires the
	// delegation supervisor; nil keeps the shared pending refusal for every
	// replacement.
	ClearFinishedSubAgents func(scope string) int
	// Group-scope callbacks use the runtime supervisor for interactive runs.
	// OpenGroupScope opens a driver's scope; the run stream's requests carry
	// it (RunInput.DelegationGroupScope) and the loop seals it, never the session.
	OpenGroupScope      func(agent.DelegationGroupLedger) (scope string, release func())
	SnapshotGroupLedger func(string) agent.DelegationGroupLedger
	// SeedSubAgentOutputs replaces a freshly opened scope's sub-agent output
	// records with the conversation's saved ledger and raises the supervisor's
	// agent ID counter to its floor. The session calls it once per new driver,
	// after the scope opens and before any job is accepted. cmd/steiner wires the
	// delegation supervisor; nil skips seeding.
	SeedSubAgentOutputs func(scope string, l agent.SubAgentOutputLedger)
	// SnapshotSubAgentOutputs reads a driver scope's sub-agent output records.
	// The driver calls it from its snapshot callback under its output mutex, so
	// it must only touch supervisor state: it must never reenter the driver or
	// take the interactive Session lock. cmd/steiner wires the delegation
	// supervisor; nil disables output persistence.
	SnapshotSubAgentOutputs func(scope string) (agent.SubAgentOutputLedger, bool)
	// SetCompletionSink installs the driver as the supervisor's completion
	// sink each time the session builds one, replacing a retired driver.
	SetCompletionSink func(agent.CompletionSink)
	// Clock drives the driver's completion coalescing window; nil is real time.
	Clock agent.Clock
	// MaxTokensPerEpisode caps completion tokens per conversation episode; 0 is unlimited.
	MaxTokensPerEpisode int
	// StartupModel is the model reference selected at process start, before a
	// resumed session restores its own. Empty falls back to the session's
	// effective active model at construction.
	StartupModel string
	// StartupModelSource records where StartupModel came from: one of
	// ModelSourceFlag, ModelSourceEnv, or ModelSourceProfile. Empty means
	// ModelSourceProfile.
	StartupModelSource string
}
