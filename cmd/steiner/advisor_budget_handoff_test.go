package main

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/luispabon/steiner/internal/advisor"
	"github.com/luispabon/steiner/internal/config"
	"github.com/luispabon/steiner/internal/interactive"
	"github.com/luispabon/steiner/internal/output"
	"github.com/luispabon/steiner/internal/provider"
	"github.com/luispabon/steiner/internal/session"
)

// advisorBudgetProvider scripts main-agent turns and answers advisor requests,
// which carry no tools, with a distinct note so the test can see which handler
// reached the model.
type advisorBudgetProvider struct {
	mu           sync.Mutex
	mainSteps    []func(provider.ChatRequest) provider.ChatResponse
	advisorCalls int
}

func (p *advisorBudgetProvider) ChatCompletion(_ context.Context, req provider.ChatRequest) (provider.ChatResponse, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if !requestHasTool(req, advisor.ToolName) {
		p.advisorCalls++
		return textResponse(fmt.Sprintf("advisor guidance %d", p.advisorCalls)), nil
	}
	if len(p.mainSteps) == 0 {
		return provider.ChatResponse{}, fmt.Errorf("unscripted main-agent request")
	}
	step := p.mainSteps[0]
	p.mainSteps = p.mainSteps[1:]
	return step(req), nil
}

func (p *advisorBudgetProvider) StreamChatCompletion(context.Context, provider.ChatRequest) (<-chan provider.ChatChunk, error) {
	return nil, fmt.Errorf("stream not used")
}

func (p *advisorBudgetProvider) SupportsUsageStats() bool { return false }

func (p *advisorBudgetProvider) advisorCallCount() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.advisorCalls
}

func requestHasTool(req provider.ChatRequest, name string) bool {
	for _, spec := range req.Tools {
		if spec.Function.Name == name {
			return true
		}
	}
	return false
}

// TestCLIAdvisorBudgetResetsOnAcceptedWorkflowHandoff drives the interactive
// session built by the CLI seams with the runtime advisor state that
// BuildDelegateRegistry receives. It exhausts the parent budget, proves a
// later same-session turn is refused, accepts a workflow handoff, and proves
// the first advisor call after the handoff settlement clear reaches the model.
func TestCLIAdvisorBudgetResetsOnAcceptedWorkflowHandoff(t *testing.T) {
	prov := &advisorBudgetProvider{mainSteps: []func(provider.ChatRequest) provider.ChatResponse{
		step(toolCallsResponse(provider.ToolCall{ID: "advisor-1", Name: advisor.ToolName, Arguments: map[string]any{}})),
		step(textResponse("first turn done")),
		step(toolCallsResponse(provider.ToolCall{ID: "advisor-2", Name: advisor.ToolName, Arguments: map[string]any{}})),
		step(textResponse("second turn done")),
		step(toolCallsResponse(provider.ToolCall{ID: "handoff", Name: "workflow_handoff", Arguments: map[string]any{
			"next": "implement", "target": ".steiner/plans/step-2",
		}})),
		step(toolCallsResponse(provider.ToolCall{ID: "advisor-3", Name: advisor.ToolName, Arguments: map[string]any{}})),
		step(textResponse("after handoff done")),
	}}

	workDir := t.TempDir()
	plansDir := filepath.Join(workDir, ".steiner", "plans", "step-2")
	mustMkdirAll(t, plansDir)
	writeFile(t, filepath.Join(plansDir, "overview.md"), "overview")
	writeFile(t, filepath.Join(plansDir, "plan.yaml"), "steps: []")

	cfg := testRuntimeConfig("test-model")
	model := cfg.Models.Definitions["test-model"]
	model.Advanced.Limits.ContextWindow = 200_000
	model.Advanced.Limits.MaxOutputTokens = 4096
	cfg.Models.Definitions["test-model"] = model
	cfg.Limits.MaxTurns = 10
	cfg.Limits.MaxTokens = 1_000_000
	cfg.Advisor = config.AdvisorConfig{Enabled: true, MaxUsesPerRun: 1}

	requested := make(chan struct{}, 1)
	store, err := session.NewStore(t.TempDir())
	if err != nil {
		t.Fatalf("session.NewStore() error = %v", err)
	}
	rt := cliRuntime{
		cfg:          cfg,
		provider:     prov,
		workDir:      workDir,
		homeDir:      t.TempDir(),
		sessionStore: store,
		events: output.SinkFunc(func(event output.Event) {
			if event.Type == output.EventTypeWorkflowHandoffRequested {
				select {
				case requested <- struct{}{}:
				default:
				}
			}
		}),
		advisorState: advisor.NewSharedState(),
	}
	sess, err := buildInteractiveSession(rt)
	if err != nil {
		t.Fatalf("buildInteractiveSession() error = %v", err)
	}
	rt = buildInteractiveRuntime(rt, sess)
	wireInteractiveRunner(rt, sess)
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		sess.Close(ctx)
	})

	submit(t, sess, "first turn")
	waitRuns(t, sess)
	if got := toolResultInConversation(sess.Conversation(), "advisor-1"); !strings.Contains(got, "advisor guidance 1") {
		t.Fatalf("first advisor result = %q, want guidance from the model", got)
	}
	if got := prov.advisorCallCount(); got != 1 {
		t.Fatalf("advisor model calls after first turn = %d, want 1", got)
	}

	submit(t, sess, "second turn")
	waitRuns(t, sess)
	if got := toolResultInConversation(sess.Conversation(), "advisor-2"); !strings.Contains(got, advisor.BudgetExhaustedMessagePrefix) {
		t.Fatalf("second same-session advisor result = %q, want the budget-exhausted refusal", got)
	}
	if got := prov.advisorCallCount(); got != 1 {
		t.Fatalf("advisor model calls after the refused turn = %d, want 1", got)
	}

	submit(t, sess, "hand off")
	select {
	case <-requested:
	case <-time.After(10 * time.Second):
		t.Fatal("workflow handoff request was not emitted")
	}
	if err := sess.Handle(context.Background(), interactive.SubmitWorkflowHandoff{Decision: "accept"}); err != nil {
		t.Fatalf("accept workflow handoff: %v", err)
	}
	waitRuns(t, sess)

	// The accepted handoff settlement clears the conversation before starting
	// the next phase; these are the same session actions it issues.
	if err := sess.Handle(context.Background(), interactive.ClearConversation{}); err != nil {
		t.Fatalf("handoff settlement clear: %v", err)
	}
	submit(t, sess, "after handoff")
	waitRuns(t, sess)

	got := toolResultInConversation(sess.Conversation(), "advisor-3")
	if strings.Contains(got, advisor.BudgetExhaustedMessagePrefix) {
		t.Fatalf("post-handoff advisor result = %q, want a fresh budget", got)
	}
	if !strings.Contains(got, "advisor guidance 2") {
		t.Fatalf("post-handoff advisor result = %q, want guidance from the model", got)
	}
	if got := prov.advisorCallCount(); got != 2 {
		t.Fatalf("advisor model calls after the handoff = %d, want 2", got)
	}
}
