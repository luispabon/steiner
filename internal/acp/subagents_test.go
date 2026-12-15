package acp

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	sdk "github.com/caelis-labs/acp-go-sdk"

	"github.com/luispabon/steiner/internal/output"
	"github.com/luispabon/steiner/internal/tool"
)

const testParentSessionID = "parent-session"

func testTracker(caps clientCapabilities) *delegationTracker {
	return newDelegationTracker(delegationTrackerOptions{
		parentSessionID: testParentSessionID,
		threadID:        testParentSessionID,
		caps:            caps,
	})
}

func childCaps() clientCapabilities {
	return clientCapabilities{subagents: true}
}

func testOccurrence(callID, batchID, agentID string) output.DelegationOccurrence {
	return output.DelegationOccurrence{CallID: callID, BatchID: batchID, AgentID: agentID}
}

func testAccepted(callID, batchID, agentID string) output.Event {
	return output.NewDelegationAcceptedEvent(testOccurrence(callID, batchID, agentID), "")
}

func testQueued(callID, batchID, agentID, task string) output.Event {
	return output.WithAgentScope(
		output.NewDelegationQueuedEvent(testOccurrence(callID, batchID, agentID), "code", task), agentID)
}

func testStarted(callID, batchID, agentID, task string) output.Event {
	return output.WithAgentScope(
		output.NewDelegationStartedEvent(testOccurrence(callID, batchID, agentID), task, "", "code"), agentID)
}

func testComplete(agentID, status string, durationMs int64, out string) output.Event {
	return output.WithAgentScope(output.NewDelegationCompleteEvent(output.DelegationCompleteParams{
		DelegationOccurrence: testOccurrence("call-1", "batch-1", agentID),
		Status:               status,
		DurationMs:           durationMs,
		Output:               out,
	}), agentID)
}

func testFailed(batchID, agentID string, durationMs int64, errText string) output.Event {
	return output.WithAgentScope(output.NewDelegationFailedEvent(output.DelegationFailedParams{
		DelegationOccurrence: testOccurrence("call-1", batchID, agentID),
		DurationMs:           durationMs,
		Error:                errText,
	}), agentID)
}

func testAckFinish(batchID, agentID string) output.Event {
	body, err := json.Marshal(map[string]any{
		"output":       "Sub-agent started.",
		"status":       "running",
		"continuation": map[string]any{"agent_id": agentID},
	})
	if err != nil {
		panic(err)
	}
	return output.NewToolCallFinishedEventWithAdmission(1, "sub_agent", "call-1", string(body), nil, output.ToolPreview{},
		&tool.DelegationAdmission{Status: tool.DelegationAdmissionAccepted, BatchID: batchID, AgentID: agentID})
}

func runTracker(t *testing.T, tracker *delegationTracker, events ...output.Event) []subagentUpdate {
	t.Helper()
	var all []subagentUpdate
	for _, event := range events {
		all = append(all, tracker.Handle(event)...)
	}
	return all
}

func requireUpdateCount(t *testing.T, updates []subagentUpdate) {
	t.Helper()
	if len(updates) == 0 {
		t.Fatal("no updates emitted")
	}
}

func subagentUpdateSummary(update sdk.SessionUpdate) string {
	payload, _ := json.Marshal(update)
	switch {
	case update.SubagentUpdate != nil:
		return "subagent " + string(payload)
	case update.ToolCallUpdate != nil:
		return "tool_update " + string(payload)
	case update.ToolCall != nil:
		return "tool " + string(payload)
	default:
		return string(payload)
	}
}

