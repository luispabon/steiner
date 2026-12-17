package agent

import "context"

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
