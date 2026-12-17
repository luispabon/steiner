package agent

import (
	"context"

	"github.com/luispabon/steiner/internal/output"
)

// DriverRunInput is what the driver hands the host's run function for one
// turn sequence.
type DriverRunInput struct {
	Conversation     []Message
	Lineage          ConversationLineage
	DrainInbox       func() InboxDrain
	PendingSubAgents func() []PendingSubAgent
	// MaxTokens of 0 means the host default.
	MaxTokens int
	// ParentUsage seeds the run's stateful compaction trigger. Nil when the
	// driver carries none for the current generation.
	ParentUsage *ParentUsage
	// LastMainRequest seeds the run's last main request (see
	// RunRequest.SeedLastMainRequest). Zero when none is recorded.
	LastMainRequest LastMainRequest
}

// DriverRunOutput is what a run function returns to the driver.
type DriverRunOutput struct {
	Conversation []Message
	Lineage      ConversationLineage
	TokenCount   int
	StopReason   StopReason
	// SkipAdoption keeps the driver's conversation and adopts only the
	// lineage; set for workflow handoff.
	SkipAdoption bool
	// ParentUsage is the run's last successful parent usage, carried into the
	// driver's next run for the same generation.
	ParentUsage *ParentUsage
	// LastMainRequest replaces the driver's carried value when it is non-zero,
	// even on error. A zero value replaces it only on success, so a failed run
	// that returns none keeps the carried value (see CarryLastMainRequest). A successful run with no new
	// main call returns the request it was seeded with, or zero when the identity
	// changed. A successful main call returns its new request, whose At is the
	// call's start time.
	LastMainRequest LastMainRequest
}

// DriverRunFunc runs one turn sequence. The host builds the RunRequest. It
// must return when ctx is cancelled and must not wait on sub-agents.
type DriverRunFunc func(ctx context.Context, in DriverRunInput) (DriverRunOutput, error)

// BackgroundAgents is the driver's view of the sub-agent supervisor.
type BackgroundAgents interface {
	Pending() []PendingSubAgent
	HasPending() bool
	MarkDelivered(parentCallIDs []string)
	Ledger() []SubAgentLedgerEntry
}

// DriverSnapshot is the durable state saved at every driver transition.
type DriverSnapshot struct {
	Conversation []Message
	Lineage      ConversationLineage
	Ledger       []SubAgentLedgerEntry
	GroupLedger  DelegationGroupLedger
	// OutputLedger is the durable set of sub-agent outputs. Hosts persist it;
	// the driver does not read it back.
	OutputLedger SubAgentOutputLedger
	// LastMainRequest is the last successful main request carried between
	// runs. Hosts persist it so a resumed session keeps its prompt-cache age;
	// it is never part of the lineage.
	LastMainRequest LastMainRequest
}

// SubmitMeta carries host side effects attached to a submitted prompt.
type SubmitMeta struct {
	// SkillBlocks are rendered skill envelopes delivered ahead of this prompt's
	// text. When any queued prompt carries blocks they replace the blocks
	// PrepareTurn computed for the same delivery.
	SkillBlocks []string
	// SubmissionID correlates the prompt with the host's own submission
	// record. A non-empty ID makes the driver emit a user input event when the
	// prompt is consumed; empty keeps the host's existing rendering.
	SubmissionID string
}

// DriverOptions configures a ConversationDriver.
type DriverOptions struct {
	Run DriverRunFunc
	// Background may be nil when the session has no sub-agents.
	Background BackgroundAgents
	// GroupLedger seeds durable delegation group state when no snapshot callback is bound.
	GroupLedger DelegationGroupLedger
	// SnapshotDelegationGroups captures current supervisor group state. It runs
	// outside the driver lock.
	SnapshotDelegationGroups func() DelegationGroupLedger
	// OutputLedger seeds durable sub-agent output state, used until a snapshot
	// callback first succeeds.
	OutputLedger *SubAgentOutputLedger
	// SnapshotSubAgentOutputs captures current supervisor output state and
	// reports whether it is meaningful. A false result falls back to the last
	// ledger the driver recorded. It runs outside the driver mutex but under
	// outputMu, and must not call back into ConversationDriver. Lock order is
	// outputMu then the supervisor mutex; the supervisor never calls the
	// driver while holding its mutex.
	SnapshotSubAgentOutputs func() (SubAgentOutputLedger, bool)
	// Steers may be nil (headless oneshot).
	Steers *SteerQueue
	// ProcessSteers rewrites queued steering messages before delivery and
	// returns warnings for the driver to emit, for hosts whose receiving
	// conversation has its own image store. It runs under the driver lock, so
	// it must not emit events and must keep the work bounded: no network calls,
	// no user input, and no file access beyond the small writes needed to land
	// a steer's images in the receiving store.
	ProcessSteers func([]SteerMessage) ([]SteerMessage, []string)
	// Save persists a snapshot. A save error is reported as a warning event
	// and never stops the loop: losing one durability point is better than
	// wedging the conversation.
	Save   func(ctx context.Context, snap DriverSnapshot) error
	Events output.EventSink
	// Clock defaults to the real clock.
	Clock Clock
	// PrepareTurn supplies the mode notice and skill deltas prefixed to the
	// first message of each started sequence.
	PrepareTurn func(ctx context.Context, conv []Message) DeliveryParts
	// MaxTokensPerEpisode caps the completion tokens one episode may use; 0 is
	// unlimited. See episodeBudget.
	MaxTokensPerEpisode int
	// LastMainRequest seeds the value carried between runs, so a host can
	// resume one it persisted. Zero starts without a recorded request.
	LastMainRequest LastMainRequest
}

type compactionFunc func(ctx context.Context, conv []Message) ([]Message, ConversationLineage, error)

type compactionRequest struct {
	fn   compactionFunc
	done func()
}

// carriedParentUsage is parent usage tagged with the latest lineage generation
// it was measured in. A later generation makes it stale.
type carriedParentUsage struct {
	generationID int
	usage        *ParentUsage
}
