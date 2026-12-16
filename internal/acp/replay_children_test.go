package acp

import (
	"testing"

	sdk "github.com/caelis-labs/acp-go-sdk"

	"github.com/luispabon/steiner/internal/agent"
	"github.com/luispabon/steiner/internal/tool"
)

const (
	childTestThread = "thread-1"
	childTestChild  = childTestThread + ":code-1"
	childTestAck    = `{"ok":true,"result":{"status":"running"}}`
)

func childCallArgs() map[string]any {
	return map[string]any{"objective": "do work"}
}

// childOutputs returns an output ledger with one record for child code-1.
func childOutputs(record agent.SubAgentOutput) *agent.SubAgentOutputLedger {
	record.AgentID = "code-1"
	record.AgentType = "code"
	record.BatchID = "batch-1"
	return &agent.SubAgentOutputLedger{Version: agent.SubAgentOutputLedgerVersion, Records: []agent.SubAgentOutput{record}}
}

// delegateTranscript is one sub_agent call that started child code-1, followed
// by the delivery message for completions when any are given.
func delegateTranscript(t *testing.T, completions ...agent.SubAgentCompletion) []agent.Message {
	t.Helper()
	messages := []agent.Message{
		{Role: agent.MessageRoleAssistant, ToolCalls: []agent.ToolCall{{ID: "call-1", Name: "sub_agent", Arguments: childCallArgs()}}},
		{
			Role:                agent.MessageRoleTool,
			ToolCallID:          "call-1",
			Name:                "sub_agent",
			Content:             childTestAck,
			DelegationAdmission: &tool.DelegationAdmission{Status: tool.DelegationAdmissionAccepted, AgentID: "code-1", BatchID: "batch-1"},
		},
	}
	if len(completions) > 0 {
		messages = append(messages, replayDeliveryMessage(t, agent.DeliveryParts{Completions: completions}))
	}
	return messages
}

func noticeUpdates(notices []replayNotice) []sdk.SessionUpdate {
	updates := make([]sdk.SessionUpdate, 0, len(notices))
	for _, notice := range notices {
		updates = append(updates, notice.update)
	}
	return updates
}

// assertReplayNotices compares updates and their target sessions in order.
func assertReplayNotices(t *testing.T, got, want []replayNotice) {
	t.Helper()
	assertSessionUpdates(t, noticeUpdates(got), noticeUpdates(want))
	for i := range want {
		if got[i].sessionID != want[i].sessionID {
			t.Errorf("notice %d session = %q, want %q", i, got[i].sessionID, want[i].sessionID)
		}
	}
	assertNoRawEnvelopes(t, noticeUpdates(got))
}

