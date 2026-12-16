package acp

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"

	"github.com/luispabon/steiner/internal/agent"
	"github.com/luispabon/steiner/internal/output"
)

// promptOwnership serializes ownership of one ACP session prompt over the
// conversation driver. It is a pure state machine: it never calls the SDK,
// performs client I/O, waits for bootstrap, flushes the sink or waits for a
// handoff. One operation mutex covers short state transitions and the bounded
// nonblocking driver actions configured in promptOwnershipConfig.
//
// Wiring seam (step 8c.2):
//   - call observe from the ordered sink tap for every unscoped output event;
//   - call admit from Prompt with submit/steer closures that capture the
//     prepared prompt content and images, then wait on entry.done; call
//     dropEntry(entry) if the request context ends first; run any pre-host
//     bootstrap under entry.ctx, which cancels only after entry.done is
//     published;
//   - construct with deferActivation when the host is lazy, then call
//     activate(epoch) after the session host driver is stored and callable;
//   - call cancel from session/cancel, close when the host closes the session,
//     and recheck when a workflow handoff stops holding settlement;
//   - call newOwnerSubmissionID to adopt the continuation submission id of an
//     accepted workflow handoff, and abandonContinuation to revert that
//     unacknowledged id when settlement fails.
//
// Every callback on promptOwnershipConfig and every submit/steer closure runs
// while the operation mutex is held. It must be bounded and nonblocking, and
// must not call back into promptOwnership synchronously. Before activate, no
// driver callback runs: admitted prompts queue FIFO and drop, cancel and close
// resolve entries locally.
var (
	// errSteerNotRunning is the designated not-running sentinel: steer returned
	// it because no active run can receive the steer, so admit falls back to a
	// normal submit with the same submission ID. Wiring maps the interactive
	// not-running error to this sentinel.
	errSteerNotRunning = errors.New("acp: no active run to receive steer")
	// errSubmissionUnavailable reports an admission with no submit action.
	errSubmissionUnavailable = errors.New("acp: submission action unavailable")
)

// promptOutcome is the terminal outcome of one owned prompt submission. Values
// use the ACP PromptResponse stopReason wire strings.
type promptOutcome string

const (
	outcomeEndTurn   promptOutcome = "end_turn"
	outcomeMaxTurns  promptOutcome = "max_turn_requests"
	outcomeMaxTokens promptOutcome = "max_tokens"
	outcomeCancelled promptOutcome = "cancelled"
)

// promptResult is sent once on ownershipEntry.done. A non-nil err means the
// submission action failed and no prompt was queued or owned.
type promptResult struct {
	outcome promptOutcome
	err     error
}

// These match the internal/agent.StopReason values carried by
// output.StopReasonEvent.
const (
	stopReasonCancelled = string(agent.StopReasonCancelled)
	stopReasonMaxTurns  = string(agent.StopReasonMaxTurns)
	stopReasonMaxTokens = string(agent.StopReasonMaxTokens)
)

// conversationView tracks the last ConversationStateEvent state.
type conversationView string

const (
	viewIdle       conversationView = "idle"
	viewGenerating conversationView = "generating"
	viewWaiting    conversationView = "waiting"
)

// promptOwnershipConfig carries bounded driver callbacks invoked while the
// controller holds its operation mutex. Nil callbacks are skipped; the
// controller installs no default no-op hooks.
type promptOwnershipConfig struct {
	// epoch optionally filters ConversationStateEvent by driver epoch. Zero
	// disables filtering. Events without an epoch are accepted, so an
	// unstamped producer cannot lose every state update.
	epoch uint64
	// withdraw atomically removes an unsubmitted prompt, returning true only
	// when the item was removed unconsumed. When nil, a submitted prompt is
	// still treated as possibly consumed; only an unsubmitted entry releases
	// without confirmation.
	withdraw func(submissionID string) bool
	// interrupt cancels the driver's active run, even when no prompt is owned.
	interrupt func()
	// cancelPermissions cancels pending foreground permission requests.
	cancelPermissions func()
	// handoffBusy reports whether a workflow handoff holds settlement from
	// conversation state events. Explicit cancellation of a never-submitted or
	// successfully withdrawn owner still completes immediately: there is no
	// consumed boundary to gate. Call recheck when the handoff ends.
	handoffBusy func() bool
	// deferActivation holds every admitted prompt in the FIFO queue until
	// activate runs, so no driver callback runs before the session host
	// exists. The zero value starts ready for callers with an immediate host.
	deferActivation bool
}