func TestDelegationTrackerAnnouncesChildAndClaimsParentCall(t *testing.T) {
	t.Parallel()
	tracker := testTracker(childCaps())
	expectParentUpdates(t,
		runTracker(t, tracker, testAccepted("call-1", "batch-1", "child-1"),
			testStarted("call-1", "batch-1", "child-1", "explore the repo")),
		"subagent {\"sessionId\":\"parent-session:child-1\",\"sessionUpdate\":\"subagent_update\",\"state\":{\"state\":\"running\"},\"title\":\"explore the repo\"}",
		"tool_update {\"content\":[{\"sessionId\":\"parent-session:child-1\",\"type\":\"session\"}],\"sessionUpdate\":\"tool_call_update\",\"toolCallId\":\"call-1\"}",
	)
	if parentID, agentID, ok := tracker.isChild("parent-session:child-1"); !ok || parentID != testParentSessionID || agentID != "child-1" {
		t.Fatalf("isChild() = (%q, %q, %v), want (%q, %q, true)", parentID, agentID, ok, testParentSessionID, "child-1")
	}
}

func expectParentUpdates(t *testing.T, updates []subagentUpdate, want ...string) {
	t.Helper()
	if len(updates) != len(want) {
		got := make([]string, 0, len(updates))
		for _, u := range updates {
			got = append(got, u.sessionID+" "+subagentUpdateSummary(u.update))
		}
		t.Fatalf("updates = %v, want %v", got, want)
	}
	for i, u := range updates {
		if u.sessionID != testParentSessionID {
			t.Errorf("update %d session = %q, want %q", i, u.sessionID, testParentSessionID)
		}
		if got := subagentUpdateSummary(u.update); got != want[i] {
			t.Errorf("update %d = %s, want %s", i, got, want[i])
		}
	}
}

func TestDelegationTrackerWithoutSubagentsCapabilityOnlyShowsParentCall(t *testing.T) {
	t.Parallel()
	tracker := testTracker(clientCapabilities{})
	updates := runTracker(t, tracker,
		testAccepted("call-1", "batch-1", "child-1"),
		testStarted("call-1", "batch-1", "child-1", "task"),
		testAckFinish("batch-1", "child-1"),
		testComplete("child-1", "complete", 1200, "done"),
	)
	if len(updates) != 1 {
		t.Fatalf("updates = %d (%+v), want only the parent tool_call_update", len(updates), updates)
	}
	if updates[0].sessionID != testParentSessionID || updates[0].update.ToolCallUpdate == nil {
		t.Fatalf("update = %+v, want a parent tool_call_update", updates[0])
	}
	if status := updates[0].update.ToolCallUpdate.Status; status == nil || *status != sdk.ToolCallStatusCompleted {
		t.Fatalf("status = %v, want completed", status)
	}
	if _, _, ok := tracker.isChild("parent-session:child-1"); ok {
		t.Error("isChild() reported a child without the subagents capability")
	}
}

func TestDelegationTrackerSuppressesAsyncAckFinish(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name           string
		result         string
		admission      *tool.DelegationAdmission
		wantSuppressed bool
		wantSettlement bool
	}{
		{
			name:           "accepted running ack",
			result:         `{"output":"Sub-agent started.","status":"running","continuation":{"agent_id":"child-1"}}`,
			admission:      &tool.DelegationAdmission{Status: tool.DelegationAdmissionAccepted, BatchID: "batch-1", AgentID: "child-1"},
			wantSuppressed: true,
			wantSettlement: true,
		},
		{
			name:           "accepted queued ack",
			result:         `{"output":"Sub-agent queued.","status":"queued","continuation":{"agent_id":"child-1"}}`,
			admission:      &tool.DelegationAdmission{Status: tool.DelegationAdmissionAccepted, BatchID: "batch-1", AgentID: "child-1"},
			wantSuppressed: true,
			wantSettlement: true,
		},
		{
			name:      "rejected admission keeps failure",
			result:    `{"status":"rejected"}`,
			admission: &tool.DelegationAdmission{Status: tool.DelegationAdmissionRejected, BatchID: "batch-1"},
		},
		{
			name:      "no admission keeps failure",
			result:    `{"status":"running"}`,
			admission: nil,
		},
		{
			name:      "blocking result keeps its own outcome",
			result:    `{"output":"final","status":"complete"}`,
			admission: &tool.DelegationAdmission{Status: tool.DelegationAdmissionAccepted, BatchID: "batch-1", AgentID: "child-1"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			tracker := testTracker(clientCapabilities{})
			finished := output.NewToolCallFinishedEventWithAdmission(1, "sub_agent", "call-1", tt.result, nil, output.ToolPreview{}, tt.admission)
			if updates := tracker.Handle(finished); len(updates) != 0 {
				t.Fatalf("Handle(finish) = %+v, want nil", updates)
			}
			if got := tracker.suppressToolFinished("call-1"); got != tt.wantSuppressed {
				t.Fatalf("suppressToolFinished = %v, want %v", got, tt.wantSuppressed)
			}
			if !tt.wantSettlement {
				return
			}
			completed := runTracker(t, tracker, testComplete("child-1", "complete", 0, ""))
			if len(completed) != 1 {
				t.Fatalf("completion updates = %+v, want the parent completion", completed)
			}
			if tracker.suppressToolFinished("call-1") {
				t.Error("suppression outlived the delegation settlement")
			}
		})
	}
}

