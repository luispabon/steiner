package acp

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/luispabon/steiner/internal/output"
)

type ownershipRecorder struct {
	mu sync.Mutex

	log            []string
	submitErr      error
	steerErr       error
	withdrawResult bool
	handoff        atomic.Bool
}

func (r *ownershipRecorder) append(action string) {
	r.log = append(r.log, action)
}

func (r *ownershipRecorder) submitAction(id string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.append("submit:" + id)
	return r.submitErr
}

func (r *ownershipRecorder) steerAction(id string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.append("steer:" + id)
	return r.steerErr
}

func (r *ownershipRecorder) withdrawAction(id string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.append("withdraw:" + id)
	return r.withdrawResult
}

func (r *ownershipRecorder) interruptAction() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.append("interrupt")
}

func (r *ownershipRecorder) cancelPermissionsAction() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.append("cancel_permissions")
}

func (r *ownershipRecorder) config() promptOwnershipConfig {
	return promptOwnershipConfig{
		withdraw:          r.withdrawAction,
		interrupt:         r.interruptAction,
		cancelPermissions: r.cancelPermissionsAction,
		handoffBusy:       r.handoff.Load,
	}
}

func (r *ownershipRecorder) deferredConfig() promptOwnershipConfig {
	cfg := r.config()
	cfg.deferActivation = true
	return cfg
}

func (r *ownershipRecorder) actions() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.log...)
}

func (r *ownershipRecorder) setSubmitErr(err error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.submitErr = err
}

func (r *ownershipRecorder) setSteerErr(err error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.steerErr = err
}

func (r *ownershipRecorder) setWithdrawResult(result bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.withdrawResult = result
}

func assertOwnershipActions(t *testing.T, rec *ownershipRecorder, want ...string) {
	t.Helper()
	if got := rec.actions(); !slices.Equal(got, want) {
		t.Fatalf("actions = %v, want %v", got, want)
	}
}

func assertOwnershipPending(t *testing.T, entry *ownershipEntry) {
	t.Helper()
	select {
	case result := <-entry.done:
		t.Fatalf("entry %s resolved early: outcome=%q err=%v", entry.id, result.outcome, result.err)
	default:
	}
}

func requireOwnershipResult(t *testing.T, entry *ownershipEntry, want promptOutcome, wantErr error) {
	t.Helper()
	select {
	case result := <-entry.done:
		if wantErr != nil {
			if !errors.Is(result.err, wantErr) {
				t.Fatalf("entry %s err = %v, want %v", entry.id, result.err, wantErr)
			}
			return
		}
		if result.err != nil {
			t.Fatalf("entry %s unexpected error: %v", entry.id, result.err)
		}
		if result.outcome != want {
			t.Fatalf("entry %s outcome = %q, want %q", entry.id, result.outcome, want)
		}
	default:
		t.Fatalf("entry %s did not resolve", entry.id)
	}
}

func requireOwnershipContextLive(t *testing.T, entry *ownershipEntry) {
	t.Helper()
	if err := entry.ctx.Err(); err != nil {
		t.Fatalf("entry %s ctx err = %v, want live context", entry.id, err)
	}
}

func requireOwnershipContextEnded(t *testing.T, entry *ownershipEntry) {
	t.Helper()
	if err := entry.ctx.Err(); !errors.Is(err, context.Canceled) {
		t.Fatalf("entry %s ctx err = %v, want context.Canceled", entry.id, err)
	}
}

// requireOwnershipContextCancelled asserts that a cancelled context already has
// its authoritative result buffered on entry.done.
func requireOwnershipContextCancelled(t *testing.T, entry *ownershipEntry) {
	t.Helper()
	requireOwnershipContextEnded(t, entry)
	select {
	case result := <-entry.done:
		if result.outcome != outcomeCancelled || result.err != nil {
			t.Fatalf("entry %s result = %+v, want cancelled without error", entry.id, result)
		}
	default:
		t.Fatalf("entry %s context cancelled before result was published", entry.id)
	}
}

func observeOwnershipUserInput(ctrl *promptOwnership, id string) {
	ctrl.observe(output.NewUserInputEventWithSubmission("prompt", "prompt", nil, id))
}

func observeOwnershipStop(ctrl *promptOwnership, reason string) {
	ctrl.observe(output.NewStopReasonEvent(1, reason, nil))
}

func observeOwnershipState(ctrl *promptOwnership, state string, budgetExhausted bool, epoch uint64) {
	event := output.NewConversationStateEvent(state, false, 0, budgetExhausted)
	if epoch != 0 {
		payload := event.Payload.(output.ConversationStateEvent)
		payload.Epoch = epoch
		event = output.Event{Type: event.Type, Payload: payload}
	}
	ctrl.observe(event)
}

func TestOwnershipIdleAdmissionAckStateSeparation(t *testing.T) {
	rec := &ownershipRecorder{}
	ctrl := newPromptOwnership(rec.config())
	entry := ctrl.admit(context.Background(), rec.submitAction, rec.steerAction)
	if entry.id == "" || entry.seq != 1 {
		t.Fatalf("entry id=%q seq=%d, want non-empty id and seq 1", entry.id, entry.seq)
	}
	assertOwnershipPending(t, entry)
	assertOwnershipActions(t, rec, "submit:"+entry.id)

	// A stale idle before acknowledgement must not settle the owner.
	observeOwnershipState(ctrl, "idle", false, 0)
	assertOwnershipPending(t, entry)
	if ctrl.owner != entry {
		t.Fatalf("owner = %v, want admitted entry", ctrl.owner)
	}

	// Stop reasons before acknowledgement are ignored.
	observeOwnershipStop(ctrl, "max_turns")
	observeOwnershipUserInput(ctrl, entry.id)
	observeOwnershipStop(ctrl, "complete")
	observeOwnershipState(ctrl, "idle", false, 0)

	requireOwnershipResult(t, entry, outcomeEndTurn, nil)
	assertOwnershipPending(t, entry)
	assertOwnershipActions(t, rec, "submit:"+entry.id)
}