// ownershipEntry is one admitted prompt. admit returns it with a buffered done
// channel that receives exactly one promptResult. The request context skips a
// queued or freshly admitted prompt whose request is already gone; wiring
// calls dropEntry when the request context ends while waiting.
type ownershipEntry struct {
	id     string
	seq    uint64
	done   chan promptResult
	ctx    context.Context
	cancel context.CancelFunc
	submit func(submissionID string) error
	steer  func(submissionID string) error

	// Guarded by promptOwnership.mu.
	acked           bool
	cancelled       bool
	submitted       bool
	resolved        bool
	lastStop        string
	adoption        *ownershipAdoption
	completionGated bool
	completed       bool
}

// ownershipAdoption remembers an owner's acknowledgement state before a
// workflow handoff continuation id was adopted, so an unacknowledged
// continuation can be reverted when settlement fails.
type ownershipAdoption struct {
	id       string
	acked    bool
	lastStop string
}

// promptOwnership owns the single active prompt slot for one ACP session.
type promptOwnership struct {
	cfg promptOwnershipConfig

	mu sync.Mutex

	view    conversationView
	owner   *ownershipEntry
	queue   []*ownershipEntry
	seq     uint64
	ready   bool
	closing bool
	// closeErr records a host close failure while the descriptor stays
	// registered for a retry. Admissions return it instead of cancelled.
	closeErr error

	settleEligible bool
	settleBudget   bool
}

func newPromptOwnership(cfg promptOwnershipConfig) *promptOwnership {
	return &promptOwnership{cfg: cfg, ready: !cfg.deferActivation}
}

// admit admits one prompt and returns its entry without waiting for settlement.
// The caller waits on entry.done. A prompt rejected because the controller is
// closing or ctx is already done is returned already resolved as cancelled.
// submit and steer capture the prepared prompt content (including images) and
// receive the controller's correlated submission ID; both must return without
// blocking. When the view is generating, steer is tried first and falls back to
// submit only on errSteerNotRunning. Any other error resolves the entry with
// that error and leaves no owner or queue item.
func (c *promptOwnership) admit(ctx context.Context, submit, steer func(submissionID string) error) *ownershipEntry {
	return c.admitEntry(ctx, submit, steer, false)
}

// admitCompletion admits an owned command whose submission is acknowledged by
// the action returning success instead of by a correlated user_input event.
// The owner settles only when complete reports the same submission id, or
// resolves as cancelled after cancellation and completion.
func (c *promptOwnership) admitCompletion(ctx context.Context, submit func(submissionID string) error) *ownershipEntry {
	return c.admitEntry(ctx, submit, nil, true)
}

func (c *promptOwnership) admitEntry(ctx context.Context, submit, steer func(submissionID string) error, completionGated bool) *ownershipEntry {
	if ctx == nil {
		ctx = context.Background()
	}
	entryCtx, cancel := context.WithCancel(ctx)
	entry := &ownershipEntry{
		done:            make(chan promptResult, 1),
		ctx:             entryCtx,
		cancel:          cancel,
		submit:          submit,
		steer:           steer,
		completionGated: completionGated,
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closeErr != nil {
		c.finishEntryLocked(entry, promptResult{err: sessionCloseFailedError(c.closeErr)})
		return entry
	}
	if c.closing || ctx.Err() != nil {
		c.finishEntryLocked(entry, promptResult{outcome: outcomeCancelled})
		return entry
	}
	c.seq++
	entry.seq = c.seq
	entry.id = fmt.Sprintf("acp-%d", entry.seq)
	if !c.ready || c.owner != nil {
		c.queue = append(c.queue, entry)
		return entry
	}
	if !c.startOwnerLocked(entry, c.view == viewGenerating) {
		c.promoteLocked()
	}
	return entry
}

// newOwnerSubmissionID allocates the submission id for a workflow turn that
// continues the current owner. The owner adopts it, clearing its
// acknowledgement and any settlement held from the handoff stop reason, so it
// settles only after the next workflow turn is acknowledged and the driver goes
// idle. The seq counter keeps the id unique against queued admissions.
func (c *promptOwnership) newOwnerSubmissionID() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.seq++
	id := fmt.Sprintf("acp-%d", c.seq)
	if c.owner == nil || c.owner.resolved {
		return id
	}
	c.owner.adoption = &ownershipAdoption{
		id:       c.owner.id,
		acked:    c.owner.acked,
		lastStop: c.owner.lastStop,
	}
	c.owner.id = id
	c.owner.acked = false
	c.owner.lastStop = ""
	c.clearSettlementLocked()
	return id
}

