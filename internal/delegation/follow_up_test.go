package delegation

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/luispabon/steiner/internal/agent"
	"github.com/luispabon/steiner/internal/config"
	"github.com/luispabon/steiner/internal/output"
	"github.com/luispabon/steiner/internal/prompt"
	"github.com/luispabon/steiner/internal/provider"
	"github.com/luispabon/steiner/internal/tool"
)

func TestFollowUpToolDef(t *testing.T) {
	t.Parallel()
	called := false
	def := FollowUpToolDef(func(_ context.Context, _ map[string]any) (any, error) {
		called = true
		return nil, nil
	})

	if def.Name != FollowUpToolName {
		t.Fatalf("Name=%q, want %q", def.Name, FollowUpToolName)
	}
	const wantDescription = "Continue work with an existing sub-agent by sending a follow-up message. Use this to resume a suitable warm agent for the same bounded deliverable in the same live workspace, sequentially, to guide incomplete work, request refinements, make related corrections with the responsible implementation agent, or request a narrow re-check from the original reviewer. Use fresh delegation for unavailable or non-resumable sessions, material lane or scope changes, independent or wider review, or removed worktrees; workflow handoffs are not safe continuation boundaries."
	if def.Description != wantDescription {
		t.Fatalf("Description=%q, want %q", def.Description, wantDescription)
	}
	props, ok := def.ParameterSchema["properties"].(map[string]any)
	if !ok {
		t.Fatal("properties missing from schema")
	}
	for _, key := range []string{"agent_id", "message", "group", "context_from"} {
		if _, ok := props[key]; !ok {
			t.Fatalf("property %q missing from schema", key)
		}
	}
	contextFrom, ok := props["context_from"].(map[string]any)
	if !ok {
		t.Fatal("context_from is not a schema object")
	}
	if contextFrom["type"] != "array" {
		t.Errorf("context_from type = %v, want array", contextFrom["type"])
	}
	if items, ok := contextFrom["items"].(map[string]any); !ok || items["type"] != "string" {
		t.Errorf("context_from items = %v, want string items", contextFrom["items"])
	}
	required, ok := def.ParameterSchema["required"].([]any)
	if !ok || !reflect.DeepEqual(required, []any{"agent_id", "message"}) {
		t.Fatalf("required=%v, want [agent_id message]", required)
	}
	if _, err := def.Handler(context.Background(), nil); err != nil {
		t.Fatalf("handler() error = %v", err)
	}
	if !called {
		t.Fatal("handler was not called")
	}
}

func TestFollowUpHandler_UnknownAgentID(t *testing.T) {
	t.Parallel()
	var runCount atomic.Int32
	deps := minimalDeps(&mockRunner{runFunc: func(context.Context, agent.RunRequest) (agent.RunState, error) {
		runCount.Add(1)
		return successRunState(), nil
	}})
	deps.AsyncSubAgents = true
	deps.SessionStore = NewSessionStore()
	deps.Supervisor, _ = newAsyncSupervisor(deps.SubAgentCfg.MaxParallel)
	handler := NewFollowUpHandler(deps.SubAgentHandlerDeps)

	_, err := handler(context.Background(), map[string]any{
		"agent_id": "missing",
		"message":  "continue",
	})
	if err == nil {
		t.Fatal("expected error for unknown agent id")
	}
	if !strings.Contains(err.Error(), `"missing"`) {
		t.Fatalf("error = %q, want it to name the agent", err)
	}
	if got := runCount.Load(); got != 0 {
		t.Fatalf("runner calls = %d, want 0 for unknown agent", got)
	}
	if pending := deps.Supervisor.Pending(); len(pending) != 0 {
		t.Fatalf("supervised agents = %+v, want none for unknown agent", pending)
	}
}

func TestFollowUpHandler_RetainsConversationAndResetsBudget(t *testing.T) {
	t.Parallel()
	store := NewSessionStore()
	store.Save(&ChildSession{
		Spec: Spec{
			AgentID:   "child-1",
			AgentType: AgentTypeReview,
			Task:      "inspect code",
			Limits: Limits{
				MaxTurns:          2,
				OutputLimitTokens: 9,
			},
		},
		Request: agent.RunRequest{
			Prompt: promptWithConversation("initial task"),
			Limits: agent.Limits{MaxTurns: 2, MaxTokens: 9},
		},
		Conversation: []agent.Message{
			{Role: agent.MessageRoleUser, Content: "initial task"},
			{Role: agent.MessageRoleAssistant, Content: "first answer"},
		},
		TurnCount:     2,
		TokenCount:    40,
		ToolCallCount: 1,
	})

	var capturedReq agent.RunRequest
	events := &recordingEventSink{}
	handler := NewFollowUpHandler(SubAgentHandlerDeps{
		SubAgentCfg:  config.SubAgentConfig{MaxTurns: 7, MaxTokens: 77, MaxFollowUps: 100},
		Events:       events,
		SessionStore: store,
		Runner: &mockRunner{runFunc: func(_ context.Context, req agent.RunRequest) (agent.RunState, error) {
			capturedReq = req
			return agent.RunState{
				Conversation: []agent.Message{
					{Role: agent.MessageRoleUser, Content: "initial task"},
					{Role: agent.MessageRoleAssistant, Content: "first answer"},
					{Role: agent.MessageRoleUser, Content: "continue with more detail"},
					{
						Role:    agent.MessageRoleAssistant,
						Content: "second answer",
						ToolCalls: []agent.ToolCall{
							{ID: "call-2", Name: "read", Arguments: map[string]any{"path": "main.go"}},
						},
					},
				},
				TurnCount:  5, // cumulative: session had 2, follow-up ran 3 more
				TokenCount: 15,
				StopReason: agent.StopReasonComplete,
			}, nil
		}},
	})

	got, err := handler(context.Background(), map[string]any{
		"agent_id": "child-1",
		"message":  "continue with more detail",
	})
	if err != nil {
		t.Fatalf("handler returned error: %v", err)
	}

	if capturedReq.Limits.MaxTurns != 17 {
		t.Fatalf("MaxTurns=%d, want 17 (session.TurnCount 2 + enforced fresh MaxTurns 15)", capturedReq.Limits.MaxTurns)
	}
	if capturedReq.Limits.MaxTokens != 77 {
		t.Fatalf("MaxTokens=%d, want 77", capturedReq.Limits.MaxTokens)
	}
	if capturedReq.Prompt.Conversation != nil {
		t.Fatalf("Prompt.Conversation = %#v, want nil for native history", capturedReq.Prompt.Conversation)
	}
	if len(capturedReq.SourceConversation) != 3 {
		t.Fatalf("source conversation length = %d, want 3", len(capturedReq.SourceConversation))
	}
	if capturedReq.SourceConversation[0].Content != "initial task" || capturedReq.SourceConversation[1].Content != "first answer" {
		t.Fatalf("prior conversation was not retained: %#v", capturedReq.SourceConversation)
	}
	last := capturedReq.SourceConversation[len(capturedReq.SourceConversation)-1]
	if last.Role != agent.MessageRoleUser || last.Content != "continue with more detail" {
		t.Fatalf("last follow-up message = %#v, want appended user follow-up", last)
	}

	result, ok := got.(tool.ExecutionResult)
	if !ok {
		t.Fatalf("result type = %T, want tool.ExecutionResult", got)
	}
	delegationResult, ok := result.Value.(Result)
	if !ok {
		t.Fatalf("result.Value type = %T, want Result", result.Value)
	}
	if delegationResult.FollowUpCount != 1 {
		t.Fatalf("FollowUpCount=%d, want 1", delegationResult.FollowUpCount)
	}
	started := startedEvents(events.Events())
	if len(started) != 1 {
		t.Fatalf("started events = %d, want 1", len(started))
	}
	payload, ok := started[0].Payload.(output.DelegationStartedEvent)
	if !ok {
		t.Fatalf("started payload = %T, want DelegationStartedEvent", started[0].Payload)
	}
	if payload.AgentType != string(AgentTypeReview) || started[0].Scope.AgentID != "child-1" || started[0].Scope.AgentType != string(AgentTypeReview) {
		t.Errorf("started type/scope = %q/%+v, want %q and agent scope", payload.AgentType, started[0].Scope, AgentTypeReview)
	}

	session, ok := store.Get("child-1")
	if !ok {
		t.Fatal("session missing after follow-up")
	}
	if session.FollowUpCount != 1 {
		t.Fatalf("stored FollowUpCount=%d, want 1", session.FollowUpCount)
	}
	if session.TurnCount != 5 {
		t.Fatalf("stored TurnCount=%d, want 5", session.TurnCount)
	}
	if session.TokenCount != 55 {
		t.Fatalf("stored TokenCount=%d, want 55", session.TokenCount)
	}
	if session.ToolCallCount != 2 {
		t.Fatalf("stored ToolCallCount=%d, want 2", session.ToolCallCount)
	}
}

func TestFollowUpHandler_MultipleFollowUpsAccumulateStats(t *testing.T) {
	t.Parallel()
	store := NewSessionStore()
	store.Save(&ChildSession{
		Spec: Spec{AgentID: "child-2", Task: "inspect code"},
		Request: agent.RunRequest{
			Prompt: promptWithConversation("initial task"),
			Limits: agent.Limits{MaxTurns: 1, MaxTokens: 1},
		},
		Conversation: []agent.Message{
			{Role: agent.MessageRoleUser, Content: "initial task"},
			{Role: agent.MessageRoleAssistant, Content: "first answer"},
		},
		TurnCount:     1,
		TokenCount:    10,
		ToolCallCount: 0,
	})

	call := 0
	var maxTurns []int
	handler := NewFollowUpHandler(SubAgentHandlerDeps{
		SubAgentCfg:  config.SubAgentConfig{MaxTurns: 5, MaxTokens: 50, MaxFollowUps: 100},
		SessionStore: store,
		Runner: &mockRunner{runFunc: func(_ context.Context, req agent.RunRequest) (agent.RunState, error) {
			call++
			maxTurns = append(maxTurns, req.Limits.MaxTurns)
			// The real runner reports a cumulative turn count: the session
			// starts at 1 and each follow-up adds 2 turns.
			return agent.RunState{
				Conversation: req.SourceConversation,
				TurnCount:    1 + 2*call,
				TokenCount:   5 * call,
				StopReason:   agent.StopReasonComplete,
			}, nil
		}},
	})

	first, err := handler(context.Background(), map[string]any{"agent_id": "child-2", "message": "follow up one"})
	if err != nil {
		t.Fatalf("first follow-up error: %v", err)
	}
	second, err := handler(context.Background(), map[string]any{"agent_id": "child-2", "message": "follow up two"})
	if err != nil {
		t.Fatalf("second follow-up error: %v", err)
	}

	firstResult := first.(tool.ExecutionResult).Value.(Result)
	secondResult := second.(tool.ExecutionResult).Value.(Result)
	if firstResult.FollowUpCount != 1 {
		t.Fatalf("first FollowUpCount=%d, want 1", firstResult.FollowUpCount)
	}
	if secondResult.FollowUpCount != 2 {
		t.Fatalf("second FollowUpCount=%d, want 2", secondResult.FollowUpCount)
	}

	session, ok := store.Get("child-2")
	if !ok {
		t.Fatal("session missing after follow-ups")
	}
	if session.FollowUpCount != 2 {
		t.Fatalf("stored FollowUpCount=%d, want 2", session.FollowUpCount)
	}
	// Cumulative end-of-run count (1 + 2 + 2), not a sum of cumulative counts.
	if session.TurnCount != 5 {
		t.Fatalf("stored TurnCount=%d, want 5", session.TurnCount)
	}
	if want := []int{1 + 15, 3 + 15}; len(maxTurns) != 2 || maxTurns[0] != want[0] || maxTurns[1] != want[1] {
		t.Fatalf("follow-up MaxTurns=%v, want %v", maxTurns, want)
	}
	if session.TokenCount != 25 {
		t.Fatalf("stored TokenCount=%d, want 25", session.TokenCount)
	}
}

