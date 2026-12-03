package delegation

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/luispabon/steiner/internal/agent"
	"github.com/luispabon/steiner/internal/output"
	"github.com/luispabon/steiner/internal/provider"
)

func TestFailedDelegateReason_IncludesError(t *testing.T) {
	t.Parallel()
	err := errors.New("deadline exceeded")
	reason := failedDelegateReason(err, nil, agent.RunState{}, 0)
	if !strings.Contains(reason, "delegation failed: deadline exceeded") {
		t.Fatalf("expected failure reason, got: %s", reason)
	}
}

func TestFailedDelegateReason_CountsToolActivity(t *testing.T) {
	t.Parallel()
	err := errors.New("deadline exceeded")
	state := agent.RunState{Conversation: []agent.Message{{Role: agent.MessageRoleAssistant, ToolCalls: []agent.ToolCall{{ID: "c0", Name: "read"}}}}}
	reason := failedDelegateReason(err, nil, state, 0)
	if !strings.Contains(reason, "activity before failure: 1 tool call(s)") {
		t.Errorf("expected tool activity count in reason, got: %s", reason)
	}
}

func TestFailedDelegateReason_CancellationSaysSessionPreserved(t *testing.T) {
	t.Parallel()
	reason := failedDelegateReason(context.Canceled, context.Canceled, agent.RunState{}, 0)
	if !strings.Contains(reason, "session is preserved") || !strings.Contains(reason, "follow_up") {
		t.Fatalf("expected preserved-session follow_up note, got: %s", reason)
	}
}

func TestCancelledDelegateReason_ZeroTurnsTellsParentSessionIsPreserved(t *testing.T) {
	t.Parallel()
	reason := cancelledDelegateReason(agent.RunState{StopReason: agent.StopReasonCancelled}, 0)
	if !strings.Contains(reason, "before this run did any work") {
		t.Errorf("expected a run-scoped no-work claim, got: %s", reason)
	}
	if !strings.Contains(reason, "session is preserved") || !strings.Contains(reason, "follow_up") {
		t.Fatalf("expected preserved-session follow_up note, got: %s", reason)
	}
}

// TestCancelledDelegateReason_CompactedActivityIsNotNoWork pins that compaction
// summarizing a run's messages cannot make its cancellation read as no work:
// the run-local turn count comes from RunState.TurnCount, not the conversation.
func TestCancelledDelegateReason_CompactedActivityIsNotNoWork(t *testing.T) {
	t.Parallel()
	state := agent.RunState{
		TurnCount:  5,
		StopReason: agent.StopReasonCancelled,
		Conversation: []agent.Message{
			{Role: agent.MessageRoleSummary, Content: "summary of turns 3-5"},
			{Role: agent.MessageRoleUser, Content: "inbox delivery"},
		},
	}
	reason := cancelledDelegateReason(state, 2)
	if strings.Contains(reason, "did any work") {
		t.Fatalf("reason claims no work after compacted turns: %s", reason)
	}
	if !strings.Contains(reason, "cancelled after 3 turns") {
		t.Errorf("reason = %q, want the run-local turn count 3", reason)
	}
	if !strings.Contains(reason, "no tool calls remain") || !strings.Contains(reason, "session is preserved") {
		t.Errorf("reason = %q, want the retained-conversation note and the resume notice", reason)
	}
}

func TestCancelledDelegateReason_UsesRunLocalTurnCount(t *testing.T) {
	t.Parallel()
	state := agent.RunState{
		TurnCount:  7,
		StopReason: agent.StopReasonCancelled,
		Conversation: []agent.Message{
			{Role: agent.MessageRoleAssistant, Content: "earlier answer", Turn: 5},
			{Role: agent.MessageRoleAssistant, ToolCalls: []agent.ToolCall{{ID: "c6", Name: "grep"}}, Turn: 6},
			{Role: agent.MessageRoleAssistant, ToolCalls: []agent.ToolCall{{ID: "c7", Name: "read"}}, Turn: 7},
		},
	}
	reason := cancelledDelegateReason(state, 5)
	if !strings.Contains(reason, "cancelled after 2 turns, 2 tool call(s)") {
		t.Errorf("reason = %q, want the run-local turn and tool counts", reason)
	}
	if strings.Contains(reason, "7 turns") {
		t.Errorf("reason = %q, want no cumulative turn count", reason)
	}
}

