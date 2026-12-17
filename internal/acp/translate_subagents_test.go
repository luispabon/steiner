package acp

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"

	sdk "github.com/caelis-labs/acp-go-sdk"

	"github.com/luispabon/steiner/internal/output"
	"github.com/luispabon/steiner/internal/tool"
	"github.com/luispabon/steiner/internal/tool/builtin"
	"github.com/luispabon/steiner/internal/toolpreview"
)

// childRunScopedTypes lists the child-scoped events that startChildDelegation
// and its callers emit, in order.
var childRunScopedTypes = []string{
	output.EventTypeDelegationStarted,
	output.EventTypeToolCallStarted,
	output.EventTypeToolCallFinished,
	output.EventTypeDelegationComplete,
}

func newSubagentSink(t *testing.T, caps clientCapabilities, client *fakeUpdateClient, onScoped func(output.Event)) *updateSink {
	t.Helper()
	return newTestUpdateSink(t, updateSinkOptions{
		sessionID:     testParentSessionID,
		client:        client,
		caps:          caps,
		delegations:   testTracker(caps),
		onScopedEvent: onScoped,
	})
}

// startChildDelegation emits the parent sub_agent call, its accepted async
// acknowledgement, the start of child-1, and the child's first mutate call.
func startChildDelegation(sink *updateSink) {
	sink.Emit(output.NewToolCallStartedEvent(1, "sub_agent", "call-1", nil))
	sink.Emit(testAccepted("call-1", "batch-1", "child-1"))
	sink.Emit(testAckFinish("batch-1", "child-1"))
	sink.Emit(testStarted("call-1", "batch-1", "child-1", "explore the repo"))
	sink.Emit(output.WithAgentScope(output.NewToolCallStartedEvent(1, "mutate", "child-call", nil), "child-1"))
}

func childDiffChange() []builtin.FileChange {
	return []builtin.FileChange{{
		Path: "/repo/child.txt", Op: builtin.FileChangeOp("create"), NewText: "child\n", NewExists: true,
	}}
}

// notificationSummary names one notification for ordered assertions:
// "<session> subagent <child> running|idle", "<session> tool <call>", or
// "<session> tool_update <call> <status or ->".
func notificationSummary(n sdk.SessionNotification) string {
	session := string(n.SessionId)
	switch {
	case n.Update.SubagentUpdate != nil:
		state := "none"
		if st := n.Update.SubagentUpdate.State; st != nil && st.Running != nil {
			state = "running"
		} else if st != nil && st.Idle != nil {
			state = "idle"
		}
		return fmt.Sprintf("%s subagent %s %s", session, n.Update.SubagentUpdate.SessionId, state)
	case n.Update.ToolCall != nil:
		return fmt.Sprintf("%s tool %s", session, n.Update.ToolCall.ToolCallId)
	case n.Update.ToolCallUpdate != nil:
		update := n.Update.ToolCallUpdate
		status := "-"
		if update.Status != nil {
			status = string(*update.Status)
		}
		return fmt.Sprintf("%s tool_update %s %s", session, update.ToolCallId, status)
	default:
		return session + " other"
	}
}

func assertNotificationSummaries(t *testing.T, client *fakeUpdateClient, want ...string) {
	t.Helper()
	notifications := client.recorded()
	got := make([]string, 0, len(notifications))
	for _, n := range notifications {
		got = append(got, notificationSummary(n))
	}
	if !slices.Equal(got, want) {
		t.Fatalf("notifications =\n%q\nwant\n%q", got, want)
	}
}

func TestUpdateSinkSubagentsParentOnly(t *testing.T) {
	client := &fakeUpdateClient{}
	var scoped []string
	sink := newSubagentSink(t, clientCapabilities{}, client, func(event output.Event) {
		scoped = append(scoped, event.Type)
	})
	observer := newDiffObserver(diffObserverOptions{sender: sink})

	startChildDelegation(sink)
	observer.FilesChanged(context.Background(), "child-call", childDiffChange())
	sink.Emit(output.WithAgentScope(output.NewToolCallFinishedEvent(1, "mutate", "child-call", "applied", nil), "child-1"))
	sink.Emit(testComplete("child-1", "complete", 1000, "done"))
	flushUpdateSink(t, sink)

	// The async ack is suppressed and the child is never shown, so the parent
	// call completes only from the delegation settle.
	assertNotificationSummaries(t, client,
		"parent-session tool call-1",
		"parent-session tool_update call-1 completed",
	)
	if !slices.Equal(scoped, childRunScopedTypes) {
		t.Errorf("onScopedEvent types = %v, want %v", scoped, childRunScopedTypes)
	}
}

