package agent

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"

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

// ConversationDriver is the single writer of a conversation. One loop
// goroutine starts turn sequences from inbox items (prompts, steers, sub-agent
// completions), adopts each run's result and tracks whether the model is
// generating, idle or waiting on background sub-agents.
type ConversationDriver struct {
	opts  DriverOptions
	clock Clock

	// mu guards everything below. Emission of events is serialised by emitMu,
	// handed over from mu in unlockEmit so events keep their order.
	mu          sync.Mutex
	conv        []Message
	lineage     ConversationLineage
	state       DriverState
	held        bool
	epoch       uint64
	cancel      context.CancelFunc
	compacting  bool
	users       []SteerMessage
	userBlocks  [][]string // aligned with users: entry i holds the blocks submitted with users[i]
	completions []SubAgentCompletion
	compactions []compactionRequest
	started     bool
	closing     bool

	saving int // saves in flight; WaitQuiescent waits for them
	// steersParked keeps steers already queued when the user stopped a turn
	// from starting a run. A later Submit or NotifySteer releases them.
	steersParked bool
	// stopDrainBlocked blocks the runner's boundary drain after a stop until
	// the interrupted run returns, so input submitted after the stop cannot
	// join the canceled run.
	stopDrainBlocked bool

	episodeUsed   int
	exhausted     bool
	window        Timer
	windowGen     uint64
	windowExpired bool

	// parentUsage is the in-memory parent usage carried between runs. It is
	// never snapshotted or persisted.
	parentUsage carriedParentUsage
	// lastMainRequest is the last successful main request carried between runs.
	// It is snapshotted and persisted, but never enters the lineage. Compaction
	// and lineage advancement leave it unchanged.
	lastMainRequest LastMainRequest

	// outputMu serialises the host output snapshot callback and guards
	// lastOutputLedger. Callers acquire it without d.mu held; the callback
	// must not call back into the driver.
	outputMu sync.Mutex
	// lastOutputLedger is the most recent successful sub-agent output
	// snapshot, or the seed.
	lastOutputLedger SubAgentOutputLedger

	lastEmitted   driverStateKey
	emitted       bool
	pendingEvents []output.Event
	changed       chan struct{}
	emitMu        sync.Mutex

	wake chan struct{}
	done chan struct{}
}

// NewConversationDriver returns a driver over conv and lineage. It is inert
// until Start.
func NewConversationDriver(opts DriverOptions, conv []Message, lineage ConversationLineage) *ConversationDriver {
	clock := opts.Clock
	if clock == nil {
		clock = realClock{}
	}
	opts.GroupLedger = opts.GroupLedger.Clone()
	opts.OutputLedger = CloneSubAgentOutputLedger(opts.OutputLedger)
	lastOutputLedger := SubAgentOutputLedger{}
	if opts.OutputLedger != nil {
		lastOutputLedger = *opts.OutputLedger
	}
	return &ConversationDriver{
		opts:             opts,
		clock:            clock,
		conv:             slices.Clone(conv),
		lineage:          lineage.Clone(),
		lastMainRequest:  opts.LastMainRequest,
		lastOutputLedger: lastOutputLedger,
		state:            DriverIdle,
		changed:          make(chan struct{}),
		wake:             make(chan struct{}, 1),
		done:             make(chan struct{}),
	}
}

// Start runs the loop goroutine until ctx is cancelled or Close is called.
// Later calls, and calls after Close, do nothing.
func (d *ConversationDriver) Start(ctx context.Context) {
	d.mu.Lock()
	if d.started || d.closing {
		d.mu.Unlock()
		return
	}
	d.started = true
	d.mu.Unlock()
	go d.loop(ctx)
}

func (d *ConversationDriver) loop(ctx context.Context) {
	defer close(d.done)
	defer func() { d.finalize(context.WithoutCancel(ctx)) }()
	for {
		select {
		case <-d.wake:
		case <-ctx.Done():
			return
		}
		for d.step(ctx) {
		}
		if d.isClosing() {
			return
		}
	}
}

func (d *ConversationDriver) isClosing() bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.closing
}

func (d *ConversationDriver) signalWake() {
	select {
	case d.wake <- struct{}{}:
	default:
	}
}