func TestCancelledDelegateReason_NamesLastToolWithoutArguments(t *testing.T) {
	t.Parallel()
	state := agent.RunState{
		TurnCount: 3, TokenCount: 1500, StopReason: agent.StopReasonCancelled,
		Conversation: []agent.Message{{Role: agent.MessageRoleAssistant, ToolCalls: []agent.ToolCall{{ID: "c0", Name: "glob", Arguments: map[string]any{"pattern": "**/*_test.go"}}}}},
	}
	reason := cancelledDelegateReason(state, 0)
	if !strings.Contains(reason, "last activity: glob;") || strings.Contains(reason, "**/*_test.go") || !strings.Contains(reason, "session is preserved") {
		t.Errorf("unexpected cancellation reason: %s", reason)
	}
}

func TestSpawnDelegateRunsChildOnceAtTurnLimit(t *testing.T) {
	t.Parallel()
	calls := 0
	state := agent.RunState{
		StopReason:   agent.StopReasonMaxTurns,
		TurnCount:    2,
		TokenCount:   17,
		Conversation: []agent.Message{{Role: agent.MessageRoleAssistant, ToolCalls: []agent.ToolCall{{Name: "read"}}}},
	}
	runner := &mockRunner{runFunc: func(_ context.Context, req agent.RunRequest) (agent.RunState, error) {
		calls++
		if req.Limits.MaxTurns != 2 {
			t.Errorf("MaxTurns = %d, want 2", req.Limits.MaxTurns)
		}
		return state, nil
	}}

	result, gotState, usage, err := SpawnDelegate(context.Background(), Spec{AgentID: "single-run", Limits: Limits{MaxTurns: 2}}, agent.RunRequest{Limits: agent.Limits{MaxTurns: 2}}, runner, nil, nil)
	if err != nil {
		t.Fatalf("SpawnDelegate error: %v", err)
	}
	if calls != 1 {
		t.Fatalf("runner calls = %d, want 1", calls)
	}
	if gotState.StopReason != agent.StopReasonMaxTurns || usage != tokenUsageOf(state) {
		t.Fatalf("state/usage = (%s, %+v), want max-turn state and %+v", gotState.StopReason, usage, tokenUsageOf(state))
	}
	if got := result.Value.(Result).TurnCount; got != state.TurnCount {
		t.Fatalf("result turns = %d, want %d", got, state.TurnCount)
	}
}

func TestTurnBudgetNoticeFunc(t *testing.T) {
	t.Parallel()
	got := turnBudgetNoticeFunc()(21, 30)
	for _, field := range []string{"21", "30", "9", "remaining"} {
		if !strings.Contains(got, field) {
			t.Errorf("turn budget notice %q does not express dynamic field %q", got, field)
		}
	}
}

func TestSpawnDelegate_SetsInitialTurnBudgetNotice(t *testing.T) {
	t.Parallel()
	var capturedReq agent.RunRequest
	runner := &mockRunner{runFunc: func(_ context.Context, req agent.RunRequest) (agent.RunState, error) {
		capturedReq = req
		return successRunState(), nil
	}}
	_, _, _, err := SpawnDelegate(context.Background(), Spec{AgentID: "initial-notice"}, agent.RunRequest{}, runner, nil, nil)
	if err != nil {
		t.Fatalf("SpawnDelegate error: %v", err)
	}
	if capturedReq.TurnBudgetNotice == nil {
		t.Fatal("expected TurnBudgetNotice to be set on the child run")
	}
	if got := capturedReq.TurnBudgetNotice(21, 30); !strings.Contains(got, "You have used 21 of 30 turns (9 remaining).") {
		t.Errorf("unexpected turn budget notice: %q", got)
	}
}

