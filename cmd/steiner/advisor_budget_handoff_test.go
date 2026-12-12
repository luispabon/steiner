package main

import (
	"context"
	"fmt"
	"io"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/spf13/cobra"

	"github.com/luispabon/steiner/internal/advisor"
	"github.com/luispabon/steiner/internal/config"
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
// session and TUI built by the CLI seams with the runtime advisor state that
// BuildDelegateRegistry receives. It exhausts the parent budget, proves a
// later same-session turn is refused, accepts a workflow handoff through the
// real TUI modal, and proves the TUI's settlement clears the conversation and
// starts the next phase with a fresh advisor budget.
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
	accepted := make(chan struct{}, 1)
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
			switch event.Type {
			case output.EventTypeWorkflowHandoffRequested:
				signalOnce(requested)
			case output.EventTypeWorkflowHandoffAccepted:
				signalOnce(accepted)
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

	cmd := &cobra.Command{}
	cmd.SetContext(context.Background())
	app, err := buildInteractiveApp(cmd, &cliFlags{}, rt, sess)
	if err != nil {
		t.Fatalf("buildInteractiveApp() error = %v", err)
	}
	sess.DisplaySink().Set(app.EventSink())
	prog := app.NewProgram(
		tea.WithInput(strings.NewReader("")),
		tea.WithOutput(io.Discard),
		tea.WithoutRenderer(),
		tea.WithoutSignalHandler(),
		tea.WithWindowSize(120, 40),
	)
	done := make(chan struct{}, 1)
	go func() {
		_, _ = prog.Run()
		done <- struct{}{}
	}()
	t.Cleanup(func() {
		prog.Quit()
		select {
		case <-done:
		case <-time.After(5 * time.Second):
		}
	})
	// Send is a barrier: it returns once the loop has taken the message, so the
	// model has its window size before runtime events arrive.
	prog.Send(tea.WindowSizeMsg{Width: 120, Height: 40})

	submit(t, sess, "first turn")
	waitRuns(t, sess)
	if got := toolResultInConversation(sess.Conversation(), "advisor-1"); !strings.Contains(got, "advisor guidance 1") {
		t.Fatalf("first advisor result = %q, want guidance from the model", got)
	}
	if got := prov.advisorCallCount(); got != 1 {
		t.Fatalf("advisor model calls after first turn = %d, want 1", got)
	}
	sessionBeforeHandoff := sess.SessionID()

	submit(t, sess, "second turn")
	waitRuns(t, sess)
	if got := sess.SessionID(); got != sessionBeforeHandoff {
		t.Fatalf("session id after the refused turn = %q, want the same session %q", got, sessionBeforeHandoff)
	}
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

	// Drive the real TUI. Until the model consumes the requested event the
	// composer is empty, so a stray Enter is a no-op; once the modal owns the
	// keyboard the same Enter accepts the handoff. Retrying keeps the test
	// independent of how many messages the event loop processes first.
	acceptDeadline := time.After(10 * time.Second)
	enterTicker := time.NewTicker(5 * time.Millisecond)
	defer enterTicker.Stop()
accept:
	for {
		select {
		case <-accepted:
			break accept
		case <-acceptDeadline:
			t.Fatal("TUI did not accept the workflow handoff")
		case <-enterTicker.C:
			prog.Send(tea.KeyPressMsg{Code: tea.KeyEnter})
		}
	}

	// The TUI settles the accepted handoff by waiting for the run, clearing
	// the conversation and launching the next phase. The launched phase's
	// first advisor call proves the settlement reset the budget.
	waitForCondition(t, 20*time.Second, "post-handoff advisor call", func() bool {
		return prov.advisorCallCount() >= 2
	})
	waitRuns(t, sess)

	conv := sess.Conversation()
	got := toolResultInConversation(conv, "advisor-3")
	if strings.Contains(got, advisor.BudgetExhaustedMessagePrefix) {
		t.Fatalf("post-handoff advisor result = %q, want a fresh budget", got)
	}
	if !strings.Contains(got, "advisor guidance 2") {
		t.Fatalf("post-handoff advisor result = %q, want guidance from the model", got)
	}
	if got := prov.advisorCallCount(); got != 2 {
		t.Fatalf("advisor model calls after the handoff = %d, want 2", got)
	}
	if got := sess.SessionID(); got == sessionBeforeHandoff {
		t.Fatalf("session id after the handoff = %q, want the settlement clear to start a new session", got)
	}
	var transcript strings.Builder
	for _, msg := range conv {
		transcript.WriteString(msg.Content)
		transcript.WriteString("\n")
	}
	if got := transcript.String(); !strings.Contains(got, "/implement .steiner/plans/step-2") {
		t.Fatalf("post-handoff transcript does not carry the launched workflow prompt:\n%s", got)
	}
	if got := transcript.String(); strings.Contains(got, "second turn") {
		t.Fatalf("post-handoff transcript still carries the pre-handoff conversation:\n%s", got)
	}
}

func signalOnce(ch chan struct{}) {
	select {
	case ch <- struct{}{}:
	default:
	}
}

func waitForCondition(t *testing.T, timeout time.Duration, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", what)
}