// abandonContinuation reverts an owner's unacknowledged continuation submission
// id after workflow handoff settlement fails, so the owner settles from its
// previous acknowledgement instead of waiting for an id that never arrives. An
// already acknowledged continuation is left untouched. A cancelled owner
// resolves as cancelled immediately.
func (c *promptOwnership) abandonContinuation() {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closing {
		return
	}
	owner := c.owner
	if owner == nil || owner.resolved || owner.adoption == nil || owner.acked {
		return
	}
	adoption := owner.adoption
	owner.adoption = nil
	owner.id = adoption.id
	owner.acked = adoption.acked
	owner.lastStop = adoption.lastStop
	if owner.cancelled {
		c.finishEntryLocked(owner, promptResult{outcome: outcomeCancelled})
		c.owner = nil
		c.clearSettlementLocked()
		c.promoteLocked()
		return
	}
	if owner.acked && c.view != viewGenerating {
		c.settleEligible = true
		c.settleBudget = false
		c.trySettleLocked()
	}
}

// dropEntry handles a request context that ended before the prompt settled. It
// leaves completed or already removed entries untouched. A queued entry is
// removed without touching the driver; an owner follows the cancel owner path
// for that entry only, promoting the remaining queue when it is released.
func (c *promptOwnership) dropEntry(entry *ownershipEntry) {
	if entry == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closing || entry.resolved {
		return
	}
	if c.owner == entry {
		if entry.cancelled {
			return
		}
		c.cancelOwnerLocked(entry, true)
		return
	}
	for i, queued := range c.queue {
		if queued != entry {
			continue
		}
		copy(c.queue[i:], c.queue[i+1:])
		c.queue[len(c.queue)-1] = nil
		c.queue = c.queue[:len(c.queue)-1]
		c.finishEntryLocked(entry, promptResult{outcome: outcomeCancelled})
		return
	}
}

// observe consumes one ordered output event from the session sink. Payloads
// may be values or pointers. Scoped child-agent events are ignored.
func (c *promptOwnership) observe(ev output.Event) {
	if ev.Scope.AgentID != "" {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closing {
		return
	}
	switch ev.Type {
	case output.EventTypeUserInput:
		input, ok := userInputPayload(ev.Payload)
		if ok {
			c.acknowledgeLocked(input.SubmissionID)
		}
	case output.EventTypeSteerReceived:
		steer, ok := steerReceivedPayload(ev.Payload)
		if !ok {
			return
		}
		for _, id := range steer.SubmissionIDs {
			c.acknowledgeLocked(id)
		}
	case output.EventTypeStopReason:
		stop, ok := stopReasonPayload(ev.Payload)
		if ok && c.owner != nil && c.owner.acked {
			c.owner.lastStop = strings.TrimSpace(stop.Reason)
		}
	case output.EventTypeConversationState:
		state, ok := conversationStatePayload(ev.Payload)
		if ok {
			c.observeStateLocked(state)
		}
	}
}

// cancel handles session/cancel. It interrupts even with no owner so an unowned
// autonomous run stops, and interrupts immediately after any Withdraw instead
// of deferring to acknowledgement. Queued prompts present at the cancel are
// detached and resolved cancelled.
func (c *promptOwnership) cancel() {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closing {
		return
	}
	// Cancel foreground permissions first so a prompt admitted after this
	// cancel cannot inherit a stale permission cancellation.
	c.cancelPermissionsLocked()
	// All queued entries were admitted before this cancel, so detaching the
	// whole queue resolves them atomically under the same mutex.
	c.detachCancelledQueueLocked()
	if c.owner == nil {
		c.interruptLocked()
		return
	}
	c.cancelOwnerLocked(c.owner, false)
}

// complete marks a completion-gated owner as finished and settles it, or
// resolves it as cancelled when cancellation arrived first. Completion runs
// outside the operation mutex and is safe to call from any goroutine; unknown
// or non-gated owners are ignored.
func (c *promptOwnership) complete(submissionID string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closing {
		return
	}
	owner := c.owner
	if owner == nil || owner.resolved || submissionID == "" || owner.id != submissionID || !owner.completionGated {
		return
	}
	owner.completed = true
	owner.acked = true
	owner.lastStop = ""
	owner.adoption = nil
	c.settleEligible = true
	c.settleBudget = false
	c.trySettleLocked()
}

// recheck re-evaluates a settlement held by handoffBusy after the handoff ends.
// It stores no new state and is safe to call from any goroutine.
func (c *promptOwnership) recheck() {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closing {
		return
	}
	c.trySettleLocked()
}

// activate marks a deferred controller ready now that the session host driver
// exists, stores the driver epoch for later state filtering and promotes the
// FIFO head. Activation is idempotent and does nothing after close. An observed
// state survives activation: only a live generating view makes the head try
// steer first, and promoted successors always submit.
func (c *promptOwnership) activate(epoch uint64) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closing || c.ready {
		return
	}
	c.cfg.epoch = epoch
	c.ready = true
	c.promoteLockedWithInitialSteer(c.view == viewGenerating)
}