func TestDelegationTrackerAckAfterSettlementCompletesOnce(t *testing.T) {
	t.Parallel()
	tracker := testTracker(clientCapabilities{})
	runTracker(t, tracker, testAccepted("call-1", "batch-1", "child-1"),
		testComplete("child-1", "complete", 1000, "done"))
	updates := tracker.Handle(testAckFinish("batch-1", "child-1"))
	if len(updates) != 1 {
		t.Fatalf("updates = %+v, want the deferred parent completion only", updates)
	}
	update := updates[0].update.ToolCallUpdate
	if update == nil || update.Status == nil || *update.Status != sdk.ToolCallStatusCompleted {
		t.Fatalf("update = %+v, want a completed tool_call_update", updates[0].update)
	}
	if got := toolUpdateText(t, updates[0].update); got != "completed in 1s\n\ndone" {
		t.Fatalf("summary = %q, want the completion summary", got)
	}
	if !tracker.suppressToolFinished("call-1") {
		t.Fatal("suppressToolFinished() = false after a settled ack, want true so the ordinary ack does not overwrite the completion")
	}
	// The mark belongs to the ack event only: a later finish reusing the call id is not suppressed.
	tracker.Handle(output.NewToolCallFinishedEventWithAdmission(1, "sub_agent", "call-1", "limit reached",
		errors.New("limit reached"), output.ToolPreview{},
		&tool.DelegationAdmission{Status: tool.DelegationAdmissionRejected, BatchID: "batch-2", AgentID: "child-2"}))
	if tracker.suppressToolFinished("call-1") {
		t.Error("a later finish reusing call-1 inherited the ack suppression")
	}
}

func TestDelegationTrackerSettlesParentSummary(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name       string
		terminal   output.Event
		wantStatus sdk.ToolCallStatus
		wantText   string
	}{
		{
			name:       "complete",
			terminal:   testComplete("child-1", "complete", 1200, "found three files"),
			wantStatus: sdk.ToolCallStatusCompleted,
			wantText:   "completed in 1.2s\n\nfound three files",
		},
		{
			name:       "cancelled child",
			terminal:   testComplete("child-1", "cancelled", 0, ""),
			wantStatus: sdk.ToolCallStatusFailed,
			wantText:   "Cancelled by user",
		},
		{
			name:       "failed",
			terminal:   testFailed("batch-1", "child-1", 250, "child crashed"),
			wantStatus: sdk.ToolCallStatusFailed,
			wantText:   "failed in 250ms: child crashed",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			tracker := testTracker(clientCapabilities{})
			runTracker(t, tracker, testAccepted("call-1", "batch-1", "child-1"),
				testAckFinish("batch-1", "child-1"))
			updates := runTracker(t, tracker, tt.terminal)
			requireUpdateCount(t, updates)
			if len(updates) != 1 {
				t.Fatalf("updates = %+v, want the parent completion only", updates)
			}
			update := updates[0].update.ToolCallUpdate
			if update == nil {
				t.Fatalf("update = %+v, want a tool_call_update", updates[0].update)
			}
			if update.Status == nil || *update.Status != tt.wantStatus {
				t.Fatalf("status = %v, want %v", update.Status, tt.wantStatus)
			}
			if got := toolUpdateText(t, updates[0].update); got != tt.wantText {
				t.Fatalf("summary = %q, want %q", got, tt.wantText)
			}
			followUp := runTracker(t, tracker, tt.terminal)
			if len(followUp) != 0 {
				t.Fatalf("repeat terminal = %+v, want nil", followUp)
			}
		})
	}
}

