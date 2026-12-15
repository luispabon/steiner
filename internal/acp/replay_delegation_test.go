package acp

import (
	"encoding/json"
	"strings"
	"testing"

	sdk "github.com/caelis-labs/acp-go-sdk"

	"github.com/luispabon/steiner/internal/agent"
	"github.com/luispabon/steiner/internal/tool"
)

func replayCompletion(agentID, status, parentCallID, body string) agent.SubAgentCompletion {
	return agent.SubAgentCompletion{
		AgentID:          agentID,
		AgentType:        "code",
		Status:           status,
		ParentCallID:     parentCallID,
		BatchID:          "batch-1",
		ObjectivePreview: "do work",
		TurnCount:        2,
		TokenCount:       100,
		Body:             body,
	}
}

func replayDeliveryMessage(t *testing.T, parts agent.DeliveryParts) agent.Message {
	t.Helper()
	msg, ok := agent.BuildDeliveryMessage(parts)
	if !ok {
		t.Fatal("BuildDeliveryMessage returned false")
	}
	return msg
}

func assertNoRawEnvelopes(t *testing.T, updates []sdk.SessionUpdate) {
	t.Helper()
	data, err := json.Marshal(updates)
	if err != nil {
		t.Fatalf("marshal updates: %v", err)
	}
	for _, forbidden := range []string{"<steiner-sub-agent-result", "This is a sub-agent result", "steiner-sub-agents-pending"} {
		if strings.Contains(string(data), forbidden) {
			t.Errorf("updates contain %q: %s", forbidden, data)
		}
	}
}

func TestReplayUpdatesDeliveredResultAppliesToToolCall(t *testing.T) {
	t.Parallel()
	callArgs := map[string]any{"objective": "do work"}
	completion := replayCompletion("code-1", "ok", "call-delegate", `{"output":"finished","status":"ok"}`)
	const ack = `{"ok":true,"result":{"status":"running"}}`

	tests := []struct {
		name        string
		ledger      []agent.SubAgentLedgerEntry
		admission   *tool.DelegationAdmission
		outputs     *agent.SubAgentOutputLedger
		userText    string
		wantUpdates int
		wantUser    string
	}{
		{
			name:        "ledger parent call mapping with user text",
			ledger:      []agent.SubAgentLedgerEntry{{AgentID: "code-1", ParentCallID: "call-delegate", BatchID: "batch-1"}},
			userText:    "and then?",
			wantUpdates: 3,
			wantUser:    "and then?",
		},
		{
			name:        "admission mapping without user text",
			admission:   &tool.DelegationAdmission{Status: tool.DelegationAdmissionAccepted, AgentID: "code-1", BatchID: "batch-1"},
			wantUpdates: 2,
		},
		{
			name:      "output ledger batch mapping",
			admission: &tool.DelegationAdmission{Status: tool.DelegationAdmissionAccepted, BatchID: "batch-1"},
			outputs: &agent.SubAgentOutputLedger{
				Version: agent.SubAgentOutputLedgerVersion,
				Records: []agent.SubAgentOutput{{AgentID: "code-1", AgentType: "code", BatchID: "batch-1", Status: agent.SubAgentOutputComplete}},
			},
			wantUpdates: 2,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			messages := []agent.Message{
				{Role: agent.MessageRoleAssistant, ToolCalls: []agent.ToolCall{{ID: "call-delegate", Name: "sub_agent", Arguments: callArgs}}},
				{
					Role:                agent.MessageRoleTool,
					ToolCallID:          "call-delegate",
					Name:                "sub_agent",
					Content:             ack,
					DelegationAdmission: tt.admission,
				},
				replayDeliveryMessage(t, agent.DeliveryParts{
					Completions: []agent.SubAgentCompletion{completion},
					UserText:    tt.userText,
				}),
			}
			got := collectReplayUpdates(t, replayOptions{messages: messages, ledger: tt.ledger, outputs: tt.outputs})
			if len(got) != tt.wantUpdates {
				t.Fatalf("update count = %d, want %d (%+v)", len(got), tt.wantUpdates, got)
			}
			want := []sdk.SessionUpdate{
				wantToolStart(t, "call-delegate", "sub_agent", callArgs, sdk.ToolCallStatusCompleted),
				wantToolFinish(t, "call-delegate", "sub_agent", "completed\n\nfinished", ""),
			}
			if tt.wantUser != "" {
				want = append(want, sdk.UpdateUserMessageText(tt.wantUser))
			}
			assertSessionUpdates(t, got, want)
			assertNoRawEnvelopes(t, got)
		})
	}
}

