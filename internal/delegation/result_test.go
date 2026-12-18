package delegation

import (
	"context"
	"strings"
	"testing"

	"github.com/luispabon/steiner/internal/advisor"
	"github.com/luispabon/steiner/internal/agent"
)

func makeRunStateWithToolCall(turnCount, tokenCount int, stopReason agent.StopReason, toolName string, toolArgs map[string]any) agent.RunState {
	return agent.RunState{
		TurnCount:  turnCount,
		TokenCount: tokenCount,
		StopReason: stopReason,
		Conversation: []agent.Message{
			{Role: agent.MessageRoleAssistant, ToolCalls: []agent.ToolCall{{ID: "c0", Name: toolName, Arguments: toolArgs}}},
		},
	}
}

func makeRunState(turnCount, tokenCount int, stopReason agent.StopReason, lastAssistantMsg string) agent.RunState {
	state := agent.RunState{
		TurnCount:  turnCount,
		TokenCount: tokenCount,
		StopReason: stopReason,
	}
	if lastAssistantMsg != "" {
		state.Conversation = []agent.Message{
			{Role: agent.MessageRoleAssistant, Content: lastAssistantMsg},
		}
	}
	return state
}

func TestBuildResult(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name                 string
		agentID              string
		state                agent.RunState
		wantStatus           Status
		wantTurnCount        int
		wantTokenCount       int
		wantOutput           string
		wantStopReason       string
		wantSessionResumable bool
	}{
		{
			name:           "maps complete stop reason",
			agentID:        "agent-1",
			state:          makeRunState(5, 1000, agent.StopReasonComplete, "test output"),
			wantStatus:     StatusComplete,
			wantTurnCount:  5,
			wantTokenCount: 1000,
			wantOutput:     "test output",
			wantStopReason: "",
		},
		{
			name:           "maps error stop reason",
			agentID:        "agent-2",
			state:          makeRunState(2, 500, agent.StopReasonError, ""),
			wantStatus:     StatusFailed,
			wantTurnCount:  2,
			wantTokenCount: 500,
			wantOutput:     "",
			wantStopReason: "",
		},
		{
			name:                 "cancelled run with a completed turn maps to partial",
			agentID:              "agent-3",
			state:                makeRunState(1, 100, agent.StopReasonCancelled, ""),
			wantStatus:           StatusPartial,
			wantTurnCount:        1,
			wantTokenCount:       100,
			wantOutput:           "",
			wantStopReason:       "cancelled",
			wantSessionResumable: true,
		},
		{
			name:                 "cancelled with output maps to partial",
			agentID:              "agent-3b",
			state:                makeRunState(5, 2000, agent.StopReasonCancelled, "useful work"),
			wantStatus:           StatusPartial,
			wantTurnCount:        5,
			wantTokenCount:       2000,
			wantOutput:           "useful work",
			wantStopReason:       "cancelled",
			wantSessionResumable: true,
		},
		{
			name:                 "cancelled with tool calls but no text maps to partial",
			agentID:              "agent-3d",
			state:                makeRunStateWithToolCall(3, 1500, agent.StopReasonCancelled, "glob", map[string]any{"pattern": "**/*_test.go"}),
			wantStatus:           StatusPartial,
			wantTurnCount:        3,
			wantTokenCount:       1500,
			wantOutput:           "",
			wantStopReason:       "cancelled",
			wantSessionResumable: true,
		},
		{
			name:                 "cancelled zero turns maps to cancelled",
			agentID:              "agent-3c",
			state:                makeRunState(0, 0, agent.StopReasonCancelled, ""),
			wantStatus:           StatusCancelled,
			wantTurnCount:        0,
			wantTokenCount:       0,
			wantOutput:           "",
			wantStopReason:       "",
			wantSessionResumable: true,
		},
		{
			name:           "max_turns stop reason maps to partial",
			agentID:        "agent-4",
			state:          makeRunState(10, 5000, agent.StopReasonMaxTurns, "result"),
			wantStatus:     StatusPartial,
			wantTurnCount:  10,
			wantTokenCount: 5000,
			wantOutput:     "result",
			wantStopReason: "max_turns",
		},
		{
			name:           "max_tokens stop reason maps to partial",
			agentID:        "agent-5",
			state:          makeRunState(8, 100000, agent.StopReasonMaxTokens, "partial result"),
			wantStatus:     StatusPartial,
			wantTurnCount:  8,
			wantTokenCount: 100000,
			wantOutput:     "partial result",
			wantStopReason: "max_tokens",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := buildResultInternal(tt.agentID, tt.state, 0, nil, tokenUsageOf(tt.state))

			if got.AgentID != tt.agentID {
				t.Errorf("AgentID=%q, want %q", got.AgentID, tt.agentID)
			}
			if got.Status != tt.wantStatus {
				t.Errorf("Status=%q, want %q", got.Status, tt.wantStatus)
			}
			if got.TurnCount != tt.wantTurnCount {
				t.Errorf("TurnCount=%d, want %d", got.TurnCount, tt.wantTurnCount)
			}
			if got.TokenCount != tt.wantTokenCount {
				t.Errorf("TokenCount=%d, want %d", got.TokenCount, tt.wantTokenCount)
			}
			if got.Output != tt.wantOutput {
				t.Errorf("Output=%q, want %q", got.Output, tt.wantOutput)
			}
			if got.StopReason != tt.wantStopReason {
				t.Errorf("StopReason=%q, want %q", got.StopReason, tt.wantStopReason)
			}
			if got.SessionResumable != tt.wantSessionResumable {
				t.Errorf("SessionResumable=%v, want %v", got.SessionResumable, tt.wantSessionResumable)
			}
		})
	}
}

