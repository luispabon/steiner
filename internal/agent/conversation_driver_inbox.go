package agent

import (
	"context"
	"slices"

	"github.com/luispabon/steiner/internal/output"
)

// Submit queues a user prompt. It lifts a hold and wakes the loop; the prompt
// is delivered together with everything else buffered. It reports whether the
// prompt was queued: empty prompts and prompts after Close are rejected.
func (d *ConversationDriver) Submit(text string, images []ImageBlock, meta SubmitMeta) bool {
	if text == "" && len(images) == 0 {
		return false
	}
	d.mu.Lock()
	if d.closing {
		d.unlockEmit()
		return false
	}
	d.users = append(d.users, SteerMessage{Text: text, Images: images, ID: meta.SubmissionID})
	d.userBlocks = append(d.userBlocks, slices.Clone(meta.SkillBlocks))
	d.held = false
	d.steersParked = false
	d.resetEpisodeLocked()
	d.unlockEmit()
	d.signalWake()
	return true
}

// WithdrawSubmission removes a buffered prompt or correlated steer with the
// given non-empty submission ID before the driver consumes it. It reports
// whether an item was removed; a consumed item cannot be withdrawn. Remaining
// items keep their order.
func (d *ConversationDriver) WithdrawSubmission(id string) bool {
	if id == "" {
		return false
	}
	d.mu.Lock()
	defer d.unlockEmit()
	if i := slices.IndexFunc(d.users, func(m SteerMessage) bool { return m.ID == id }); i >= 0 {
		d.users = slices.Delete(d.users, i, i+1)
		d.userBlocks = slices.Delete(d.userBlocks, i, i+1)
		return true
	}
	return d.opts.Steers.RemoveByID(id)
}

// NotifySteer wakes the loop after text was added to the steer queue. Like a
// prompt, a steer lifts a hold. The text stays in the queue until drained.
func (d *ConversationDriver) NotifySteer() {
	d.mu.Lock()
	if d.closing {
		d.unlockEmit()
		return
	}
	if d.opts.Steers.Len() > 0 {
		d.held = false
		d.steersParked = false
	}
	d.unlockEmit()
	d.signalWake()
}

// DetachSteers stops the driver reading the steer queue. A replaced driver
// calls it so it cannot take steers meant for its successor or a oneshot run.
func (d *ConversationDriver) DetachSteers() {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.detachSteersLocked()
}

// detachSteersLocked is DetachSteers for a caller that already holds d.mu.
func (d *ConversationDriver) detachSteersLocked() {
	d.opts.Steers = nil
}

// AttachSteers makes the driver read q again after a DetachSteers.
func (d *ConversationDriver) AttachSteers(q *SteerQueue) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.opts.Steers = q
}

// DeliverCompletions implements CompletionSink. Completions are buffered until
// the next drain; while held they accumulate without waking the model.
func (d *ConversationDriver) DeliverCompletions(cs []SubAgentCompletion) {
	if len(cs) == 0 {
		return
	}
	d.mu.Lock()
	if d.closing {
		d.unlockEmit()
		return
	}
	d.completions = append(d.completions, cs...)
	d.updateCompletionWindowLocked()
	d.unlockEmit()
	d.signalWake()
}

// discardCompletionsLocked drops undelivered completions and the coalescing
// window. A replacement that discards the old conversation uses it so finalize
// cannot append discarded results to the old transcript or announce delivery.
// The caller must hold d.mu.
func (d *ConversationDriver) discardCompletionsLocked() {
	d.completions = nil
	d.disarmWindowLocked()
}

// RequestCompaction queues fn to run once the driver is not generating.
// Completions arriving meanwhile wait until it finishes. done runs after the
// request is adopted and saved, or after it is rejected or drained. Rejection
// and drain callbacks run asynchronously, outside driver locks.
func (d *ConversationDriver) RequestCompaction(fn func(ctx context.Context, conv []Message) ([]Message, ConversationLineage, error), done func()) {
	d.mu.Lock()
	if d.closing {
		d.unlockEmit()
		dispatchCompactionDone(done)
		return
	}
	d.compactions = append(d.compactions, compactionRequest{fn: fn, done: done})
	d.unlockEmit()
	d.signalWake()
}