// TestFollowUpHandler_DelegationStartedUsesFollowUpCallID guards against a
// regression where the follow_up handler reused the original delegate call's
// ParentCallID (stored on session.Spec) when emitting DelegationStartedEvent.
// The TUI binds each follow-up's display box to its own DelegationStartedEvent
// by matching CallID; a stale ID makes the bind fall back to FIFO segment
// matching, which can attach one agent's streaming output to another agent's
// box when multiple follow-ups/delegations are pending concurrently.
func TestFollowUpHandler_DelegationStartedUsesFollowUpCallID(t *testing.T) {
	t.Parallel()
	store := NewSessionStore()
	store.Save(&ChildSession{
		Spec: Spec{
			AgentID:      "child-3",
			AgentType:    AgentTypeReview,
			Task:         "inspect code",
			ParentCallID: "original-delegate-call-id",
		},
		Request: agent.RunRequest{
			Prompt: promptWithConversation("initial task"),
			Limits: agent.Limits{MaxTurns: 1, MaxTokens: 1},
		},
		Conversation: []agent.Message{
			{Role: agent.MessageRoleUser, Content: "initial task"},
			{Role: agent.MessageRoleAssistant, Content: "first answer"},
		},
		TurnCount: 1,
	})

	events := &recordingEventSink{}
	handler := NewFollowUpHandler(SubAgentHandlerDeps{
		SubAgentCfg:  config.SubAgentConfig{MaxTurns: 5, MaxTokens: 50, MaxFollowUps: 100},
		Events:       events,
		SessionStore: store,
		Runner: &mockRunner{runFunc: func(_ context.Context, req agent.RunRequest) (agent.RunState, error) {
			return agent.RunState{
				Conversation: providerToAgentMessages(req.Prompt.Conversation),
				TurnCount:    2,
				StopReason:   agent.StopReasonComplete,
			}, nil
		}},
	})

	ctx := context.WithValue(context.Background(), tool.ExecutionCallIDKey{}, "follow-up-call-id")
	if _, err := handler(ctx, map[string]any{"agent_id": "child-3", "message": "continue"}); err != nil {
		t.Fatalf("handler returned error: %v", err)
	}

	started := startedEvents(events.Events())
	if len(started) != 1 {
		t.Fatalf("started events = %d, want 1", len(started))
	}
	payload, ok := started[0].Payload.(output.DelegationStartedEvent)
	if !ok {
		t.Fatalf("started payload = %T, want DelegationStartedEvent", started[0].Payload)
	}
	if payload.CallID != "follow-up-call-id" {
		t.Fatalf("DelegationStartedEvent.CallID = %q, want the follow_up call's own CallID %q, not the original delegate call's ID carried over from session.Spec", payload.CallID, "follow-up-call-id")
	}
}

func TestFollowUpHandler_RefusesSessionWithoutInitialConversation(t *testing.T) {
	t.Parallel()
	store := NewSessionStore()
	store.Save(&ChildSession{
		Spec:    Spec{AgentID: "child-never-ran", Task: "inspect code"},
		Request: agent.RunRequest{Prompt: promptWithConversation("initial task")},
	})

	runs := 0
	handler := NewFollowUpHandler(SubAgentHandlerDeps{
		SubAgentCfg:  config.SubAgentConfig{MaxTurns: 5, MaxTokens: 50, MaxFollowUps: 100},
		SessionStore: store,
		Runner: &mockRunner{runFunc: func(context.Context, agent.RunRequest) (agent.RunState, error) {
			runs++
			return successRunState(), nil
		}},
	})

	got, err := handler(context.Background(), map[string]any{
		"agent_id": "child-never-ran",
		"message":  "retry with narrower scope",
	})
	if err == nil {
		t.Fatal("expected follow-up of a session with no initial conversation to be refused")
	}
	if got != nil {
		t.Fatalf("got non-nil result %v for refused follow-up", got)
	}
	if !strings.Contains(err.Error(), "cancelled before it ran") || !strings.Contains(err.Error(), "fresh sub_agent") {
		t.Fatalf("error = %q, want an actionable fresh-sub-agent error", err.Error())
	}
	if runs != 0 {
		t.Fatalf("runner calls = %d, want 0", runs)
	}
	if _, ok := store.Get("child-never-ran"); !ok {
		t.Fatal("refused follow-up dropped the stored session")
	}
}

func TestFollowUpHandler_CodeRemediationOnlyForProvisionedCodeSession(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name               string
		tools              []provider.ToolSpec
		buildRemediation   func(t *testing.T) *RemediationConfig
		wantRemediation    bool
		wantExpectedBranch string
	}{
		{
			name:  "code session",
			tools: []provider.ToolSpec{{Function: provider.ToolFunctionSpec{Name: "mutate"}}},
			buildRemediation: func(t *testing.T) *RemediationConfig {
				repo := setupTestRepo(t)
				runCmd(t, repo, "git", "checkout", "-b", "delegate/code-session")
				return &RemediationConfig{
					WorktreePath:   repo,
					ExpectedBranch: "delegate/code-session",
					IsDirty: func(context.Context) ([]string, error) {
						return []string{"changed.go"}, nil
					},
					Head:      func(context.Context) (string, error) { return "before-remediation", nil },
					Committed: func(context.Context, string, []string) (bool, error) { return true, nil },
				}
			},
			wantRemediation:    true,
			wantExpectedBranch: "delegate/code-session",
		},
		{
			name:  "non-code session",
			tools: []provider.ToolSpec{{Function: provider.ToolFunctionSpec{Name: "read"}}},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var remediation *RemediationConfig
			if tt.buildRemediation != nil {
				remediation = tt.buildRemediation(t)
			}
			wantExpectedPath := ""
			if remediation != nil {
				wantExpectedPath = remediation.WorktreePath
			}
			store := NewSessionStore()
			store.Save(&ChildSession{
				Spec:         Spec{AgentID: "follow-up-agent", Task: "continue work"},
				Request:      agent.RunRequest{Prompt: promptWithConversation("initial task"), Tools: tt.tools},
				Conversation: []agent.Message{{Role: agent.MessageRoleAssistant, Content: "initial result"}},
				TurnCount:    1,
				Remediation:  remediation,
			})

			remediationCalls := 0
			remediationDirtyChecks := 0
			var remediationRequest agent.RunRequest
			if remediation != nil {
				isDirty := remediation.IsDirty
				remediation.IsDirty = func(ctx context.Context) ([]string, error) {
					remediationDirtyChecks++
					if remediationDirtyChecks == 1 {
						return isDirty(ctx)
					}
					return nil, nil
				}
			}
			handler := NewFollowUpHandler(SubAgentHandlerDeps{
				SubAgentCfg:  config.SubAgentConfig{MaxTurns: 5, MaxTokens: 50, MaxFollowUps: 100},
				SessionStore: store,
				Runner: &mockRunner{runFunc: func(_ context.Context, req agent.RunRequest) (agent.RunState, error) {
					if len(req.SourceConversation) > 0 && strings.Contains(req.SourceConversation[len(req.SourceConversation)-1].Content, "Pre-remediation HEAD") {
						remediationCalls++
						remediationRequest = req
					}
					return agent.RunState{
						Conversation: []agent.Message{{Role: agent.MessageRoleAssistant, Content: "follow-up result"}},
						TurnCount:    2, // cumulative: session had 1
						TokenCount:   5,
						StopReason:   agent.StopReasonComplete,
					}, nil
				}},
			})

			got, err := handler(context.Background(), map[string]any{
				"agent_id": "follow-up-agent",
				"message":  "continue",
			})
			if err != nil {
				t.Fatalf("handler returned error: %v", err)
			}
			result := got.(tool.ExecutionResult).Value.(Result)
			if (remediationCalls > 0) != tt.wantRemediation {
				t.Fatalf("remediation calls = %d, want remediation=%t", remediationCalls, tt.wantRemediation)
			}
			if tt.wantRemediation {
				if !strings.Contains(result.Output, "<remediation note: committed remaining changes; worktree left clean>") {
					t.Fatalf("output = %q, missing remediation note", result.Output)
				}
				prompt := remediationRequest.SourceConversation[len(remediationRequest.SourceConversation)-1].Content
				if !strings.Contains(prompt, wantExpectedPath) || !strings.Contains(prompt, tt.wantExpectedBranch) {
					t.Fatalf("remediation prompt = %q, want path %q and branch %q", prompt, wantExpectedPath, tt.wantExpectedBranch)
				}
			} else if strings.Contains(result.Output, "<remediation note:") {
				t.Fatalf("non-code follow-up output = %q, unexpectedly contains remediation note", result.Output)
			}
			if tt.wantRemediation {
				session, ok := store.Get("follow-up-agent")
				if !ok {
					t.Fatal("session missing after code follow-up")
				}
				if session.Remediation != remediation {
					t.Fatal("remediation state was not preserved in session")
				}
				if session.FollowUpCount != 1 || session.TurnCount != 2 || session.TokenCount != 10 {
					t.Fatalf("session stats = (follow-ups=%d, turns=%d, tokens=%d), want (1, 2, 10)", session.FollowUpCount, session.TurnCount, session.TokenCount)
				}
			}
		})
	}
}

func TestFollowUpHandler_DeniesMutateChildInPlanMode(t *testing.T) {
	t.Parallel()
	store := NewSessionStore()
	store.Save(&ChildSession{
		Spec: Spec{AgentID: "child-mutate", Task: "fix bug"},
		Request: agent.RunRequest{
			Prompt: promptWithConversation("initial task"),
			Tools:  []provider.ToolSpec{{Function: provider.ToolFunctionSpec{Name: "mutate"}}},
		},
		Conversation: []agent.Message{
			{Role: agent.MessageRoleUser, Content: "initial task"},
		},
	})

	runs := 0
	handler := NewFollowUpHandler(SubAgentHandlerDeps{
		SessionStore: store,
		Runner: &mockRunner{runFunc: func(_ context.Context, _ agent.RunRequest) (agent.RunState, error) {
			runs++
			return agent.RunState{}, nil
		}},
	})

	ctx := context.WithValue(context.Background(), tool.ExecutionModeKey{}, config.ExecutionModePlan)
	_, err := handler(ctx, map[string]any{
		"agent_id": "child-mutate",
		"message":  "continue",
	})
	if err == nil {
		t.Fatal("expected error denying follow-up in plan mode")
	}
	want := "follow_up: plan mode is active; sub-agents that can mutate files are unavailable. " +
		"Ask the user to switch to build mode, or call workflow_handoff when your plan is ready"
	if got := err.Error(); got != want {
		t.Fatalf("error = %q, want %q", got, want)
	}
	if runs != 0 {
		t.Fatalf("runs = %d, want 0 (child runner must not be invoked when denied)", runs)
	}
}