// step does one unit of loop work and reports whether more may be ready.
func (d *ConversationDriver) step(ctx context.Context) bool {
	d.mu.Lock()
	if d.closing {
		d.unlockEmit()
		return false
	}
	between := d.state == DriverGenerating
	if !between && len(d.compactions) > 0 {
		return d.compact(ctx)
	}
	if d.held || !d.wakeReadyLocked() {
		return d.notReadyLocked(ctx, between)
	}
	if d.budgetSpentLocked() {
		d.exhausted = true
		return d.settleQuietLocked(ctx)
	}
	conv := slices.Clone(d.conv)
	d.unlockEmit()

	var parts DeliveryParts
	if d.opts.PrepareTurn != nil {
		parts = d.opts.PrepareTurn(ctx, conv)
	}

	d.mu.Lock()
	if d.closing {
		d.unlockEmit()
		return false
	}
	if d.held {
		// A stop in the PrepareTurn gap withdrew the wake. Keep buffered items
		// for the next prompt instead of starting the run the check before the
		// gap approved. A take-back only withdraws its own item, so the drain
		// below still settles or starts on whatever is left.
		return d.notReadyLocked(ctx, between)
	}
	result := d.drainItemsLocked(parts, !d.steersParked)
	drain := result.drain
	if drain.Message == nil {
		// The wake item was taken back between the check and the drain.
		d.settleLocked()
		return d.saveAndUnlock(ctx, false)
	}
	if !drain.Wake {
		// A take-back left quiet deliveries only. Quiet items never start a
		// run: record them and settle.
		d.appendLocked(*drain.Message)
		d.settleLocked()
		return d.saveAndUnlock(ctx, false)
	}
	d.appendLocked(*drain.Message)
	d.announceConsumedLocked(result)
	d.state = DriverGenerating
	d.epoch++
	runCtx, cancel := context.WithCancel(ctx)
	d.cancel = cancel
	in := DriverRunInput{
		Conversation:     slices.Clone(d.conv),
		Lineage:          d.lineage.Clone(),
		DrainInbox:       d.drainForRun,
		PendingSubAgents: d.pendingFn(),
		MaxTokens:        d.runMaxTokensLocked(),
		ParentUsage:      d.carriedParentUsageLocked(),
		LastMainRequest:  d.lastMainRequest,
	}
	snap := d.snapshotLocked()
	d.unlockEmit()
	if drain.Message.PendingImageDelivery() != nil {
		if err := d.saveRequiredImageDelivery(ctx, d.withDelegationState(snap)); err != nil {
			cancel()
			d.mu.Lock()
			d.warnLocked(output.ConversationWarningKindSave, fmt.Sprintf("save conversation before image delivery: %v", err))
			d.abortPendingImageDeliveryLocked(fmt.Errorf("save conversation before image delivery: %w", err))
			d.settleLocked()
			d.stopDrainBlocked = false
			d.unlockEmit()
			return false
		}
	} else {
		d.save(ctx, d.withDelegationState(snap))
	}

	out, err := d.opts.Run(runCtx, in)
	cancel()
	d.finish(ctx, out, err)
	return true
}

// announceConsumedLocked queues the acknowledgements for the items a drain
// consumed: a user input event per tracked prompt and a steer received event
// for the steers that started the sequence. The caller must hold d.mu.
func (d *ConversationDriver) announceConsumedLocked(result drainResult) {
	for _, prompt := range result.prompts {
		if prompt.ID == "" {
			continue
		}
		// The host tracks this submission, so acknowledge it now that the
		// prompt is consumed. Untracked prompts render on submit instead, and
		// the driver knows no UI mode, so these events omit it.
		d.pendingEvents = append(d.pendingEvents,
			output.NewUserInputEventWithSubmission(prompt.Text, "", outputImageBlocks(prompt.Images), prompt.ID))
	}
	if result.steer.Text != "" || len(result.steerIDs) > 0 {
		// A steer that starts a sequence never passes the runner's boundary
		// drain, so announce it here for the UI to render.
		d.pendingEvents = append(d.pendingEvents,
			output.NewSteerReceivedEventWithSubmissions(result.steer.Text, outputImageBlocks(result.steer.Images), result.steerIDs))
	}
}

// announceQuietConsumedLocked acknowledges the tracked prompts and steers a
// quiet drain consumed, through the same correlation events the run path uses.
// Untracked input stays silent on quiet paths as it always has. It reports
// whether any correlated input was acknowledged.
func (d *ConversationDriver) announceQuietConsumedLocked(result drainResult) bool {
	correlated := false
	for _, prompt := range result.prompts {
		if prompt.ID == "" {
			continue
		}
		correlated = true
		d.pendingEvents = append(d.pendingEvents,
			output.NewUserInputEventWithSubmission(prompt.Text, "", outputImageBlocks(prompt.Images), prompt.ID))
	}
	if len(result.steerIDs) > 0 {
		// One event carries the whole merged steer text, tracked and untracked
		// items alike, so a mixed quiet batch is not rendered twice.
		correlated = true
		d.pendingEvents = append(d.pendingEvents,
			output.NewSteerReceivedEventWithSubmissions(result.steer.Text, outputImageBlocks(result.steer.Images), result.steerIDs))
	}
	return correlated
}