func TestDelegationTrackerChildStateFollowsLifecycle(t *testing.T) {
	t.Parallel()
	tracker := testTracker(childCaps())
	runTracker(t, tracker, testAccepted("call-1", "batch-1", "child-1"),
		testStarted("call-1", "batch-1", "child-1", "task"),
		testAckFinish("batch-1", "child-1"))
	updates := runTracker(t, tracker, testComplete("child-1", "complete", 500, "done"))
	if len(updates) != 2 {
		t.Fatalf("updates = %+v, want child idle then parent completion", updates)
	}
	idle := updates[0].update.SubagentUpdate
	if idle == nil || idle.State == nil || idle.State.Idle == nil {
		t.Fatalf("first update = %+v, want an idle subagent_update", updates[0].update)
	}
	if updates[0].sessionID != testParentSessionID {
		t.Fatalf("child state update session = %q, want the parent", updates[0].sessionID)
	}
}

func TestDelegationTrackerQueuedChildAnnouncedOnce(t *testing.T) {
	t.Parallel()
	tracker := testTracker(childCaps())
	updates := runTracker(t, tracker,
		testAccepted("call-1", "batch-1", "child-1"),
		testQueued("call-1", "batch-1", "child-1", "queued task"),
		testQueued("call-1", "batch-1", "child-1", "queued task"),
		testStarted("call-1", "batch-1", "child-1", "queued task"),
	)
	if len(updates) != 3 {
		t.Fatalf("updates = %+v, want queued announce, running announce and session content", updates)
	}
	if got := subagentUpdateSummary(updates[0].update); !strings.Contains(got, "queued task") || strings.Contains(got, "\"state\"") {
		t.Fatalf("queued announce = %s, want title with no state", got)
	}
	if got := subagentUpdateSummary(updates[1].update); !strings.Contains(got, "\"state\":\"running\"") {
		t.Fatalf("running announce = %s, want state running", got)
	}
}

func TestDelegationTrackerFollowUpReusesAgentChildSession(t *testing.T) {
	t.Parallel()
	tracker := testTracker(childCaps())
	runTracker(t, tracker,
		testAccepted("call-1", "batch-1", "child-7"),
		testStarted("call-1", "batch-1", "child-7", "first"),
		testAckFinish("batch-1", "child-7"),
		testComplete("child-7", "complete", 0, "one"),
	)
	updates := runTracker(t, tracker,
		testAccepted("call-2", "batch-2", "child-7"),
		testStarted("call-2", "batch-2", "child-7", "second"),
	)
	if len(updates) != 2 {
		t.Fatalf("updates = %+v, want running announce and a new parent session reference", updates)
	}
	if got := subagentUpdateSummary(updates[0].update); !strings.Contains(got, "parent-session:child-7") {
		t.Fatalf("follow-up announce = %s, want the original child session id", got)
	}
	if got := subagentUpdateSummary(updates[1].update); !strings.Contains(got, `"toolCallId":"call-2"`) {
		t.Fatalf("follow-up session content = %s, want it on the new parent call", got)
	}
	if _, agentID, ok := tracker.isChild("parent-session:child-7"); !ok || agentID != "child-7" {
		t.Fatalf("isChild() = (%q, %v), want child-7", agentID, ok)
	}
}