func TestUpdateSinkSubagentsRouteChildSessions(t *testing.T) {
	client := &fakeUpdateClient{}
	var scoped []string
	sink := newSubagentSink(t, childCaps(), client, func(event output.Event) {
		scoped = append(scoped, event.Type)
	})
	observer := newDiffObserver(diffObserverOptions{sender: sink})

	startChildDelegation(sink)
	observer.FilesChanged(context.Background(), "child-call", childDiffChange())
	sink.Emit(output.WithAgentScope(output.NewToolCallFinishedEvent(1, "mutate", "child-call", "applied 1 operation(s)", nil), "child-1"))
	sink.Emit(testComplete("child-1", "complete", 1000, "done"))
	flushUpdateSink(t, sink)

	assertNotificationSummaries(t, client,
		"parent-session tool call-1",
		"parent-session subagent parent-session:child-1 running",
		"parent-session tool_update call-1 -",
		"parent-session:child-1 tool child-call",
		"parent-session:child-1 tool_update child-call -",
		"parent-session:child-1 tool_update child-call completed",
		"parent-session subagent parent-session:child-1 idle",
		"parent-session tool_update call-1 completed",
	)
	notifications := client.recorded()
	if diff := notifications[4].Update.ToolCallUpdate.Content[0].Diff; diff == nil || diff.Path != "/repo/child.txt" {
		t.Errorf("child diff = %+v, want /repo/child.txt", diff)
	}
	if finish := notifications[5].Update.ToolCallUpdate.Content; len(finish) == 0 || finish[0].Diff == nil {
		t.Errorf("child completion content = %+v, want the diff first", finish)
	}
	if !slices.Equal(scoped, childRunScopedTypes) {
		t.Errorf("onScopedEvent types = %v, want %v", scoped, childRunScopedTypes)
	}
	if _, diffs := updateSinkTrackingCounts(sink); diffs != 0 {
		t.Errorf("diff tracking after child completion = %d, want 0", diffs)
	}
}

func TestUpdateSinkSubagentsDropDiffAfterChildSettles(t *testing.T) {
	client := &fakeUpdateClient{}
	sink := newSubagentSink(t, childCaps(), client, nil)
	observer := newDiffObserver(diffObserverOptions{sender: sink})

	startChildDelegation(sink)
	sink.Emit(testComplete("child-1", "complete", 1000, "done"))
	observer.FilesChanged(context.Background(), "child-call", childDiffChange())
	flushUpdateSink(t, sink)

	assertNotificationSummaries(t, client,
		"parent-session tool call-1",
		"parent-session subagent parent-session:child-1 running",
		"parent-session tool_update call-1 -",
		"parent-session:child-1 tool child-call",
		"parent-session subagent parent-session:child-1 idle",
		"parent-session tool_update call-1 completed",
	)
}

func TestUpdateSinkSubagentsKeepImmediateFailure(t *testing.T) {
	client := &fakeUpdateClient{}
	sink := newSubagentSink(t, childCaps(), client, nil)

	sink.Emit(output.NewToolCallStartedEvent(1, "sub_agent", "call-1", nil))
	sink.Emit(output.NewToolCallFinishedEventWithAdmission(1, "sub_agent", "call-1", "limit reached",
		errors.New("limit reached"), toolpreview.Preview{}, &tool.DelegationAdmission{Status: tool.DelegationAdmissionRejected, BatchID: "batch-1", AgentID: "child-1"}))
	flushUpdateSink(t, sink)

	assertNotificationSummaries(t, client,
		"parent-session tool call-1",
		"parent-session tool_update call-1 failed",
	)
}

func TestUpdateSinkSubagentsAckAfterCompletionKeepsSummary(t *testing.T) {
	client := &fakeUpdateClient{}
	sink := newSubagentSink(t, clientCapabilities{}, client, nil)

	sink.Emit(output.NewToolCallStartedEvent(1, "sub_agent", "call-1", nil))
	sink.Emit(testAccepted("call-1", "batch-1", "child-1"))
	sink.Emit(testComplete("child-1", "complete", 1000, "done"))
	sink.Emit(testAckFinish("batch-1", "child-1"))
	flushUpdateSink(t, sink)

	assertNotificationSummaries(t, client,
		"parent-session tool call-1",
		"parent-session tool_update call-1 completed",
	)
	updates := notificationUpdates(client.recorded())
	if got := toolUpdateText(t, updates[1]); got != "completed in 1s\n\ndone" {
		t.Fatalf("parent completion summary = %q, want the deferred completion", got)
	}
}

