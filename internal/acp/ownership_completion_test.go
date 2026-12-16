package acp

import (
	"context"
	"slices"
	"testing"
)

func TestOwnershipCompletionGatedSettlesOnComplete(t *testing.T) {
	rec := &ownershipRecorder{}
	ctrl := newPromptOwnership(rec.config())
	entry := ctrl.admitCompletion(context.Background(), rec.submitAction)
	if entry.id == "" {
		t.Fatal("admitCompletion() returned empty entry id")
	}
	if !entry.acked || !entry.completionGated || entry.completed {
		t.Fatalf("entry after submit = %+v, want acked completion-gated not completed", entry)
	}
	// A stale idle before completion must not settle the command owner.
	observeOwnershipState(ctrl, "idle", false, 0)
	assertOwnershipPending(t, entry)
	if ctrl.owner != entry {
		t.Fatalf("owner = %v, want admitted entry", ctrl.owner)
	}
	// Completion for another submission id is ignored.
	ctrl.complete("acp-999")
	assertOwnershipPending(t, entry)
	ctrl.complete(entry.id)
	requireOwnershipResult(t, entry, outcomeEndTurn, nil)
	assertOwnershipPending(t, entry)
	if ctrl.owner != nil {
		t.Fatalf("owner after complete = %v, want nil", ctrl.owner)
	}
}

func TestOwnershipCompletionGatedCancelSettlesCancelled(t *testing.T) {
	rec := &ownershipRecorder{}
	ctrl := newPromptOwnership(rec.config())
	entry := ctrl.admitCompletion(context.Background(), rec.submitAction)
	observeOwnershipState(ctrl, "idle", false, 0)
	assertOwnershipPending(t, entry)
	ctrl.cancel()
	assertOwnershipPending(t, entry)
	if !entry.cancelled || !entry.acked || entry.completed {
		t.Fatalf("entry after cancel = %+v, want cancelled acked not completed", entry)
	}
	assertOwnershipActions(t, rec, "submit:"+entry.id, "cancel_permissions", "interrupt")
	ctrl.complete(entry.id)
	requireOwnershipResult(t, entry, outcomeCancelled, nil)
	if ctrl.owner != nil {
		t.Fatalf("owner after cancelled complete = %v, want nil", ctrl.owner)
	}
}

func TestOwnershipCompleteIgnoresNormalOwnerAndRespectsHandoff(t *testing.T) {
	rec := &ownershipRecorder{}
	rec.handoff.Store(true)
	ctrl := newPromptOwnership(rec.config())
	normal := ctrl.admit(context.Background(), rec.submitAction, rec.steerAction)
	ctrl.complete(normal.id)
	assertOwnershipPending(t, normal)
	if normal.acked {
		t.Fatal("complete() acknowledged a non-completion-gated owner")
	}
	ctrl.close()
	requireOwnershipResult(t, normal, outcomeCancelled, nil)

	rec = &ownershipRecorder{}
	rec.handoff.Store(true)
	ctrl = newPromptOwnership(rec.config())
	entry := ctrl.admitCompletion(context.Background(), rec.submitAction)
	ctrl.complete(entry.id)
	assertOwnershipPending(t, entry)
	rec.handoff.Store(false)
	ctrl.recheck()
	requireOwnershipResult(t, entry, outcomeEndTurn, nil)
	if got := rec.actions(); !slices.Equal(got, []string{"submit:" + entry.id}) {
		t.Fatalf("actions = %v, want submit only", got)
	}
}