func TestSpawnDelegate_DoesNotEmitStartedEvent(t *testing.T) {
	t.Parallel()
	sink := &collectingSink{}
	runner := &mockRunner{runFunc: func(_ context.Context, _ agent.RunRequest) (agent.RunState, error) { return successRunState(), nil }}
	req := agent.RunRequest{ResolvedModel: provider.ResolvedModel{Alias: "inferx/deepseek-v4-flash"}}
	spec := Spec{AgentID: "child-callid", Task: "inspect", ParentCallID: "call_parent"}
	_, _, _, err := SpawnDelegate(context.Background(), spec, req, runner, sink, nil)
	if err != nil {
		t.Fatalf("SpawnDelegate error: %v", err)
	}
	for _, event := range sink.events {
		if event.Type == output.EventTypeDelegationStarted {
			t.Error("SpawnDelegate emitted a DelegationStarted event")
		}
	}
}

// TestFailedDelegateExecutionIgnoresEarlierRuns pins run-local attribution for
// a follow-up that fails before producing its own assistant message: the
// earlier answer and its tool activity must not be reported as this run's.
func TestFailedDelegateExecutionIgnoresEarlierRuns(t *testing.T) {
	t.Parallel()
	spec := Spec{AgentID: "child-follow-up", PriorTurnCount: 2}
	prior := []agent.Message{
		{Role: agent.MessageRoleUser, Content: "initial task"},
		{Role: agent.MessageRoleAssistant, Content: "first answer", Turn: 2, ToolCalls: []agent.ToolCall{{ID: "c0", Name: "read"}}},
	}

	t.Run("failed run reports no output", func(t *testing.T) {
		t.Parallel()
		state := agent.RunState{TurnCount: 2, StopReason: agent.StopReasonError, Conversation: prior}
		res := failedDelegateExecution(spec, state, TokenUsage{}, errors.New("boom"), nil, newTraceCollector(spec.AgentID, spec.Task), nil)
		result := res.Value.(Result)
		if result.Output != "" {
			t.Errorf("output = %q, want empty", result.Output)
		}
		if strings.Contains(result.Reason, "activity before failure") {
			t.Errorf("reason = %q, want no earlier run's tool activity", result.Reason)
		}
	})

	t.Run("cancelled run before activity is cancelled", func(t *testing.T) {
		t.Parallel()
		state := agent.RunState{TurnCount: 2, StopReason: agent.StopReasonCancelled, Conversation: prior}
		res := failedDelegateExecution(spec, state, TokenUsage{}, context.Canceled, context.Canceled, newTraceCollector(spec.AgentID, spec.Task), nil)
		result := res.Value.(Result)
		if result.Status != StatusCancelled {
			t.Errorf("status = %q, want %q", result.Status, StatusCancelled)
		}
		if result.Output != "" {
			t.Errorf("output = %q, want empty", result.Output)
		}
	})

	t.Run("cancelled after compacted turns stays partial", func(t *testing.T) {
		t.Parallel()
		state := agent.RunState{
			TurnCount:  4,
			StopReason: agent.StopReasonCancelled,
			Conversation: []agent.Message{
				{Role: agent.MessageRoleSummary, Content: "summary of turns 3-4"},
				{Role: agent.MessageRoleUser, Content: "inbox delivery"},
			},
		}
		result := failedDelegateExecution(spec, state, TokenUsage{}, context.Canceled, context.Canceled, newTraceCollector(spec.AgentID, spec.Task), nil).Value.(Result)
		if result.Status != StatusPartial || result.StopReason != "cancelled" {
			t.Fatalf("status/reason = %q/%q, want partial/cancelled", result.Status, result.StopReason)
		}
		if strings.Contains(result.Reason, "before any work") {
			t.Errorf("reason = %q, want no no-work claim after compacted turns", result.Reason)
		}
	})
}