func TestUpdateSinkSubagentsFollowUpReusesChildSession(t *testing.T) {
	client := &fakeUpdateClient{}
	sink := newSubagentSink(t, childCaps(), client, nil)

	sink.Emit(output.NewToolCallStartedEvent(1, "sub_agent", "call-1", nil))
	sink.Emit(testAccepted("call-1", "batch-1", "child-1"))
	sink.Emit(testAckFinishFor("call-1", "batch-1", "child-1"))
	sink.Emit(testStarted("call-1", "batch-1", "child-1", "explore the repo"))
	sink.Emit(testComplete("child-1", "complete", 1000, "done"))
	// The follow_up is a new parent call that reuses the child-1 session.
	sink.Emit(output.NewToolCallStartedEvent(1, "sub_agent", "call-2", nil))
	sink.Emit(testAccepted("call-2", "batch-2", "child-1"))
	sink.Emit(testAckFinishFor("call-2", "batch-2", "child-1"))
	sink.Emit(testStarted("call-2", "batch-2", "child-1", "follow up"))
	sink.Emit(testCompleteFor("call-2", "batch-2", "child-1"))
	flushUpdateSink(t, sink)

	assertNotificationSummaries(t, client,
		"parent-session tool call-1",
		"parent-session subagent parent-session:child-1 running",
		"parent-session tool_update call-1 -",
		"parent-session subagent parent-session:child-1 idle",
		"parent-session tool_update call-1 completed",
		"parent-session tool call-2",
		"parent-session subagent parent-session:child-1 running",
		"parent-session tool_update call-2 -",
		"parent-session subagent parent-session:child-1 idle",
		"parent-session tool_update call-2 completed",
	)
}

// TestUpdateSinkSubagentsGroupedResultsSettleEachBatch checks that one delivery
// message settles each parent call it names with that call's own outcome.
func TestUpdateSinkSubagentsGroupedResultsSettleEachBatch(t *testing.T) {
	client := &fakeUpdateClient{}
	sink := newSubagentSink(t, childCaps(), client, nil)

	sink.Emit(output.NewToolCallStartedEvent(1, "sub_agent", "call-1", nil))
	sink.Emit(output.NewToolCallStartedEvent(1, "sub_agent", "call-2", nil))
	sink.Emit(testAccepted("call-1", "batch-1", "child-1"))
	sink.Emit(testAccepted("call-2", "batch-1", "child-2"))
	sink.Emit(testAckFinishFor("call-1", "batch-1", "child-1"))
	sink.Emit(testAckFinishFor("call-2", "batch-1", "child-2"))
	sink.Emit(testStarted("call-1", "batch-1", "child-1", "explore"))
	sink.Emit(testStarted("call-2", "batch-1", "child-2", "review"))
	sink.Emit(output.NewSubAgentsDeliveredEvent([]output.DeliveredSubAgent{
		{BatchID: "batch-1", ParentCallID: "call-1", AgentID: "child-1", Status: "complete", DurationMs: 1000},
		{BatchID: "batch-1", ParentCallID: "call-2", AgentID: "child-2", Status: "failed", DurationMs: 1000},
	}))
	flushUpdateSink(t, sink)

	assertNotificationSummaries(t, client,
		"parent-session tool call-1",
		"parent-session tool call-2",
		"parent-session subagent parent-session:child-1 running",
		"parent-session tool_update call-1 -",
		"parent-session subagent parent-session:child-2 running",
		"parent-session tool_update call-2 -",
		"parent-session subagent parent-session:child-1 idle",
		"parent-session tool_update call-1 completed",
		"parent-session subagent parent-session:child-2 idle",
		"parent-session tool_update call-2 failed",
	)
	updates := notificationUpdates(client.recorded())
	if got := toolUpdateText(t, updates[7]); got != "completed in 1s" {
		t.Errorf("call-1 summary = %q, want completed in 1s", got)
	}
	if got := toolUpdateText(t, updates[9]); got != "failed in 1s" {
		t.Errorf("call-2 summary = %q, want failed in 1s", got)
	}
}

func TestUpdateSinkNilDelegationsSendNoChildUpdates(t *testing.T) {
	client := &fakeUpdateClient{}
	var scoped []string
	sink := newTestUpdateSink(t, updateSinkOptions{
		sessionID: testParentSessionID,
		client:    client,
		caps:      childCaps(),
		onScopedEvent: func(event output.Event) {
			scoped = append(scoped, event.Type)
		},
	})
	observer := newDiffObserver(diffObserverOptions{sender: sink})

	startChildDelegation(sink)
	observer.FilesChanged(context.Background(), "child-call", childDiffChange())
	sink.Emit(output.WithAgentScope(output.NewToolCallFinishedEvent(1, "mutate", "child-call", "applied", nil), "child-1"))
	sink.Emit(testComplete("child-1", "complete", 1000, "done"))
	flushUpdateSink(t, sink)

	// Without a tracker the ack is not suppressed, so its ordinary completed
	// update is the only parent completion.
	assertNotificationSummaries(t, client,
		"parent-session tool call-1",
		"parent-session tool_update call-1 completed",
	)
	if !slices.Equal(scoped, childRunScopedTypes) {
		t.Errorf("onScopedEvent types = %v, want %v", scoped, childRunScopedTypes)
	}
}
