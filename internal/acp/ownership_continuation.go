package acp

import "fmt"

// ownershipAdoption remembers an owner's acknowledgement state before a
// workflow handoff continuation id was adopted, so an unacknowledged
// continuation can be reverted when settlement fails.
type ownershipAdoption struct {
	id       string
	acked    bool
	lastStop string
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