func TestBuildResultCarriesCacheTokens(t *testing.T) {
	t.Parallel()
	state := agent.RunState{
		TurnCount:         3,
		TokenCount:        1000,
		StopReason:        agent.StopReasonComplete,
		InputTokens:       200,
		CacheReadTokens:   750,
		CacheCreateTokens: 50,
		Conversation: []agent.Message{
			{Role: agent.MessageRoleAssistant, Content: "done"},
		},
	}

	got := buildResultInternal("agent-cache", state, 0, nil, tokenUsageOf(state))

	if got.InputTokens != 200 {
		t.Errorf("InputTokens=%d, want 200", got.InputTokens)
	}
	if got.CacheReadTokens != 750 {
		t.Errorf("CacheReadTokens=%d, want 750", got.CacheReadTokens)
	}
	if got.CacheCreateTokens != 50 {
		t.Errorf("CacheCreateTokens=%d, want 50", got.CacheCreateTokens)
	}
}

func TestCountAdvisorUsage(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name       string
		conv       []agent.Message
		wantUses   int
		wantDenied int
	}{
		{
			name:       "no advisor calls",
			conv:       []agent.Message{},
			wantUses:   0,
			wantDenied: 0,
		},
		{
			name: "one successful advisor call",
			conv: []agent.Message{
				{
					Role: agent.MessageRoleAssistant,
					ToolCalls: []agent.ToolCall{
						{ID: "c1", Name: "advisor", Arguments: map[string]any{"question": "test"}},
					},
				},
				{
					Role:    agent.MessageRoleTool,
					Name:    "advisor",
					Content: "advice",
				},
			},
			wantUses:   1,
			wantDenied: 0,
		},
		{
			name: "one denied advisor call",
			conv: []agent.Message{
				{
					Role: agent.MessageRoleAssistant,
					ToolCalls: []agent.ToolCall{
						{ID: "c1", Name: "advisor", Arguments: map[string]any{"question": "test"}},
					},
				},
				{
					Role:    agent.MessageRoleTool,
					Name:    "advisor",
					Content: "advisor budget exhausted for this session (1/1); proceed on your own judgment",
				},
			},
			wantUses:   0,
			wantDenied: 1,
		},
		{
			name: "one refused call while investigations pending",
			conv: []agent.Message{
				{
					Role: agent.MessageRoleAssistant,
					ToolCalls: []agent.ToolCall{
						{ID: "c1", Name: "advisor", Arguments: map[string]any{"question": "test"}},
					},
				},
				{
					Role:    agent.MessageRoleTool,
					Name:    "advisor",
					Content: advisor.PendingInvestigationsMessage([]string{"explore abc123"}),
				},
			},
			wantUses:   0,
			wantDenied: 0,
		},
		{
			name: "three calls, two denied (one successful, two denied)",
			conv: []agent.Message{
				{
					Role: agent.MessageRoleAssistant,
					ToolCalls: []agent.ToolCall{
						{ID: "c1", Name: "advisor", Arguments: map[string]any{"question": "q1"}},
					},
				},
				{
					Role:    agent.MessageRoleTool,
					Name:    "advisor",
					Content: "good advice",
				},
				{
					Role: agent.MessageRoleAssistant,
					ToolCalls: []agent.ToolCall{
						{ID: "c2", Name: "advisor", Arguments: map[string]any{"question": "q2"}},
					},
				},
				{
					Role:    agent.MessageRoleTool,
					Name:    "advisor",
					Content: "advisor budget exhausted for this session (1/1); proceed on your own judgment",
				},
				{
					Role: agent.MessageRoleAssistant,
					ToolCalls: []agent.ToolCall{
						{ID: "c3", Name: "advisor", Arguments: map[string]any{"question": "q3"}},
					},
				},
				{
					Role:    agent.MessageRoleTool,
					Name:    "advisor",
					Content: "advisor budget exhausted for this session (1/1); proceed on your own judgment",
				},
			},
			wantUses:   1,
			wantDenied: 2,
		},
		{
			name: "advisor call with other tools",
			conv: []agent.Message{
				{
					Role: agent.MessageRoleAssistant,
					ToolCalls: []agent.ToolCall{
						{ID: "c1", Name: "read", Arguments: map[string]any{"path": "file.go"}},
						{ID: "c2", Name: "advisor", Arguments: map[string]any{"question": "test"}},
					},
				},
				{
					Role:    agent.MessageRoleTool,
					Name:    "read",
					Content: "file content",
				},
				{
					Role:    agent.MessageRoleTool,
					Name:    "advisor",
					Content: "advice",
				},
			},
			wantUses:   1,
			wantDenied: 0,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			uses, denied := countAdvisorUsage(tt.conv)
			if uses != tt.wantUses {
				t.Errorf("uses=%d, want %d", uses, tt.wantUses)
			}
			if denied != tt.wantDenied {
				t.Errorf("denied=%d, want %d", denied, tt.wantDenied)
			}
		})
	}
}