func TestOwnershipAckMatchingIDsValueAndPointer(t *testing.T) {
	tests := []struct {
		name  string
		event func(id string) output.Event
	}{
		{
			name: "user input value",
			event: func(id string) output.Event {
				return output.NewUserInputEventWithSubmission("prompt", "prompt", nil, id)
			},
		},
		{
			name: "user input pointer",
			event: func(id string) output.Event {
				payload := output.UserInputEvent{Content: "prompt", SubmissionID: id}
				return output.Event{Type: output.EventTypeUserInput, Payload: &payload}
			},
		},
		{
			name: "steer received value",
			event: func(id string) output.Event {
				return output.NewSteerReceivedEventWithSubmissions("steer", nil, []string{"other", id})
			},
		},
		{
			name: "steer received pointer",
			event: func(id string) output.Event {
				payload := output.SteerReceivedEvent{Text: "steer", SubmissionIDs: []string{"other", id}}
				return output.Event{Type: output.EventTypeSteerReceived, Payload: &payload}
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rec := &ownershipRecorder{}
			ctrl := newPromptOwnership(rec.config())
			entry := ctrl.admit(context.Background(), rec.submitAction, rec.steerAction)

			ctrl.observe(tt.event("other-" + entry.id))
			observeOwnershipState(ctrl, "idle", false, 0)
			assertOwnershipPending(t, entry)

			ctrl.observe(tt.event(entry.id))
			observeOwnershipState(ctrl, "waiting", false, 0)
			requireOwnershipResult(t, entry, outcomeEndTurn, nil)
		})
	}
}

func TestOwnershipStopReasonMapAndBudgetFallback(t *testing.T) {
	tests := []struct {
		name   string
		reason string
		budget bool
		want   promptOutcome
	}{
		{name: "complete", reason: "complete", want: "end_turn"},
		{name: "cancelled", reason: "cancelled", want: "cancelled"},
		{name: "max turns", reason: "max_turns", want: "max_turn_requests"},
		{name: "max tokens", reason: "max_tokens", want: "max_tokens"},
		{name: "error", reason: "error", want: "end_turn"},
		{name: "workflow handoff", reason: "workflow_handoff", want: "end_turn"},
		{name: "usage limit", reason: "usage_limit", want: "end_turn"},
		{name: "unknown", reason: "surprise", want: "end_turn"},
		{name: "empty", reason: "", want: "end_turn"},
		{name: "budget fallback", reason: "", budget: true, want: "max_tokens"},
		{name: "budget does not override reason", reason: "complete", budget: true, want: "end_turn"},
		{name: "explicit max tokens with budget", reason: "max_tokens", budget: true, want: "max_tokens"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rec := &ownershipRecorder{}
			ctrl := newPromptOwnership(rec.config())
			entry := ctrl.admit(context.Background(), rec.submitAction, rec.steerAction)

			// Budget exhaustion is never a bypass for acknowledgement.
			observeOwnershipState(ctrl, "idle", true, 0)
			assertOwnershipPending(t, entry)

			observeOwnershipUserInput(ctrl, entry.id)
			if tt.reason != "" {
				observeOwnershipStop(ctrl, tt.reason)
			}
			observeOwnershipState(ctrl, "idle", tt.budget, 0)
			requireOwnershipResult(t, entry, tt.want, nil)
		})
	}
}

func TestOwnershipSteerAttemptAndFallback(t *testing.T) {
	t.Run("steer success", func(t *testing.T) {
		rec := &ownershipRecorder{}
		ctrl := newPromptOwnership(rec.config())
		observeOwnershipState(ctrl, "generating", false, 0)
		entry := ctrl.admit(context.Background(), rec.submitAction, rec.steerAction)
		assertOwnershipPending(t, entry)
		assertOwnershipActions(t, rec, "steer:"+entry.id)

		ctrl.observe(output.NewSteerReceivedEventWithSubmissions("steer", nil, []string{entry.id}))
		observeOwnershipState(ctrl, "waiting", false, 0)
		requireOwnershipResult(t, entry, outcomeEndTurn, nil)
	})

	t.Run("sentinel fallback to submit", func(t *testing.T) {
		rec := &ownershipRecorder{}
		rec.setSteerErr(fmt.Errorf("wrapped: %w", errSteerNotRunning))
		ctrl := newPromptOwnership(rec.config())
		observeOwnershipState(ctrl, "generating", false, 0)
		entry := ctrl.admit(context.Background(), rec.submitAction, rec.steerAction)
		assertOwnershipPending(t, entry)
		assertOwnershipActions(t, rec, "steer:"+entry.id, "submit:"+entry.id)

		observeOwnershipUserInput(ctrl, entry.id)
		observeOwnershipState(ctrl, "idle", false, 0)
		requireOwnershipResult(t, entry, outcomeEndTurn, nil)
	})

	t.Run("non-sentinel steer error", func(t *testing.T) {
		boom := errors.New("boom")
		rec := &ownershipRecorder{}
		rec.setSteerErr(boom)
		ctrl := newPromptOwnership(rec.config())
		observeOwnershipState(ctrl, "generating", false, 0)
		entry := ctrl.admit(context.Background(), rec.submitAction, rec.steerAction)
		requireOwnershipResult(t, entry, "", boom)
		assertOwnershipActions(t, rec, "steer:"+entry.id)
		if ctrl.owner != nil || len(ctrl.queue) != 0 {
			t.Fatalf("owner=%v queue=%d, want no owner or queue item", ctrl.owner, len(ctrl.queue))
		}

		rec.setSteerErr(nil)
		next := ctrl.admit(context.Background(), rec.submitAction, rec.steerAction)
		if next.seq != 2 || ctrl.owner != next {
			t.Fatalf("next seq=%d owner=%v, want seq 2 and owner", next.seq, ctrl.owner)
		}
		assertOwnershipActions(t, rec, "steer:"+entry.id, "steer:"+next.id)
	})

	t.Run("idle view uses submit", func(t *testing.T) {
		rec := &ownershipRecorder{}
		ctrl := newPromptOwnership(rec.config())
		observeOwnershipState(ctrl, "idle", false, 0)
		entry := ctrl.admit(context.Background(), rec.submitAction, rec.steerAction)
		assertOwnershipPending(t, entry)
		assertOwnershipActions(t, rec, "submit:"+entry.id)
	})
}

