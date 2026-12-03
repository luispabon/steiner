package agent

import (
	"context"
	"slices"

	"github.com/luispabon/steiner/internal/output"
)

// DriverState is the conversation driver's state.
type DriverState string

const (
	// DriverIdle means the model is stopped and no sub-agent is pending.
	DriverIdle DriverState = "idle"
	// DriverGenerating means a run is in flight.
	DriverGenerating DriverState = "generating"
	// DriverWaiting means the model is stopped while sub-agents are pending or
	// completions are held.
	DriverWaiting DriverState = "waiting"
)

type driverStateKey struct {
	state   DriverState
	held    bool
	pending int
	budget  bool
}

// State returns the driver state and whether completions are held.
func (d *ConversationDriver) State() (DriverState, bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.state, d.held
}

// Busy reports whether a run or compaction is in flight, a submitted prompt
// is queued and not yet started, or a transition snapshot is being saved.
func (d *ConversationDriver) Busy() bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	return !d.idleLocked()
}

// Snapshot returns a copy of the driver's durable state.
func (d *ConversationDriver) Snapshot() DriverSnapshot {
	d.mu.Lock()
	snap := d.snapshotLocked()
	d.mu.Unlock()
	return d.withDelegationState(snap)
}

func (d *ConversationDriver) snapshotLocked() DriverSnapshot {
	snap := DriverSnapshot{Conversation: slices.Clone(d.conv), Lineage: d.lineage.Clone(), LastMainRequest: d.lastMainRequest}
	if d.opts.Background != nil {
		snap.Ledger = d.opts.Background.Ledger()
	}
	return snap
}

func (d *ConversationDriver) withDelegationState(snap DriverSnapshot) DriverSnapshot {
	ledger := d.opts.GroupLedger
	if d.opts.SnapshotDelegationGroups != nil {
		ledger = d.opts.SnapshotDelegationGroups()
	}
	snap.GroupLedger = ledger.Clone()
	snap.OutputLedger = d.snapshotOutputLedger()
	return snap
}

// snapshotOutputLedger records and returns the sub-agent output ledger. The
// host callback runs without the driver lock. A nil callback or a failed
// snapshot falls back to the last recorded ledger. Concurrent successful
// snapshots may arrive out of order, so a stale result can replace a newer
// one; hosts that need strict ordering must serialise their callback.
func (d *ConversationDriver) snapshotOutputLedger() SubAgentOutputLedger {
	if d.opts.SnapshotSubAgentOutputs != nil {
		if current, ok := d.opts.SnapshotSubAgentOutputs(); ok {
			clone := current.Clone()
			d.outputMu.Lock()
			d.lastOutputLedger = clone
			d.outputMu.Unlock()
		}
	}
	d.outputMu.Lock()
	defer d.outputMu.Unlock()
	return d.lastOutputLedger.Clone()
}

func (d *ConversationDriver) hasPendingLocked() bool {
	return len(d.completions) > 0 || (d.opts.Background != nil && d.opts.Background.HasPending())
}

// settleLocked moves to the state a stopped model rests in. A hold with
// nothing to hold back is dropped.
func (d *ConversationDriver) settleLocked() {
	pending := d.hasPendingLocked()
	if !pending {
		d.held = false
	}
	if pending || d.held {
		d.state = DriverWaiting
		return
	}
	d.state = DriverIdle
	d.resetEpisodeLocked()
}

// StopTurn cancels the current run and holds completions: they accumulate
// without waking the model until the next prompt. With no run in flight it
// only holds, and only when something is pending.
func (d *ConversationDriver) StopTurn() {
	d.mu.Lock()
	defer d.unlockEmit()
	if d.state == DriverGenerating {
		d.stopLocked()
		return
	}
	if d.hasPendingLocked() {
		d.held = true
	}
}

// stopEpoch is StopTurn scoped to one run epoch; a stop for an epoch that has
// already ended must not cancel a later run.
func (d *ConversationDriver) stopEpoch(epoch uint64) {
	d.mu.Lock()
	defer d.unlockEmit()
	if d.state == DriverGenerating && d.epoch == epoch {
		d.stopLocked()
	}
}

func (d *ConversationDriver) stopLocked() {
	d.held = true
	d.steersParked = true
	if d.cancel != nil {
		d.cancel()
	}
}

// ReplaceOutcome is the result of ConversationDriver.ReplaceWhileHeld.
type ReplaceOutcome int