// drainForRun is the DrainInbox handed to the runner. While held, after a stop
// of this run, or closing nothing is delivered: items stay buffered for the
// next sequence or Close.
func (d *ConversationDriver) drainForRun() InboxDrain {
	d.mu.Lock()
	defer d.unlockEmit()
	if d.held || d.closing || d.stopDrainBlocked {
		return InboxDrain{}
	}
	return d.drainLocked(DeliveryParts{})
}

// processSteersLocked applies the host's steer rewrite to the steers drained
// from the queue and queues the warnings it returns. The caller must hold
// d.mu.
func (d *ConversationDriver) processSteersLocked(steers []SteerMessage) []SteerMessage {
	if d.opts.ProcessSteers == nil || len(steers) == 0 {
		return steers
	}
	processed, warnings := d.opts.ProcessSteers(steers)
	for _, warning := range warnings {
		d.warnLocked(output.ConversationWarningKindRun, warning)
	}
	return processed
}

// drainLocked takes every buffered prompt, steer and completion into one
// message, prefixed by prefix. It returns the zero value when nothing was
// buffered. Steers.Drain is atomic, so a take-back racing this drain gets each
// steer or the drain does, never both. A run woken by a completion leaves
// steers a StopTurn parked queued, since no Submit or NotifySteer released
// them.
//
// MarkDelivered runs before the runner appends the message. That is safe
// because the runner appends synchronously on the same goroutine before any
// other inbox access, and Pending is read after MarkDelivered so an agent
// whose result is in this message is never also listed as pending.
func (d *ConversationDriver) drainLocked(prefix DeliveryParts) InboxDrain {
	return d.drainItemsLocked(prefix, !d.steersParked).drain
}

// drainResult is one drain's delivery plus what its hosts acknowledge: the
// prompts through a user input event and the steers through a steer received
// event, so no consumed item is acknowledged twice.
type drainResult struct {
	drain    InboxDrain
	steer    SteerMessage
	prompts  []SteerMessage
	steerIDs []string
}

// drainItemsLocked is drainLocked that also returns the items to announce.
// A false takeSteers leaves the steer queue untouched, so a quiet settle or a
// wake run cannot consume a steer a StopTurn parked.
func (d *ConversationDriver) drainItemsLocked(prefix DeliveryParts, takeSteers bool) drainResult {
	prompts, blocks, steers, completions := d.takeInboxLocked(takeSteers)
	if len(prompts) == 0 && len(steers) == 0 && len(completions) == 0 {
		return drainResult{}
	}

	items := make([]SteerMessage, 0, len(prompts)+len(steers))
	items = append(items, prompts...)
	items = append(items, steers...)
	parts, wake := d.deliveryPartsLocked(prefix, items, blocks, completions)
	msg, ok := BuildDeliveryMessage(parts)
	if !ok {
		return drainResult{}
	}
	if len(parts.Images) > 0 {
		msg = withPendingImageDelivery(msg, pendingImageDeliveryFor(msg, items, parts))
	}
	d.disarmWindowLocked()
	d.appendDeliveredCompletions(completions)
	steer := mergedSteerMessage(steers)
	steerIDs := submissionIDs(steers)
	// Images carries only the consumed steers, so the SteerReceived event the
	// runner emits never renders a normal prompt's images. The delivery Message
	// above still carries every image through parts.Images.
	return drainResult{
		drain: InboxDrain{
			Message:       &msg,
			Wake:          wake,
			UserText:      parts.UserText,
			Images:        steer.Images,
			SubmissionIDs: append(submissionIDs(prompts), steerIDs...),
		},
		steer:    steer,
		prompts:  prompts,
		steerIDs: steerIDs,
	}
}

// takeInboxLocked removes every buffered prompt, steer and completion from the
// driver, applying the host's steer rewrite to the taken steers. When
// takeSteers is false the steer queue is left untouched. The caller must hold
// d.mu.
func (d *ConversationDriver) takeInboxLocked(takeSteers bool) (prompts []SteerMessage, blocks []string, steers []SteerMessage, completions []SubAgentCompletion) {
	prompts = d.users
	blocks = mergeUserBlocks(d.userBlocks)
	d.users = nil
	d.userBlocks = nil
	if takeSteers {
		steers = d.processSteersLocked(d.opts.Steers.Drain())
	}
	completions = d.completions
	d.completions = nil
	return prompts, blocks, steers, completions
}