func TestOwnershipQueueFIFOAndPromotion(t *testing.T) {
	rec := &ownershipRecorder{}
	ctrl := newPromptOwnership(rec.config())
	observeOwnershipState(ctrl, "idle", false, 0)

	entries := []*ownershipEntry{
		ctrl.admit(context.Background(), rec.submitAction, rec.steerAction),
		ctrl.admit(context.Background(), rec.submitAction, rec.steerAction),
		ctrl.admit(context.Background(), rec.submitAction, rec.steerAction),
	}
	seen := map[string]bool{}
	for i, entry := range entries {
		if entry.seq != uint64(i+1) {
			t.Fatalf("entry %d seq = %d, want %d", i, entry.seq, i+1)
		}
		if entry.id == "" || seen[entry.id] {
			t.Fatalf("entry %d id = %q, want unique non-empty id", i, entry.id)
		}
		seen[entry.id] = true
		assertOwnershipPending(t, entry)
	}
	assertOwnershipActions(t, rec, "submit:"+entries[0].id)

	observeOwnershipUserInput(ctrl, entries[0].id)
	observeOwnershipState(ctrl, "idle", false, 0)
	requireOwnershipResult(t, entries[0], outcomeEndTurn, nil)
	assertOwnershipActions(t, rec, "submit:"+entries[0].id, "submit:"+entries[1].id)
	assertOwnershipPending(t, entries[1])
	assertOwnershipPending(t, entries[2])

	observeOwnershipUserInput(ctrl, entries[1].id)
	observeOwnershipState(ctrl, "waiting", false, 0)
	requireOwnershipResult(t, entries[1], outcomeEndTurn, nil)
	assertOwnershipActions(t, rec, "submit:"+entries[0].id, "submit:"+entries[1].id, "submit:"+entries[2].id)

	observeOwnershipUserInput(ctrl, entries[2].id)
	observeOwnershipState(ctrl, "idle", false, 0)
	requireOwnershipResult(t, entries[2], outcomeEndTurn, nil)
}

func TestOwnershipDropQueuedEntryPreservesOrder(t *testing.T) {
	t.Run("drop queued entry", func(t *testing.T) {
		rec := &ownershipRecorder{}
		ctrl := newPromptOwnership(rec.config())
		owner := ctrl.admit(context.Background(), rec.submitAction, rec.steerAction)
		q1 := ctrl.admit(context.Background(), rec.submitAction, rec.steerAction)
		q2 := ctrl.admit(context.Background(), rec.submitAction, rec.steerAction)
		q3 := ctrl.admit(context.Background(), rec.submitAction, rec.steerAction)

		ctrl.dropEntry(q2)
		requireOwnershipResult(t, q2, outcomeCancelled, nil)
		assertOwnershipPending(t, q2)
		assertOwnershipPending(t, owner)
		assertOwnershipPending(t, q1)
		assertOwnershipPending(t, q3)
		assertOwnershipActions(t, rec, "submit:"+owner.id)

		ctrl.dropEntry(q2)
		assertOwnershipActions(t, rec, "submit:"+owner.id)

		observeOwnershipUserInput(ctrl, owner.id)
		observeOwnershipState(ctrl, "idle", false, 0)
		requireOwnershipResult(t, owner, outcomeEndTurn, nil)
		assertOwnershipPending(t, q1)
		assertOwnershipActions(t, rec, "submit:"+owner.id, "submit:"+q1.id)

		observeOwnershipUserInput(ctrl, q1.id)
		observeOwnershipState(ctrl, "idle", false, 0)
		requireOwnershipResult(t, q1, outcomeEndTurn, nil)
		assertOwnershipPending(t, q3)
		assertOwnershipActions(t, rec, "submit:"+owner.id, "submit:"+q1.id, "submit:"+q3.id)
	})

	t.Run("promotion skips cancelled context", func(t *testing.T) {
		rec := &ownershipRecorder{}
		ctrl := newPromptOwnership(rec.config())
		owner := ctrl.admit(context.Background(), rec.submitAction, rec.steerAction)
		cancelledCtx, cancel := context.WithCancel(context.Background())
		q1 := ctrl.admit(cancelledCtx, rec.submitAction, rec.steerAction)
		cancel()
		q2 := ctrl.admit(context.Background(), rec.submitAction, rec.steerAction)

		observeOwnershipUserInput(ctrl, owner.id)
		observeOwnershipState(ctrl, "idle", false, 0)
		requireOwnershipResult(t, owner, outcomeEndTurn, nil)
		requireOwnershipResult(t, q1, outcomeCancelled, nil)
		assertOwnershipPending(t, q2)
		assertOwnershipActions(t, rec, "submit:"+owner.id, "submit:"+q2.id)

		observeOwnershipUserInput(ctrl, q2.id)
		observeOwnershipState(ctrl, "idle", false, 0)
		requireOwnershipResult(t, q2, outcomeEndTurn, nil)
	})
}

func TestOwnershipDropOwnerCancelsAndPromotes(t *testing.T) {
	t.Run("withdraw true releases and promotes with submit", func(t *testing.T) {
		rec := &ownershipRecorder{}
		ctrl := newPromptOwnership(rec.config())
		owner := ctrl.admit(context.Background(), rec.submitAction, rec.steerAction)
		observeOwnershipState(ctrl, "generating", false, 0)
		queued := ctrl.admit(context.Background(), rec.submitAction, rec.steerAction)
		rec.setWithdrawResult(true)

		ctrl.dropEntry(owner)
		requireOwnershipResult(t, owner, outcomeCancelled, nil)
		assertOwnershipPending(t, queued)
		if ctrl.owner != queued {
			t.Fatalf("owner = %v, want promoted queued entry", ctrl.owner)
		}
		assertOwnershipActions(t, rec, "submit:"+owner.id, "withdraw:"+owner.id, "interrupt", "submit:"+queued.id)

		ctrl.dropEntry(owner)
		assertOwnershipPending(t, owner)
		assertOwnershipActions(t, rec, "submit:"+owner.id, "withdraw:"+owner.id, "interrupt", "submit:"+queued.id)
	})

	t.Run("withdraw false keeps cancelled owner until acknowledged settle", func(t *testing.T) {
		rec := &ownershipRecorder{}
		ctrl := newPromptOwnership(rec.config())
		owner := ctrl.admit(context.Background(), rec.submitAction, rec.steerAction)
		queued := ctrl.admit(context.Background(), rec.submitAction, rec.steerAction)
		rec.setWithdrawResult(false)

		ctrl.dropEntry(owner)
		assertOwnershipPending(t, owner)
		assertOwnershipPending(t, queued)
		assertOwnershipActions(t, rec, "submit:"+owner.id, "withdraw:"+owner.id, "interrupt")

		observeOwnershipUserInput(ctrl, owner.id)
		assertOwnershipPending(t, owner)
		assertOwnershipActions(t, rec, "submit:"+owner.id, "withdraw:"+owner.id, "interrupt")

		observeOwnershipState(ctrl, "idle", false, 0)
		requireOwnershipResult(t, owner, outcomeCancelled, nil)
		assertOwnershipPending(t, queued)
		assertOwnershipActions(t, rec, "submit:"+owner.id, "withdraw:"+owner.id, "interrupt", "submit:"+queued.id)

		ctrl.dropEntry(owner)
		assertOwnershipActions(t, rec, "submit:"+owner.id, "withdraw:"+owner.id, "interrupt", "submit:"+queued.id)
	})
}