func TestEffectiveAdvisorBudget(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name             string
		advisorAvailable bool
		budget           int
		wantBudget       int
	}{
		{
			name:             "advisor unavailable, zero budget",
			advisorAvailable: false,
			budget:           0,
			wantBudget:       0,
		},
		{
			name:             "advisor available with default budget of 1",
			advisorAvailable: true,
			budget:           1,
			wantBudget:       1,
		},
		{
			name:             "advisor available with custom budget of 3",
			advisorAvailable: true,
			budget:           3,
			wantBudget:       3,
		},
		{
			name:             "advisor available but budget is zero (treated as unavailable)",
			advisorAvailable: true,
			budget:           0,
			wantBudget:       0,
		},
		{
			name:             "advisor unavailable, non-zero budget",
			advisorAvailable: false,
			budget:           5,
			wantBudget:       0,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := effectiveAdvisorBudget(tt.advisorAvailable, tt.budget)
			if got != tt.wantBudget {
				t.Errorf("effectiveAdvisorBudget=%d, want %d", got, tt.wantBudget)
			}
		})
	}
}

func TestAppendAdvisorSummaryLine(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name               string
		output             string
		uses               int
		denied             int
		wantOutputContains string
		wantUnchanged      bool
	}{
		{
			name:          "no advisor activity leaves output unchanged",
			output:        "output",
			uses:          0,
			denied:        0,
			wantUnchanged: true,
		},
		{
			name:               "uses only",
			output:             "output",
			uses:               1,
			denied:             0,
			wantOutputContains: "advisor: 1 used, 0 denied",
		},
		{
			name:               "uses and denied, budget exhausted",
			output:             "output",
			uses:               2,
			denied:             1,
			wantOutputContains: "advisor: 2 used, 1 denied (budget exhausted)",
		},
		{
			name:               "empty output, denied only",
			output:             "",
			uses:               0,
			denied:             1,
			wantOutputContains: "advisor: 0 used, 1 denied (budget exhausted)",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := appendAdvisorSummaryLine(tt.output, tt.uses, tt.denied)
			if tt.wantUnchanged {
				if got != tt.output {
					t.Errorf("got %q, want unchanged %q", got, tt.output)
				}
				return
			}
			if !strings.Contains(got, tt.wantOutputContains) {
				t.Errorf("Output %q does not contain %q", got, tt.wantOutputContains)
			}
		})
	}
}