// mergeUserBlocks flattens the skill blocks submitted with buffered prompts,
// keeping first occurrence order across prompts and dropping duplicates.
func mergeUserBlocks(lists [][]string) []string {
	var blocks []string
	for _, list := range lists {
		for _, block := range list {
			if !slices.Contains(blocks, block) {
				blocks = append(blocks, block)
			}
		}
	}
	return blocks
}

// deliveryPartsLocked folds the drained inbox into one delivery and reports
// whether it wakes the run. The caller must hold d.mu.
func (d *ConversationDriver) deliveryPartsLocked(prefix DeliveryParts, items []SteerMessage, blocks []string, completions []SubAgentCompletion) (DeliveryParts, bool) {
	wake := len(items) > 0
	if !d.exhausted {
		wake = wake || slices.ContainsFunc(completions, func(c SubAgentCompletion) bool { return !c.Quiet })
	}
	parts := prefix
	if !wake {
		// A quiet delivery settles without starting a sequence, so the prepared
		// mode notice and skill blocks stay unused.
		parts = DeliveryParts{}
	}
	if len(blocks) > 0 {
		parts.SkillBlocks = blocks
	}
	parts.Completions = completions
	if bg := d.opts.Background; bg != nil {
		if len(completions) > 0 {
			ids := make([]string, len(completions))
			for i, c := range completions {
				ids[i] = c.ParentCallID
			}
			bg.MarkDelivered(ids)
		}
		parts.Pending = bg.Pending()
	}
	if len(items) > 0 {
		merged := MergeSteers(items)
		parts.UserText = merged.Content
		parts.Images = merged.Images
	}
	return parts, wake
}

// pendingImageDeliveryFor records the text a delivery keeps once its images are
// quarantined, marking the marker fresh for this turn.
func pendingImageDeliveryFor(message Message, items []SteerMessage, parts DeliveryParts) *PendingImageDelivery {
	textItems := make([]SteerMessage, 0, len(items))
	for _, item := range items {
		if len(item.Images) == 0 {
			textItems = append(textItems, item)
		}
	}
	retainedParts := parts
	retainedParts.Images = nil
	retainedParts.UserText = ""
	if len(textItems) > 0 {
		retainedParts.UserText = MergeSteers(textItems).Content
	}
	retained, _ := BuildDeliveryMessage(retainedParts)
	return &PendingImageDelivery{
		Retained:  RetainedImageContext{Role: retained.Role, Content: retained.Content, Source: retained.Source, RequestText: retained.RequestText},
		Records:   imageRecoveryRecords(items),
		Timestamp: message.Timestamp,
		AttemptID: newImageDeliveryAttemptID(),
		Fresh:     true,
	}
}

// appendDeliveredCompletions announces the completions this delivery consumed.
func (d *ConversationDriver) appendDeliveredCompletions(completions []SubAgentCompletion) {
	if len(completions) == 0 {
		return
	}
	delivered := make([]output.DeliveredSubAgent, len(completions))
	for i, c := range completions {
		delivered[i] = output.DeliveredSubAgent{
			AgentID:      c.AgentID,
			AgentType:    c.AgentType,
			Status:       c.Status,
			ParentCallID: c.ParentCallID,
			BatchID:      c.BatchID,
			DurationMs:   c.Duration.Milliseconds(),
		}
	}
	d.pendingEvents = append(d.pendingEvents, output.NewSubAgentsDeliveredEvent(delivered))
}

// mergedSteerMessage merges the steers this drain consumed for the
// SteerReceived announcement.
func mergedSteerMessage(steers []SteerMessage) SteerMessage {
	if len(steers) == 0 {
		return SteerMessage{}
	}
	merged := MergeSteers(steers)
	return SteerMessage{Text: merged.Content, Images: merged.Images}
}