func TestOwnershipCancelBeforeAckWithdrawTrue(t *testing.T) {
	rec := &ownershipRecorder{}
	ctrl := newPromptOwnership(rec.config())
	owner := ctrl.admit(context.Background(), rec.submitAction, rec.steerAction)
	queued := ctrl.admit(context.Background(), rec.submitAction, rec.steerAction)
	rec.setWithdrawResult(true)

	ctrl.cancel()
	requireOwnershipResult(t, owner, outcomeCancelled, nil)
	requireOwnershipResult(t, queued, outcomeCancelled, nil)
	if ctrl.owner != nil {
		t.Fatalf("owner = %v, want nil after withdrawn cancel", ctrl.owner)
	}
	assertOwnershipActions(t, rec, "submit:"+owner.id, "cancel_permissions", "withdraw:"+owner.id, "interrupt")

	next := ctrl.admit(context.Background(), rec.submitAction, rec.steerAction)
	assertOwnershipPending(t, next)
	if next.seq <= owner.seq {
		t.Fatalf("next seq = %d, want > %d", next.seq, owner.seq)
	}
	assertOwnershipActions(t, rec, "submit:"+owner.id, "cancel_permissions", "withdraw:"+owner.id, "interrupt", "submit:"+next.id)

	// The old run's idle must not release the newly admitted owner before ack.
	observeOwnershipState(ctrl, "idle", false, 0)
	assertOwnershipPending(t, next)
	observeOwnershipUserInput(ctrl, next.id)
	observeOwnershipState(ctrl, "idle", false, 0)
	requireOwnershipResult(t, next, outcomeEndTurn, nil)
}

func TestOwnershipCancelBeforeAckWithdrawFalseInterruptsImmediately(t *testing.T) {
	rec := &ownershipRecorder{}
	ctrl := newPromptOwnership(rec.config())
	owner := ctrl.admit(context.Background(), rec.submitAction, rec.steerAction)
	queued := ctrl.admit(context.Background(), rec.submitAction, rec.steerAction)
	rec.setWithdrawResult(false)

	ctrl.cancel()
	requireOwnershipResult(t, queued, outcomeCancelled, nil)
	assertOwnershipPending(t, owner)
	assertOwnershipActions(t, rec, "submit:"+owner.id, "cancel_permissions", "withdraw:"+owner.id, "interrupt")

	// A request-context drop for the already cancelled owner must not repeat work.
	ctrl.dropEntry(owner)
	assertOwnershipPending(t, owner)
	assertOwnershipActions(t, rec, "submit:"+owner.id, "cancel_permissions", "withdraw:"+owner.id, "interrupt")

	// A stale idle before acknowledgement must not release the cancelled owner.
	observeOwnershipState(ctrl, "idle", false, 0)
	assertOwnershipPending(t, owner)

	next := ctrl.admit(context.Background(), rec.submitAction, rec.steerAction)
	assertOwnershipPending(t, next)
	assertOwnershipActions(t, rec, "submit:"+owner.id, "cancel_permissions", "withdraw:"+owner.id, "interrupt")

	observeOwnershipUserInput(ctrl, owner.id)
	assertOwnershipPending(t, owner)
	observeOwnershipState(ctrl, "idle", false, 0)
	requireOwnershipResult(t, owner, outcomeCancelled, nil)
	assertOwnershipPending(t, next)
	assertOwnershipActions(t, rec, "submit:"+owner.id, "cancel_permissions", "withdraw:"+owner.id, "interrupt", "submit:"+next.id)

	observeOwnershipUserInput(ctrl, next.id)
	observeOwnershipState(ctrl, "idle", false, 0)
	requireOwnershipResult(t, next, outcomeEndTurn, nil)
}

func TestOwnershipCancelAfterAckHoldsOwnerUntilSettle(t *testing.T) {
	rec := &ownershipRecorder{}
	ctrl := newPromptOwnership(rec.config())
	owner := ctrl.admit(context.Background(), rec.submitAction, rec.steerAction)
	observeOwnershipUserInput(ctrl, owner.id)
	observeOwnershipStop(ctrl, "complete")

	ctrl.cancel()
	assertOwnershipPending(t, owner)
	assertOwnershipActions(t, rec, "submit:"+owner.id, "cancel_permissions", "interrupt")

	next := ctrl.admit(context.Background(), rec.submitAction, rec.steerAction)
	assertOwnershipPending(t, next)
	assertOwnershipActions(t, rec, "submit:"+owner.id, "cancel_permissions", "interrupt")

	observeOwnershipState(ctrl, "idle", false, 0)
	requireOwnershipResult(t, owner, outcomeCancelled, nil)
	assertOwnershipPending(t, next)
	assertOwnershipActions(t, rec, "submit:"+owner.id, "cancel_permissions", "interrupt", "submit:"+next.id)

	observeOwnershipUserInput(ctrl, next.id)
	observeOwnershipState(ctrl, "idle", false, 0)
	requireOwnershipResult(t, next, outcomeEndTurn, nil)
}

func TestOwnershipCancelNoOwnerInterrupts(t *testing.T) {
	rec := &ownershipRecorder{}
	ctrl := newPromptOwnership(rec.config())
	ctrl.cancel()
	assertOwnershipActions(t, rec, "cancel_permissions", "interrupt")

	entry := ctrl.admit(context.Background(), rec.submitAction, rec.steerAction)
	assertOwnershipPending(t, entry)
	assertOwnershipActions(t, rec, "cancel_permissions", "interrupt", "submit:"+entry.id)

	t.Run("nil callbacks", func(t *testing.T) {
		bare := newPromptOwnership(promptOwnershipConfig{})
		bare.cancel()
		bare.recheck()
		bare.close()
		entry := bare.admit(context.Background(), func(string) error { return nil }, nil)
		requireOwnershipResult(t, entry, outcomeCancelled, nil)
	})
}

