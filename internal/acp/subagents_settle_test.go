package acp

import (
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"testing"

	sdk "github.com/caelis-labs/acp-go-sdk"

	"github.com/luispabon/steiner/internal/output"
	"github.com/luispabon/steiner/internal/tool"
)

// testAckFinishFor is the accepted async acknowledgement for callID.
func testAckFinishFor(callID, batchID, agentID string) output.Event {
	body, err := json.Marshal(map[string]any{
		"output":       "Sub-agent started.",
		"status":       "running",
		"continuation": map[string]any{"agent_id": agentID},
	})
	if err != nil {
		panic(err)
	}
	return output.NewToolCallFinishedEventWithAdmission(1, "sub_agent", callID, string(body), nil, output.ToolPreview{},
		&tool.DelegationAdmission{Status: tool.DelegationAdmissionAccepted, BatchID: batchID, AgentID: agentID})
}

// testCompleteFor is the child's completion for one occurrence of callID.
func testCompleteFor(callID, batchID, agentID string) output.Event {
	return output.WithAgentScope(output.NewDelegationCompleteEvent(output.DelegationCompleteParams{
		DelegationOccurrence: testOccurrence(callID, batchID, agentID),
		Status:               "complete",
	}), agentID)
}

// parentToolCallUpdate returns the last parent tool_call_update in updates.
func parentToolCallUpdate(t *testing.T, updates []subagentUpdate) sdk.SessionUpdate {
	t.Helper()
	for i := len(updates) - 1; i >= 0; i-- {
		if updates[i].update.ToolCallUpdate != nil {
			return updates[i].update
		}
	}
	t.Fatalf("updates = %+v, want a parent tool_call_update", updates)
	return sdk.SessionUpdate{}
}

func TestDelegationTrackerSettleOutstandingFailsUnsettledOccurrences(t *testing.T) {
	t.Parallel()
	tracker := testTracker(childCaps())
	runTracker(t, tracker,
		testAccepted("call-1", "batch-1", "child-1"),
		testStarted("call-1", "batch-1", "child-1", "task"),
		testAckFinishFor("call-1", "batch-1", "child-1"),
		// call-2 completes before the close, so only call-1 is outstanding.
		testAccepted("call-2", "batch-2", "child-2"),
		testStarted("call-2", "batch-2", "child-2", "other"),
		testCompleteFor("call-2", "batch-2", "child-2"),
	)
	updates := tracker.settleOutstanding()
	if len(updates) != 2 {
		t.Fatalf("settleOutstanding() = %+v, want child-1 failed idle and call-1 failure", updates)
	}
	idle := updates[0].update.SubagentUpdate
	if idle == nil || idle.State == nil || idle.State.Idle == nil || idle.State.Idle.IdleStateUpdate.Error == nil {
		t.Fatalf("update[0] = %+v, want the child failed idle state", updates[0].update)
	}
	if updates[0].sessionID != testParentSessionID {
		t.Errorf("child state session = %q, want the parent", updates[0].sessionID)
	}
	parent := parentToolCallUpdate(t, updates)
	if status := parent.ToolCallUpdate.Status; status == nil || *status != sdk.ToolCallStatusFailed {
		t.Fatalf("parent status = %v, want failed", status)
	}
	if parent.ToolCallUpdate.ToolCallId != "call-1" {
		t.Errorf("parent call = %q, want call-1", parent.ToolCallUpdate.ToolCallId)
	}
	if got := toolUpdateText(t, parent); got != sessionClosedDelegationSummary {
		t.Errorf("summary = %q, want %q", got, sessionClosedDelegationSummary)
	}
	if again := tracker.settleOutstanding(); len(again) != 0 {
		t.Errorf("second settleOutstanding() = %+v, want nil", again)
	}
}

