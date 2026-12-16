package agent

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/luispabon/steiner/internal/output"
)

func nextDriverEvent(t *testing.T, h *driverHarness) output.Event {
	t.Helper()
	select {
	case e := <-h.events:
		return e
	case <-time.After(driverTestTimeout):
		t.Fatal("timed out waiting for a driver event")
		return output.Event{}
	}
}

func requireStateEvent(t *testing.T, e output.Event, state DriverState, budget bool) {
	t.Helper()
	p, ok := e.Payload.(output.ConversationStateEvent)
	if !ok {
		t.Fatalf("event payload = %T, want ConversationStateEvent", e.Payload)
	}
	if p.State != string(state) || p.BudgetExhausted != budget {
		t.Fatalf("state event = %+v, want state %s budget=%v", p, state, budget)
	}
}

// A steer consumed by the exhausted-budget quiet settle is acknowledged and
// followed by the waiting state event even though its dedup key is unchanged.
func TestConversationDriverQuietSettleAcknowledgesTrackedSteerSameState(t *testing.T) {
	t.Parallel()
	h := budgetHarness(t, 500)
	h.bg.setPending("a", "b")
	h.start()

	h.d.Submit("go", nil, SubmitMeta{})
	h.nextRun().finishWith(500, StopReasonMaxTokens)
	h.waitBudgetExhausted()

	h.steers.Add(SteerMessage{Text: "steer me", ID: "steer-1"})
	h.d.NotifySteer()
	h.nextEventIsSteerAck(t, "steer me", []string{"steer-1"})
	requireStateEvent(t, nextDriverEvent(t, h), DriverWaiting, true)
	h.noRun()

	h.d.mu.Lock()
	state, held, exhausted := h.d.state, h.d.held, h.d.exhausted
	conv := slices.Clone(h.d.conv)
	h.d.mu.Unlock()
	if state != DriverWaiting || held || !exhausted {
		t.Fatalf("state = %s held=%v exhausted=%v, want waiting/not held/exhausted", state, held, exhausted)
	}
	if last := conv[len(conv)-1]; !strings.Contains(last.Content, "steer me") {
		t.Fatalf("last message = %q, want the quiet-settled steer", last.Content)
	}
}

// A mixed quiet batch emits one steer received event carrying the tracked IDs
// and the merged text, then the state event.
func TestConversationDriverQuietSettleMixedBatchAcknowledgesOnce(t *testing.T) {
	t.Parallel()
	h := budgetHarness(t, 500)
	h.bg.setPending("a", "b")
	h.start()

	h.d.Submit("go", nil, SubmitMeta{})
	h.nextRun().finishWith(500, StopReasonMaxTokens)
	h.waitBudgetExhausted()

	h.steers.Add(SteerMessage{Text: "tracked", ID: "steer-1"})
	h.steers.Add(SteerMessage{Text: "untracked"})
	h.d.NotifySteer()
	h.nextEventIsSteerAck(t, "tracked\n\nuntracked", []string{"steer-1"})
	requireStateEvent(t, nextDriverEvent(t, h), DriverWaiting, true)
	h.noRun()
}

// Untracked input in a quiet drain keeps the historical silent rendering: no
// acknowledgement and no forced duplicate state event.
func TestConversationDriverQuietSettleUntrackedSteerStaysSilent(t *testing.T) {
	t.Parallel()
	h := budgetHarness(t, 500)
	h.bg.setPending("a", "b")
	h.start()

	h.d.Submit("go", nil, SubmitMeta{})
	h.nextRun().finishWith(500, StopReasonMaxTokens)
	h.waitBudgetExhausted()

	h.steers.Add(SteerMessage{Text: "untracked"})
	h.d.NotifySteer()
	h.waitFor("untracked steer to be settled", func() bool {
		return h.d.opts.Steers.Len() == 0 && h.d.saving == 0 && len(h.d.conv) > 0 &&
			strings.Contains(h.d.conv[len(h.d.conv)-1].Content, "untracked")
	})
	h.noRun()
	h.closeDriver()
	if events := h.drainEvents(); len(events) != 0 {
		t.Fatalf("events after untracked quiet settle = %+v, want none", events)
	}
}