func TestOwnershipCancelWithNilWithdrawKeepsSubmittedOwnerUntilSettle(t *testing.T) {
	rec := &ownershipRecorder{}
	cfg := rec.config()
	cfg.withdraw = nil
	ctrl := newPromptOwnership(cfg)
	owner := ctrl.admit(context.Background(), rec.submitAction, rec.steerAction)
	queued := ctrl.admit(context.Background(), rec.submitAction, rec.steerAction)

	ctrl.cancel()
	requireOwnershipResult(t, queued, outcomeCancelled, nil)
	assertOwnershipPending(t, owner)
	if ctrl.owner != owner {
		t.Fatalf("owner = %v, want submitted owner held after nil-withdraw cancel", ctrl.owner)
	}
	assertOwnershipActions(t, rec, "submit:"+owner.id, "cancel_permissions", "interrupt")

	// Without confirmed withdrawal the submitted owner still needs ack and settle.
	observeOwnershipState(ctrl, "idle", false, 0)
	assertOwnershipPending(t, owner)
	observeOwnershipUserInput(ctrl, owner.id)
	observeOwnershipState(ctrl, "idle", false, 0)
	requireOwnershipResult(t, owner, outcomeCancelled, nil)
	assertOwnershipActions(t, rec, "submit:"+owner.id, "cancel_permissions", "interrupt")
}

func TestOwnershipHandoffHoldAndRecheck(t *testing.T) {
	t.Run("hold then recheck promotes", func(t *testing.T) {
		rec := &ownershipRecorder{}
		rec.handoff.Store(true)
		ctrl := newPromptOwnership(rec.config())
		owner := ctrl.admit(context.Background(), rec.submitAction, rec.steerAction)
		queued := ctrl.admit(context.Background(), rec.submitAction, rec.steerAction)
		observeOwnershipUserInput(ctrl, owner.id)
		observeOwnershipState(ctrl, "idle", false, 0)
		assertOwnershipPending(t, owner)
		assertOwnershipPending(t, queued)
		assertOwnershipActions(t, rec, "submit:"+owner.id)

		rec.handoff.Store(false)
		ctrl.recheck()
		requireOwnershipResult(t, owner, outcomeEndTurn, nil)
		assertOwnershipPending(t, queued)
		assertOwnershipActions(t, rec, "submit:"+owner.id, "submit:"+queued.id)

		observeOwnershipUserInput(ctrl, queued.id)
		observeOwnershipState(ctrl, "idle", false, 0)
		requireOwnershipResult(t, queued, outcomeEndTurn, nil)
	})

	t.Run("generating clears stale eligibility", func(t *testing.T) {
		rec := &ownershipRecorder{}
		rec.handoff.Store(true)
		ctrl := newPromptOwnership(rec.config())
		owner := ctrl.admit(context.Background(), rec.submitAction, rec.steerAction)
		observeOwnershipUserInput(ctrl, owner.id)
		observeOwnershipState(ctrl, "idle", false, 0)
		assertOwnershipPending(t, owner)
		if !ctrl.settleEligible {
			t.Fatal("settleEligible = false, want held eligibility")
		}

		observeOwnershipState(ctrl, "generating", false, 0)
		if ctrl.settleEligible {
			t.Fatal("settleEligible = true after generating, want cleared")
		}
		rec.handoff.Store(false)
		ctrl.recheck()
		assertOwnershipPending(t, owner)

		observeOwnershipState(ctrl, "idle", false, 0)
		requireOwnershipResult(t, owner, outcomeEndTurn, nil)
	})

	t.Run("cancel held eligibility settles cancelled at recheck", func(t *testing.T) {
		rec := &ownershipRecorder{}
		rec.handoff.Store(true)
		ctrl := newPromptOwnership(rec.config())
		owner := ctrl.admit(context.Background(), rec.submitAction, rec.steerAction)
		observeOwnershipUserInput(ctrl, owner.id)
		observeOwnershipState(ctrl, "idle", false, 0)

		ctrl.cancel()
		assertOwnershipPending(t, owner)
		assertOwnershipActions(t, rec, "submit:"+owner.id, "cancel_permissions", "interrupt")

		rec.handoff.Store(false)
		ctrl.recheck()
		requireOwnershipResult(t, owner, outcomeCancelled, nil)
	})

	t.Run("withdrawn cancel bypasses handoff gate", func(t *testing.T) {
		rec := &ownershipRecorder{}
		rec.handoff.Store(true)
		ctrl := newPromptOwnership(rec.config())
		owner := ctrl.admit(context.Background(), rec.submitAction, rec.steerAction)
		queued := ctrl.admit(context.Background(), rec.submitAction, rec.steerAction)
		rec.setWithdrawResult(true)

		ctrl.cancel()
		requireOwnershipResult(t, owner, outcomeCancelled, nil)
		requireOwnershipResult(t, queued, outcomeCancelled, nil)
		assertOwnershipActions(t, rec, "submit:"+owner.id, "cancel_permissions", "withdraw:"+owner.id, "interrupt")
	})

	t.Run("new owner has no stale eligibility", func(t *testing.T) {
		rec := &ownershipRecorder{}
		ctrl := newPromptOwnership(rec.config())
		first := ctrl.admit(context.Background(), rec.submitAction, rec.steerAction)
		observeOwnershipUserInput(ctrl, first.id)
		observeOwnershipState(ctrl, "idle", false, 0)
		requireOwnershipResult(t, first, outcomeEndTurn, nil)

		rec.handoff.Store(true)
		second := ctrl.admit(context.Background(), rec.submitAction, rec.steerAction)
		observeOwnershipUserInput(ctrl, second.id)
		rec.handoff.Store(false)
		ctrl.recheck()
		assertOwnershipPending(t, second)

		observeOwnershipState(ctrl, "idle", false, 0)
		requireOwnershipResult(t, second, outcomeEndTurn, nil)
	})
}

