package agent

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"

	"github.com/luispabon/steiner/internal/output"
)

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

	return d.startRunLocked(ctx, between, parts)
}

// startRunLocked reacquires d.mu after the PrepareTurn gap and either settles
// buffered items or starts a run. It reports whether more work may be ready.
func (d *ConversationDriver) startRunLocked(ctx context.Context, between bool, parts DeliveryParts) bool {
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
	in := d.prepareRunInputLocked()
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

// prepareRunInputLocked builds the run input from the current conversation. The
// caller must hold d.mu; it neither acquires nor releases the lock.
func (d *ConversationDriver) prepareRunInputLocked() DriverRunInput {
	return DriverRunInput{
		Conversation:     slices.Clone(d.conv),
		Lineage:          d.lineage.Clone(),
		DrainInbox:       d.drainForRun,
		PendingSubAgents: d.pendingFn(),
		MaxTokens:        d.runMaxTokensLocked(),
		ParentUsage:      d.carriedParentUsageLocked(),
		LastMainRequest:  d.lastMainRequest,
	}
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