func TestProviderRelativeWorktreePath(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name         string
		projectRoot  string
		worktreePath string
		wantPath     string
		wantOmitted  bool
	}{
		{
			name:         "empty project root yields omitted",
			projectRoot:  "",
			worktreePath: "/home/x/proj/.steiner/worktrees/abc/main/agent-1",
			wantOmitted:  true,
		},
		{
			name:         "empty worktree path yields omitted",
			projectRoot:  "/home/x/proj",
			worktreePath: "",
			wantOmitted:  true,
		},
		{
			name:         "worktree outside root yields omitted",
			projectRoot:  "/home/x/proj",
			worktreePath: "/etc/passwd",
			wantOmitted:  true,
		},
		{
			name:         "worktree not under .steiner/worktrees yields omitted",
			projectRoot:  "/home/x/proj",
			worktreePath: "/home/x/proj/other/path",
			wantOmitted:  true,
		},
		{
			name:         "valid relative path converts correctly",
			projectRoot:  "/home/x/proj",
			worktreePath: "/home/x/proj/.steiner/worktrees/abc/main/agent-1",
			wantPath:     ".steiner/worktrees/abc/main/agent-1",
		},
		{
			name:         "valid with trailing slashes normalizes",
			projectRoot:  "/home/x/proj/",
			worktreePath: "/home/x/proj/.steiner/worktrees/abc/main/agent-1/",
			wantPath:     ".steiner/worktrees/abc/main/agent-1",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := providerRelativeWorktreePath(tt.projectRoot, tt.worktreePath)
			if tt.wantOmitted {
				if got != "" {
					t.Errorf("expected omitted (empty) result, got %q", got)
				}
			} else {
				if got != tt.wantPath {
					t.Errorf("got %q, want %q", got, tt.wantPath)
				}
			}
		})
	}
}