func TestOwnershipEpochFiltering(t *testing.T) {
	t.Run("mismatched nonzero epoch ignored", func(t *testing.T) {
		rec := &ownershipRecorder{}
		cfg := rec.config()
		cfg.epoch = 7
		ctrl := newPromptOwnership(cfg)
		owner := ctrl.admit(context.Background(), rec.submitAction, rec.steerAction)
		observeOwnershipUserInput(ctrl, owner.id)

		observeOwnershipState(ctrl, "idle", false, 6)
		assertOwnershipPending(t, owner)
		observeOwnershipState(ctrl, "idle", false, 7)
		requireOwnershipResult(t, owner, outcomeEndTurn, nil)
	})

	t.Run("unstamped event accepted", func(t *testing.T) {
		rec := &ownershipRecorder{}
		cfg := rec.config()
		cfg.epoch = 7
		ctrl := newPromptOwnership(cfg)
		owner := ctrl.admit(context.Background(), rec.submitAction, rec.steerAction)
		observeOwnershipUserInput(ctrl, owner.id)
		observeOwnershipState(ctrl, "idle", false, 0)
		requireOwnershipResult(t, owner, outcomeEndTurn, nil)
	})

	t.Run("matching pointer state accepted", func(t *testing.T) {
		rec := &ownershipRecorder{}
		cfg := rec.config()
		cfg.epoch = 7
		ctrl := newPromptOwnership(cfg)
		owner := ctrl.admit(context.Background(), rec.submitAction, rec.steerAction)
		observeOwnershipUserInput(ctrl, owner.id)
		payload := output.ConversationStateEvent{State: "idle", Epoch: 7}
		ctrl.observe(output.Event{Type: output.EventTypeConversationState, Payload: &payload})
		requireOwnershipResult(t, owner, outcomeEndTurn, nil)
	})

	t.Run("unconfigured epoch never filters", func(t *testing.T) {
		rec := &ownershipRecorder{}
		ctrl := newPromptOwnership(rec.config())
		owner := ctrl.admit(context.Background(), rec.submitAction, rec.steerAction)
		observeOwnershipUserInput(ctrl, owner.id)
		observeOwnershipState(ctrl, "idle", false, 99)
		requireOwnershipResult(t, owner, outcomeEndTurn, nil)
	})
}

func TestOwnershipCloseTerminal(t *testing.T) {
	rec := &ownershipRecorder{}
	ctrl := newPromptOwnership(rec.config())
	owner := ctrl.admit(context.Background(), rec.submitAction, rec.steerAction)
	queued := ctrl.admit(context.Background(), rec.submitAction, rec.steerAction)

	ctrl.close()
	requireOwnershipResult(t, owner, outcomeCancelled, nil)
	requireOwnershipResult(t, queued, outcomeCancelled, nil)
	assertOwnershipActions(t, rec, "submit:"+owner.id, "cancel_permissions")

	ctrl.close()
	ctrl.cancel()
	ctrl.recheck()
	ctrl.dropEntry(owner)
	ctrl.dropEntry(queued)
	observeOwnershipUserInput(ctrl, owner.id)
	observeOwnershipState(ctrl, "idle", false, 0)
	observeOwnershipStop(ctrl, "complete")
	assertOwnershipActions(t, rec, "submit:"+owner.id, "cancel_permissions")

	rejected := ctrl.admit(context.Background(), rec.submitAction, rec.steerAction)
	requireOwnershipResult(t, rejected, outcomeCancelled, nil)
	assertOwnershipActions(t, rec, "submit:"+owner.id, "cancel_permissions")
}

func TestOwnershipAdmissionErrorsAndCancelledContext(t *testing.T) {
	boom := errors.New("boom")
	rec := &ownershipRecorder{}
	rec.setSubmitErr(boom)
	ctrl := newPromptOwnership(rec.config())

	failed := ctrl.admit(context.Background(), rec.submitAction, rec.steerAction)
	requireOwnershipResult(t, failed, "", boom)
	if ctrl.owner != nil || len(ctrl.queue) != 0 {
		t.Fatalf("owner=%v queue=%d, want no owner or queue item", ctrl.owner, len(ctrl.queue))
	}
	assertOwnershipActions(t, rec, "submit:"+failed.id)

	rec.setSubmitErr(nil)
	entry := ctrl.admit(context.Background(), rec.submitAction, rec.steerAction)
	assertOwnershipPending(t, entry)
	if entry.seq != failed.seq+1 || entry.id == failed.id {
		t.Fatalf("seq=%d id=%q after failed seq=%d id=%q", entry.seq, entry.id, failed.seq, failed.id)
	}
	if ctrl.owner != entry {
		t.Fatalf("owner = %v, want admitted entry", ctrl.owner)
	}
	assertOwnershipActions(t, rec, "submit:"+failed.id, "submit:"+entry.id)

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	rejected := ctrl.admit(ctx, rec.submitAction, rec.steerAction)
	requireOwnershipResult(t, rejected, outcomeCancelled, nil)
	if ctrl.owner != entry || len(ctrl.queue) != 0 {
		t.Fatalf("owner=%v queue=%d, want original owner and no queue item", ctrl.owner, len(ctrl.queue))
	}
	assertOwnershipActions(t, rec, "submit:"+failed.id, "submit:"+entry.id)
}

func TestOwnershipPreHostFIFOAdmission(t *testing.T) {
	rec := &ownershipRecorder{}
	ctrl := newPromptOwnership(rec.deferredConfig())
	entries := []*ownershipEntry{
		ctrl.admit(context.Background(), rec.submitAction, rec.steerAction),
		ctrl.admit(context.Background(), rec.submitAction, rec.steerAction),
		ctrl.admit(context.Background(), rec.submitAction, rec.steerAction),
	}
	if ctrl.ready {
		t.Fatal("ready = true before activate, want deferred")
	}
	if ctrl.owner != nil || len(ctrl.queue) != len(entries) {
		t.Fatalf("owner=%v queue=%d, want no owner and %d queued", ctrl.owner, len(ctrl.queue), len(entries))
	}
	for i, entry := range entries {
		if entry.seq != uint64(i+1) {
			t.Fatalf("entry %d seq = %d, want %d", i, entry.seq, i+1)
		}
		assertOwnershipPending(t, entry)
		requireOwnershipContextLive(t, entry)
	}
	assertOwnershipActions(t, rec)

	ctrl.activate(4)
	if !ctrl.ready || ctrl.cfg.epoch != 4 {
		t.Fatalf("ready=%v epoch=%d, want ready and epoch 4", ctrl.ready, ctrl.cfg.epoch)
	}
	if ctrl.owner != entries[0] {
		t.Fatalf("owner = %v, want FIFO head", ctrl.owner)
	}
	assertOwnershipActions(t, rec, "submit:"+entries[0].id)

	// Activation is idempotent and keeps the epoch stored by the first call.
	ctrl.activate(9)
	if ctrl.cfg.epoch != 4 {
		t.Fatalf("epoch after second activate = %d, want 4", ctrl.cfg.epoch)
	}
	assertOwnershipActions(t, rec, "submit:"+entries[0].id)

	// A stale stop reason or idle before ack still cannot settle the owner.
	observeOwnershipStop(ctrl, "max_turns")
	observeOwnershipState(ctrl, "idle", false, 0)
	assertOwnershipPending(t, entries[0])

	observeOwnershipUserInput(ctrl, entries[0].id)
	observeOwnershipStop(ctrl, "complete")
	observeOwnershipState(ctrl, "idle", false, 0)
	requireOwnershipResult(t, entries[0], outcomeEndTurn, nil)
	requireOwnershipContextEnded(t, entries[0])
	assertOwnershipPending(t, entries[1])
	requireOwnershipContextLive(t, entries[1])
	assertOwnershipActions(t, rec, "submit:"+entries[0].id, "submit:"+entries[1].id)

	observeOwnershipUserInput(ctrl, entries[1].id)
	observeOwnershipState(ctrl, "idle", false, 0)
	requireOwnershipResult(t, entries[1], outcomeEndTurn, nil)
	requireOwnershipContextEnded(t, entries[1])
	assertOwnershipActions(t, rec, "submit:"+entries[0].id, "submit:"+entries[1].id, "submit:"+entries[2].id)

	observeOwnershipUserInput(ctrl, entries[2].id)
	observeOwnershipState(ctrl, "idle", false, 0)
	requireOwnershipResult(t, entries[2], outcomeEndTurn, nil)
	requireOwnershipContextEnded(t, entries[2])
}