func TestFollowUpHandler_AllowsMutateChildInBuildMode(t *testing.T) {
	t.Parallel()
	store := NewSessionStore()
	store.Save(&ChildSession{
		Spec: Spec{AgentID: "child-mutate", Task: "fix bug"},
		Request: agent.RunRequest{
			Prompt: promptWithConversation("initial task"),
			Tools:  []provider.ToolSpec{{Function: provider.ToolFunctionSpec{Name: "mutate"}}},
		},
		Conversation: []agent.Message{
			{Role: agent.MessageRoleUser, Content: "initial task"},
		},
	})

	runs := 0
	handler := NewFollowUpHandler(SubAgentHandlerDeps{
		SubAgentCfg:  config.SubAgentConfig{MaxFollowUps: 100},
		SessionStore: store,
		Runner: &mockRunner{runFunc: func(_ context.Context, _ agent.RunRequest) (agent.RunState, error) {
			runs++
			return agent.RunState{
				Conversation: []agent.Message{
					{Role: agent.MessageRoleUser, Content: "initial task"},
					{Role: agent.MessageRoleAssistant, Content: "done"},
				},
				TurnCount:  1,
				TokenCount: 5,
				StopReason: agent.StopReasonComplete,
			}, nil
		}},
	})

	ctx := context.WithValue(context.Background(), tool.ExecutionModeKey{}, config.ExecutionModeBuild)
	_, err := handler(ctx, map[string]any{
		"agent_id": "child-mutate",
		"message":  "continue",
	})
	if err != nil {
		t.Fatalf("handler returned error: %v", err)
	}
	if runs != 1 {
		t.Fatalf("runs = %d, want 1 (child runner must be invoked in build mode)", runs)
	}
}

func TestFollowUpHandler_NonMutateChildNotDeniedInPlanMode(t *testing.T) {
	t.Parallel()
	store := NewSessionStore()
	store.Save(&ChildSession{
		Spec: Spec{AgentID: "child-readonly", Task: "investigate"},
		Request: agent.RunRequest{
			Prompt: promptWithConversation("initial task"),
			Tools: []provider.ToolSpec{
				{Function: provider.ToolFunctionSpec{Name: "read"}},
				{Function: provider.ToolFunctionSpec{Name: "grep"}},
			},
		},
		Conversation: []agent.Message{
			{Role: agent.MessageRoleUser, Content: "initial task"},
		},
	})

	runs := 0
	handler := NewFollowUpHandler(SubAgentHandlerDeps{
		SubAgentCfg:  config.SubAgentConfig{MaxFollowUps: 100},
		SessionStore: store,
		Runner: &mockRunner{runFunc: func(_ context.Context, _ agent.RunRequest) (agent.RunState, error) {
			runs++
			return agent.RunState{
				Conversation: []agent.Message{
					{Role: agent.MessageRoleUser, Content: "initial task"},
					{Role: agent.MessageRoleAssistant, Content: "found it"},
				},
				TurnCount:  1,
				TokenCount: 5,
				StopReason: agent.StopReasonComplete,
			}, nil
		}},
	})

	ctx := context.WithValue(context.Background(), tool.ExecutionModeKey{}, config.ExecutionModePlan)
	_, err := handler(ctx, map[string]any{
		"agent_id": "child-readonly",
		"message":  "continue",
	})
	if err != nil {
		t.Fatalf("handler returned error: %v", err)
	}
	if runs != 1 {
		t.Fatalf("runs = %d, want 1 (non-mutate child must not be denied in plan mode)", runs)
	}
}

func TestFollowUpHandler_RejectsDeadCodeWorktree(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name           string
		setupWorktree  func(t *testing.T) string
		expectedBranch string
		wantCause      string
	}{
		{
			name: "worktree directory deleted",
			setupWorktree: func(t *testing.T) string {
				dir := t.TempDir()
				path := filepath.Join(dir, "gone")
				return path
			},
			expectedBranch: "delegate/child-dead",
			wantCause:      "verify worktree path",
		},
		{
			name: "worktree exists but branch mismatch",
			setupWorktree: func(t *testing.T) string {
				repo := setupTestRepo(t)
				runCmd(t, repo, "git", "checkout", "-b", "unexpected-branch")
				return repo
			},
			expectedBranch: "delegate/child-dead",
			wantCause:      "verify worktree branch",
		},
		{
			name: "worktree exists but has no .git (recreated by mutate)",
			setupWorktree: func(t *testing.T) string {
				return t.TempDir()
			},
			expectedBranch: "delegate/child-dead",
			wantCause:      "git branch --show-current",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			worktreePath := tt.setupWorktree(t)

			store := NewSessionStore()
			store.Save(&ChildSession{
				Spec:         Spec{AgentID: "child-dead", Task: "fix bug"},
				Request:      agent.RunRequest{Prompt: promptWithConversation("initial task"), Tools: []provider.ToolSpec{{Function: provider.ToolFunctionSpec{Name: "mutate"}}}},
				Conversation: []agent.Message{{Role: agent.MessageRoleUser, Content: "initial task"}},
				Remediation: &RemediationConfig{
					WorktreePath:   worktreePath,
					ExpectedBranch: tt.expectedBranch,
				},
			})

			runs := 0
			events := &recordingEventSink{}
			activeController := NewActiveController()
			handler := NewFollowUpHandler(SubAgentHandlerDeps{
				SubAgentCfg:      config.SubAgentConfig{MaxFollowUps: 100},
				Events:           events,
				SessionStore:     store,
				ActiveController: activeController,
				Runner: &mockRunner{runFunc: func(_ context.Context, _ agent.RunRequest) (agent.RunState, error) {
					runs++
					return agent.RunState{}, nil
				}},
			})

			result, err := handler(context.Background(), map[string]any{
				"agent_id": "child-dead",
				"message":  "continue",
			})
			if err == nil {
				t.Fatal("expected error for dead code worktree")
			}
			if result != nil {
				t.Fatalf("got non-nil result %v for dead worktree (should return nil, err)", result)
			}
			if !strings.Contains(err.Error(), `follow_up: agent "child-dead"'s worktree is no longer usable`) {
				t.Fatalf("error = %q, want it to name the failure and remedy", err.Error())
			}
			if !strings.Contains(err.Error(), "delegate a fresh sub-agent instead") {
				t.Fatalf("error = %q, want remedy text", err.Error())
			}
			if !strings.Contains(err.Error(), tt.wantCause) {
				t.Fatalf("error = %q, want it to wrap the underlying cause %q", err.Error(), tt.wantCause)
			}
			if !tool.IsModelGuidance(err) {
				t.Fatalf("error = %q, want it marked as model guidance so the TUI omits it", err.Error())
			}
			if runs != 0 {
				t.Fatalf("runs = %d, want 0 (child must never run against a dead worktree)", runs)
			}
			if started := startedEvents(events.Events()); len(started) != 0 {
				t.Fatalf("started events = %d, want 0 (no DelegationStartedEvent for a rejected follow-up)", len(started))
			}
			if ids := activeController.ActiveAgentIDs(); len(ids) != 0 {
				t.Fatalf("active agent ids = %v, want none registered", ids)
			}
		})
	}
}

func TestFollowUpHandler_NonCodeSessionSkipsWorktreeCheck(t *testing.T) {
	t.Parallel()
	store := NewSessionStore()
	store.Save(&ChildSession{
		Spec:         Spec{AgentID: "child-readonly-followup", Task: "investigate"},
		Request:      agent.RunRequest{Prompt: promptWithConversation("initial task"), Tools: []provider.ToolSpec{{Function: provider.ToolFunctionSpec{Name: "read"}}}},
		Conversation: []agent.Message{{Role: agent.MessageRoleUser, Content: "initial task"}},
	})

	runs := 0
	handler := NewFollowUpHandler(SubAgentHandlerDeps{
		SubAgentCfg:  config.SubAgentConfig{MaxFollowUps: 100},
		SessionStore: store,
		Runner: &mockRunner{runFunc: func(_ context.Context, req agent.RunRequest) (agent.RunState, error) {
			runs++
			return agent.RunState{
				Conversation: providerToAgentMessages(req.Prompt.Conversation),
				TurnCount:    1,
				StopReason:   agent.StopReasonComplete,
			}, nil
		}},
	})

	_, err := handler(context.Background(), map[string]any{
		"agent_id": "child-readonly-followup",
		"message":  "continue",
	})
	if err != nil {
		t.Fatalf("handler returned error: %v", err)
	}
	if runs != 1 {
		t.Fatalf("runs = %d, want 1 (non-code follow-up must not be gated by the worktree check)", runs)
	}
}

func TestFollowUpHandler_CodeSessionWithLiveWorktreeStillResumes(t *testing.T) {
	t.Parallel()
	repo := setupTestRepo(t)
	runCmd(t, repo, "git", "checkout", "-b", "delegate/child-live")

	store := NewSessionStore()
	store.Save(&ChildSession{
		Spec:         Spec{AgentID: "child-live", Task: "fix bug"},
		Request:      agent.RunRequest{Prompt: promptWithConversation("initial task"), Tools: []provider.ToolSpec{{Function: provider.ToolFunctionSpec{Name: "mutate"}}}},
		Conversation: []agent.Message{{Role: agent.MessageRoleUser, Content: "initial task"}},
		Remediation: &RemediationConfig{
			WorktreePath:   repo,
			ExpectedBranch: "delegate/child-live",
			IsDirty:        func(context.Context) ([]string, error) { return nil, nil },
			Head:           func(context.Context) (string, error) { return "head", nil },
			Committed:      func(context.Context, string, []string) (bool, error) { return true, nil },
		},
	})

	runs := 0
	handler := NewFollowUpHandler(SubAgentHandlerDeps{
		SubAgentCfg:  config.SubAgentConfig{MaxFollowUps: 100},
		SessionStore: store,
		Runner: &mockRunner{runFunc: func(_ context.Context, req agent.RunRequest) (agent.RunState, error) {
			runs++
			return agent.RunState{
				Conversation: providerToAgentMessages(req.Prompt.Conversation),
				TurnCount:    1,
				StopReason:   agent.StopReasonComplete,
			}, nil
		}},
	})

	_, err := handler(context.Background(), map[string]any{
		"agent_id": "child-live",
		"message":  "continue",
	})
	if err != nil {
		t.Fatalf("handler returned error: %v", err)
	}
	if runs != 1 {
		t.Fatalf("runs = %d, want 1 (a live, correctly-branched worktree must still resume)", runs)
	}
}