func TestDelegationTrackerGroupsResultsByBatch(t *testing.T) {
	t.Parallel()
	tracker := testTracker(clientCapabilities{})
	runTracker(t, tracker,
		testAccepted("call-1", "batch-1", "child-1"),
		testAckFinish("batch-1", "child-1"),
		testAccepted("call-1", "batch-2", "child-2"),
		testAckFinish("batch-2", "child-2"),
	)
	updates := runTracker(t, tracker, output.NewSubAgentsDeliveredEvent([]output.DeliveredSubAgent{
		{AgentID: "child-1", Status: "complete", ParentCallID: "call-1", BatchID: "batch-1", DurationMs: 1000},
		{AgentID: "child-2", Status: "failed", ParentCallID: "call-1", BatchID: "batch-2", DurationMs: 2000},
	}))
	if len(updates) != 2 {
		t.Fatalf("updates = %+v, want one completion per batch occurrence", updates)
	}
	if status := updates[0].update.ToolCallUpdate.Status; status == nil || *status != sdk.ToolCallStatusCompleted {
		t.Fatalf("batch-1 status = %v, want completed", status)
	}
	if status := updates[1].update.ToolCallUpdate.Status; status == nil || *status != sdk.ToolCallStatusFailed {
		t.Fatalf("batch-2 status = %v, want failed", status)
	}
	if got := toolUpdateText(t, updates[0].update); !strings.Contains(got, "completed in 1s") {
		t.Fatalf("batch-1 summary = %q, want a completion summary", got)
	}
}

func TestDelegationTrackerDeliveredResultSettlesWithoutTerminalEvent(t *testing.T) {
	t.Parallel()
	tracker := testTracker(clientCapabilities{})
	runTracker(t, tracker,
		testAccepted("call-1", "batch-1", "child-1"),
		testAckFinish("batch-1", "child-1"),
	)
	updates := runTracker(t, tracker, output.NewSubAgentsDeliveredEvent([]output.DeliveredSubAgent{
		{AgentID: "child-1", Status: "cancelled", ParentCallID: "call-1", BatchID: "batch-1"},
	}))
	if len(updates) != 1 {
		t.Fatalf("updates = %+v, want one parent completion", updates)
	}
	if got := toolUpdateText(t, updates[0].update); got != "Cancelled by user" {
		t.Fatalf("summary = %q, want the cancellation summary", got)
	}
}

func TestDelegationTrackerUserCancelReportsCancelledSummary(t *testing.T) {
	t.Parallel()
	tracker := testTracker(childCaps())
	runTracker(t, tracker,
		testAccepted("call-1", "batch-1", "child-1"),
		testStarted("call-1", "batch-1", "child-1", "task"),
		testAckFinish("batch-1", "child-1"),
	)
	action, ok := tracker.cancelChild("parent-session:child-1")
	if !ok || action.AgentID != "child-1" {
		t.Fatalf("cancelChild() = (%+v, %v), want a child-1 cancel", action, ok)
	}
	updates := runTracker(t, tracker, testFailed("batch-1", "child-1", 0, "context canceled"))
	if len(updates) != 2 {
		t.Fatalf("updates = %+v, want child idle and parent completion", updates)
	}
	parent := updates[1].update.ToolCallUpdate
	if parent == nil || parent.Status == nil || *parent.Status != sdk.ToolCallStatusFailed {
		t.Fatalf("parent completion = %+v, want a failed tool_call_update", parent)
	}
	if got := toolUpdateText(t, updates[1].update); got != "Cancelled by user" {
		t.Fatalf("summary = %q, want %q", got, cancelledDelegationSummary)
	}
}