func TestDelegationTrackerSettleOutstandingFailsBlockingOccurrence(t *testing.T) {
	t.Parallel()
	// A blocking call has no suppressed finish, and its child is never announced.
	tracker := testTracker(clientCapabilities{})
	runTracker(t, tracker, testAccepted("call-1", "batch-1", "child-1"))
	updates := tracker.settleOutstanding()
	if len(updates) != 1 {
		t.Fatalf("settleOutstanding() = %+v, want only the parent failure", updates)
	}
	if status := parentToolCallUpdate(t, updates).ToolCallUpdate.Status; status == nil || *status != sdk.ToolCallStatusFailed {
		t.Fatalf("parent status = %v, want failed", status)
	}
}

func TestDelegationTrackerCancelRaceKeepsChildOutcome(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name        string
		cancelFirst bool
		terminal    output.Event
		wantStatus  sdk.ToolCallStatus
		wantText    string
	}{
		{
			name:       "completion then cancel keeps completed",
			terminal:   testComplete("child-1", "complete", 1000, "done"),
			wantStatus: sdk.ToolCallStatusCompleted,
			wantText:   "completed in 1s\n\ndone",
		},
		{
			name:        "cancel then completion keeps completed",
			cancelFirst: true,
			terminal:    testComplete("child-1", "complete", 1000, "done"),
			wantStatus:  sdk.ToolCallStatusCompleted,
			wantText:    "completed in 1s\n\ndone",
		},
		{
			name:        "cancel then cancelled status",
			cancelFirst: true,
			terminal:    testComplete("child-1", "cancelled", 1000, ""),
			wantStatus:  sdk.ToolCallStatusFailed,
			wantText:    cancelledDelegationSummary,
		},
		{
			name:        "cancel then failure",
			cancelFirst: true,
			terminal:    testFailed("batch-1", "child-1", 0, "context canceled"),
			wantStatus:  sdk.ToolCallStatusFailed,
			wantText:    cancelledDelegationSummary,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			tracker := testTracker(childCaps())
			runTracker(t, tracker,
				testAccepted("call-1", "batch-1", "child-1"),
				testStarted("call-1", "batch-1", "child-1", "task"),
				testAckFinishFor("call-1", "batch-1", "child-1"),
			)
			cancel := func() {
				if _, ok := tracker.cancelChild("parent-session:child-1"); !ok {
					t.Error("cancelChild() = false, want a child-1 cancel")
				}
			}
			if tt.cancelFirst {
				cancel()
			}
			updates := tracker.Handle(tt.terminal)
			if !tt.cancelFirst {
				// The cancel lands after the terminal event and changes nothing.
				cancel()
			}
			parent := parentToolCallUpdate(t, updates)
			if status := parent.ToolCallUpdate.Status; status == nil || *status != tt.wantStatus {
				t.Fatalf("parent status = %v, want %v", status, tt.wantStatus)
			}
			if got := toolUpdateText(t, parent); got != tt.wantText {
				t.Errorf("summary = %q, want %q", got, tt.wantText)
			}
		})
	}
}

// TestDelegationTrackerCancelChildRacesHandle runs cancelChild on another
// goroutine while occurrences settle. Every round must still complete with its
// own summary, and the race detector checks the shared state.
func TestDelegationTrackerCancelChildRacesHandle(t *testing.T) {
	t.Parallel()
	const rounds = 200
	tracker := testTracker(childCaps())
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		for range rounds {
			tracker.cancelChild("parent-session:child-1")
		}
	}()
	var all []subagentUpdate
	for i := range rounds {
		batch := fmt.Sprintf("batch-%d", i)
		all = append(all, runTracker(t, tracker,
			testAccepted("call-1", batch, "child-1"),
			testStarted("call-1", batch, "child-1", "task"),
			testAckFinishFor("call-1", batch, "child-1"),
			testCompleteFor("call-1", batch, "child-1"),
		)...)
	}
	wg.Wait()
	completions := 0
	for _, u := range all {
		update := u.update.ToolCallUpdate
		if update == nil || update.Status == nil {
			continue
		}
		completions++
		if *update.Status != sdk.ToolCallStatusCompleted {
			t.Fatalf("status = %v, want completed", *update.Status)
		}
		if got := toolUpdateText(t, u.update); got != "completed" {
			t.Fatalf("summary = %q, want completed", got)
		}
	}
	if completions != rounds {
		t.Fatalf("completions = %d, want %d (one per round)", completions, rounds)
	}
}