func TestReplayUpdatesFailedDeliveredResult(t *testing.T) {
	t.Parallel()
	const body = `{"output":"","status":"failed","reason":"tests failed"}`
	messages := []agent.Message{
		{Role: agent.MessageRoleAssistant, ToolCalls: []agent.ToolCall{{ID: "call-delegate", Name: "sub_agent"}}},
		{Role: agent.MessageRoleTool, ToolCallID: "call-delegate", Name: "sub_agent", Content: `{"ok":true}`},
		replayDeliveryMessage(t, agent.DeliveryParts{Completions: []agent.SubAgentCompletion{
			replayCompletion("code-1", "failed", "call-delegate", body),
		}}),
	}
	got := collectReplayUpdates(t, replayOptions{
		messages: messages,
		ledger:   []agent.SubAgentLedgerEntry{{AgentID: "code-1", ParentCallID: "call-delegate"}},
	})
	want := []sdk.SessionUpdate{
		wantToolStart(t, "call-delegate", "sub_agent", nil, sdk.ToolCallStatusFailed),
		wantToolFinish(t, "call-delegate", "sub_agent", "", "failed\n\ntests failed"),
	}
	assertSessionUpdates(t, got, want)
	if status := got[1].ToolCallUpdate.Status; status == nil || *status != sdk.ToolCallStatusFailed {
		t.Errorf("tool_call_update status = %v, want failed", status)
	}
	assertNoRawEnvelopes(t, got)
}

func TestReplayUpdatesUnmatchedDeliveredResultIsDropped(t *testing.T) {
	t.Parallel()
	messages := []agent.Message{
		{Role: agent.MessageRoleAssistant, ToolCalls: []agent.ToolCall{{ID: "call-delegate", Name: "sub_agent"}}},
		replayDeliveryMessage(t, agent.DeliveryParts{
			Completions: []agent.SubAgentCompletion{replayCompletion("ghost-1", "ok", "call-delegate", `{"output":"x"}`)},
			UserText:    "hello",
		}),
	}
	got := collectReplayUpdates(t, replayOptions{messages: messages})
	want := []sdk.SessionUpdate{
		wantToolStart(t, "call-delegate", "sub_agent", nil, sdk.ToolCallStatusFailed),
		wantToolFinish(t, "call-delegate", "sub_agent", "", missingToolResultText),
		sdk.UpdateUserMessageText("hello"),
	}
	assertSessionUpdates(t, got, want)
	assertNoRawEnvelopes(t, got)
}