func TestFollowUpHandler_CodeSessionProjectsWorktreePath(t *testing.T) {
	t.Parallel()
	// Set up a proper project root with .steiner/worktrees structure.
	projectRoot := t.TempDir()
	parentRepo := setupTestRepoIn(t, projectRoot)

	// Create a worktree under .steiner/worktrees within the project root.
	worktreeDir := filepath.Join(projectRoot, ".steiner", "worktrees", "a1b2c3d4", "main", "child-1")
	if err := os.MkdirAll(worktreeDir, 0o755); err != nil {
		t.Fatalf("failed to create worktree dir: %v", err)
	}

	// Initialize the worktree as a git repo branched from parent.
	runCmd(t, parentRepo, "git", "worktree", "add", "-b", "delegate/child-1", worktreeDir, "HEAD")

	store := NewSessionStore()
	store.Save(&ChildSession{
		Spec:         Spec{AgentID: "child-1", Task: "fix bug"},
		Request:      agent.RunRequest{Prompt: promptWithConversation("initial task"), Tools: []provider.ToolSpec{{Function: provider.ToolFunctionSpec{Name: "mutate"}}}},
		Conversation: []agent.Message{{Role: agent.MessageRoleUser, Content: "initial task"}},
		Remediation: &RemediationConfig{
			WorktreePath:   worktreeDir,
			ExpectedBranch: "delegate/child-1",
			IsDirty:        func(context.Context) ([]string, error) { return nil, nil },
			Head:           func(context.Context) (string, error) { return "abc123", nil },
			Committed:      func(context.Context, string, []string) (bool, error) { return true, nil },
		},
	})

	var capturedResult tool.ExecutionResult
	runs := 0
	handler := NewFollowUpHandler(SubAgentHandlerDeps{
		WorkDir:      projectRoot,
		SubAgentCfg:  config.SubAgentConfig{MaxFollowUps: 100},
		SessionStore: store,
		Runner: &mockRunner{runFunc: func(_ context.Context, req agent.RunRequest) (agent.RunState, error) {
			runs++
			return agent.RunState{
				Conversation: providerToAgentMessages(req.Prompt.Conversation),
				TurnCount:    1,
				StopReason:   agent.StopReasonComplete,
			}, nil
		}},
	})

	result, err := handler(context.Background(), map[string]any{
		"agent_id": "child-1",
		"message":  "continue",
	})
	if err != nil {
		t.Fatalf("handler returned error: %v", err)
	}
	if runs != 1 {
		t.Fatalf("runs = %d, want 1", runs)
	}

	execResult, ok := result.(tool.ExecutionResult)
	if !ok {
		t.Fatalf("result type = %T, want tool.ExecutionResult", result)
	}
	capturedResult = execResult

	delegationResult, ok := capturedResult.Value.(Result)
	if !ok {
		t.Fatalf("result.Value type = %T, want Result", capturedResult.Value)
	}

	// Verify the internal absolute path is preserved (unchanged behavior).
	if delegationResult.WorktreePath != worktreeDir {
		t.Fatalf("internal WorktreePath = %q, want %q (absolute path from remediation)", delegationResult.WorktreePath, worktreeDir)
	}

	// Verify the projected relative path is correctly computed.
	envelope := delegationResult.ProjectToolResult()
	wantRel, err := filepath.Rel(projectRoot, worktreeDir)
	if err != nil {
		t.Fatalf("filepath.Rel() error = %v", err)
	}
	wantRel = filepath.ToSlash(wantRel)
	if envelope.WorktreePath != wantRel {
		t.Fatalf("projected worktree_path = %q, want %q", envelope.WorktreePath, wantRel)
	}

	// Verify continuation is set.
	if envelope.Continuation == nil || envelope.Continuation.AgentID != "child-1" {
		t.Fatalf("continuation = %v, want AgentID child-1", envelope.Continuation)
	}
}

func TestFollowUpHandler_CodeSessionRejectsDeadWorktreeOmitsPath(t *testing.T) {
	t.Parallel()
	projectRoot := t.TempDir()

	store := NewSessionStore()
	// Create a session with a worktree path that doesn't exist.
	deadWorktreePath := filepath.Join(projectRoot, ".steiner", "worktrees", "dead", "main", "child-gone")
	store.Save(&ChildSession{
		Spec:         Spec{AgentID: "child-gone", Task: "fix bug"},
		Request:      agent.RunRequest{Prompt: promptWithConversation("initial task"), Tools: []provider.ToolSpec{{Function: provider.ToolFunctionSpec{Name: "mutate"}}}},
		Conversation: []agent.Message{{Role: agent.MessageRoleUser, Content: "initial task"}},
		Remediation: &RemediationConfig{
			WorktreePath:   deadWorktreePath,
			ExpectedBranch: "delegate/child-gone",
		},
	})

	handler := NewFollowUpHandler(SubAgentHandlerDeps{
		WorkDir:      projectRoot,
		SubAgentCfg:  config.SubAgentConfig{MaxFollowUps: 100},
		SessionStore: store,
		Runner: &mockRunner{runFunc: func(_ context.Context, _ agent.RunRequest) (agent.RunState, error) {
			return agent.RunState{}, nil
		}},
	})

	got, err := handler(context.Background(), map[string]any{
		"agent_id": "child-gone",
		"message":  "continue",
	})
	if err == nil {
		t.Fatal("expected error for dead worktree, got nil")
	}
	if got != nil {
		t.Fatalf("got non-nil result %v for rejected dead worktree (should return nil, err)", got)
	}
	if !strings.Contains(err.Error(), "no longer usable") {
		t.Fatalf("error = %q, want it to describe the worktree as unusable", err.Error())
	}
}

func TestFollowUpHandler_CodeSessionPartialRetainsPath(t *testing.T) {
	t.Parallel()
	// Test that a non-complete (partial) result still includes the worktree path.
	projectRoot := t.TempDir()
	parentRepo := setupTestRepoIn(t, projectRoot)

	worktreeDir := filepath.Join(projectRoot, ".steiner", "worktrees", "a1b2c3d4", "main", "child-partial")
	if err := os.MkdirAll(worktreeDir, 0o755); err != nil {
		t.Fatalf("failed to create worktree dir: %v", err)
	}

	runCmd(t, parentRepo, "git", "worktree", "add", "-b", "delegate/child-partial", worktreeDir, "HEAD")

	store := NewSessionStore()
	store.Save(&ChildSession{
		Spec: Spec{AgentID: "child-partial", Task: "implement feature"},
		Request: agent.RunRequest{
			Prompt: promptWithConversation("initial task"),
			Limits: agent.Limits{MaxTurns: 1},
			Tools:  []provider.ToolSpec{{Function: provider.ToolFunctionSpec{Name: "mutate"}}},
		},
		Conversation: []agent.Message{{Role: agent.MessageRoleUser, Content: "initial task"}},
		Remediation: &RemediationConfig{
			WorktreePath:   worktreeDir,
			ExpectedBranch: "delegate/child-partial",
			IsDirty:        func(context.Context) ([]string, error) { return nil, nil },
			Head:           func(context.Context) (string, error) { return "abc123", nil },
			Committed:      func(context.Context, string, []string) (bool, error) { return true, nil },
		},
	})

	runs := 0
	handler := NewFollowUpHandler(SubAgentHandlerDeps{
		WorkDir:      projectRoot,
		SubAgentCfg:  config.SubAgentConfig{MaxFollowUps: 100, MaxTurns: 1},
		SessionStore: store,
		Runner: &mockRunner{runFunc: func(_ context.Context, _ agent.RunRequest) (agent.RunState, error) {
			runs++
			// Simulate hitting turn limit (partial result).
			return agent.RunState{
				Conversation: []agent.Message{
					{Role: agent.MessageRoleUser, Content: "initial task"},
					{Role: agent.MessageRoleAssistant, Content: "partial work"},
				},
				TurnCount:  1,
				StopReason: agent.StopReasonMaxTurns,
			}, nil
		}},
	})

	result, err := handler(context.Background(), map[string]any{
		"agent_id": "child-partial",
		"message":  "continue",
	})
	if err != nil {
		t.Fatalf("handler returned error: %v", err)
	}

	execResult, ok := result.(tool.ExecutionResult)
	if !ok {
		t.Fatalf("result type = %T, want tool.ExecutionResult", result)
	}

	delegationResult, ok := execResult.Value.(Result)
	if !ok {
		t.Fatalf("result.Value type = %T, want Result", execResult.Value)
	}

	// Status should be partial (not complete).
	if delegationResult.Status != StatusPartial {
		t.Fatalf("Status = %q, want %q", delegationResult.Status, StatusPartial)
	}

	// Verify the internal absolute path is still set.
	if delegationResult.WorktreePath != worktreeDir {
		t.Fatalf("internal WorktreePath = %q, want %q", delegationResult.WorktreePath, worktreeDir)
	}

	// Verify the projected relative path is present even for partial results.
	envelope := delegationResult.ProjectToolResult()
	wantRel, err := filepath.Rel(projectRoot, worktreeDir)
	if err != nil {
		t.Fatalf("filepath.Rel() error = %v", err)
	}
	wantRel = filepath.ToSlash(wantRel)
	if envelope.WorktreePath != wantRel {
		t.Fatalf("projected worktree_path = %q for partial result, want %q", envelope.WorktreePath, wantRel)
	}

	// Verify continuation is set.
	if envelope.Continuation == nil || envelope.Continuation.AgentID != "child-partial" {
		t.Fatalf("continuation = %v for partial result, want AgentID child-partial", envelope.Continuation)
	}
}

func TestFollowUpHandler_CodeSessionCancelledRetainsPath(t *testing.T) {
	t.Parallel()
	// Test that a cancelled follow-up result still includes the worktree path.
	projectRoot := t.TempDir()
	parentRepo := setupTestRepoIn(t, projectRoot)

	worktreeDir := filepath.Join(projectRoot, ".steiner", "worktrees", "a1b2c3d4", "main", "child-cancelled")
	if err := os.MkdirAll(worktreeDir, 0o755); err != nil {
		t.Fatalf("failed to create worktree dir: %v", err)
	}

	runCmd(t, parentRepo, "git", "worktree", "add", "-b", "delegate/child-cancelled", worktreeDir, "HEAD")

	store := NewSessionStore()
	store.Save(&ChildSession{
		Spec: Spec{AgentID: "child-cancelled", Task: "implement feature"},
		Request: agent.RunRequest{
			Prompt: promptWithConversation("initial task"),
			Tools:  []provider.ToolSpec{{Function: provider.ToolFunctionSpec{Name: "mutate"}}},
		},
		Conversation: []agent.Message{{Role: agent.MessageRoleUser, Content: "initial task"}},
		Remediation: &RemediationConfig{
			WorktreePath:   worktreeDir,
			ExpectedBranch: "delegate/child-cancelled",
			IsDirty:        func(context.Context) ([]string, error) { return nil, nil },
			Head:           func(context.Context) (string, error) { return "abc123", nil },
			Committed:      func(context.Context, string, []string) (bool, error) { return true, nil },
		},
	})

	handler := NewFollowUpHandler(SubAgentHandlerDeps{
		WorkDir:      projectRoot,
		SubAgentCfg:  config.SubAgentConfig{MaxFollowUps: 100},
		SessionStore: store,
		Runner: &mockRunner{runFunc: func(_ context.Context, _ agent.RunRequest) (agent.RunState, error) {
			// Simulate the run being cancelled before any turn completes.
			return agent.RunState{StopReason: agent.StopReasonCancelled}, nil
		}},
	})

	result, err := handler(context.Background(), map[string]any{
		"agent_id": "child-cancelled",
		"message":  "continue",
	})
	if err != nil {
		t.Fatalf("handler returned error: %v", err)
	}

	execResult, ok := result.(tool.ExecutionResult)
	if !ok {
		t.Fatalf("result type = %T, want tool.ExecutionResult", result)
	}

	delegationResult, ok := execResult.Value.(Result)
	if !ok {
		t.Fatalf("result.Value type = %T, want Result", execResult.Value)
	}

	if delegationResult.Status != StatusCancelled {
		t.Fatalf("Status = %q, want %q", delegationResult.Status, StatusCancelled)
	}

	if delegationResult.WorktreePath != worktreeDir {
		t.Fatalf("internal WorktreePath = %q, want %q", delegationResult.WorktreePath, worktreeDir)
	}

	envelope := delegationResult.ProjectToolResult()
	wantRel, err := filepath.Rel(projectRoot, worktreeDir)
	if err != nil {
		t.Fatalf("filepath.Rel() error = %v", err)
	}
	wantRel = filepath.ToSlash(wantRel)
	if envelope.WorktreePath != wantRel {
		t.Fatalf("projected worktree_path = %q for cancelled result, want %q", envelope.WorktreePath, wantRel)
	}
}