// TestDelegationTrackerDeliveredFallbackIsDeterministic checks the parent-call
// fallback of a delivery without a batch id. Map iteration is random, so each
// case repeats to expose a nondeterministic pick.
func TestDelegationTrackerDeliveredFallbackIsDeterministic(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name         string
		newerSettled bool
		wantSettled  string
	}{
		{name: "newest unsettled occurrence", wantSettled: "batch-2"},
		{name: "skips a settled newest occurrence", newerSettled: true, wantSettled: "batch-1"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			for range 20 {
				tracker := testTracker(clientCapabilities{})
				runTracker(t, tracker,
					testAccepted("call-1", "batch-1", "child-1"),
					testAccepted("call-1", "batch-2", "child-2"),
				)
				if tt.newerSettled {
					runTracker(t, tracker, testCompleteFor("call-1", "batch-2", "child-2"))
				}
				batches := []string{"batch-1", "batch-2"}
				before := make(map[string]bool, len(batches))
				for _, batch := range batches {
					before[batch] = tracker.occurrences[subagentKey(batch, "call-1")].settled
				}
				runTracker(t, tracker, output.NewSubAgentsDeliveredEvent([]output.DeliveredSubAgent{
					{AgentID: "ghost", ParentCallID: "call-1", Status: "complete"},
				}))
				for _, batch := range batches {
					settled := tracker.occurrences[subagentKey(batch, "call-1")].settled
					if batch == tt.wantSettled && !settled {
						t.Fatalf("%s not settled, want the delivery to settle it", batch)
					}
					if batch != tt.wantSettled && settled != before[batch] {
						t.Fatalf("%s settled = %v, want the delivery to leave it unchanged", batch, settled)
					}
				}
			}
		})
	}
}

// TestDelegationTrackerLateStartAfterSettleDoesNotReviveChild covers a started
// event that arrives after its occurrence settled: it must not announce the
// child as running or attach session content to the settled parent call.
func TestDelegationTrackerLateStartAfterSettleDoesNotReviveChild(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name  string
		setup []output.Event
		late  output.Event
	}{
		{
			name: "start after settled failure",
			setup: []output.Event{
				testAccepted("call-1", "batch-1", "child-1"),
				testStarted("call-1", "batch-1", "child-1", "task"),
				testAckFinishFor("call-1", "batch-1", "child-1"),
				testFailed("batch-1", "child-1", 0, "child crashed"),
			},
			late: testStarted("call-1", "batch-1", "child-1", "task"),
		},
		{
			name: "start after failure beat announcement",
			setup: []output.Event{
				testAccepted("call-1", "batch-1", "child-1"),
				testAckFinishFor("call-1", "batch-1", "child-1"),
				testFailed("batch-1", "child-1", 0, "child crashed"),
			},
			late: testStarted("call-1", "batch-1", "child-1", "task"),
		},
		{
			name: "start after settled completion",
			setup: []output.Event{
				testAccepted("call-1", "batch-1", "child-1"),
				testStarted("call-1", "batch-1", "child-1", "task"),
				testAckFinishFor("call-1", "batch-1", "child-1"),
				testCompleteFor("call-1", "batch-1", "child-1"),
			},
			late: testStarted("call-1", "batch-1", "child-1", "task"),
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			tracker := testTracker(childCaps())
			runTracker(t, tracker, tt.setup...)
			if updates := tracker.Handle(tt.late); len(updates) != 0 {
				t.Fatalf("late started = %+v, want no update after settlement", updates)
			}
		})
	}
}