func TestOwnershipActivationStatePreservation(t *testing.T) {
	t.Run("observed generating steers head only", func(t *testing.T) {
		rec := &ownershipRecorder{}
		ctrl := newPromptOwnership(rec.deferredConfig())
		head := ctrl.admit(context.Background(), rec.submitAction, rec.steerAction)
		next := ctrl.admit(context.Background(), rec.submitAction, rec.steerAction)
		observeOwnershipState(ctrl, "generating", false, 0)
		assertOwnershipActions(t, rec)

		ctrl.activate(3)
		if ctrl.view != viewGenerating {
			t.Fatalf("view = %q, want preserved generating", ctrl.view)
		}
		assertOwnershipActions(t, rec, "steer:"+head.id)
		requireOwnershipContextLive(t, head)
		requireOwnershipContextLive(t, next)

		ctrl.observe(output.NewSteerReceivedEventWithSubmissions("steer", nil, []string{head.id}))
		observeOwnershipState(ctrl, "idle", false, 0)
		requireOwnershipResult(t, head, outcomeEndTurn, nil)
		// D7: a FIFO successor promoted by settlement always submits.
		assertOwnershipActions(t, rec, "steer:"+head.id, "submit:"+next.id)
		assertOwnershipPending(t, next)

		observeOwnershipUserInput(ctrl, next.id)
		observeOwnershipState(ctrl, "idle", false, 0)
		requireOwnershipResult(t, next, outcomeEndTurn, nil)
	})

	t.Run("generating steer fallback then successor submit", func(t *testing.T) {
		rec := &ownershipRecorder{}
		rec.setSteerErr(fmt.Errorf("wrapped: %w", errSteerNotRunning))
		ctrl := newPromptOwnership(rec.deferredConfig())
		head := ctrl.admit(context.Background(), rec.submitAction, rec.steerAction)
		next := ctrl.admit(context.Background(), rec.submitAction, rec.steerAction)
		observeOwnershipState(ctrl, "generating", false, 0)

		ctrl.activate(3)
		assertOwnershipActions(t, rec, "steer:"+head.id, "submit:"+head.id)
		assertOwnershipPending(t, head)

		observeOwnershipUserInput(ctrl, head.id)
		observeOwnershipState(ctrl, "idle", false, 0)
		requireOwnershipResult(t, head, outcomeEndTurn, nil)
		assertOwnershipActions(t, rec, "steer:"+head.id, "submit:"+head.id, "submit:"+next.id)
		assertOwnershipPending(t, next)
	})

	t.Run("non-generating state survives activation", func(t *testing.T) {
		rec := &ownershipRecorder{}
		ctrl := newPromptOwnership(rec.deferredConfig())
		head := ctrl.admit(context.Background(), rec.submitAction, rec.steerAction)
		observeOwnershipState(ctrl, "waiting", false, 0)
		assertOwnershipActions(t, rec)

		ctrl.activate(3)
		if ctrl.view != viewWaiting {
			t.Fatalf("view = %q, want preserved waiting", ctrl.view)
		}
		assertOwnershipActions(t, rec, "submit:"+head.id)
	})

	t.Run("activation epoch filters later states", func(t *testing.T) {
		rec := &ownershipRecorder{}
		ctrl := newPromptOwnership(rec.deferredConfig())
		entry := ctrl.admit(context.Background(), rec.submitAction, rec.steerAction)
		ctrl.activate(7)
		assertOwnershipActions(t, rec, "submit:"+entry.id)

		observeOwnershipUserInput(ctrl, entry.id)
		observeOwnershipState(ctrl, "idle", false, 6)
		assertOwnershipPending(t, entry)
		observeOwnershipState(ctrl, "idle", false, 7)
		requireOwnershipResult(t, entry, outcomeEndTurn, nil)
	})
}

func TestOwnershipPreHostCancelCutoff(t *testing.T) {
	t.Run("cancel resolves queue and later prompt stays live", func(t *testing.T) {
		rec := &ownershipRecorder{}
		ctrl := newPromptOwnership(rec.deferredConfig())
		p1 := ctrl.admit(context.Background(), rec.submitAction, rec.steerAction)
		p2 := ctrl.admit(context.Background(), rec.submitAction, rec.steerAction)

		ctrl.cancel()
		assertOwnershipActions(t, rec)
		requireOwnershipContextCancelled(t, p1)
		requireOwnershipContextCancelled(t, p2)

		p3 := ctrl.admit(context.Background(), rec.submitAction, rec.steerAction)
		if p3.seq <= p2.seq {
			t.Fatalf("p3 seq = %d, want > %d", p3.seq, p2.seq)
		}
		assertOwnershipPending(t, p3)
		requireOwnershipContextLive(t, p3)
		assertOwnershipActions(t, rec)

		ctrl.activate(5)
		assertOwnershipActions(t, rec, "submit:"+p3.id)
		if ctrl.owner != p3 {
			t.Fatalf("owner = %v, want post-cutoff entry", ctrl.owner)
		}

		observeOwnershipUserInput(ctrl, p3.id)
		observeOwnershipState(ctrl, "idle", false, 0)
		requireOwnershipResult(t, p3, outcomeEndTurn, nil)
	})

	t.Run("request cancel affects only its entry before activation", func(t *testing.T) {
		rec := &ownershipRecorder{}
		ctrl := newPromptOwnership(rec.deferredConfig())
		reqCtx, cancelReq := context.WithCancel(context.Background())
		p1 := ctrl.admit(reqCtx, rec.submitAction, rec.steerAction)
		p2 := ctrl.admit(context.Background(), rec.submitAction, rec.steerAction)

		cancelReq()
		requireOwnershipContextEnded(t, p1)
		requireOwnershipContextLive(t, p2)
		assertOwnershipActions(t, rec)

		ctrl.dropEntry(p1)
		requireOwnershipContextCancelled(t, p1)
		requireOwnershipContextLive(t, p2)
		assertOwnershipActions(t, rec)

		ctrl.activate(5)
		assertOwnershipActions(t, rec, "submit:"+p2.id)
		if ctrl.owner != p2 {
			t.Fatalf("owner = %v, want entry with live request context", ctrl.owner)
		}
	})

	t.Run("ready controller keeps post-cutoff prompt", func(t *testing.T) {
		rec := &ownershipRecorder{}
		ctrl := newPromptOwnership(rec.config())
		owner := ctrl.admit(context.Background(), rec.submitAction, rec.steerAction)
		rec.setWithdrawResult(true)

		ctrl.cancel()
		requireOwnershipContextCancelled(t, owner)
		next := ctrl.admit(context.Background(), rec.submitAction, rec.steerAction)
		requireOwnershipContextLive(t, next)
		assertOwnershipPending(t, next)
		assertOwnershipActions(t, rec,
			"submit:"+owner.id,
			"cancel_permissions",
			"withdraw:"+owner.id,
			"interrupt",
			"submit:"+next.id,
		)

		observeOwnershipUserInput(ctrl, next.id)
		observeOwnershipState(ctrl, "idle", false, 0)
		requireOwnershipResult(t, next, outcomeEndTurn, nil)
	})
}