func TestChildHasMutateTool(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name  string
		tools []provider.ToolSpec
		want  bool
	}{
		{
			name:  "contains mutate",
			tools: []provider.ToolSpec{{Function: provider.ToolFunctionSpec{Name: "read"}}, {Function: provider.ToolFunctionSpec{Name: "mutate"}}},
			want:  true,
		},
		{
			name:  "without mutate",
			tools: []provider.ToolSpec{{Function: provider.ToolFunctionSpec{Name: "read"}}, {Function: provider.ToolFunctionSpec{Name: "grep"}}},
			want:  false,
		},
		{
			name:  "empty list",
			tools: []provider.ToolSpec{},
			want:  false,
		},
		{
			name:  "nil list",
			tools: nil,
			want:  false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := childHasMutateTool(agent.RunRequest{Tools: tt.tools})
			if got != tt.want {
				t.Fatalf("childHasMutateTool() = %v, want %v", got, tt.want)
			}
		})
	}
}

func setupTestRepoIn(t *testing.T, dir string) string {
	runCmd(t, dir, "git", "init")
	runCmd(t, dir, "git", "config", "user.email", "test@example.com")
	runCmd(t, dir, "git", "config", "user.name", "Test User")

	// Create an initial commit.
	initialFile := filepath.Join(dir, "initial.txt")
	if err := os.WriteFile(initialFile, []byte("initial"), 0o644); err != nil {
		t.Fatalf("write initial file: %v", err)
	}
	runCmd(t, dir, "git", "add", "initial.txt")
	runCmd(t, dir, "git", "commit", "-m", "initial commit")

	return dir
}

func promptWithConversation(contents ...string) prompt.AssemblyOptions {
	conversation := make([]provider.Message, 0, len(contents))
	for _, content := range contents {
		conversation = append(conversation, provider.Message{Role: provider.MessageRoleUser, Content: content})
	}
	return prompt.AssemblyOptions{Conversation: conversation}
}

func providerToAgentMessages(messages []provider.Message) []agent.Message {
	out := make([]agent.Message, 0, len(messages))
	for _, message := range messages {
		out = append(out, agent.Message{
			Role:    agent.MessageRole(message.Role),
			Content: message.Content,
			Turn:    message.Turn,
		})
	}
	return out
}
func TestFollowUpHandler_FreshBudgetWithHighPriorTurnCount(t *testing.T) {
	t.Parallel()
	store := NewSessionStore()

	// Build a conversation with 58 prior turns (simulating a long prior session).
	conv := make([]agent.Message, 58)
	for i := 0; i < 58; i++ {
		role := agent.MessageRoleUser
		if i%2 == 1 {
			role = agent.MessageRoleAssistant
		}
		conv[i] = agent.Message{
			Role:    role,
			Content: fmt.Sprintf("message-%d", i+1),
			Turn:    i + 1,
		}
	}

	store.Save(&ChildSession{
		Spec: Spec{
			AgentID: "child-budget",
			Task:    "big task",
			Limits:  Limits{MaxTurns: 58, OutputLimitTokens: 100000},
		},
		Request: agent.RunRequest{
			Prompt: promptWithConversation("initial task"),
			Limits: agent.Limits{MaxTurns: 58, MaxTokens: 100000},
		},
		Conversation:  conv,
		TurnCount:     58,
		TokenCount:    5000,
		ToolCallCount: 10,
	})

	var capturedReq agent.RunRequest
	runs := 0
	handler := NewFollowUpHandler(SubAgentHandlerDeps{
		SubAgentCfg:  config.SubAgentConfig{MaxTurns: 30, MaxTokens: 100000, MaxFollowUps: 100},
		SessionStore: store,
		Runner: &mockRunner{runFunc: func(_ context.Context, req agent.RunRequest) (agent.RunState, error) {
			capturedReq = req
			runs++

			// Simulate the real runner's stopRunBeforeTurn check:
			// state.TurnCount = max Turn value from conversation.
			maxTurn := 0
			for _, msg := range req.Prompt.Conversation {
				if msg.Turn > maxTurn {
					maxTurn = msg.Turn
				}
			}
			if req.Limits.MaxTurns > 0 && maxTurn >= req.Limits.MaxTurns {
				return agent.RunState{
					StopReason: agent.StopReasonMaxTurns,
					TurnCount:  maxTurn,
				}, nil
			}

			// Return a successful completion after consuming 1 new turn.
			return agent.RunState{
				Conversation: providerToAgentMessages(req.Prompt.Conversation),
				TurnCount:    maxTurn + 1,
				TokenCount:   5001,
				StopReason:   agent.StopReasonComplete,
			}, nil
		}},
	})

	got, err := handler(context.Background(), map[string]any{
		"agent_id": "child-budget",
		"message":  "continue the work",
	})
	if err != nil {
		t.Fatalf("handler returned error: %v", err)
	}

	// Verify the handler set MaxTurns to include prior turn count,
	// so the runner does not immediately stop at StopReasonMaxTurns.
	if capturedReq.Limits.MaxTurns != 58+30 {
		t.Fatalf("MaxTurns=%d, want %d (session.TurnCount 58 + fresh MaxTurns 30)", capturedReq.Limits.MaxTurns, 58+30)
	}

	// Verify the runner was actually invoked (not immediately stopped by turn limit).
	if runs == 0 {
		t.Fatal("follow-up did not run any turns — cumulative TurnCount blocked fresh budget")
	}

	// Verify the follow-up produced a successful result.
	result, ok := got.(tool.ExecutionResult)
	if !ok {
		t.Fatalf("result type = %T, want tool.ExecutionResult", got)
	}
	delegationResult, ok := result.Value.(Result)
	if !ok {
		t.Fatalf("result.Value type = %T, want Result", result.Value)
	}
	if delegationResult.FollowUpCount != 1 {
		t.Fatalf("FollowUpCount=%d, want 1", delegationResult.FollowUpCount)
	}
}

// TestFollowUpHandler_InterruptedPartialKeepsTurnNumbering resumes a child whose
// conversation ends in the committed incomplete assistant message. The partial's
// turn seeds the resumed run, so the next turn is partial.Turn+1 and the fresh
// max_turns budget is added on top of the committed turn.
func TestFollowUpHandler_InterruptedPartialKeepsTurnNumbering(t *testing.T) {
	t.Parallel()
	const priorTurns = 4
	partial := agent.Message{Role: agent.MessageRoleAssistant, Content: "the partial report", Turn: priorTurns, Incomplete: true}
	store := NewSessionStore()
	store.Save(&ChildSession{
		Spec: Spec{
			AgentID: "child-partial",
			Task:    "write the report",
			Limits:  Limits{MaxTurns: priorTurns, OutputLimitTokens: 100000},
		},
		Request: agent.RunRequest{
			Prompt: promptWithConversation("initial task"),
			Limits: agent.Limits{MaxTurns: priorTurns, MaxTokens: 100000},
		},
		Conversation: []agent.Message{
			{Role: agent.MessageRoleUser, Content: "initial task", Turn: 1},
			{Role: agent.MessageRoleAssistant, Content: "working", Turn: 2},
			{Role: agent.MessageRoleUser, Content: "more context", Turn: 3},
			partial,
		},
		TurnCount:     priorTurns,
		TokenCount:    500,
		ToolCallCount: 2,
	})

	var captured agent.RunRequest
	runs := 0
	handler := NewFollowUpHandler(SubAgentHandlerDeps{
		SubAgentCfg:  config.SubAgentConfig{MaxTurns: 30, MaxTokens: 100000, MaxFollowUps: 100},
		SessionStore: store,
		Runner: &mockRunner{runFunc: func(_ context.Context, req agent.RunRequest) (agent.RunState, error) {
			captured = req
			runs++
			// Mirror the real runner: the next turn is one past the highest turn
			// in the resumed conversation.
			maxTurn := 0
			for _, msg := range req.SourceConversation {
				if msg.Turn > maxTurn {
					maxTurn = msg.Turn
				}
			}
			if req.Limits.MaxTurns > 0 && maxTurn >= req.Limits.MaxTurns {
				return agent.RunState{StopReason: agent.StopReasonMaxTurns, TurnCount: maxTurn, Conversation: req.SourceConversation}, nil
			}
			conversation := append(append([]agent.Message{}, req.SourceConversation...), agent.Message{
				Role: agent.MessageRoleAssistant, Content: "completed follow-up", Turn: maxTurn + 1,
			})
			return agent.RunState{Conversation: conversation, TurnCount: maxTurn + 1, StopReason: agent.StopReasonComplete}, nil
		}},
	})

	got, err := handler(context.Background(), map[string]any{"agent_id": "child-partial", "message": "continue"})
	if err != nil {
		t.Fatalf("handler returned error: %v", err)
	}
	if runs != 1 {
		t.Fatalf("runs = %d, want 1 (the fresh budget must not stop the resume immediately)", runs)
	}
	if want := priorTurns + 30; captured.Limits.MaxTurns != want {
		t.Fatalf("MaxTurns = %d, want %d (committed turn %d + fresh 30)", captured.Limits.MaxTurns, want, priorTurns)
	}

	var resumed agent.Message
	found := false
	for _, msg := range captured.SourceConversation {
		if msg.Incomplete {
			resumed, found = msg, true
		}
	}
	if !found {
		t.Fatalf("resumed conversation lost the partial: %+v", captured.SourceConversation)
	}
	if resumed.Content != partial.Content || resumed.Turn != priorTurns {
		t.Fatalf("resumed partial = %+v, want content %q at turn %d", resumed, partial.Content, priorTurns)
	}
	last := captured.SourceConversation[len(captured.SourceConversation)-1]
	if last.Role != agent.MessageRoleUser || last.Content != "continue" {
		t.Fatalf("last resumed message = %+v, want the follow-up user message", last)
	}

	result, ok := got.(tool.ExecutionResult)
	if !ok {
		t.Fatalf("result type = %T, want tool.ExecutionResult", got)
	}
	if delegationResult, ok := result.Value.(Result); !ok || delegationResult.Status != StatusComplete {
		t.Fatalf("result.Value = %#v, want a complete result", result.Value)
	}

	updated, ok := store.Get("child-partial")
	if !ok {
		t.Fatal("session disappeared")
	}
	if want := resumed.Turn + 1; updated.TurnCount != want {
		t.Fatalf("session TurnCount = %d, want %d (the turn after the committed partial)", updated.TurnCount, want)
	}
}