// TestDelegationTrackerDuplicateTerminalAfterSettleEmitsNothing checks a second
// terminal event for an already settled occurrence changes nothing.
func TestDelegationTrackerDuplicateTerminalAfterSettleEmitsNothing(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name   string
		first  output.Event
		second output.Event
	}{
		{
			name:   "duplicate completion",
			first:  testCompleteFor("call-1", "batch-1", "child-1"),
			second: testCompleteFor("call-1", "batch-1", "child-1"),
		},
		{
			name:   "duplicate failure",
			first:  testFailed("batch-1", "child-1", 0, "child crashed"),
			second: testFailed("batch-1", "child-1", 0, "child crashed"),
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			tracker := testTracker(childCaps())
			runTracker(t, tracker,
				testAccepted("call-1", "batch-1", "child-1"),
				testStarted("call-1", "batch-1", "child-1", "task"),
				testAckFinishFor("call-1", "batch-1", "child-1"),
			)
			requireUpdateCount(t, runTracker(t, tracker, tt.first))
			if updates := tracker.Handle(tt.second); len(updates) != 0 {
				t.Fatalf("duplicate terminal = %+v, want no update", updates)
			}
		})
	}
}

// TestDelegationTrackerSettledOccurrenceDoesNotBlockNewOne checks a settled
// occurrence only guards its own identity: a new occurrence, whether a
// follow_up with a new parent call or a repeat call id in another batch, still
// announces its child as running.
func TestDelegationTrackerSettledOccurrenceDoesNotBlockNewOne(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name       string
		newCallID  string
		newBatchID string
	}{
		{name: "follow_up call", newCallID: "call-2", newBatchID: "batch-2"},
		{name: "same call id in another batch", newCallID: "call-1", newBatchID: "batch-2"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			tracker := testTracker(childCaps())
			runTracker(t, tracker,
				testAccepted("call-1", "batch-1", "child-1"),
				testStarted("call-1", "batch-1", "child-1", "first"),
				testAckFinishFor("call-1", "batch-1", "child-1"),
				testCompleteFor("call-1", "batch-1", "child-1"),
			)
			updates := runTracker(t, tracker,
				testAccepted(tt.newCallID, tt.newBatchID, "child-1"),
				testStarted(tt.newCallID, tt.newBatchID, "child-1", "second"),
			)
			if len(updates) != 2 {
				t.Fatalf("updates = %+v, want running announce and a new parent session reference", updates)
			}
			if got := subagentUpdateSummary(updates[0].update); !strings.Contains(got, `"state":"running"`) {
				t.Fatalf("running announce = %s, want state running", got)
			}
			if got := subagentUpdateSummary(updates[1].update); !strings.Contains(got, `"toolCallId":"`+tt.newCallID+`"`) {
				t.Fatalf("session content = %s, want it on parent call %s", got, tt.newCallID)
			}
		})
	}
}

func TestDelegationTrackerChildIdleClearsPendingApproval(t *testing.T) {
	t.Parallel()
	tracker := testTracker(childCaps())
	runTracker(t, tracker,
		testAccepted("call-1", "batch-1", "child-1"),
		testStarted("call-1", "batch-1", "child-1", "task"),
		testAckFinishFor("call-1", "batch-1", "child-1"),
	)
	params := output.ApprovalEventParams{Turn: 1, Tool: "mutate", CallID: "child-call", RequestID: "req-1"}
	requireParentState(t, tracker.Handle(scopedEvent("child-1", output.NewApprovalRequestedEvent(params))), "requires_action")
	// The child finishes while its approval is still pending. The first update is the child's idle state.
	finished := runTracker(t, tracker, testComplete("child-1", "complete", 0, ""))
	if len(finished) == 0 || finished[0].update.SubagentUpdate == nil || finished[0].update.SubagentUpdate.State == nil || finished[0].update.SubagentUpdate.State.Idle == nil {
		t.Fatalf("completion updates = %+v, want a child idle update first", finished)
	}
	// The approval is answered after the child finished: it changes no child state.
	if updates := tracker.Handle(scopedEvent("child-1", output.NewApprovalAcceptedEvent(params))); len(updates) != 0 {
		t.Fatalf("late approval decision = %+v, want no update", updates)
	}
	tracker.mu.Lock()
	defer tracker.mu.Unlock()
	if len(tracker.pending) != 0 {
		t.Errorf("pending approvals = %v, want none after the child went idle", tracker.pending)
	}
}