func TestOwnershipPreHostDropBeforeActivation(t *testing.T) {
	t.Run("dropped entries are never submitted", func(t *testing.T) {
		rec := &ownershipRecorder{}
		ctrl := newPromptOwnership(rec.deferredConfig())
		p1 := ctrl.admit(context.Background(), rec.submitAction, rec.steerAction)
		p2 := ctrl.admit(context.Background(), rec.submitAction, rec.steerAction)
		p3 := ctrl.admit(context.Background(), rec.submitAction, rec.steerAction)

		ctrl.dropEntry(p2)
		assertOwnershipActions(t, rec)
		requireOwnershipContextCancelled(t, p2)
		if len(ctrl.queue) != 2 || ctrl.queue[0] != p1 || ctrl.queue[1] != p3 {
			t.Fatalf("queue = %v, want [%s %s]", ctrl.queue, p1.id, p3.id)
		}
		requireOwnershipContextLive(t, p1)
		requireOwnershipContextLive(t, p3)

		// Dropping the head promotes nothing before activation.
		ctrl.dropEntry(p1)
		requireOwnershipContextCancelled(t, p1)
		assertOwnershipActions(t, rec)
		if ctrl.owner != nil || len(ctrl.queue) != 1 || ctrl.queue[0] != p3 {
			t.Fatalf("owner=%v queue=%v, want no owner and p3 queued", ctrl.owner, ctrl.queue)
		}

		cancelledReq, cancelReq := context.WithCancel(context.Background())
		cancelReq()
		rejected := ctrl.admit(cancelledReq, rec.submitAction, rec.steerAction)
		requireOwnershipContextCancelled(t, rejected)
		if rejected.seq != 0 {
			t.Fatalf("rejected seq = %d, want 0", rejected.seq)
		}
		assertOwnershipActions(t, rec)

		ctrl.activate(2)
		assertOwnershipActions(t, rec, "submit:"+p3.id)
		if ctrl.owner != p3 {
			t.Fatalf("owner = %v, want surviving queued entry", ctrl.owner)
		}
	})

	t.Run("request-cancelled head skipped at activation", func(t *testing.T) {
		rec := &ownershipRecorder{}
		ctrl := newPromptOwnership(rec.deferredConfig())
		ctx, cancel := context.WithCancel(context.Background())
		head := ctrl.admit(ctx, rec.submitAction, rec.steerAction)
		next := ctrl.admit(context.Background(), rec.submitAction, rec.steerAction)
		cancel()
		requireOwnershipContextEnded(t, head)
		requireOwnershipContextLive(t, next)

		ctrl.activate(2)
		requireOwnershipContextCancelled(t, head)
		requireOwnershipContextLive(t, next)
		assertOwnershipActions(t, rec, "submit:"+next.id)
		if ctrl.owner != next {
			t.Fatalf("owner = %v, want next live entry", ctrl.owner)
		}
	})
}

func TestOwnershipCloseAndActivationOrdering(t *testing.T) {
	t.Run("activate after close is a no-op", func(t *testing.T) {
		rec := &ownershipRecorder{}
		ctrl := newPromptOwnership(rec.deferredConfig())
		p1 := ctrl.admit(context.Background(), rec.submitAction, rec.steerAction)
		p2 := ctrl.admit(context.Background(), rec.submitAction, rec.steerAction)

		ctrl.close()
		assertOwnershipActions(t, rec)
		requireOwnershipContextCancelled(t, p1)
		requireOwnershipContextCancelled(t, p2)

		ctrl.activate(6)
		assertOwnershipActions(t, rec)
		if ctrl.ready || ctrl.owner != nil || len(ctrl.queue) != 0 || ctrl.cfg.epoch != 0 {
			t.Fatalf("after activate post-close: ready=%v owner=%v queue=%d epoch=%d",
				ctrl.ready, ctrl.owner, len(ctrl.queue), ctrl.cfg.epoch)
		}

		rejected := ctrl.admit(context.Background(), rec.submitAction, rec.steerAction)
		requireOwnershipContextCancelled(t, rejected)
		assertOwnershipActions(t, rec)
	})

	t.Run("close after activation cancels owner and queue", func(t *testing.T) {
		rec := &ownershipRecorder{}
		ctrl := newPromptOwnership(rec.deferredConfig())
		p1 := ctrl.admit(context.Background(), rec.submitAction, rec.steerAction)
		p2 := ctrl.admit(context.Background(), rec.submitAction, rec.steerAction)

		ctrl.activate(3)
		assertOwnershipActions(t, rec, "submit:"+p1.id)

		ctrl.close()
		assertOwnershipActions(t, rec, "submit:"+p1.id, "cancel_permissions")
		requireOwnershipContextCancelled(t, p1)
		requireOwnershipContextCancelled(t, p2)

		ctrl.activate(4)
		assertOwnershipActions(t, rec, "submit:"+p1.id, "cancel_permissions")
	})
}