// forceStateEventLocked makes the next unlockEmit emit the current state even
// if its dedup key matches the last emitted one. A quiet drain has no state
// transition of its own, so an acknowledged owner still needs the settled
// state event to follow its acknowledgement.
func (d *ConversationDriver) forceStateEventLocked() {
	d.emitted = false
}

// saveRequiredImageDelivery persists the checkpoint a pending image delivery
// needs before it reaches the provider. Unlike save, its failure stops the run.
func (d *ConversationDriver) saveRequiredImageDelivery(ctx context.Context, snap DriverSnapshot) error {
	if d.opts.Save == nil {
		return nil
	}
	return d.opts.Save(ctx, snap)
}

// abortPendingImageDeliveryLocked quarantines the delivery that could not be
// checkpointed, records its failure event once and leaves the conversation with
// only its retained unrelated context.
func (d *ConversationDriver) abortPendingImageDeliveryLocked(cause error) {
	index := PendingImageDeliveryIndex(d.lineage)
	if index < 0 {
		return
	}
	pending := d.lineage.Generations[len(d.lineage.Generations)-1].Messages[index].PendingImageDelivery()
	conversation, lineage, ok := QuarantineImageDelivery(d.lineage, index, ImageRecoveryFailed)
	if !ok {
		return
	}
	d.conv = conversation
	d.lineage = lineage
	records := cloneImageRecoveryRecords(pending.Records)
	for i := range records {
		records[i].Status = ImageRecoveryFailed
	}
	d.pendingEvents = append(d.pendingEvents, imageDeliveryFailedEvent(ImageDeliveryAttemptID(pending, 0), imageDeliveryCause(cause), records))
}

// notReadyLocked handles a step whose inbox may not start a run: mid-sequence
// it settles the state, otherwise it records quiet items and leaves wake items
// buffered for a later wake.
func (d *ConversationDriver) notReadyLocked(ctx context.Context, between bool) bool {
	if between {
		d.settleLocked()
		return d.saveAndUnlock(ctx, true)
	}
	if d.quietSettleableLocked() {
		return d.settleQuietLocked(ctx)
	}
	d.unlockEmit()
	return false
}

func (d *ConversationDriver) pendingFn() func() []PendingSubAgent {
	if d.opts.Background == nil {
		return nil
	}
	return d.opts.Background.Pending
}

// finish adopts a returned run and, in the same critical section, either keeps
// generating (an item arrived after the last boundary drain) or settles.
func (d *ConversationDriver) finish(ctx context.Context, out DriverRunOutput, err error) {
	d.mu.Lock()
	d.cancel = nil
	d.stopDrainBlocked = false
	if !out.SkipAdoption && len(out.Conversation) > 0 {
		d.conv = out.Conversation
	}
	advanced := len(out.Lineage.Generations) > len(d.lineage.Generations)
	if len(out.Lineage.Generations) > 0 {
		d.lineage = out.Lineage.Clone()
	}
	d.carryParentUsageLocked(advanced, out.ParentUsage)
	// A failed run keeps the carried value unless it returned a request: a
	// successful main call may have happened before the error.
	d.lastMainRequest = CarryLastMainRequest(d.lastMainRequest, out.LastMainRequest, err)
	if err != nil && !errors.Is(err, context.Canceled) {
		d.warnLocked(output.ConversationWarningKindRun, fmt.Sprintf("run failed: %v", err))
	}
	d.recordRunLocked(out)
	if d.closing || d.held || !d.wakeReadyLocked() {
		d.settleLocked()
	}
	d.saveAndUnlock(ctx, false)
}

// carriedParentUsage is parent usage tagged with the latest lineage generation
// it was measured in. A later generation makes it stale.
type carriedParentUsage struct {
	generationID int
	usage        *ParentUsage
}

// carriedParentUsageLocked returns a copy of the carried usage when it was
// measured in the latest generation, or nil. An empty lineage has no latest
// generation, so it never returns usage.
func (d *ConversationDriver) carriedParentUsageLocked() *ParentUsage {
	if len(d.lineage.Generations) == 0 || d.parentUsage.usage == nil || d.parentUsage.generationID != d.lineage.latestGenerationID() {
		return nil
	}
	return d.parentUsage.usage.Clone()
}