const (
	// ReplaceNotHeld means the driver had no held completions, so the caller
	// must apply its own non-held guard.
	ReplaceNotHeld ReplaceOutcome = iota
	// ReplaceBusy means a run, compaction, queued prompt, save or close was in
	// flight.
	ReplaceBusy
	// ReplaceRefused means check declined the replacement; nothing changed.
	ReplaceRefused
	// ReplaceDone means check accepted and swap ran.
	ReplaceDone
)

// ReplaceWhileHeld atomically verifies the driver is held and not busy, then
// runs check under the driver lock. When check accepts, it discards buffered
// completions and the coalescing window, detaches the steer queue, runs swap,
// and closes the old inbox, all under the same lock, so no completion, wake,
// steer or settle can change held, start a run, or reach the old transcript
// between the check and the swap. The caller must still retire the closed
// driver. check and swap must not call back into d. The caller must hold any
// outer session lock across the call and keep it held through swap.
func (d *ConversationDriver) ReplaceWhileHeld(check func() bool, swap func()) ReplaceOutcome {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.closing || !d.idleLocked() {
		return ReplaceBusy
	}
	if !d.held {
		return ReplaceNotHeld
	}
	if !check() {
		return ReplaceRefused
	}
	d.discardCompletionsLocked()
	d.detachSteersLocked()
	swap()
	// Close the old inbox before releasing the lock so a delivery or steer
	// cannot start a run after the caller swaps the live driver.
	d.closing = true
	return ReplaceDone
}

// WaitIdle blocks until the driver is not generating, compacting or saving and
// has no prompt to start, or ctx ends. Unlike WaitQuiescent it ignores pending
// sub-agents and the steer queue, which a stop parks and a oneshot run or take-back
// may own, so it returns when the model is done, not when the whole
// conversation is at rest. A steer only counts once NotifySteer woke the loop.
func (d *ConversationDriver) WaitIdle(ctx context.Context) error {
	for {
		d.mu.Lock()
		if d.idleLocked() {
			d.mu.Unlock()
			return nil
		}
		changed := d.changed
		d.mu.Unlock()
		select {
		case <-changed:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}

func (d *ConversationDriver) idleLocked() bool {
	return d.state != DriverGenerating && d.saving == 0 && !d.compacting && len(d.compactions) == 0 &&
		len(d.users) == 0
}

// WaitQuiescent blocks until the driver is idle, has nothing queued and no
// sub-agent is pending, or ctx ends. It returns ErrEpisodeBudgetExhausted when
// the episode budget is spent while sub-agents are still pending.
func (d *ConversationDriver) WaitQuiescent(ctx context.Context) error {
	for {
		d.mu.Lock()
		if d.budgetBlockedLocked() {
			d.mu.Unlock()
			return ErrEpisodeBudgetExhausted
		}
		if d.quiescentLocked() {
			d.mu.Unlock()
			return nil
		}
		changed := d.changed
		d.mu.Unlock()
		select {
		case <-changed:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}

func (d *ConversationDriver) quiescentLocked() bool {
	return d.state == DriverIdle && d.saving == 0 && !d.compacting && len(d.compactions) == 0 &&
		len(d.users) == 0 && d.opts.Steers.Len() == 0 && !d.hasPendingLocked()
}

// warnLocked queues a conversation warning event of the given kind.
func (d *ConversationDriver) warnLocked(kind, msg string) {
	d.pendingEvents = append(d.pendingEvents, output.NewConversationWarningEvent(kind, msg))
}

// unlockEmit releases d.mu, first queuing a state event when state, held or
// the pending count changed, and wakes WaitQuiescent callers. Events are
// emitted after unlocking, in lock order, so sinks may call back into the
// driver.
func (d *ConversationDriver) unlockEmit() {
	close(d.changed)
	d.changed = make(chan struct{})
	if d.opts.Events == nil {
		d.pendingEvents = nil
		d.mu.Unlock()
		return
	}
	key := driverStateKey{state: d.state, held: d.held, budget: d.exhausted}
	if d.opts.Background != nil {
		key.pending = len(d.opts.Background.Pending())
	}
	if !d.emitted || key != d.lastEmitted {
		d.emitted = true
		d.lastEmitted = key
		d.pendingEvents = append(d.pendingEvents,
			output.NewConversationStateEvent(string(key.state), key.held, key.pending, key.budget))
	}
	events := d.pendingEvents
	d.pendingEvents = nil
	if len(events) == 0 {
		d.mu.Unlock()
		return
	}
	d.emitMu.Lock()
	d.mu.Unlock()
	defer d.emitMu.Unlock()
	for _, e := range events {
		d.opts.Events.Emit(e)
	}
}