func TestFollowUpHandler_AccumulatesTokenUsageFromPriorSession(t *testing.T) {
	t.Parallel()
	store := NewSessionStore()
	store.Save(&ChildSession{
		Spec: Spec{
			AgentID: "child-cache",
			Task:    "inspect code",
			Limits:  Limits{MaxTurns: 5, OutputLimitTokens: 50},
		},
		Request: agent.RunRequest{
			Prompt: promptWithConversation("initial task"),
			Limits: agent.Limits{MaxTurns: 5, MaxTokens: 50},
		},
		Conversation: []agent.Message{
			{Role: agent.MessageRoleUser, Content: "initial task"},
			{Role: agent.MessageRoleAssistant, Content: "first answer"},
		},
		TurnCount:     1,
		TokenCount:    10,
		ToolCallCount: 0,
		TokenUsage:    TokenUsage{InputTokens: 100, CacheReadTokens: 900, CacheCreateTokens: 0, OutputTokens: 10},
	})

	var capturedEvent *output.DelegationCompleteEvent
	handler := NewFollowUpHandler(SubAgentHandlerDeps{
		SubAgentCfg:  config.SubAgentConfig{MaxTurns: 5, MaxTokens: 50, MaxFollowUps: 100},
		SessionStore: store,
		Events: output.SinkFunc(func(ev output.Event) {
			if ev.Type == output.EventTypeDelegationComplete {
				complete, ok := ev.Payload.(output.DelegationCompleteEvent)
				if ok {
					capturedEvent = &complete
				}
			}
		}),
		Runner: &mockRunner{runFunc: func(_ context.Context, _ agent.RunRequest) (agent.RunState, error) {
			return agent.RunState{
				Conversation: []agent.Message{
					{Role: agent.MessageRoleUser, Content: "initial task"},
					{Role: agent.MessageRoleAssistant, Content: "second answer"},
				},
				TurnCount:         1,
				TokenCount:        5,
				InputTokens:       20,
				CacheReadTokens:   5,
				CacheCreateTokens: 0,
				StopReason:        agent.StopReasonComplete,
			}, nil
		}},
	})

	got, err := handler(context.Background(), map[string]any{
		"agent_id": "child-cache",
		"message":  "continue",
	})
	if err != nil {
		t.Fatalf("handler returned error: %v", err)
	}

	result := got.(tool.ExecutionResult).Value.(Result)
	if result.InputTokens != 120 {
		t.Fatalf("InputTokens=%d, want 120 (prior 100 + run 20)", result.InputTokens)
	}
	if result.CacheReadTokens != 905 {
		t.Fatalf("CacheReadTokens=%d, want 905 (prior 900 + run 5)", result.CacheReadTokens)
	}
	if result.CacheCreateTokens != 0 {
		t.Fatalf("CacheCreateTokens=%d, want 0", result.CacheCreateTokens)
	}

	if capturedEvent == nil {
		t.Fatal("DelegationCompleteEvent was not emitted")
	}
	if capturedEvent.InputTokens != 120 {
		t.Fatalf("event InputTokens=%d, want 120", capturedEvent.InputTokens)
	}
	if capturedEvent.CacheReadTokens != 905 {
		t.Fatalf("event CacheReadTokens=%d, want 905", capturedEvent.CacheReadTokens)
	}
	if capturedEvent.CacheCreateTokens != 0 {
		t.Fatalf("event CacheCreateTokens=%d, want 0", capturedEvent.CacheCreateTokens)
	}

	session, ok := store.Get("child-cache")
	if !ok {
		t.Fatal("session missing after follow-up")
	}
	wantUsage := TokenUsage{InputTokens: 120, CacheReadTokens: 905, CacheCreateTokens: 0, OutputTokens: 15}
	if session.TokenUsage != wantUsage {
		t.Fatalf("stored TokenUsage=%+v, want %+v", session.TokenUsage, wantUsage)
	}
}

func TestFollowUpHandler_FailedRunReportsCumulativeTokenUsage(t *testing.T) {
	t.Parallel()
	store := NewSessionStore()
	store.Save(&ChildSession{
		Spec: Spec{
			AgentID: "child-failed-cache",
			Task:    "inspect code",
			Limits:  Limits{MaxTurns: 5, OutputLimitTokens: 50},
		},
		Request: agent.RunRequest{
			Prompt: promptWithConversation("initial task"),
			Limits: agent.Limits{MaxTurns: 5, MaxTokens: 50},
		},
		Conversation: []agent.Message{
			{Role: agent.MessageRoleUser, Content: "initial task"},
			{Role: agent.MessageRoleAssistant, Content: "first answer"},
		},
		TurnCount:     1,
		TokenCount:    10,
		ToolCallCount: 0,
		TokenUsage:    TokenUsage{InputTokens: 100, CacheReadTokens: 900, CacheCreateTokens: 30, OutputTokens: 10},
	})

	handler := NewFollowUpHandler(SubAgentHandlerDeps{
		SubAgentCfg:  config.SubAgentConfig{MaxTurns: 5, MaxTokens: 50, MaxFollowUps: 100},
		SessionStore: store,
		Runner: &mockRunner{runFunc: func(_ context.Context, _ agent.RunRequest) (agent.RunState, error) {
			return agent.RunState{
				Conversation: []agent.Message{
					{Role: agent.MessageRoleUser, Content: "initial task"},
					{Role: agent.MessageRoleAssistant, Content: "partial answer"},
				},
				TurnCount:         1,
				TokenCount:        5,
				InputTokens:       20,
				CacheReadTokens:   5,
				CacheCreateTokens: 3,
				StopReason:        agent.StopReasonError,
			}, errors.New("provider stream failed")
		}},
	})

	got, err := handler(context.Background(), map[string]any{
		"agent_id": "child-failed-cache",
		"message":  "continue",
	})
	if err != nil {
		t.Fatalf("handler returned error: %v", err)
	}

	result := got.(tool.ExecutionResult).Value.(Result)
	if result.Status != StatusFailed {
		t.Fatalf("Status=%q, want %q", result.Status, StatusFailed)
	}
	if result.TokenCount != 15 {
		t.Fatalf("TokenCount=%d, want 15 (prior 10 + run 5)", result.TokenCount)
	}
	if result.InputTokens != 120 {
		t.Fatalf("InputTokens=%d, want 120 (prior 100 + run 20)", result.InputTokens)
	}
	if result.CacheReadTokens != 905 {
		t.Fatalf("CacheReadTokens=%d, want 905 (prior 900 + run 5)", result.CacheReadTokens)
	}
	if result.CacheCreateTokens != 33 {
		t.Fatalf("CacheCreateTokens=%d, want 33 (prior 30 + run 3)", result.CacheCreateTokens)
	}

	session, ok := store.Get("child-failed-cache")
	if !ok {
		t.Fatal("session missing after follow-up")
	}
	wantUsage := TokenUsage{InputTokens: 120, CacheReadTokens: 905, CacheCreateTokens: 33, OutputTokens: 15}
	if session.TokenUsage != wantUsage {
		t.Fatalf("stored TokenUsage=%+v, want %+v", session.TokenUsage, wantUsage)
	}
}

func TestFollowUpHandler_ReusesOriginalProjectRoot(t *testing.T) {
	t.Parallel()
	// Verify that follow_up reuses the original session's ProjectRoot,
	// which was set from the provisioned worktree path in the original
	// delegate call. This ensures the follow-up call operates in the same
	// isolated worktree, not a fresh location.

	originalProjectRoot := "/tmp/.steiner/worktrees/original-agent"

	store := NewSessionStore()
	store.Save(&ChildSession{
		Spec: Spec{
			AgentID: "code-agent",
			Task:    "implement feature",
		},
		Request: agent.RunRequest{
			Prompt: prompt.AssemblyOptions{
				ProjectRoot:  originalProjectRoot,
				Conversation: []provider.Message{{Role: provider.MessageRoleUser, Content: "initial task"}},
			},
			Limits: agent.Limits{MaxTurns: 2, MaxTokens: 100},
		},
		Conversation: []agent.Message{
			{Role: agent.MessageRoleUser, Content: "initial task"},
			{Role: agent.MessageRoleAssistant, Content: "first answer"},
		},
		TurnCount:  1,
		TokenCount: 50,
	})

	var capturedReq agent.RunRequest
	handler := NewFollowUpHandler(SubAgentHandlerDeps{
		SubAgentCfg:  config.SubAgentConfig{MaxTurns: 5, MaxTokens: 100, MaxFollowUps: 100},
		SessionStore: store,
		Runner: &mockRunner{runFunc: func(_ context.Context, req agent.RunRequest) (agent.RunState, error) {
			capturedReq = req
			return agent.RunState{
				Conversation: []agent.Message{
					{Role: agent.MessageRoleUser, Content: "initial task"},
					{Role: agent.MessageRoleAssistant, Content: "first answer"},
					{Role: agent.MessageRoleUser, Content: "continue"},
					{Role: agent.MessageRoleAssistant, Content: "second answer"},
				},
				TurnCount:  2,
				TokenCount: 75,
				StopReason: agent.StopReasonComplete,
			}, nil
		}},
	})

	_, err := handler(context.Background(), map[string]any{
		"agent_id": "code-agent",
		"message":  "continue with more detail",
	})
	if err != nil {
		t.Fatalf("handler returned error: %v", err)
	}

	// The follow-up request should preserve the original ProjectRoot from the session.
	if capturedReq.Prompt.ProjectRoot != originalProjectRoot {
		t.Errorf("follow-up ProjectRoot = %q, want %q (original worktree path)",
			capturedReq.Prompt.ProjectRoot, originalProjectRoot)
	}
}

func TestFollowUpHandler_EnforcesMaxFollowUps(t *testing.T) {
	t.Parallel()
	store := NewSessionStore()
	store.Save(&ChildSession{
		Spec: Spec{
			AgentID:   "child-max",
			AgentType: AgentTypeReview,
			Task:      "inspect code",
		},
		Request: agent.RunRequest{
			Prompt: promptWithConversation("initial task"),
			Limits: agent.Limits{MaxTurns: 2, MaxTokens: 9},
		},
		Conversation: []agent.Message{
			{Role: agent.MessageRoleUser, Content: "initial task"},
			{Role: agent.MessageRoleAssistant, Content: "first answer"},
		},
		TurnCount:     1,
		TokenCount:    10,
		ToolCallCount: 0,
		FollowUpCount: 0,
	})

	events := &recordingEventSink{}
	handler := NewFollowUpHandler(SubAgentHandlerDeps{
		SubAgentCfg:  config.SubAgentConfig{MaxTurns: 5, MaxTokens: 50, MaxFollowUps: 2},
		Events:       events,
		SessionStore: store,
		Runner: &mockRunner{runFunc: func(_ context.Context, req agent.RunRequest) (agent.RunState, error) {
			return agent.RunState{
				Conversation: req.SourceConversation,
				TurnCount:    2,
				TokenCount:   15,
				StopReason:   agent.StopReasonComplete,
			}, nil
		}},
	})

	first, err := handler(context.Background(), map[string]any{"agent_id": "child-max", "message": "follow up one"})
	if err != nil {
		t.Fatalf("first follow-up error: %v", err)
	}
	if first == nil {
		t.Fatal("first follow-up returned nil result")
	}

	second, err := handler(context.Background(), map[string]any{"agent_id": "child-max", "message": "follow up two"})
	if err != nil {
		t.Fatalf("second follow-up error: %v", err)
	}
	if second == nil {
		t.Fatal("second follow-up returned nil result")
	}

	third, err := handler(context.Background(), map[string]any{"agent_id": "child-max", "message": "follow up three"})
	if err == nil {
		t.Fatal("third follow-up should have returned error at max ceiling")
	}
	if third != nil {
		t.Fatalf("third follow-up returned non-nil result: %v", third)
	}

	want := `follow_up: agent "child-max" has reached the maximum of 2 follow-up resumes`
	if !strings.Contains(err.Error(), want) {
		t.Fatalf("error message = %q, want to contain %q", err.Error(), want)
	}

	startedEventsAfterRefusal := startedEvents(events.Events())
	if len(startedEventsAfterRefusal) != 2 {
		t.Fatalf("DelegationStartedEvent count = %d, want 2 (refusing third follow-up means no event emitted for it)", len(startedEventsAfterRefusal))
	}
}

