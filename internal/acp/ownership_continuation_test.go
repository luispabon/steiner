package acp

import (
	"context"
	"testing"
)

func TestOwnershipContinuationSubmissionID(t *testing.T) {
	t.Run("handoff adoption requires a fresh acknowledgement", func(t *testing.T) {
		rec := &ownershipRecorder{}
		rec.handoff.Store(true)
		ctrl := newPromptOwnership(rec.config())
		owner := ctrl.admit(context.Background(), rec.submitAction, rec.steerAction)
		queued := ctrl.admit(context.Background(), rec.submitAction, rec.steerAction)
		oldID := owner.id
		observeOwnershipUserInput(ctrl, oldID)
		observeOwnershipState(ctrl, "generating", false, 0)
		observeOwnershipStop(ctrl, handoffStopReason)
		observeOwnershipState(ctrl, "idle", false, 0)
		assertOwnershipPending(t, owner)

		newID := ctrl.newOwnerSubmissionID()
		if newID == "" || newID == oldID || newID == queued.id {
			t.Fatalf("new submission id = %q, want unique against %q and queued %q", newID, oldID, queued.id)
		}
		if owner.id != newID {
			t.Fatalf("owner id = %q, want adopted %q", owner.id, newID)
		}
		if owner.acked {
			t.Fatal("owner acked = true after adoption, want false")
		}
		if ctrl.settleEligible {
			t.Fatal("settleEligible = true after adoption, want false")
		}

		// Clearing busy before the next turn is acknowledged must not settle.
		rec.handoff.Store(false)
		ctrl.recheck()
		assertOwnershipPending(t, owner)

		// The superseded submission id no longer acknowledges the owner.
		observeOwnershipUserInput(ctrl, oldID)
		observeOwnershipState(ctrl, "idle", false, 0)
		assertOwnershipPending(t, owner)

		observeOwnershipUserInput(ctrl, newID)
		observeOwnershipState(ctrl, "idle", false, 0)
		requireOwnershipResult(t, owner, outcomeEndTurn, nil)
		assertOwnershipPending(t, queued)
		assertOwnershipActions(t, rec, "submit:"+oldID, "submit:"+queued.id)
	})

	t.Run("ack and idle before busy clears settle on recheck", func(t *testing.T) {
		rec := &ownershipRecorder{}
		rec.handoff.Store(true)
		ctrl := newPromptOwnership(rec.config())
		owner := ctrl.admit(context.Background(), rec.submitAction, rec.steerAction)
		observeOwnershipUserInput(ctrl, owner.id)
		observeOwnershipState(ctrl, "generating", false, 0)
		observeOwnershipStop(ctrl, handoffStopReason)
		observeOwnershipState(ctrl, "idle", false, 0)

		newID := ctrl.newOwnerSubmissionID()
		observeOwnershipUserInput(ctrl, newID)
		observeOwnershipState(ctrl, "idle", false, 0)
		assertOwnershipPending(t, owner)

		rec.handoff.Store(false)
		ctrl.recheck()
		requireOwnershipResult(t, owner, outcomeEndTurn, nil)
	})

	t.Run("workflow handoff stop held while busy", func(t *testing.T) {
		rec := &ownershipRecorder{}
		rec.handoff.Store(true)
		ctrl := newPromptOwnership(rec.config())
		owner := ctrl.admit(context.Background(), rec.submitAction, rec.steerAction)
		observeOwnershipUserInput(ctrl, owner.id)
		observeOwnershipState(ctrl, "generating", false, 0)
		observeOwnershipStop(ctrl, handoffStopReason)
		observeOwnershipState(ctrl, "idle", false, 0)
		assertOwnershipPending(t, owner)

		rec.handoff.Store(false)
		ctrl.recheck()
		requireOwnershipResult(t, owner, outcomeEndTurn, nil)
	})

	t.Run("cancel after adoption settles cancelled on acknowledgement", func(t *testing.T) {
		rec := &ownershipRecorder{}
		rec.handoff.Store(true)
		ctrl := newPromptOwnership(rec.config())
		owner := ctrl.admit(context.Background(), rec.submitAction, rec.steerAction)
		observeOwnershipUserInput(ctrl, owner.id)
		observeOwnershipState(ctrl, "idle", false, 0)
		newID := ctrl.newOwnerSubmissionID()

		rec.setWithdrawResult(false)
		ctrl.cancel()
		assertOwnershipPending(t, owner)

		rec.handoff.Store(false)
		ctrl.recheck()
		assertOwnershipPending(t, owner)
		observeOwnershipUserInput(ctrl, newID)
		observeOwnershipState(ctrl, "idle", false, 0)
		requireOwnershipResult(t, owner, outcomeCancelled, nil)
	})

	t.Run("no owner still mints unique ids", func(t *testing.T) {
		rec := &ownershipRecorder{}
		ctrl := newPromptOwnership(rec.config())
		first := ctrl.newOwnerSubmissionID()
		second := ctrl.newOwnerSubmissionID()
		if first == "" || second == "" || first == second {
			t.Fatalf("ids = (%q, %q), want two distinct non-empty ids", first, second)
		}
		entry := ctrl.admit(context.Background(), rec.submitAction, rec.steerAction)
		if entry.id == first || entry.id == second {
			t.Fatalf("entry id = %q, want distinct from continuation ids", entry.id)
		}
	})
}
