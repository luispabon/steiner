package acp

import (
	"strings"
	"testing"

	"github.com/luispabon/steiner/internal/output"
)

func scopedEvent(agentID string, event output.Event) output.Event {
	if agentID == "" {
		return event
	}
	return output.WithAgentScope(event, agentID)
}

func requireChildSession(t *testing.T, updates []subagentUpdate, childID string) {
	t.Helper()
	if len(updates) == 0 {
		t.Fatal("no updates emitted")
	}
	for i, update := range updates {
		if update.sessionID != childID {
			t.Fatalf("update %d session = %q, want the child session %q", i, update.sessionID, childID)
		}
	}
}

// requireParentState asserts the single update is a subagent_update carrying the
// given state discriminator on the parent session.
func requireParentState(t *testing.T, updates []subagentUpdate, wantState string) {
	t.Helper()
	if len(updates) != 1 {
		t.Fatalf("updates = %+v, want one child state update", updates)
	}
	if updates[0].sessionID != testParentSessionID {
		t.Fatalf("state update session = %q, want the parent", updates[0].sessionID)
	}
	got := subagentUpdateSummary(updates[0].update)
	if !strings.Contains(got, `"state":{"`+wantState+`":{`) && !strings.Contains(got, `"state":{"state":"`+wantState+`"`) {
		t.Fatalf("update = %s, want child state %q", got, wantState)
	}
}

func TestDelegationTrackerRoutesChildEventsToChildSession(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		event   output.Event
		wantTag string
	}{
		{
			name:    "assistant chunk",
			event:   output.NewAssistantChunkEventWithSource(1, "child text", output.ChunkSourceAssistant),
			wantTag: "agent_message_chunk",
		},
		{
			name:    "thinking chunk",
			event:   output.NewThinkingChunkEventWithSource(1, "child thought", output.ChunkSourceAssistant),
			wantTag: "agent_thought_chunk",
		},
		{
			name:    "tool call start",
			event:   output.NewToolCallStartedEvent(1, "read", "child-call", map[string]any{"path": "a.go"}),
			wantTag: "tool_call",
		},
		{
			name:    "tool call finish",
			event:   output.NewToolCallFinishedEvent(1, "read", "child-call", "contents", nil),
			wantTag: "tool_call_update",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			tracker := testTracker(childCaps())
			runTracker(t, tracker,
				testAccepted("call-1", "batch-1", "child-1"),
				testStarted("call-1", "batch-1", "child-1", "task"),
			)
			updates := tracker.Handle(scopedEvent("child-1", tt.event))
			requireChildSession(t, updates, "parent-session:child-1")
			if got := subagentUpdateSummary(updates[0].update); !strings.Contains(got, tt.wantTag) {
				t.Fatalf("update = %s, want a %s update", got, tt.wantTag)
			}
		})
	}
}

func TestDelegationTrackerDropsChildEventsWithoutCapability(t *testing.T) {
	t.Parallel()
	tracker := testTracker(clientCapabilities{})
	runTracker(t, tracker,
		testAccepted("call-1", "batch-1", "child-1"),
		testStarted("call-1", "batch-1", "child-1", "task"),
	)
	if updates := tracker.Handle(scopedEvent("child-1", output.NewAssistantChunkEventWithSource(1, "child text", output.ChunkSourceAssistant))); len(updates) != 0 {
		t.Fatalf("child chunk = %+v, want nil without the subagents capability", updates)
	}
}

func TestDelegationTrackerDropsUnknownChildEvents(t *testing.T) {
	t.Parallel()
	tracker := testTracker(childCaps())
	runTracker(t, tracker, testAccepted("call-1", "batch-1", "child-1"))
	if updates := tracker.Handle(scopedEvent("ghost", output.NewAssistantChunkEventWithSource(1, "text", output.ChunkSourceAssistant))); len(updates) != 0 {
		t.Fatalf("unknown child chunk = %+v, want nil", updates)
	}
}

func TestDelegationTrackerScopedApprovalRequiresActionThenIdle(t *testing.T) {
	t.Parallel()
	tracker := testTracker(childCaps())
	runTracker(t, tracker,
		testAccepted("call-1", "batch-1", "child-1"),
		testStarted("call-1", "batch-1", "child-1", "task"),
		testAckFinish("batch-1", "child-1"),
	)
	params := output.ApprovalEventParams{Turn: 1, Tool: "mutate", CallID: "child-call", RequestID: "req-1"}
	updates := tracker.Handle(scopedEvent("child-1", output.NewApprovalRequestedEvent(params)))
	requireParentState(t, updates, "requires_action")
	t.Run("decision returns running", func(t *testing.T) {
		updates := tracker.Handle(scopedEvent("child-1", output.NewApprovalAcceptedEvent(params)))
		requireParentState(t, updates, "running")
	})
	t.Run("completion returns idle", func(t *testing.T) {
		// Re-arm a pending approval, then let the child finish instead of
		// answering it: completion must clear the pending state to idle.
		requireParentState(t, tracker.Handle(scopedEvent("child-1", output.NewApprovalRequestedEvent(params))), "requires_action")
		finished := runTracker(t, tracker, testComplete("child-1", "complete", 0, ""))
		if len(finished) == 0 || finished[0].update.SubagentUpdate == nil || finished[0].update.SubagentUpdate.State == nil || finished[0].update.SubagentUpdate.State.Idle == nil {
			t.Fatalf("completion updates = %+v, want a child idle update", finished)
		}
	})
}

func TestDelegationTrackerDiffTargetRoutesLiveChildCalls(t *testing.T) {
	t.Parallel()
	tracker := testTracker(childCaps())
	runTracker(t, tracker,
		testAccepted("call-1", "batch-1", "child-1"),
		testStarted("call-1", "batch-1", "child-1", "task"),
		testAckFinish("batch-1", "child-1"),
	)
	if childID, ok := tracker.diffTarget("child-mutate", "child-1"); !ok || childID != "parent-session:child-1" {
		t.Fatalf("diffTarget(live) = (%q, %v), want (parent-session:child-1, true)", childID, ok)
	}
	if _, ok := tracker.diffTarget("call-1", "child-1"); ok {
		t.Error("diffTarget() matched the parent delegation call id")
	}
	if _, ok := tracker.diffTarget("child-mutate", "ghost"); ok {
		t.Error("diffTarget() matched an unknown child")
	}
}

func TestDelegationTrackerCancelUnknownSessionIsIgnored(t *testing.T) {
	t.Parallel()
	tracker := testTracker(childCaps())
	if _, ok := tracker.cancelChild(testParentSessionID); ok {
		t.Error("cancelChild() matched the parent session id")
	}
	if _, ok := tracker.cancelChild("parent-session:unknown"); ok {
		t.Error("cancelChild() matched an unknown child session id")
	}
}