// TestProjectToolResult_InterruptedOutputNotice pins the partial projection: an
// incomplete last assistant message adds the truncation notice to the reason,
// a completed message leaves the short base token alone, and a partial result's
// own Reason never reaches the projection.
func TestProjectToolResult_InterruptedOutputNotice(t *testing.T) {
	t.Parallel()
	// Pins the model-facing wording and the turn of the states built below.
	const wantNotice = "output is the partial assistant message from turn 2; the model call ended mid-message and the text may be truncated"
	makeState := func(stopReason agent.StopReason, content string, incomplete bool) agent.RunState {
		state := makeRunState(2, 100, stopReason, content)
		if incomplete {
			state.Conversation[0].Turn = 2
			state.Conversation[0].Incomplete = true
		}
		return state
	}
	tests := []struct {
		name         string
		stopReason   agent.StopReason
		content      string
		incomplete   bool
		wantPrefix   string
		wantNotice   bool
		wantNoNotice bool
	}{
		{
			name:       "cancelled partial with interrupted output",
			stopReason: agent.StopReasonCancelled,
			content:    "work so far",
			incomplete: true,
			wantPrefix: "cancelled; ",
			wantNotice: true,
		},
		{
			name:         "cancelled partial without interrupted output",
			stopReason:   agent.StopReasonCancelled,
			content:      "work so far",
			wantPrefix:   "cancelled",
			wantNoNotice: true,
		},
		{
			name:       "max turns partial with interrupted output",
			stopReason: agent.StopReasonMaxTurns,
			content:    "work so far",
			incomplete: true,
			wantPrefix: "limit reached; ",
			wantNotice: true,
		},
		{
			name:         "max turns partial without interrupted output",
			stopReason:   agent.StopReasonMaxTurns,
			content:      "work so far",
			wantPrefix:   "limit reached",
			wantNoNotice: true,
		},
		{
			name:       "max tokens partial with interrupted output",
			stopReason: agent.StopReasonMaxTokens,
			content:    "work so far",
			incomplete: true,
			wantPrefix: "limit reached; ",
			wantNotice: true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			state := makeState(tt.stopReason, tt.content, tt.incomplete)
			result := buildResultInternal("a", state, 0, nil, tokenUsageOf(state))
			if result.Status != StatusPartial {
				t.Fatalf("status = %q, want %q", result.Status, StatusPartial)
			}
			envelope := result.ProjectToolResult()
			if !strings.HasPrefix(envelope.Reason, tt.wantPrefix) {
				t.Errorf("reason = %q, want prefix %q", envelope.Reason, tt.wantPrefix)
			}
			if tt.wantNoNotice && envelope.Reason != tt.wantPrefix {
				t.Errorf("reason = %q, want exactly %q", envelope.Reason, tt.wantPrefix)
			}
			if tt.wantNotice {
				if want := tt.wantPrefix + wantNotice; envelope.Reason != want {
					t.Errorf("reason = %q, want exactly %q", envelope.Reason, want)
				}
			}
		})
	}

	t.Run("failed builder carries the notice without its failure explanation", func(t *testing.T) {
		t.Parallel()
		state := agent.RunState{Conversation: []agent.Message{
			{Role: agent.MessageRoleAssistant, Content: "work so far", Turn: 2, Incomplete: true},
		}}
		result := failedDelegateExecution(Spec{AgentID: "a"}, state, TokenUsage{}, context.Canceled, context.Canceled, newTraceCollector("a", "task"), nil).Value.(Result)
		if result.Status != StatusPartial {
			t.Fatalf("status = %q, want %q", result.Status, StatusPartial)
		}
		envelope := result.ProjectToolResult()
		if want := "cancelled; " + wantNotice; envelope.Reason != want {
			t.Errorf("reason = %q, want exactly %q", envelope.Reason, want)
		}
	})

	t.Run("partial explanation stays out of the projection", func(t *testing.T) {
		t.Parallel()
		state := agent.RunState{Conversation: []agent.Message{
			{Role: agent.MessageRoleAssistant, Content: "work so far", Turn: 2},
		}}
		result := failedDelegateExecution(Spec{AgentID: "a"}, state, TokenUsage{}, context.Canceled, context.Canceled, newTraceCollector("a", "task"), nil).Value.(Result)
		if result.Status != StatusPartial || result.Reason == "" {
			t.Fatalf("result = %#v, want a partial result with its own explanation", result)
		}
		if envelope := result.ProjectToolResult(); envelope.Reason != "cancelled" {
			t.Errorf("reason = %q, want exactly %q", envelope.Reason, "cancelled")
		}
	})
}

func TestProjectToolResultWorktreePathSerialization(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name        string
		result      Result
		wantPath    string
		wantOmitted bool
	}{
		{
			name: "empty provider path is omitted",
			result: Result{
				Output: "done",
				Status: StatusComplete,
			},
			wantOmitted: true,
		},
		{
			name: "populated provider path is included",
			result: Result{
				Output:               "done",
				Status:               StatusComplete,
				providerWorktreePath: ".steiner/worktrees/abc/main/agent-1",
			},
			wantPath: ".steiner/worktrees/abc/main/agent-1",
		},
		{
			name: "absolute WorktreePath does not leak to envelope",
			result: Result{
				Output:               "done",
				Status:               StatusComplete,
				WorktreePath:         "/home/x/proj/.steiner/worktrees/abc/main/agent-1",
				providerWorktreePath: "",
			},
			wantOmitted: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			envelope := tt.result.ProjectToolResult()
			if tt.wantOmitted {
				if envelope.WorktreePath != "" {
					t.Errorf("expected omitted worktree_path, got %q", envelope.WorktreePath)
				}
			} else {
				if envelope.WorktreePath != tt.wantPath {
					t.Errorf("got %q, want %q", envelope.WorktreePath, tt.wantPath)
				}
			}
		})
	}
}