func TestReplayDelegationOutcomes(t *testing.T) {
	t.Parallel()
	completed := replayCompletion("code-1", "ok", "call-1", `{"output":"finished","status":"ok"}`)
	completedOutputs := childOutputs(agent.SubAgentOutput{Status: agent.SubAgentOutputComplete, Objective: "do work", Output: "finished"})
	tests := []struct {
		name        string
		messages    []agent.Message
		ledger      []agent.SubAgentLedgerEntry
		outputs     *agent.SubAgentOutputLedger
		wantResult  string
		wantError   string
		childTitle  string
		childFailed bool
		childOutput string
	}{
		{
			name:        "completed",
			messages:    delegateTranscript(t, completed),
			outputs:     completedOutputs,
			wantResult:  "completed\n\nfinished",
			childTitle:  "do work",
			childOutput: "finished",
		},
		{
			name:        "completed with ledger entry already delivered",
			messages:    delegateTranscript(t, completed),
			ledger:      []agent.SubAgentLedgerEntry{{AgentID: "code-1", ParentCallID: "call-1", BatchID: "batch-1"}},
			outputs:     completedOutputs,
			wantResult:  "completed\n\nfinished",
			childTitle:  "do work",
			childOutput: "finished",
		},
		{
			name:        "failed",
			messages:    delegateTranscript(t, replayCompletion("code-1", "failed", "call-1", `{"output":"","status":"failed","reason":"tests failed"}`)),
			outputs:     childOutputs(agent.SubAgentOutput{Status: "failed", Objective: "do work"}),
			wantError:   "failed\n\ntests failed",
			childTitle:  "do work",
			childFailed: true,
		},
		{
			name:        "cancelled",
			messages:    delegateTranscript(t, replayCompletion("code-1", "cancelled", "call-1", `{"output":"","status":"cancelled"}`)),
			outputs:     childOutputs(agent.SubAgentOutput{Status: "cancelled", Objective: "do work"}),
			wantError:   "Cancelled by user",
			childTitle:  "do work",
			childFailed: true,
		},
		{
			name:        "lost",
			messages:    delegateTranscript(t),
			ledger:      []agent.SubAgentLedgerEntry{{AgentID: "code-1", AgentType: "code", ParentCallID: "call-1", BatchID: "batch-1"}},
			wantError:   "failed: Lost when the session was reloaded",
			childTitle:  "Sub-agent code-1",
			childFailed: true,
		},
	}
	modes := []struct {
		name string
		caps clientCapabilities
	}{
		{name: "without subagents", caps: clientCapabilities{}},
		{name: "with subagents", caps: clientCapabilities{subagents: true}},
	}
	for _, tt := range tests {
		for _, mode := range modes {
			t.Run(tt.name+" "+mode.name, func(t *testing.T) {
				t.Parallel()
				start := sdk.ToolCallStatusCompleted
				if tt.wantError != "" {
					start = sdk.ToolCallStatusFailed
				}
				want := []replayNotice{
					{childTestThread, wantToolStart(t, "call-1", "sub_agent", childCallArgs(), start)},
					{childTestThread, wantToolFinish(t, "call-1", "sub_agent", tt.wantResult, tt.wantError)},
				}
				if mode.caps.subagents {
					want = append(want, replayNotice{childTestThread, subagentSessionUpdate(childTestChild, tt.childTitle, idleStateUpdate(tt.childFailed))})
					if tt.childOutput != "" {
						want = append(want, replayNotice{childTestChild, sdk.UpdateAgentMessageText(tt.childOutput)})
					}
				}
				got := collectReplayNotices(t, replayOptions{
					messages:  tt.messages,
					ledger:    tt.ledger,
					outputs:   tt.outputs,
					caps:      mode.caps,
					sessionID: childTestThread,
				})
				assertReplayNotices(t, got, want)
			})
		}
	}
}

func TestReplayDelegationFollowUpReusesChild(t *testing.T) {
	t.Parallel()
	first := replayCompletion("code-1", "ok", "call-1", `{"output":"first","status":"ok"}`)
	second := replayCompletion("code-1", "ok", "call-2", `{"output":"second","status":"ok"}`)
	second.BatchID = "batch-2"
	admission := func(batchID string) *tool.DelegationAdmission {
		return &tool.DelegationAdmission{Status: tool.DelegationAdmissionAccepted, AgentID: "code-1", BatchID: batchID}
	}
	messages := []agent.Message{
		{Role: agent.MessageRoleAssistant, ToolCalls: []agent.ToolCall{{ID: "call-1", Name: "sub_agent", Arguments: map[string]any{"objective": "one"}}}},
		{Role: agent.MessageRoleTool, ToolCallID: "call-1", Name: "sub_agent", Content: childTestAck, DelegationAdmission: admission("batch-1")},
		replayDeliveryMessage(t, agent.DeliveryParts{Completions: []agent.SubAgentCompletion{first}}),
		{Role: agent.MessageRoleAssistant, ToolCalls: []agent.ToolCall{{ID: "call-2", Name: "sub_agent", Arguments: map[string]any{"objective": "two"}}}},
		{Role: agent.MessageRoleTool, ToolCallID: "call-2", Name: "sub_agent", Content: childTestAck, DelegationAdmission: admission("batch-2")},
		replayDeliveryMessage(t, agent.DeliveryParts{Completions: []agent.SubAgentCompletion{second}}),
	}
	outputs := childOutputs(agent.SubAgentOutput{Status: agent.SubAgentOutputComplete, Objective: "two", Output: "second"})
	got := collectReplayNotices(t, replayOptions{
		messages:  messages,
		outputs:   outputs,
		caps:      clientCapabilities{subagents: true},
		sessionID: childTestThread,
	})
	want := []replayNotice{
		{childTestThread, wantToolStart(t, "call-1", "sub_agent", map[string]any{"objective": "one"}, sdk.ToolCallStatusCompleted)},
		{childTestThread, wantToolFinish(t, "call-1", "sub_agent", "completed\n\nfirst", "")},
		{childTestThread, wantToolStart(t, "call-2", "sub_agent", map[string]any{"objective": "two"}, sdk.ToolCallStatusCompleted)},
		{childTestThread, wantToolFinish(t, "call-2", "sub_agent", "completed\n\nsecond", "")},
		{childTestThread, subagentSessionUpdate(childTestChild, "two", idleStateUpdate(false))},
		{childTestChild, sdk.UpdateAgentMessageText("second")},
	}
	assertReplayNotices(t, got, want)
}