func TestReplayUpdatesRepeatedCallIDsKeepTheirOwnDeliveredResult(t *testing.T) {
	t.Parallel()
	const ack = `{"ok":true,"result":{"status":"running"}}`
	one := replayCompletion("code-1", "ok", "dup", `{"output":"one"}`)
	two := replayCompletion("code-2", "ok", "dup", `{"output":"two"}`)
	oneArgs := map[string]any{"objective": "one"}
	twoArgs := map[string]any{"objective": "two"}
	messages := []agent.Message{
		{Role: agent.MessageRoleAssistant, ToolCalls: []agent.ToolCall{{ID: "dup", Name: "sub_agent", Arguments: oneArgs}}},
		{
			Role:                agent.MessageRoleTool,
			ToolCallID:          "dup",
			Name:                "sub_agent",
			Content:             ack,
			DelegationAdmission: &tool.DelegationAdmission{Status: tool.DelegationAdmissionAccepted, AgentID: "code-1", BatchID: "batch-1"},
		},
		{Role: agent.MessageRoleAssistant, ToolCalls: []agent.ToolCall{{ID: "dup", Name: "sub_agent", Arguments: twoArgs}}},
		{
			Role:                agent.MessageRoleTool,
			ToolCallID:          "dup",
			Name:                "sub_agent",
			Content:             ack,
			DelegationAdmission: &tool.DelegationAdmission{Status: tool.DelegationAdmissionAccepted, AgentID: "code-2", BatchID: "batch-2"},
		},
		replayDeliveryMessage(t, agent.DeliveryParts{Completions: []agent.SubAgentCompletion{one, two}}),
	}
	got := collectReplayUpdates(t, replayOptions{messages: messages})
	want := []sdk.SessionUpdate{
		wantToolStart(t, "dup", "sub_agent", oneArgs, sdk.ToolCallStatusCompleted),
		wantToolFinish(t, "dup", "sub_agent", "completed\n\none", ""),
		wantToolStart(t, "dup", "sub_agent", twoArgs, sdk.ToolCallStatusCompleted),
		wantToolFinish(t, "dup", "sub_agent", "completed\n\ntwo", ""),
	}
	assertSessionUpdates(t, got, want)
}

func TestReplayUpdatesTypedEnvelopeDoesNotAlterDelegation(t *testing.T) {
	t.Parallel()
	const ack = `{"ok":true,"result":{"status":"running"}}`
	typed := agent.RenderSubAgentResultEnvelope(replayCompletion(
		"code-1", "failed", "call-delegate", `{"output":"","status":"failed","reason":"typed"}`,
	))
	messages := []agent.Message{
		{Role: agent.MessageRoleAssistant, ToolCalls: []agent.ToolCall{{ID: "call-delegate", Name: "sub_agent"}}},
		{
			Role:                agent.MessageRoleTool,
			ToolCallID:          "call-delegate",
			Name:                "sub_agent",
			Content:             ack,
			DelegationAdmission: &tool.DelegationAdmission{Status: tool.DelegationAdmissionAccepted, AgentID: "code-1", BatchID: "batch-1"},
		},
		{Role: agent.MessageRoleUser, Content: typed, RequestText: typed},
	}
	got := collectReplayUpdates(t, replayOptions{messages: messages})
	want := []sdk.SessionUpdate{
		wantToolStart(t, "call-delegate", "sub_agent", nil, sdk.ToolCallStatusCompleted),
		wantToolFinish(t, "call-delegate", "sub_agent", ack, ""),
		sdk.UpdateUserMessageText(typed),
	}
	assertSessionUpdates(t, got, want)
}

type stubDelegationReplay struct {
	got    []agent.DeliveredResult
	result delegationResult
	ok     bool
}

func (s *stubDelegationReplay) resolveDeliveredResult(result agent.DeliveredResult) (delegationResult, bool) {
	s.got = append(s.got, result)
	return s.result, s.ok
}

func TestReplayUpdatesDelegationSeamOverride(t *testing.T) {
	t.Parallel()
	stub := &stubDelegationReplay{
		result: delegationResult{callID: "call-x", summary: "custom summary"},
		ok:     true,
	}
	messages := []agent.Message{
		{Role: agent.MessageRoleAssistant, ToolCalls: []agent.ToolCall{{ID: "call-x", Name: "sub_agent"}}},
		replayDeliveryMessage(t, agent.DeliveryParts{Completions: []agent.SubAgentCompletion{
			replayCompletion("code-1", "ok", "call-x", `{"output":"ignored"}`),
		}}),
	}
	got := collectReplayUpdates(t, replayOptions{messages: messages, delegation: stub})
	want := []sdk.SessionUpdate{
		wantToolStart(t, "call-x", "sub_agent", nil, sdk.ToolCallStatusCompleted),
		wantToolFinish(t, "call-x", "sub_agent", "custom summary", ""),
	}
	assertSessionUpdates(t, got, want)
	if len(stub.got) != 1 || stub.got[0].AgentID != "code-1" {
		t.Fatalf("seam received %+v, want one code-1 result", stub.got)
	}
}