// failClose records a host close failure so admissions return an RPC error
// rather than the cancelled outcome of the terminal controller state. The
// controller stays terminal; a successful retried close detaches it instead.
func (c *promptOwnership) failClose(err error) {
	if err == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.closeErr = err
}

// closeFailure returns the host close failure recorded while the descriptor
// stays registered, or nil.
func (c *promptOwnership) closeFailure() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.closeErr
}

// close makes the controller terminal and resolves the owner and every queued
// prompt as cancelled without waiting for acknowledgements. Host close and
// sink drain remain the caller's responsibility (step 8c.2).
func (c *promptOwnership) close() {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closing {
		return
	}
	c.closing = true
	c.cancelPermissionsLocked()
	if c.owner != nil {
		c.finishEntryLocked(c.owner, promptResult{outcome: outcomeCancelled})
		c.owner = nil
	}
	for _, entry := range c.queue {
		c.finishEntryLocked(entry, promptResult{outcome: outcomeCancelled})
	}
	c.queue = nil
	c.clearSettlementLocked()
}

func (c *promptOwnership) startOwnerLocked(entry *ownershipEntry, allowSteer bool) bool {
	c.owner = entry
	c.clearSettlementLocked()
	if entry.completionGated {
		allowSteer = false
	}
	if allowSteer && entry.steer != nil {
		err := entry.steer(entry.id)
		if err == nil {
			entry.submitted = true
			return true
		}
		if !errors.Is(err, errSteerNotRunning) {
			c.failSubmissionLocked(entry, err)
			return false
		}
	}
	if entry.submit == nil {
		c.failSubmissionLocked(entry, errSubmissionUnavailable)
		return false
	}
	if err := entry.submit(entry.id); err != nil {
		c.failSubmissionLocked(entry, err)
		return false
	}
	entry.submitted = true
	if entry.completionGated {
		// The action accepted the command and will run it to completion; no
		// correlated user_input event will acknowledge this submission.
		entry.acked = true
		entry.lastStop = ""
	}
	return true
}

func (c *promptOwnership) failSubmissionLocked(entry *ownershipEntry, err error) {
	c.finishEntryLocked(entry, promptResult{err: err})
	if c.owner == entry {
		c.owner = nil
	}
}

// promoteLocked advances to the oldest live queued prompt. A queued prompt is
// always started as a normal submit; steer is only attempted on fresh admission
// while the view says generating.
func (c *promptOwnership) promoteLocked() {
	c.promoteLockedWithInitialSteer(false)
}

func (c *promptOwnership) promoteLockedWithInitialSteer(allowHeadSteer bool) {
	for c.ready && c.owner == nil && !c.closing && len(c.queue) > 0 {
		entry := c.queue[0]
		c.queue[0] = nil
		c.queue = c.queue[1:]
		if len(c.queue) == 0 {
			c.queue = nil
		}
		if entry == nil || entry.resolved {
			continue
		}
		if entry.ctx.Err() != nil {
			c.finishEntryLocked(entry, promptResult{outcome: outcomeCancelled})
			continue
		}
		c.startOwnerLocked(entry, allowHeadSteer)
		allowHeadSteer = false
	}
}

// cancelOwnerLocked applies explicit cancellation to one owner. It withdraws
// first, then interrupts immediately regardless of the withdraw result. A
// never-submitted owner or one whose withdrawal returned true completes
// immediately without the handoff gate: there is no consumed boundary to gate.
// A submitted owner that cannot be confirmed withdrawn stays marked cancelled
// until an acknowledged settled state arrives; ordinary or consumed-owner
// settlement remains gated by handoffBusy.
func (c *promptOwnership) cancelOwnerLocked(owner *ownershipEntry, promote bool) {
	if owner == nil || owner.resolved {
		return
	}
	owner.cancelled = true
	if owner.acked {
		c.interruptLocked()
		c.trySettleLocked()
		return
	}
	withdrawn := !owner.submitted
	if owner.submitted && c.cfg.withdraw != nil {
		withdrawn = c.cfg.withdraw(owner.id)
	}
	c.interruptLocked()
	if !withdrawn {
		return
	}
	c.finishEntryLocked(owner, promptResult{outcome: outcomeCancelled})
	if c.owner == owner {
		c.owner = nil
	}
	c.clearSettlementLocked()
	if promote {
		c.promoteLocked()
	}
}