func TestDelegationTrackerChildQueries(t *testing.T) {
	t.Parallel()
	tracker := testTracker(childCaps())
	runTracker(t, tracker,
		testAccepted("call-1", "batch-1", "child-1"),
		testStarted("call-1", "batch-1", "child-1", "task"),
	)
	if parentID, agentID, ok := tracker.isChild("parent-session:child-1"); !ok || parentID != testParentSessionID || agentID != "child-1" {
		t.Fatalf("isChild() = (%q, %q, %v), want parent-session/child-1", parentID, agentID, ok)
	}
	if _, _, ok := tracker.isChild("other:child-1"); ok {
		t.Error("isChild() accepted an unknown child session id")
	}
	if _, _, ok := tracker.isChild(testParentSessionID); ok {
		t.Error("isChild() matched the parent session id")
	}
	err := tracker.childPromptError("parent-session:child-1")
	if err == nil {
		t.Fatal("childPromptError() = nil, want a -32600 error")
	}
	var requestErr *sdk.RequestError
	if !errors.As(err, &requestErr) {
		t.Fatalf("childPromptError() = %T, want *sdk.RequestError", err)
	}
	if requestErr.Code != -32600 {
		t.Fatalf("error code = %d, want -32600", requestErr.Code)
	}
	data, _ := json.Marshal(requestErr.Data)
	if !strings.Contains(string(data), testParentSessionID) {
		t.Fatalf("error data = %s, want the parent session id", data)
	}
	if err := tracker.childPromptError(testParentSessionID); err != nil {
		t.Fatalf("childPromptError(parent) = %v, want nil", err)
	}
}

func TestDelegationTrackerSummaryBounds(t *testing.T) {
	t.Parallel()
	tracker := testTracker(clientCapabilities{})
	long := strings.Repeat("x", delegationSummaryPreviewRunes+50)
	runTracker(t, tracker, testAccepted("call-1", "batch-1", "child-1"),
		testAckFinish("batch-1", "child-1"))
	updates := runTracker(t, tracker, testComplete("child-1", "complete", 0, long))
	requireUpdateCount(t, updates)
	got := toolUpdateText(t, updates[0].update)
	if len(got) > maxToolResultBytes {
		t.Fatalf("summary = %d bytes, want at most %d", len(got), maxToolResultBytes)
	}
	if !strings.HasSuffix(strings.TrimSpace(got), delegationSummaryTruncatedNote) {
		t.Fatalf("summary tail = %q, want the truncation note", got[max(0, len(got)-20):])
	}
}

func TestDelegationTrackerSummaryFormatting(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name     string
		status   string
		duration int64
		output   string
		want     string
	}{
		{name: "complete with duration and output", status: "complete", duration: 1500, output: "done", want: "completed in 1.5s\n\ndone"},
		{name: "no duration", status: "partial", output: "partial text", want: "partial\n\npartial text"},
		{name: "sub-second duration", status: "complete", duration: 250, output: "", want: "completed in 250ms"},
		{name: "empty output", status: "complete", duration: 0, output: "  ", want: "completed"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got := delegationCompletionSummary(tt.status, tt.duration, tt.output); got != tt.want {
				t.Fatalf("delegationCompletionSummary() = %q, want %q", got, tt.want)
			}
		})
	}
	if got := delegationFailureSummary("boom", 0); got != "failed: boom" {
		t.Fatalf("delegationFailureSummary() = %q, want %q", got, "failed: boom")
	}
	if got := delegationFailureSummary("", 100); got != "failed in 100ms" {
		t.Fatalf("delegationFailureSummary() = %q, want %q", got, "failed in 100ms")
	}
	if got := formatDelegationDuration(0); got != "" {
		t.Fatalf("formatDelegationDuration(0) = %q, want empty", got)
	}
	if got := formatDelegationDuration(int64(time.Second / time.Millisecond)); got != "1s" {
		t.Fatalf("formatDelegationDuration(1s) = %q, want 1s", got)
	}
}

func TestDelegationTrackerIgnoresUnrelatedEvents(t *testing.T) {
	t.Parallel()
	tracker := testTracker(childCaps())
	for _, event := range []output.Event{
		output.NewAssistantChunkEventWithSource(1, "hello", output.ChunkSourceAssistant),
		output.NewUserInputEvent("hi", "acp", nil),
		{Type: "unrelated_event"},
	} {
		if updates := tracker.Handle(event); len(updates) != 0 {
			t.Errorf("Handle(%s) = %+v, want nil", event.Type, updates)
		}
	}
}
