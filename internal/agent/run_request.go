package agent

import (
	"context"
	"time"

	"github.com/luispabon/steiner/internal/config"
	"github.com/luispabon/steiner/internal/diagnostics"
	"github.com/luispabon/steiner/internal/output"
	"github.com/luispabon/steiner/internal/prompt"
	"github.com/luispabon/steiner/internal/provider"
	"github.com/luispabon/steiner/internal/usagestats"
)

// ToolExecutor runs a named tool invocation for the agent loop.
type ToolExecutor interface {
	Execute(ctx context.Context, toolName, callID string, input map[string]any) (any, error)
}

// usageRecorder records per-call token usage for cache-hit-rate analytics.
// It is satisfied by *usagestats.Recorder; nil means recording is disabled.
type usageRecorder interface {
	Record(usagestats.Observation)
}

// ToolBatchSealer closes delegation group membership for a tool batch in one
// scope. *delegation.Supervisor satisfies it.
type ToolBatchSealer interface {
	SealGroupBatch(scope, batchID string)
}

// RunRequest carries all parameters needed for a single agent run.
type RunRequest struct {
	Provider       provider.Provider
	Executor       ToolExecutor
	Tools          []provider.ToolSpec
	Prompt         prompt.AssemblyOptions
	ModelBudget    prompt.ModelTokenBudget
	ResolvedModel  provider.ResolvedModel
	MaxTokens      *int
	Limits         Limits
	Events         output.EventSink
	ContextManager *ContextStateManager

	// HistoryCompacted seeds the run's compaction signal: an accepted manual or
	// external compaction since the last successful normal call. It is copied to
	// the first normal request and cleared once that request succeeds.
	HistoryCompacted bool

	// StreamingPreferred signals whether the caller wants streaming responses.
	// When false, ChatCompletion is tried first and streaming is used only as a
	// fallback. Interactive mode sets this to true; --exec defaults to false.
	StreamingPreferred bool

	// PromptCacheKey is a stable identifier sent to the provider to route
	// requests to the same cache shard across turns. Empty disables it.
	PromptCacheKey string

	// TransportSession routes this agent's requests within supported transports.
	TransportSession string
	// ParentTransportSession identifies the parent session for supported transports.
	ParentTransportSession string

	// CompactionLogPath is an optional file path for logging compaction request/response pairs.
	// When non-empty, compaction calls write their full API request and final response to this file.
	CompactionLogPath string

	// SegmentedCompaction is the summary segment policy for this run. Zero fields fall back to config defaults.
	SegmentedCompaction config.SegmentedCompactionPolicy

	// HistoryArchive receives the messages each compaction removes from the
	// conversation, once the compaction is adopted. Nil disables archiving
	// (exec runs and sub-agents).
	HistoryArchive HistoryArchive

	// RecallArchive receives the tool and sub-agent result bodies compaction
	// drops from the active context, so recall markers can point at them. Nil
	// disables recall (exec runs and sub-agents).
	RecallArchive RecallArchive

	// DrainInbox returns the next boundary delivery. Nil for sub-agents.
	DrainInbox func() InboxDrain

	// Sealer and GroupScope seal the run stream's delegation group batches:
	// after every tool batch the loop calls Sealer.SealGroupBatch(GroupScope,
	// batchID) with the id stamped via WithToolBatchID. Either one unset
	// disables sealing; a scope is sealed only by the stream that owns it.
	Sealer     ToolBatchSealer
	GroupScope string

	// PendingSubAgents returns the current pending list for post-compaction
	// re-injection. Nil disables it.
	PendingSubAgents func() []PendingSubAgent

	// UsageRecorder records cache-hit-rate observations per usage-bearing model
	// response. Nil disables recording (tests, unwired paths).
	UsageRecorder usageRecorder

	// UsageSource identifies which call surface this run represents, for
	// session-scoped usage attribution. The zero value is usagestats.SourceParent.
	UsageSource usagestats.Source

	// VisionCapabilities tracks per-model vision capability for the session.
	// Nil disables capability-driven retry logic (tests, unwired paths preserve old behavior).
	VisionCapabilities *VisionCapabilities

	// RequireImages makes normal model calls send their images or fail with
	// ErrImagesRequired. Set only for vision children carrying images. Compaction
	// calls strip images and do not pass through the guard. When false,
	// image-stripping and retry-without-images behavior is unchanged.
	RequireImages bool

	// ImageStore registers read-produced images for vision tools. Nil disables
	// registration, but does not prevent the parent model from receiving image data.
	ImageStore *ImageStore

	// ParallelClassOf classifies a tool call by name for concurrent-execution
	// purposes. Nil means every call runs serially, which is the pre-existing
	// behaviour and what child runs receive for the delegation class (children
	// cannot themselves delegate — see CLAUDE.md's sub-agent nesting invariant).
	// It also decides delegation admission: calls classified as
	// ParallelClassDelegation get a defaulted admission, so a request carrying
	// delegation tools must set it or no admission is recorded.
	ParallelClassOf func(toolName string) ParallelClass

	// MaxParallelTools bounds how many ParallelClassTool calls execute
	// concurrently within a turn. Must be at least 1 for any parallel
	// execution of that class to occur; a value <= 0 forces serial execution
	// for that class (see parallelRunLength's guard — never leave this path
	// reachable with an unbounded semaphore).
	MaxParallelTools int

	// MaxParallelDelegations bounds how many ParallelClassDelegation calls
	// (specialized sub-agent spawns, follow_up) execute concurrently within a
	// turn, independent of MaxParallelTools. Same zero/negative-means-serial
	// contract as MaxParallelTools.
	MaxParallelDelegations int

	// ReserveDelegationAgentID, when non-nil, mints the child agent ID for a
	// delegation tool call in the order the parent emitted its calls. The
	// ordered tool-queue phase calls it once per spawning call before any
	// handler runs, and the reserved ID is stamped on that call's execution
	// context so a concurrent handler binds its child to the parent's call
	// order instead of racing the ID generator. It returns "" for calls that
	// spawn no new child, such as follow_up resuming an existing agent. Nil
	// keeps the pre-existing behaviour: handlers generate their own ID.
	ReserveDelegationAgentID func(toolName string) string

	// SourceConversation is the real conversation with internal roles intact
	// (e.g. compaction summaries); when set, initializeRunState uses it
	// instead of reconstructing from Prompt.Conversation.
	SourceConversation []Message

	// SeedLineage is the lineage the run resumes from. Only its latest
	// generation's BackendState is used, and only when that generation matches
	// the source conversation (see seedRunLineage).
	SeedLineage ConversationLineage

	// SeedParentUsage is the last parent usage the run resumes from. It is
	// used only when it was measured on this run's model and context window
	// (see seedParentUsage). Nil starts without one.
	SeedParentUsage *ParentUsage

	// SeedLastMainRequest is the last main request the run resumes from. It is
	// used only when its provider alias, backend model ID and prompt cache key
	// all match this run's request (see seedLastMainRequest).
	SeedLastMainRequest LastMainRequest

	// Clock supplies the request clock. It stamps the start time recorded in
	// LastMainRequest, and it is read when judging whether the main prompt cache
	// is presumed cold for a compaction fallback (see
	// selectCompactionFallback). Nil uses the real clock.
	Clock Clock

	// CompactionFallback names an alternate compaction target that applies once
	// the main prompt cache is presumed cold (see selectCompactionFallback). Its
	// zero value disables the fallback.
	CompactionFallback CompactionFallback

	// PromptCacheTTL is the provider's prompt cache expiry estimate. A positive
	// value enables the cache expiry estimate on the model call event; zero
	// disables it. It is independent of CompactionFallback.
	PromptCacheTTL time.Duration

	// compactionFallbackTarget marks a request cloned for a fallback compaction
	// target by compactionFallbackRequest.
	compactionFallbackTarget bool

	// compactionElision fixes the elision decisions of a compaction operation
	// to the request that entered it. compactionFallbackRequest copies the whole
	// request, so a fallback copy keeps the main provider and estimator and
	// result elision never follows the fallback target.
	compactionElision *compactionElisionSettings

	// contextGeneration is the number of compaction stages applied within the
	// current run when the current call is issued. It restarts at 0 for each
	// run. Cache diagnostics stamp it so a cold cache can be correlated with
	// compaction. It carries no request semantics.
	contextGeneration int

	// imageDeliveryRequired marks a normal call whose request carries a live
	// user image delivery. A recognized image-attachment rejection must then
	// fail closed instead of retrying once without the images. It is set by the
	// turn immediately before the call and cleared after it.
	imageDeliveryRequired bool

	// Diagnostics receives cache-stream records for this run; emission is added
	// by stage 2 of the unified-diagnostics plan (issue #707). A nil writer is
	// a no-op, so unwired paths and tests need no special handling.
	Diagnostics *diagnostics.Writer

	// CacheBaseline, when non-nil, tracks the previous outbound message hash
	// sequence per cache-key identity so cache diagnostics can report the shared
	// prefix with the prior accepted request. Nil disables baseline tracking.
	CacheBaseline *CacheBaselineStore

	// AgentID and AgentType identify this run's delegation scope for
	// diagnostics records, mirroring output.WithAgentScope/WithAgentTypeScope.
	// Empty for the top-level parent run.
	AgentID   string
	AgentType string

	// TurnBudgetNotice, when non-nil, produces a message appended to the
	// conversation at each crossed turn-budget threshold. Nil disables notices.
	// The parent interactive run never sets this; only delegated children do.
	TurnBudgetNotice func(turnsUsed, maxTurns int) string

	// PersistPendingImageDelivery persists the runner's lineage synchronously
	// when a between-turn delivery carries a pending image delivery, before the
	// next turn can reach the provider. Nil disables the checkpoint (no session
	// store), and ordinary saves keep their warn-and-continue behavior.
	PersistPendingImageDelivery func(lineage ConversationLineage) error
}