// TestBuildResultIgnoresEarlierRuns pins run-local attribution: a follow-up
// reports only an assistant message produced after its prior-turn baseline, so
// an earlier answer is never presented as the follow-up's output.
func TestBuildResultIgnoresEarlierRuns(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name       string
		priorTurns int
		state      agent.RunState
		wantStatus Status
		wantOutput string
		wantNotice string
		wantStop   string
	}{
		{
			name:       "no new assistant message after compaction",
			priorTurns: 2,
			state: agent.RunState{
				TurnCount:  2,
				StopReason: agent.StopReasonComplete,
				Conversation: []agent.Message{
					{Role: agent.MessageRoleSummary, Content: "compacted summary"},
					{Role: agent.MessageRoleAssistant, Content: "first answer", Turn: 2},
				},
			},
			wantStatus: StatusComplete,
			wantOutput: "",
		},
		{
			name:       "new assistant message is reported",
			priorTurns: 2,
			state: agent.RunState{
				TurnCount:  3,
				StopReason: agent.StopReasonComplete,
				Conversation: []agent.Message{
					{Role: agent.MessageRoleAssistant, Content: "first answer", Turn: 2},
					{Role: agent.MessageRoleUser, Content: "continue"},
					{Role: agent.MessageRoleAssistant, Content: "second answer", Turn: 3},
				},
			},
			wantStatus: StatusComplete,
			wantOutput: "second answer",
		},
		{
			name:       "tool-only follow-up turn reports no text",
			priorTurns: 2,
			state: agent.RunState{
				TurnCount:  3,
				StopReason: agent.StopReasonMaxTurns,
				Conversation: []agent.Message{
					{Role: agent.MessageRoleAssistant, Content: "first answer", Turn: 2},
					{Role: agent.MessageRoleAssistant, ToolCalls: []agent.ToolCall{{ID: "c0", Name: "read"}}, Turn: 3},
				},
			},
			wantStatus: StatusPartial,
			wantOutput: "",
			wantStop:   "max_turns",
		},
		{
			name:       "cancelled follow-up with only earlier activity is cancelled",
			priorTurns: 2,
			state: agent.RunState{
				TurnCount:  2,
				StopReason: agent.StopReasonCancelled,
				Conversation: []agent.Message{
					{Role: agent.MessageRoleAssistant, Content: "first answer", Turn: 2, ToolCalls: []agent.ToolCall{{ID: "c0", Name: "read"}}},
				},
			},
			wantStatus: StatusCancelled,
			wantOutput: "",
		},
		{
			name:       "cancelled run whose activity compaction summarized is partial",
			priorTurns: 2,
			state: agent.RunState{
				TurnCount:  5,
				StopReason: agent.StopReasonCancelled,
				Conversation: []agent.Message{
					{Role: agent.MessageRoleSummary, Content: "summary of turns 3-5"},
					{Role: agent.MessageRoleUser, Content: "inbox delivery"},
				},
			},
			wantStatus: StatusPartial,
			wantOutput: "",
			wantStop:   "cancelled",
		},
		{
			name:       "cancelled run with no new turn after compaction is cancelled",
			priorTurns: 2,
			state: agent.RunState{
				TurnCount:  2,
				StopReason: agent.StopReasonCancelled,
				Conversation: []agent.Message{
					{Role: agent.MessageRoleSummary, Content: "summary of earlier runs"},
					{Role: agent.MessageRoleUser, Content: "follow-up message"},
				},
			},
			wantStatus: StatusCancelled,
			wantOutput: "",
		},
		{
			name:       "cancelled follow-up with its own tool call is partial",
			priorTurns: 2,
			state: agent.RunState{
				TurnCount:  3,
				StopReason: agent.StopReasonCancelled,
				Conversation: []agent.Message{
					{Role: agent.MessageRoleAssistant, Content: "first answer", Turn: 2, ToolCalls: []agent.ToolCall{{ID: "c0", Name: "read"}}},
					{Role: agent.MessageRoleAssistant, ToolCalls: []agent.ToolCall{{ID: "c1", Name: "grep"}}, Turn: 3},
				},
			},
			wantStatus: StatusPartial,
			wantOutput: "",
			wantStop:   "cancelled",
		},
		{
			name:       "earlier interrupted partial carries no notice",
			priorTurns: 2,
			state: agent.RunState{
				TurnCount:  2,
				StopReason: agent.StopReasonMaxTokens,
				Conversation: []agent.Message{
					{Role: agent.MessageRoleAssistant, Content: "cut off earlier", Turn: 2, Incomplete: true},
				},
			},
			wantStatus: StatusPartial,
			wantOutput: "",
			wantNotice: "",
			wantStop:   "max_tokens",
		},
		{
			name:       "this run's interrupted partial carries its notice",
			priorTurns: 2,
			state: agent.RunState{
				TurnCount:  3,
				StopReason: agent.StopReasonMaxTokens,
				Conversation: []agent.Message{
					{Role: agent.MessageRoleAssistant, Content: "first answer", Turn: 2},
					{Role: agent.MessageRoleAssistant, Content: "cut off now", Turn: 3, Incomplete: true},
				},
			},
			wantStatus: StatusPartial,
			wantOutput: "cut off now",
			wantNotice: "output is the partial assistant message from turn 3; the model call ended mid-message and the text may be truncated",
			wantStop:   "max_tokens",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			result := buildResultWithTrace("a", tt.state, tt.priorTurns, nil, TokenUsage{})
			if result.Status != tt.wantStatus {
				t.Errorf("status = %q, want %q", result.Status, tt.wantStatus)
			}
			if result.Output != tt.wantOutput {
				t.Errorf("output = %q, want %q", result.Output, tt.wantOutput)
			}
			if result.truncationNotice != tt.wantNotice {
				t.Errorf("truncation notice = %q, want %q", result.truncationNotice, tt.wantNotice)
			}
			if result.StopReason != tt.wantStop {
				t.Errorf("stop reason = %q, want %q", result.StopReason, tt.wantStop)
			}
		})
	}
}