func TestFollowUpHandler_CountsAttemptsTowardCeiling(t *testing.T) {
	t.Parallel()
	store := NewSessionStore()
	store.Save(&ChildSession{
		Spec: Spec{
			AgentID:   "child-counted",
			AgentType: AgentTypeReview,
			Task:      "inspect code",
		},
		Request: agent.RunRequest{
			Prompt: promptWithConversation("initial task"),
			Limits: agent.Limits{MaxTurns: 2, MaxTokens: 9},
		},
		Conversation: []agent.Message{
			{Role: agent.MessageRoleUser, Content: "initial task"},
			{Role: agent.MessageRoleAssistant, Content: "first answer"},
		},
		TurnCount:     1,
		TokenCount:    10,
		ToolCallCount: 0,
		FollowUpCount: 0,
	})

	handler := NewFollowUpHandler(SubAgentHandlerDeps{
		SubAgentCfg:  config.SubAgentConfig{MaxTurns: 5, MaxTokens: 50, MaxFollowUps: 2},
		SessionStore: store,
		Runner: &mockRunner{runFunc: func(_ context.Context, req agent.RunRequest) (agent.RunState, error) {
			return agent.RunState{
				Conversation: req.SourceConversation,
				TurnCount:    2,
				TokenCount:   15,
				StopReason:   agent.StopReasonComplete,
			}, nil
		}},
		Events: &recordingEventSink{},
	})

	call := 0
	for call = 0; call < 3; call++ {
		_, err := handler(context.Background(), map[string]any{
			"agent_id": "child-counted",
			"message":  fmt.Sprintf("follow-up %d", call+1),
		})
		if call < 2 {
			if err != nil {
				t.Fatalf("call %d: unexpected error: %v", call+1, err)
			}
		} else {
			if err == nil {
				t.Fatalf("call 3: expected error at ceiling, got nil")
			}
			if !strings.Contains(err.Error(), "has reached the maximum of 2 follow-up resumes") {
				t.Fatalf("call 3: error = %q, want 'reached the maximum'", err.Error())
			}
		}
	}

	session, ok := store.Get("child-counted")
	if !ok {
		t.Fatal("session missing")
	}
	if session.FollowUpCount != 2 {
		t.Fatalf("final FollowUpCount=%d, want 2 (ceiling enforced, no attempt 3)", session.FollowUpCount)
	}
}

// TestFollowUpHandler_TracesToolCallsAfterFirstRunClosedWriter guards against
// follow-up runs silently losing tool-call tracing once the first run has
// closed the child's trace writer.
func TestFollowUpHandler_TracesToolCallsAfterFirstRunClosedWriter(t *testing.T) {
	traceRoot := t.TempDir()
	const agentID = "child-trace-fu"
	writer := newToolCallTraceWriter(traceRoot, agentID, "sess-fu")
	if writer == nil {
		t.Fatal("newToolCallTraceWriter returned nil")
	}
	registerToolCallTraceWriter(agentID, writer)
	t.Cleanup(func() { removeAndCloseToolCallTraceWriter(agentID) })
	// First run ends: SpawnDelegate reads counters and closes the writer.
	if fields := toolCallTraceFields(agentID); fields == nil {
		t.Fatal("toolCallTraceFields returned nil for registered writer")
	}

	store := NewSessionStore()
	store.Save(&ChildSession{
		Spec: Spec{AgentID: agentID, Task: "inspect"},
		Request: agent.RunRequest{
			Prompt: promptWithConversation("initial task"),
			Events: withToolCallTrace(nil, writer),
			Limits: agent.Limits{MaxTurns: 1, MaxTokens: 1},
		},
		Conversation: []agent.Message{{Role: agent.MessageRoleUser, Content: "initial task"}},
		TurnCount:    1,
	})

	handler := NewFollowUpHandler(SubAgentHandlerDeps{
		SubAgentCfg:  config.SubAgentConfig{MaxTurns: 5, MaxTokens: 50, MaxFollowUps: 100},
		SessionStore: store,
		Runner: &mockRunner{runFunc: func(_ context.Context, req agent.RunRequest) (agent.RunState, error) {
			now := time.Now()
			req.Events.Emit(output.Event{Timestamp: now, Payload: output.ToolCallStartedEvent{Turn: 2, Tool: "read", CallID: "c1"}})
			req.Events.Emit(output.Event{Timestamp: now, Payload: output.ToolCallFinishedEvent{Turn: 2, Tool: "read", CallID: "c1", Result: "ok"}})
			return agent.RunState{
				Conversation: providerToAgentMessages(req.Prompt.Conversation),
				TurnCount:    2,
				StopReason:   agent.StopReasonComplete,
			}, nil
		}},
	})
	if _, err := handler(context.Background(), map[string]any{"agent_id": agentID, "message": "again"}); err != nil {
		t.Fatalf("follow-up error: %v", err)
	}

	data, err := os.ReadFile(writer.path)
	if err != nil {
		t.Fatalf("read trace file: %v", err)
	}
	if got := strings.Count(string(data), `"tool":"read"`); got != 1 {
		t.Fatalf("trace file has %d read lines, want 1; contents: %q", got, data)
	}
}

// TestFollowUpHandler_ReattachesVisionImagesOnly verifies that a vision
// follow-up re-sends the stored image payload on the appended final message,
// while a non-vision follow-up carries no image.
func TestFollowUpHandler_ReattachesVisionImagesOnly(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name      string
		agentType AgentType
		images    []provider.ImageBlock
		wantData  string
	}{
		{
			name:      "vision reattaches the stored image",
			agentType: AgentTypeVision,
			images:    []provider.ImageBlock{{ID: "img-1", FilePath: "/tmp/a.png", MediaType: "image/png", Data: "vision-image-data"}},
			wantData:  "vision-image-data",
		},
		{
			name:      "non-vision follow-up carries no image",
			agentType: AgentTypeReview,
			images:    []provider.ImageBlock{{ID: "img-1", FilePath: "/tmp/a.png", MediaType: "image/png", Data: "review-image-data"}},
			wantData:  "",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			store := NewSessionStore()
			store.Save(&ChildSession{
				Spec: Spec{
					AgentID:   "child-img",
					AgentType: tt.agentType,
					Task:      "look at the image",
					Images:    tt.images,
					Limits:    Limits{MaxTurns: 2, OutputLimitTokens: 9},
				},
				Request: agent.RunRequest{
					Prompt: promptWithConversation("initial task"),
					Limits: agent.Limits{MaxTurns: 2, MaxTokens: 9},
				},
				Conversation: []agent.Message{
					{Role: agent.MessageRoleUser, Content: "initial task"},
					{Role: agent.MessageRoleAssistant, Content: "first answer"},
				},
				TurnCount: 2,
			})

			var capturedReq agent.RunRequest
			handler := NewFollowUpHandler(SubAgentHandlerDeps{
				SubAgentCfg:  config.SubAgentConfig{MaxTurns: 7, MaxTokens: 77, MaxFollowUps: 100},
				Events:       &recordingEventSink{},
				SessionStore: store,
				Runner: &mockRunner{runFunc: func(_ context.Context, req agent.RunRequest) (agent.RunState, error) {
					capturedReq = req
					return agent.RunState{
						Conversation: []agent.Message{
							{Role: agent.MessageRoleUser, Content: "initial task"},
							{Role: agent.MessageRoleAssistant, Content: "first answer"},
							{Role: agent.MessageRoleUser, Content: "another question"},
							{Role: agent.MessageRoleAssistant, Content: "second answer"},
						},
						TurnCount:  3,
						StopReason: agent.StopReasonComplete,
					}, nil
				}},
			})

			if _, err := handler(context.Background(), map[string]any{
				"agent_id": "child-img",
				"message":  "another question",
			}); err != nil {
				t.Fatalf("handler returned error: %v", err)
			}

			last := capturedReq.SourceConversation[len(capturedReq.SourceConversation)-1]
			if last.Content != "another question" {
				t.Fatalf("last message content = %q, want appended follow-up", last.Content)
			}
			gotData := ""
			if len(last.Images) == 1 {
				gotData = last.Images[0].Data
			}
			if gotData != tt.wantData {
				t.Fatalf("follow-up image data = %q, want %q", gotData, tt.wantData)
			}
		})
	}
}

// newFollowUpContextFromFixture builds a saved child session, a supervisor
// scope that owns it, and a complete result for child-2 when extraResult is
// set. The caller's context_from references are classified against that scope.
func newFollowUpContextFromFixture(t *testing.T, extraResult bool, runner AgentRunner) (SubAgentHandlerDeps, *Supervisor, string) {
	t.Helper()
	store := NewSessionStore()
	store.Save(&ChildSession{
		Spec: Spec{AgentID: "child-1", AgentType: AgentTypeReview, Task: "inspect code"},
		Request: agent.RunRequest{
			Prompt: promptWithConversation("initial task"),
			Limits: agent.Limits{MaxTurns: 2, MaxTokens: 9},
		},
		Conversation: []agent.Message{
			{Role: agent.MessageRoleUser, Content: "initial task"},
			{Role: agent.MessageRoleAssistant, Content: "first answer"},
		},
		TurnCount:  1,
		TokenCount: 10,
	})
	s := NewSupervisor(SupervisorOptions{MaxParallel: 1})
	scope := newOutputScope(s)
	putOutputRecord(t, s, scope, agent.SubAgentOutput{
		AgentID: "child-1", AgentType: string(AgentTypeReview), Status: string(StatusComplete), BatchID: testBatchID(1), Output: "first answer", Origin: s.origin,
	})
	if extraResult {
		putOutputRecord(t, s, scope, agent.SubAgentOutput{
			AgentID: "child-2", AgentType: string(AgentTypeExplore), Status: string(StatusComplete), BatchID: testBatchID(1), Output: "found the parser", Origin: s.origin,
		})
	}
	deps := SubAgentHandlerDeps{
		SubAgentCfg:  config.SubAgentConfig{MaxTurns: 5, MaxTokens: 100, MaxFollowUps: 10},
		Events:       noopEventSink{},
		SessionStore: store,
		Supervisor:   s,
		GroupScope:   scope,
		Runner:       runner,
	}
	return deps, s, scope
}