// followUpTranscript starts child code-1 with call-1, follows it up with call-2,
// and delivers the second result with the given envelope call ID. The first
// result is never delivered.
func followUpTranscript(t *testing.T, deliveredCallID string) []agent.Message {
	t.Helper()
	second := replayCompletion("code-1", "ok", deliveredCallID, `{"output":"second","status":"ok"}`)
	second.BatchID = "batch-2"
	admission := func(batchID string) *tool.DelegationAdmission {
		return &tool.DelegationAdmission{Status: tool.DelegationAdmissionAccepted, AgentID: "code-1", BatchID: batchID}
	}
	return []agent.Message{
		{Role: agent.MessageRoleAssistant, ToolCalls: []agent.ToolCall{{ID: "call-1", Name: "sub_agent", Arguments: map[string]any{"objective": "one"}}}},
		{Role: agent.MessageRoleTool, ToolCallID: "call-1", Name: "sub_agent", Content: childTestAck, DelegationAdmission: admission("batch-1")},
		{Role: agent.MessageRoleAssistant, ToolCalls: []agent.ToolCall{{ID: "call-2", Name: "follow_up", Arguments: map[string]any{"objective": "two"}}}},
		{Role: agent.MessageRoleTool, ToolCallID: "call-2", Name: "follow_up", Content: childTestAck, DelegationAdmission: admission("batch-2")},
		replayDeliveryMessage(t, agent.DeliveryParts{Completions: []agent.SubAgentCompletion{second}}),
	}
}

// TestReplayDelegationFollowUpBindsByCallID checks that a delivered follow_up
// result binds to its own call by call_id, and that an earlier call it skips
// replays as lost. An empty call_id (legacy envelope) binds the earliest call.
func TestReplayDelegationFollowUpBindsByCallID(t *testing.T) {
	t.Parallel()
	oneArgs := map[string]any{"objective": "one"}
	twoArgs := map[string]any{"objective": "two"}
	tests := []struct {
		name          string
		deliveredCall string
		want          []sdk.SessionUpdate
	}{
		{
			name:          "call ID binds the follow_up and loses the first call",
			deliveredCall: "call-2",
			want: []sdk.SessionUpdate{
				wantToolStart(t, "call-1", "sub_agent", oneArgs, sdk.ToolCallStatusFailed),
				wantToolFinish(t, "call-1", "sub_agent", "", "failed: Lost when the session was reloaded"),
				wantToolStart(t, "call-2", "follow_up", twoArgs, sdk.ToolCallStatusCompleted),
				wantToolFinish(t, "call-2", "follow_up", "completed\n\nsecond", ""),
			},
		},
		{
			name:          "empty call ID falls back to the earliest call",
			deliveredCall: "",
			want: []sdk.SessionUpdate{
				wantToolStart(t, "call-1", "sub_agent", oneArgs, sdk.ToolCallStatusCompleted),
				wantToolFinish(t, "call-1", "sub_agent", "completed\n\nsecond", ""),
				wantToolStart(t, "call-2", "follow_up", twoArgs, sdk.ToolCallStatusCompleted),
				wantToolFinish(t, "call-2", "follow_up", childTestAck, ""),
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got := collectReplayUpdates(t, replayOptions{messages: followUpTranscript(t, tt.deliveredCall)})
			assertSessionUpdates(t, got, tt.want)
			assertNoRawEnvelopes(t, got)
		})
	}
}