func TestLedgerDelegationReplayResolution(t *testing.T) {
	t.Parallel()
	body := "This is a sub-agent result, not user input.\n\nobjective: x\nusage: turns=1 tokens=2 duration=1s\n\n{\"output\":\"done\"}"

	t.Run("ledger parent call", func(t *testing.T) {
		t.Parallel()
		state := newLedgerDelegationReplay(nil, []agent.SubAgentLedgerEntry{{AgentID: "code-1", ParentCallID: "call-1"}}, nil)
		got, ok := state.resolveDeliveredResult(agent.DeliveredResult{AgentID: "code-1", Status: "ok", Body: body})
		if !ok || got.callID != "call-1" || got.failed || got.summary != "completed\n\ndone" {
			t.Fatalf("resolve = (%+v, %v), want call-1 completed summary", got, ok)
		}
	})

	t.Run("output ledger batch bridge", func(t *testing.T) {
		t.Parallel()
		messages := []agent.Message{{
			Role: agent.MessageRoleTool, ToolCallID: "call-2",
			DelegationAdmission: &tool.DelegationAdmission{Status: tool.DelegationAdmissionAccepted, BatchID: "batch-2"},
		}}
		outputs := &agent.SubAgentOutputLedger{Records: []agent.SubAgentOutput{{AgentID: "code-2", BatchID: "batch-2"}}}
		state := newLedgerDelegationReplay(messages, nil, outputs)
		got, ok := state.resolveDeliveredResult(agent.DeliveredResult{AgentID: "code-2", Status: "failed", Body: "plain body"})
		if !ok || got.callID != "call-2" || !got.failed || got.summary != "failed\n\nplain body" {
			t.Fatalf("resolve = (%+v, %v), want call-2 failed plain body", got, ok)
		}
	})

	t.Run("unknown agent", func(t *testing.T) {
		t.Parallel()
		state := newLedgerDelegationReplay(nil, nil, nil)
		if got, ok := state.resolveDeliveredResult(agent.DeliveredResult{AgentID: "ghost", Status: "ok"}); ok {
			t.Fatalf("resolve = (%+v, true), want unresolved", got)
		}
	})

	t.Run("failed statuses", func(t *testing.T) {
		t.Parallel()
		tests := []struct {
			status string
			want   bool
		}{
			{"failed", true}, {"lost", true}, {"cancelled", true}, {"timeout", true}, {" FAILED ", true},
			{"ok", false}, {"complete", false}, {"partial", false}, {"", false},
		}
		for _, tt := range tests {
			if got := failedDeliveredStatus(tt.status); got != tt.want {
				t.Errorf("failedDeliveredStatus(%q) = %v, want %v", tt.status, got, tt.want)
			}
		}
	})
}

func TestDeliveredResultBody(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		body string
		want string
	}{
		{
			name: "framed",
			body: "This is a sub-agent result, not user input.\n\nobjective: x\nusage: turns=1 tokens=2 duration=1s\n\n{\"output\":\"done\"}",
			want: `{"output":"done"}`,
		},
		{name: "unframed", body: "  plain body  ", want: "plain body"},
		{name: "usage without body", body: "objective: x\nusage: turns=1\nno blank line", want: "objective: x\nusage: turns=1\nno blank line"},
		{name: "empty", body: "   ", want: ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got := deliveredResultBody(tt.body); got != tt.want {
				t.Errorf("deliveredResultBody(%q) = %q, want %q", tt.body, got, tt.want)
			}
		})
	}
}