func TestBuildContinuationRequestInheritedSection(t *testing.T) {
	base := agent.RunRequest{}
	conversation := []agent.Message{{Role: agent.MessageRoleUser, Content: "initial task"}}
	limits := Limits{MaxTurns: 3}
	plain := buildContinuationRequest(base, conversation, agent.LastMainRequest{}, "continue", nil, 2, limits)
	empty := buildContinuationRequestWithInherited(base, conversation, agent.LastMainRequest{}, "continue", "", nil, 2, limits)
	if !reflect.DeepEqual(plain, empty) {
		t.Fatal("an empty inherited section changed the continuation request")
	}
	plainLast := plain.SourceConversation[len(plain.SourceConversation)-1]
	if plainLast.Content != "continue" || plainLast.RequestText != "" {
		t.Fatalf("plain last message = %#v, want message content only", plainLast)
	}

	inherited := buildContinuationRequestWithInherited(base, conversation, agent.LastMainRequest{}, "continue", "SECTION", nil, 2, limits)
	if len(inherited.SourceConversation) != len(plain.SourceConversation) {
		t.Fatalf("source conversation length = %d, want %d", len(inherited.SourceConversation), len(plain.SourceConversation))
	}
	inheritedLast := inherited.SourceConversation[len(inherited.SourceConversation)-1]
	if inheritedLast.Content != "continue\n\nSECTION" {
		t.Fatalf("inherited last content = %q, want the section after the message", inheritedLast.Content)
	}
	if inheritedLast.RequestText != "continue" {
		t.Fatalf("inherited last RequestText = %q, want only the message", inheritedLast.RequestText)
	}
}

func TestBuildContinuationRequestPreservesRequireImages(t *testing.T) {
	t.Parallel()
	base := agent.RunRequest{RequireImages: true}
	continuation := buildContinuationRequest(base, nil, agent.LastMainRequest{}, "continue", []provider.ImageBlock{{MediaType: "image/png", Data: "abc"}}, 1, Limits{MaxTurns: 2})
	if !continuation.RequireImages {
		t.Fatal("follow-up request lost RequireImages")
	}
}

func TestFollowUpAfterVisionLatchFailsClosed(t *testing.T) {
	t.Parallel()
	prov := &fakeProvider{responses: []provider.ChatResponse{{
		Message: provider.Message{Role: provider.MessageRoleAssistant, Content: "should not run"},
	}}}
	deps := SubAgentHandlerDeps{
		SubAgentCfg:   config.SubAgentConfig{MaxFollowUps: 10, MaxTurns: 5, MaxTokens: 100},
		ParentReg:     tool.NewRegistry(tool.ToolDef{Name: "read", Handler: func(context.Context, map[string]any) (any, error) { return nil, nil }}),
		Provider:      prov,
		ResolvedModel: provider.ResolvedModel{Alias: "vision-model", BackendModelID: "vision-model"},
		Events:        noopEventSink{},
		WorkDir:       t.TempDir(),
	}
	image := provider.ImageBlock{MediaType: "image/png", Data: "abc"}
	spec := Spec{
		AgentID:   "child-vision",
		AgentType: AgentTypeVision,
		Task:      "describe the image",
		Images:    []provider.ImageBlock{image},
		Limits:    Limits{MaxTurns: 1},
	}
	override := ChildBootstrapOverrides{
		AgentType:     AgentTypeVision,
		AllowedTools:  []string{"read"},
		Provider:      prov,
		ResolvedModel: deps.ResolvedModel,
	}
	req, _, err := BuildChildRun(context.Background(), deps, override, spec)
	if err != nil {
		t.Fatalf("BuildChildRun() error = %v", err)
	}
	if !req.RequireImages {
		t.Fatal("initial vision request did not set RequireImages")
	}
	req.VisionCapabilities.LatchIncapable(req.ResolvedModel.Alias)
	if got := req.VisionCapabilities.Get(req.ResolvedModel.Alias); got != agent.VisionIncapable {
		t.Fatalf("capability = %v, want VisionIncapable", got)
	}

	store := NewSessionStore()
	store.Save(&ChildSession{
		Spec:         spec,
		Request:      req,
		Conversation: []agent.Message{{Role: agent.MessageRoleUser, Content: "initial task"}},
		TurnCount:    1,
	})
	var followReq agent.RunRequest
	realRunner := agent.NewRunner()
	deps.SessionStore = store
	deps.Runner = &mockRunner{runFunc: func(ctx context.Context, req agent.RunRequest) (agent.RunState, error) {
		followReq = req
		return realRunner.Run(ctx, req)
	}}

	raw, err := NewFollowUpHandler(deps)(context.Background(), map[string]any{
		"agent_id": "child-vision",
		"message":  "continue",
	})
	if err != nil {
		t.Fatalf("follow-up handler error = %v", err)
	}
	if !followReq.RequireImages {
		t.Fatal("follow-up request lost RequireImages")
	}
	if got := followReq.VisionCapabilities.Get(followReq.ResolvedModel.Alias); got != agent.VisionIncapable {
		t.Fatalf("follow-up capability = %v, want VisionIncapable", got)
	}
	if prov.callCount != 0 {
		t.Fatalf("provider calls = %d, want 0 after a latched incapability", prov.callCount)
	}
	execution, ok := raw.(tool.ExecutionResult)
	if !ok {
		t.Fatalf("result type = %T, want tool.ExecutionResult", raw)
	}
	result, ok := execution.Value.(Result)
	if !ok {
		t.Fatalf("result value = %T, want delegation.Result", execution.Value)
	}
	if result.Status != StatusFailed {
		t.Fatalf("status = %q, want failed", result.Status)
	}
	if !strings.Contains(result.Reason, agent.ErrImagesRequired.Error()) {
		t.Fatalf("reason = %q, want ErrImagesRequired text", result.Reason)
	}
}

func TestFollowUpHandler_ContextFromAppendsInheritedSection(t *testing.T) {
	var captured agent.RunRequest
	deps, s, scope := newFollowUpContextFromFixture(t, true, &mockRunner{runFunc: func(_ context.Context, req agent.RunRequest) (agent.RunState, error) {
		captured = req
		return successRunState(), nil
	}})
	record, ok := recordFor(t, s, scope, "child-2")
	if !ok {
		t.Fatal("child-2 record missing from the fixture")
	}
	_, err := NewFollowUpHandler(deps)(batchCtx(testBatchID(9)), map[string]any{
		"agent_id":     "child-1",
		"message":      "continue",
		"context_from": []any{"child-2"},
	})
	if err != nil {
		t.Fatalf("handler error: %v", err)
	}
	last := captured.SourceConversation[len(captured.SourceConversation)-1]
	want := "continue\n\n" + inheritedSection(renderInheritedBlocks([]agent.SubAgentOutput{record}))
	if last.Content != want {
		t.Fatalf("last message content =\n%q\nwant\n%q", last.Content, want)
	}
	if last.RequestText != "continue" {
		t.Fatalf("last RequestText = %q, want only the message", last.RequestText)
	}
}

func TestFollowUpHandler_ContextFromRejectsBeforeDispatch(t *testing.T) {
	tests := []struct {
		name     string
		ids      []any
		wantLine string
	}{
		{
			name:     "unknown",
			ids:      []any{"child-9"},
			wantLine: "child-9 is not a known sub-agent result in this conversation",
		},
		{
			name:     "self",
			ids:      []any{"child-1"},
			wantLine: "child-1 is the agent being resumed and already holds its own output; remove it",
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			runs := 0
			deps, _, _ := newFollowUpContextFromFixture(t, false, &mockRunner{runFunc: func(_ context.Context, _ agent.RunRequest) (agent.RunState, error) {
				runs++
				return successRunState(), nil
			}})
			_, err := NewFollowUpHandler(deps)(batchCtx(testBatchID(9)), map[string]any{
				"agent_id":     "child-1",
				"message":      "continue",
				"context_from": tc.ids,
			})
			if err == nil || !strings.Contains(err.Error(), "follow_up: context_from rejected, nothing was dispatched:") {
				t.Fatalf("handler error = %v, want a context_from rejection", err)
			}
			if !strings.Contains(err.Error(), tc.wantLine) {
				t.Fatalf("handler error = %v, want line %q", err, tc.wantLine)
			}
			if !tool.IsModelGuidance(err) {
				t.Fatal("context_from rejection is not model guidance")
			}
			if runs != 0 {
				t.Fatalf("runner calls = %d, want 0", runs)
			}
		})
	}
}

// TestFollowUpHandler_ReportsOnlyThisRunsAnswer pins run-local output
// attribution end to end: the stored earlier answer is never reported as the
// follow-up's output when the follow-up produced no assistant message.
func TestFollowUpHandler_ReportsOnlyThisRunsAnswer(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name       string
		run        func(agent.RunRequest) (agent.RunState, error)
		wantOutput string
	}{
		{
			name: "no new assistant message",
			run: func(req agent.RunRequest) (agent.RunState, error) {
				return agent.RunState{Conversation: req.SourceConversation, TurnCount: 2, StopReason: agent.StopReasonComplete}, nil
			},
			wantOutput: "",
		},
		{
			name: "failed before answering",
			run: func(req agent.RunRequest) (agent.RunState, error) {
				return agent.RunState{Conversation: req.SourceConversation, TurnCount: 2, StopReason: agent.StopReasonError}, errors.New("provider failed")
			},
			wantOutput: "",
		},
		{
			name: "new answer",
			run: func(req agent.RunRequest) (agent.RunState, error) {
				conversation := append(append([]agent.Message{}, req.SourceConversation...),
					agent.Message{Role: agent.MessageRoleAssistant, Content: "second answer", Turn: 3})
				return agent.RunState{Conversation: conversation, TurnCount: 3, StopReason: agent.StopReasonComplete}, nil
			},
			wantOutput: "second answer",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			store := NewSessionStore()
			store.Save(&ChildSession{
				Spec:    Spec{AgentID: "child-answer", AgentType: AgentTypeReview, Task: "inspect"},
				Request: agent.RunRequest{Prompt: promptWithConversation("initial task")},
				Conversation: []agent.Message{
					{Role: agent.MessageRoleUser, Content: "initial task"},
					{Role: agent.MessageRoleAssistant, Content: "first answer", Turn: 2},
				},
				TurnCount: 2,
			})
			handler := NewFollowUpHandler(SubAgentHandlerDeps{
				SubAgentCfg:  config.SubAgentConfig{MaxTurns: 5, MaxTokens: 50, MaxFollowUps: 100},
				SessionStore: store,
				Runner: &mockRunner{runFunc: func(_ context.Context, req agent.RunRequest) (agent.RunState, error) {
					return tt.run(req)
				}},
			})

			got, err := handler(context.Background(), map[string]any{
				"agent_id": "child-answer",
				"message":  "continue",
			})
			if err != nil {
				t.Fatalf("handler returned error: %v", err)
			}
			result, ok := got.(tool.ExecutionResult).Value.(Result)
			if !ok {
				t.Fatalf("result value = %T, want Result", got)
			}
			if result.Output != tt.wantOutput {
				t.Errorf("output = %q, want %q", result.Output, tt.wantOutput)
			}
		})
	}
}