// Close finalization acknowledges a queued tracked prompt and emits the idle
// state event even though the dedup key matches the one already emitted.
func TestConversationDriverFinalizeAcknowledgesTrackedPromptSameState(t *testing.T) {
	t.Parallel()
	h := newDriverHarness(t, nil, nil)

	h.d.Submit("queued at shutdown", nil, SubmitMeta{SubmissionID: "prompt-1"})
	h.closeDriver()

	events := h.drainEvents()
	inputs := userInputEvents(events)
	if len(inputs) != 1 || inputs[0].SubmissionID != "prompt-1" || inputs[0].Content != "queued at shutdown" {
		t.Fatalf("user input events = %+v, want one ack for prompt-1", inputs)
	}
	// The initial Submit emitted idle, and finalization must emit idle again
	// after the acknowledgement even though nothing changed state.
	var states []output.ConversationStateEvent
	for _, e := range events {
		if p, ok := e.Payload.(output.ConversationStateEvent); ok {
			states = append(states, p)
		}
	}
	if len(states) != 2 {
		t.Fatalf("state events = %+v, want initial idle plus the post-ack idle", states)
	}
	if states[1].State != string(DriverIdle) || states[1].Held || states[1].BudgetExhausted {
		t.Fatalf("post-ack state = %+v, want idle", states[1])
	}
	if len(events) != 3 || events[1].Type != output.EventTypeUserInput || events[2].Type != output.EventTypeConversationState {
		t.Fatalf("event order = %v, want idle, user_input, idle", eventTypes(events))
	}
}

// Close finalization acknowledges a tracked steer before the waiting state
// event.
func TestConversationDriverFinalizeAcknowledgesTrackedSteer(t *testing.T) {
	t.Parallel()
	h := newDriverHarness(t, nil, nil)
	h.bg.setPending("a")

	h.steers.Add(SteerMessage{Text: "late steer", ID: "steer-1"})
	h.closeDriver()

	events := h.drainEvents()
	steers := steerReceivedEvents(events)
	if len(steers) != 1 || !slices.Equal(steers[0].SubmissionIDs, []string{"steer-1"}) {
		t.Fatalf("steer events = %+v, want one ack for steer-1", steers)
	}
	var lastState output.ConversationStateEvent
	seenSteer := false
	for _, e := range events {
		if e.Type == output.EventTypeSteerReceived {
			seenSteer = true
			continue
		}
		if p, ok := e.Payload.(output.ConversationStateEvent); ok && !seenSteer {
			t.Fatalf("state event %+v emitted before the steer acknowledgement", p)
		}
		if p, ok := e.Payload.(output.ConversationStateEvent); ok {
			lastState = p
		}
	}
	if lastState.State != string(DriverWaiting) {
		t.Fatalf("last state = %+v, want waiting while sub-agent a is pending", lastState)
	}
}

// Untracked input at shutdown keeps the historical quiet finalization: no
// acknowledgement event and no forced state event.
func TestConversationDriverFinalizeUntrackedPromptStaysSilent(t *testing.T) {
	t.Parallel()
	h := newDriverHarness(t, nil, nil)

	h.d.Submit("untracked at shutdown", nil, SubmitMeta{})
	h.closeDriver()

	events := h.drainEvents()
	if inputs := userInputEvents(events); len(inputs) != 0 {
		t.Fatalf("user input events = %+v, want none", inputs)
	}
	if len(events) != 1 {
		t.Fatalf("events = %v, want only the initial idle state", eventTypes(events))
	}
	requireStateEvent(t, events[0], DriverIdle, false)
}

// nextEventIsSteerAck asserts the next driver event acknowledges the given
// steer text and submission IDs.
func (h *driverHarness) nextEventIsSteerAck(t *testing.T, text string, ids []string) {
	t.Helper()
	e := nextDriverEvent(t, h)
	p, ok := e.Payload.(output.SteerReceivedEvent)
	if !ok {
		t.Fatalf("event payload = %T, want SteerReceivedEvent", e.Payload)
	}
	if p.Text != text || !slices.Equal(p.SubmissionIDs, ids) {
		t.Fatalf("steer event = %+v, want text %q ids %v", p, text, ids)
	}
}