func (c *promptOwnership) detachCancelledQueueLocked() {
	queue := c.queue
	c.queue = nil
	for _, entry := range queue {
		if entry == nil || entry.resolved {
			continue
		}
		c.finishEntryLocked(entry, promptResult{outcome: outcomeCancelled})
	}
}

func (c *promptOwnership) acknowledgeLocked(submissionID string) {
	owner := c.owner
	if owner == nil || owner.resolved || submissionID == "" || owner.id != submissionID || owner.acked {
		return
	}
	owner.acked = true
	owner.lastStop = ""
	owner.adoption = nil
}

func (c *promptOwnership) observeStateLocked(state output.ConversationStateEvent) {
	if c.cfg.epoch != 0 && state.Epoch != 0 && state.Epoch != c.cfg.epoch {
		return
	}
	view := conversationView(strings.TrimSpace(state.State))
	switch view {
	case viewIdle, viewGenerating, viewWaiting:
		c.view = view
	default:
		return
	}
	if view == viewGenerating {
		c.clearSettlementLocked()
		return
	}
	if c.owner == nil || !c.owner.acked {
		return
	}
	c.settleEligible = true
	c.settleBudget = state.BudgetExhausted
	c.trySettleLocked()
}

func (c *promptOwnership) trySettleLocked() {
	owner := c.owner
	if owner == nil || owner.resolved || !owner.acked || !c.settleEligible {
		return
	}
	if owner.completionGated && !owner.completed {
		return
	}
	if c.cfg.handoffBusy != nil && c.cfg.handoffBusy() {
		return
	}
	result := promptResult{outcome: outcomeForStopReason(owner.lastStop, c.settleBudget)}
	if owner.cancelled {
		result = promptResult{outcome: outcomeCancelled}
	}
	c.finishEntryLocked(owner, result)
	c.owner = nil
	c.clearSettlementLocked()
	c.promoteLocked()
}

func (c *promptOwnership) clearSettlementLocked() {
	c.settleEligible = false
	c.settleBudget = false
}

func (c *promptOwnership) cancelPermissionsLocked() {
	if !c.ready || c.cfg.cancelPermissions == nil {
		return
	}
	c.cfg.cancelPermissions()
}

func (c *promptOwnership) interruptLocked() {
	if !c.ready || c.cfg.interrupt == nil {
		return
	}
	c.cfg.interrupt()
}

// finishEntryLocked is the single completion path. It publishes the buffered
// result before cancelling the entry context so a handler woken by entry.ctx
// can read the authoritative result from entry.done.
func (c *promptOwnership) finishEntryLocked(entry *ownershipEntry, result promptResult) {
	if entry == nil || entry.resolved {
		return
	}
	entry.resolved = true
	entry.done <- result
	if entry.cancel != nil {
		entry.cancel()
	}
}

func outcomeForStopReason(reason string, budgetExhausted bool) promptOutcome {
	switch strings.TrimSpace(reason) {
	case stopReasonCancelled:
		return outcomeCancelled
	case stopReasonMaxTurns:
		return outcomeMaxTurns
	case stopReasonMaxTokens:
		return outcomeMaxTokens
	case "":
		if budgetExhausted {
			return outcomeMaxTokens
		}
		return outcomeEndTurn
	default:
		return outcomeEndTurn
	}
}

func userInputPayload(payload any) (output.UserInputEvent, bool) {
	switch v := payload.(type) {
	case output.UserInputEvent:
		return v, true
	case *output.UserInputEvent:
		if v != nil {
			return *v, true
		}
	}
	return output.UserInputEvent{}, false
}

func steerReceivedPayload(payload any) (output.SteerReceivedEvent, bool) {
	switch v := payload.(type) {
	case output.SteerReceivedEvent:
		return v, true
	case *output.SteerReceivedEvent:
		if v != nil {
			return *v, true
		}
	}
	return output.SteerReceivedEvent{}, false
}

func stopReasonPayload(payload any) (output.StopReasonEvent, bool) {
	switch v := payload.(type) {
	case output.StopReasonEvent:
		return v, true
	case *output.StopReasonEvent:
		if v != nil {
			return *v, true
		}
	}
	return output.StopReasonEvent{}, false
}

func conversationStatePayload(payload any) (output.ConversationStateEvent, bool) {
	switch v := payload.(type) {
	case output.ConversationStateEvent:
		return v, true
	case *output.ConversationStateEvent:
		if v != nil {
			return *v, true
		}
	}
	return output.ConversationStateEvent{}, false
}