func TestWorktreeFromReportJSONShape(t *testing.T) {
	t.Parallel()
	t.Run("all report fields use snake_case keys", func(t *testing.T) {
		t.Parallel()
		keys, data := marshalKeys(t, agent.WorktreeFromReport{
			AgentID:             "agent-src",
			Path:                ".steiner/worktrees/main/agent-src",
			Revision:            "1111111",
			Dirty:               true,
			TreeChanged:         true,
			EndRevision:         "2222222",
			ChangedPaths:        []string{"src/main.go"},
			ChangedPathsOmitted: 3,
		})
		assertKeys(t, keys, data, []string{
			"agent_id",
			"path",
			"revision",
			"dirty",
			"tree_changed",
			"end_revision",
			"changed_paths",
			"changed_paths_omitted",
		}, nil)
	})
	t.Run("optional report fields are omitted when zero", func(t *testing.T) {
		t.Parallel()
		keys, data := marshalKeys(t, agent.WorktreeFromReport{
			AgentID: "agent-src",
			Path:    ".steiner/worktrees/main/agent-src",
		})
		assertKeys(t, keys, data, []string{"agent_id", "path"}, []string{
			"revision",
			"dirty",
			"tree_changed",
			"end_revision",
			"changed_paths",
			"changed_paths_omitted",
		})
	})
}

func TestProjectToolResultWorktreeFromProjection(t *testing.T) {
	t.Parallel()
	report := &agent.WorktreeFromReport{AgentID: "agent-src", Path: ".steiner/worktrees/main/agent-src"}
	t.Run("nil report is omitted from envelope and JSON", func(t *testing.T) {
		t.Parallel()
		envelope := Result{Output: "done", Status: StatusComplete}.ProjectToolResult()
		if envelope.WorktreeFrom != nil {
			t.Fatalf("WorktreeFrom = %+v, want nil", envelope.WorktreeFrom)
		}
		keys, data := marshalKeys(t, envelope)
		if _, ok := keys["worktree_from"]; ok {
			t.Errorf("envelope JSON should omit worktree_from: %s", data)
		}
	})
	t.Run("populated report is copied to envelope", func(t *testing.T) {
		t.Parallel()
		envelope := Result{Output: "done", Status: StatusComplete, worktreeFrom: report}.ProjectToolResult()
		if envelope.WorktreeFrom != report {
			t.Fatalf("WorktreeFrom = %+v, want %+v", envelope.WorktreeFrom, report)
		}
		keys, data := marshalKeys(t, envelope)
		if _, ok := keys["worktree_from"]; !ok {
			t.Errorf("envelope JSON missing worktree_from: %s", data)
		}
		if _, ok := keys["worktree_path"]; ok {
			t.Errorf("borrower envelope must not carry an owned worktree_path: %s", data)
		}
	})
}