// carryParentUsageLocked replaces the carried usage with a finished run's
// usage, tagged with the current latest generation. A run that advanced the
// lineage drops it: the usage describes the pre-compaction context. The one
// exception is usage with an armed StatefulFloor, which was measured after the
// advancing compaction and so describes the new generation. Usage is not carried
// while the lineage is empty, because there is no generation to tag it with.
func (d *ConversationDriver) carryParentUsageLocked(advanced bool, usage *ParentUsage) {
	if usage == nil || len(d.lineage.Generations) == 0 || (advanced && usage.StatefulFloor <= 0) {
		d.parentUsage = carriedParentUsage{}
		return
	}
	d.parentUsage = carriedParentUsage{generationID: d.lineage.latestGenerationID(), usage: usage.Clone()}
}

// LastMainRequest returns the last successful main request carried between
// runs. Compaction and lineage advancement do not clear it.
func (d *ConversationDriver) LastMainRequest() LastMainRequest {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.lastMainRequest
}

// appendLocked adds msg to the conversation and to the latest lineage
// generation so the two never drift.
func (d *ConversationDriver) appendLocked(msg Message) {
	msg = stampMessageTimestamp(msg)
	d.conv = append(d.conv, msg)
	d.lineage = d.lineage.WithAppendedMessages([]Message{msg})
}

// saveAndUnlock snapshots under the held lock, releases it and saves.
// WaitQuiescent does not return until the save has finished.
func (d *ConversationDriver) saveAndUnlock(ctx context.Context, more bool) bool {
	snap := d.snapshotLocked()
	d.saving++
	d.unlockEmit()
	d.save(ctx, d.withDelegationState(snap))
	d.mu.Lock()
	d.saving--
	d.unlockEmit()
	return more
}

func (d *ConversationDriver) save(ctx context.Context, snap DriverSnapshot) {
	if d.opts.Save == nil {
		return
	}
	if err := d.opts.Save(ctx, snap); err != nil {
		d.mu.Lock()
		d.warnLocked(output.ConversationWarningKindSave, fmt.Sprintf("save conversation: %v", err))
		d.unlockEmit()
	}
}

// compact runs the next queued compaction with the lock held on entry.
func (d *ConversationDriver) compact(ctx context.Context) bool {
	request := d.compactions[0]
	d.compactions = d.compactions[1:]
	d.compacting = true
	cctx, cancel := context.WithCancel(ctx)
	d.cancel = cancel
	conv := slices.Clone(d.conv)
	d.unlockEmit()

	newConv, lineage, err := request.fn(cctx, conv)
	cancel()

	d.mu.Lock()
	d.compacting = false
	d.cancel = nil
	switch {
	case err == nil:
		d.conv = newConv
		d.lineage = lineage.Clone()
		d.parentUsage = carriedParentUsage{}
		if d.opts.Background != nil {
			if msg, ok := BuildDeliveryMessage(DeliveryParts{Pending: d.opts.Background.Pending()}); ok {
				d.appendLocked(msg)
			}
		}
	case !errors.Is(err, context.Canceled):
		d.warnLocked(output.ConversationWarningKindCompact, fmt.Sprintf("compact conversation: %v", err))
	}
	d.saveAndUnlock(ctx, true)
	if request.done != nil {
		request.done()
	}
	return true
}

// finalize settles every remaining inbox item quietly, without running the
// model, so nothing delivered to the ledger is missing from the conversation.
func (d *ConversationDriver) finalize(ctx context.Context) {
	d.mu.Lock()
	d.closing = true
	d.disarmWindowLocked()
	drainedCompactions := d.compactions
	d.compactions = nil
	result := d.drainItemsLocked(DeliveryParts{}, true)
	if result.drain.Message != nil {
		d.appendLocked(*result.drain.Message)
	}
	if d.announceQuietConsumedLocked(result) {
		d.forceStateEventLocked()
	}
	d.held = false
	d.settleLocked()
	d.saveAndUnlock(ctx, false)
	for _, request := range drainedCompactions {
		dispatchCompactionDone(request.done)
	}
}

func dispatchCompactionDone(done func()) {
	if done != nil {
		go done()
	}
}

// Close cancels the current run, waits for it to return and adopts it, settles
// every remaining inbox item into the conversation without calling Run, then
// stops the loop. Queued compactions are dropped. It is idempotent, safe
// before Start and safe to call concurrently. If ctx ends first, Close returns
// while the loop finishes settling in the background.
func (d *ConversationDriver) Close(ctx context.Context) {
	d.mu.Lock()
	inline := false
	if !d.closing {
		d.closing = true
		if d.cancel != nil {
			d.cancel()
		}
		if !d.started {
			d.started = true
			inline = true
		}
	}
	d.mu.Unlock()

	if inline {
		d.finalize(ctx)
		close(d.done)
		return
	}
	d.signalWake()
	select {
	case <-d.done:
	case <-ctx.Done():
	}
}