// requestNow returns the request clock's time, or the real time when req has no
// clock. Both the request start stamped in LastMainRequest and the cold-cache
// check that gates a compaction fallback read the clock through it.
func requestNow(req RunRequest) time.Time {
	if req.Clock != nil {
		return req.Clock.Now()
	}
	return time.Now()
}

// LastMainRequest identifies the most recent successful main model request of
// a run: when it started and the provider alias, backend model ID and prompt
// cache key it was sent with. Compaction calls and failed calls never set it.
type LastMainRequest struct {
	At             time.Time
	ProviderAlias  string
	BackendModelID string
	PromptCacheKey string
}

// InboxDrain is one boundary delivery to the run.
type InboxDrain struct {
	// Message is appended to the conversation when non-nil.
	Message *Message
	// Wake forces another turn after a complete assistant-only turn.
	Wake bool
	// UserText is the user-typed text carried by Message; with Images it is
	// the SteerReceived payload. Empty text emits no event on its own.
	UserText string
	// Images are the image blocks attached to UserText, carried into the
	// SteerReceived payload for the UI to render.
	Images []ImageBlock
	// SubmissionIDs are the submission IDs of the items this delivery
	// consumed, in merged order with empty IDs left out. They acknowledge the
	// submissions a host tracks; a delivery with IDs but no text still emits
	// its event.
	SubmissionIDs []string
}
