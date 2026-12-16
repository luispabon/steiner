package agent

import (
	"context"
	"errors"
)

// permitImageDelivery marks the newest pending image delivery as projectable
// for this attempt when every image is deliverable, and fails closed when one
// is not. A model that cannot view images only delivers a pending marker after
// routing replaced its images with descriptions.
func (p *turnProgressor) permitImageDelivery(state RunState) (RunState, int, error) {
	index := PendingImageDeliveryIndex(state.Lineage)
	if index < 0 {
		// Nothing pending this turn: forget any earlier permit so a later image
		// rejection is not misread as a required delivery.
		p.imageDeliveryIndex = -1
		p.request.imageDeliveryRequired = false
		return state, -1, nil
	}
	message := state.Lineage.Generations[len(state.Lineage.Generations)-1].Messages[index]
	turn := state.TurnCount + 1
	fail := func(cause string) (RunState, int, error) {
		return state, index, p.imageDeliveryError(message, turn, cause)
	}
	if p.modelDeclinesImages() {
		if len(message.Images) > 0 {
			return fail("the images were not routed to the vision assistant")
		}
	} else {
		if len(message.Images) == 0 {
			return fail("the delivery no longer carries its images")
		}
		for _, image := range message.Images {
			if image.Data == "" {
				return fail("an attached image no longer carries its data")
			}
		}
	}
	next, ok := SetImageDeliveryPermit(state.Lineage, index, true)
	if !ok {
		return fail("the delivery could not be permitted")
	}
	state.Lineage = next
	state.Conversation = next.FullMessages()
	p.imageDeliveryIndex = index
	p.request.imageDeliveryRequired = true
	return state, index, nil
}

// clearImageDeliveryPermit removes the projection permit an attempt set and
// forgets its index.
func (p *turnProgressor) clearImageDeliveryPermit(state *RunState) {
	if state != nil {
		state.Lineage = clearImageDeliveryPermits(state.Lineage)
		state.Conversation = state.Lineage.FullMessages()
	}
	p.imageDeliveryIndex = -1
	p.request.imageDeliveryRequired = false
}

// resolveImageDelivery clears the marker of the exact delivery the successful
// call consumed, keeping the delivered content.
func (p *turnProgressor) resolveImageDelivery(state RunState) RunState {
	index := p.imageDeliveryIndex
	if index < 0 || !p.request.imageDeliveryRequired || len(state.Lineage.Generations) == 0 {
		return state
	}
	messages := state.Lineage.Generations[len(state.Lineage.Generations)-1].Messages
	resolved, ok := ResolveImageDelivery(messages, index)
	if !ok {
		return state
	}
	state.Lineage = state.Lineage.WithCurrentMessages(resolved)
	state.Conversation = state.Lineage.FullMessages()
	return state
}

// quarantineImageDelivery replaces the pending delivery with its retained
// context, records the failed recovery, emits the failure event once and stops
// the turn with a typed error.
func (p *turnProgressor) quarantineImageDelivery(ctx context.Context, state RunState, cause error) turnOutcome {
	failed, deliveryErr, ok := p.failPendingImageDelivery(state, cause)
	if !ok {
		return p.handleError(ctx, state, cause)
	}
	return turnOutcome{State: failed, Stop: true, Error: deliveryErr}
}

// failPendingImageDelivery quarantines the pending delivery as failed, records
// the failed recovery and emits the failure event once. It reports false when
// the state carries no pending delivery. The caller decides how to report the
// turn, so a failure that also has a provider cause keeps that cause.
func (p *turnProgressor) failPendingImageDelivery(state RunState, cause error) (RunState, *ImageDeliveryError, bool) {
	index := PendingImageDeliveryIndex(state.Lineage)
	if index < 0 {
		p.clearImageDeliveryPermit(nil)
		return state, nil, false
	}
	turn := state.TurnCount + 1
	pending := state.Lineage.Generations[len(state.Lineage.Generations)-1].Messages[index].PendingImageDelivery()
	attemptID := ImageDeliveryAttemptID(pending, turn)
	causeText := imageDeliveryCause(cause)
	conversation, lineage, ok := QuarantineImageDelivery(state.Lineage, index, ImageRecoveryFailed)
	if !ok {
		return state, nil, false
	}
	state.Lineage = lineage
	state.Conversation = conversation
	state.StopReason = StopReasonError
	records := cloneImageRecoveryRecords(pending.Records)
	for i := range records {
		records[i].Status = ImageRecoveryFailed
	}
	emitEvent(p.request.Events, imageDeliveryFailedEvent(attemptID, causeText, records))
	return state, &ImageDeliveryError{AttemptID: attemptID, ImageIDs: ImageDeliveryImageIDs(pending), Cause: causeText}, true
}

// imageDeliveryBuildError names the pending delivery a request-build failure
// stopped.
func (p *turnProgressor) imageDeliveryBuildError(state RunState, index int, err error) error {
	if len(state.Lineage.Generations) == 0 {
		return err
	}
	messages := state.Lineage.Generations[len(state.Lineage.Generations)-1].Messages
	if index < 0 || index >= len(messages) || messages[index].PendingImageDelivery() == nil {
		return err
	}
	return p.imageDeliveryError(messages[index], state.TurnCount+1, err.Error())
}

// imageDeliveryCause returns the underlying cause of a delivery error.
func imageDeliveryCause(err error) string {
	var delivery *ImageDeliveryError
	if errors.As(err, &delivery) {
		return delivery.Cause
	}
	return err.Error()
}
