package main

import (
	"context"
	"fmt"
	"io"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/spf13/cobra"

	"github.com/luispabon/steiner/internal/agent"
	"github.com/luispabon/steiner/internal/config"
	"github.com/luispabon/steiner/internal/delegation"
	"github.com/luispabon/steiner/internal/evt"
	"github.com/luispabon/steiner/internal/oneshot"
	"github.com/luispabon/steiner/internal/output"
	"github.com/luispabon/steiner/internal/provider"
)

// scopeScript is a provider whose parent turns follow a script and whose child
// turns return immediately, recording each child request so tests can assert
// that a follow_up resumed the stored conversation. Parent requests carry the
// sub_agent tool; children never do.
type scopeScript struct {
	mu     sync.Mutex
	parent []func(provider.ChatRequest) provider.ChatResponse
	// parentHandler, when set, answers every parent request instead of parent.
	// A stateful handler suits a run whose turn count depends on when results
	// arrive.
	parentHandler func(provider.ChatRequest) provider.ChatResponse
	next          int
	child         []scopeChildTurn
}

type scopeChildTurn struct {
	objective string
	messages  []provider.Message
}

func (p *scopeScript) SupportsUsageStats() bool { return false }

func (p *scopeScript) StreamChatCompletion(context.Context, provider.ChatRequest) (<-chan provider.ChatChunk, error) {
	return nil, fmt.Errorf("stream not used")
}

func (p *scopeScript) ChatCompletion(_ context.Context, req provider.ChatRequest) (provider.ChatResponse, error) {
	for _, spec := range req.Tools {
		if spec.Function.Name == delegation.SubAgentToolName {
			return p.parentTurn(req), nil
		}
	}
	return p.childTurn(req), nil
}

func (p *scopeScript) parentTurn(req provider.ChatRequest) provider.ChatResponse {
	p.mu.Lock()
	if p.parentHandler != nil {
		handler := p.parentHandler
		p.mu.Unlock()
		return handler(req)
	}
	var step func(provider.ChatRequest) provider.ChatResponse
	if p.next < len(p.parent) {
		step = p.parent[p.next]
		p.next++
	}
	p.mu.Unlock()
	if step == nil {
		return textResponse("scope script done")
	}
	return step(req)
}

func (p *scopeScript) childTurn(req provider.ChatRequest) provider.ChatResponse {
	objective := childObjective(req.Messages)
	p.mu.Lock()
	p.child = append(p.child, scopeChildTurn{objective: objective, messages: append([]provider.Message(nil), req.Messages...)})
	p.mu.Unlock()
	return textResponse("finished " + objective)
}

func (p *scopeScript) childTurns() []scopeChildTurn {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]scopeChildTurn(nil), p.child...)
}

// childObjective returns the child's first-line objective, preferring the
// delegated objective marker. A follow-up request has no marker, so its last
// user message is the follow-up text.
func childObjective(messages []provider.Message) string {
	const marker = "## Objective\n\n"
	for i := len(messages) - 1; i >= 0; i-- {
		message := messages[i]
		if message.Role != provider.MessageRoleUser || strings.TrimSpace(message.Content) == "" {
			continue
		}
		if start := strings.LastIndex(message.Content, marker); start >= 0 {
			return strings.SplitN(message.Content[start+len(marker):], "\n", 2)[0]
		}
		return strings.SplitN(strings.TrimSpace(message.Content), "\n", 2)[0]
	}
	return ""
}

// childSawObjective reports whether a child request still carries the first
// run's objective message, which proves the follow_up resumed stored history.
func childSawObjective(messages []provider.Message, objective string) bool {
	for _, message := range messages {
		if !strings.Contains(message.Content, "## Objective") {
			continue
		}
		for _, line := range strings.Split(message.Content, "\n") {
			if line == objective {
				return true
			}
		}
	}
	return false
}

func followUpCall(id, agentID, message string) provider.ToolCall {
	return provider.ToolCall{ID: id, Name: delegation.FollowUpToolName, Arguments: map[string]any{
		"agent_id": agentID, "message": message,
	}}
}

// lockedString shares a value captured by a provider script with the test
// goroutine.
type lockedString struct {
	mu    sync.Mutex
	value string
}

func (s *lockedString) set(value string) {
	s.mu.Lock()
	s.value = value
	s.mu.Unlock()
}

func (s *lockedString) get() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.value
}

// scopeTestConfig returns a config with delegation enabled and limits large
// enough for a spawn and resume in one run.
func scopeTestConfig() config.Config {
	cfg := testRuntimeConfig("test-model")
	cfg.SubAgent.Enabled = true
	cfg.SubAgent.MaxParallel = 2
	cfg.SubAgent.MaxFollowUps = 4
	model := cfg.Models.Definitions["test-model"]
	model.Advanced.Limits.ContextWindow = 200_000
	model.Advanced.Limits.MaxOutputTokens = 4096
	cfg.Models.Definitions["test-model"] = model
	cfg.Limits.MaxTurns = 20
	cfg.Limits.MaxTokens = 1_000_000
	return cfg
}

// TestExecFollowUpResumesChildInSameConversation drives a real --exec run: the
// parent spawns a blocking sub-agent, reads its result, then follow_up resumes
// the same child. Exec blocks on each child, so both results arrive in the one
// conversation without any completion sink.
func TestExecFollowUpResumesChildInSameConversation(t *testing.T) {
	cfg := scopeTestConfig()
	workDir := t.TempDir()
	controller := delegation.NewActiveController()
	sup := delegation.NewSupervisor(delegation.SupervisorOptions{MaxParallel: 2, Controller: controller})
	events := newAsyncEventRecorder()

	prov := &scopeScript{}
	var childID, followResult lockedString
	prov.parent = []func(provider.ChatRequest) provider.ChatResponse{
		step(toolCallsResponse(subAgentCall("exec-spawn", "exec-child", ""))),
		func(req provider.ChatRequest) provider.ChatResponse {
			childID.set(agentIDPattern.FindString(toolResultFor(req.Messages, "exec-spawn")))
			return toolCallsResponse(followUpCall("exec-follow", childID.get(), "exec-child-followup"))
		},
		func(req provider.ChatRequest) provider.ChatResponse {
			followResult.set(toolResultFor(req.Messages, "exec-follow"))
			return textResponse("exec done")
		},
	}

	oldBuildRuntime := buildRuntime
	t.Cleanup(func() { buildRuntime = oldBuildRuntime })
	buildRuntime = func(context.Context, *cobra.Command, *cliFlags) (cliRuntime, error) {
		return cliRuntime{
			cfg:                        cfg,
			provider:                   prov,
			workDir:                    workDir,
			homeDir:                    t.TempDir(),
			human:                      output.NewStream(io.Discard),
			status:                     output.NewStream(io.Discard),
			events:                     events,
			registry:                   runtimeRegistryWithSinkAndMode(cfg, workDir, events, false, nil, nil, nil, nil),
			delegationSessionStore:     delegation.NewSessionStore(),
			delegationActiveController: controller,
			delegationSupervisor:       sup,
		}, nil
	}

	cmd := newRootCommand()
	cmd.SetOut(io.Discard)
	cmd.SetErr(io.Discard)
	cmd.SetArgs([]string{"--exec", "spawn and resume a child"})
	if err := cmd.Execute(); err != nil {
		t.Fatalf("exec command error = %v", err)
	}

	id := childID.get()
	if id == "" {
		t.Fatal("spawn result carried no agent ID; the blocking ack should name its continuation")
	}
	turns := prov.childTurns()
	if len(turns) != 2 || turns[0].objective != "exec-child" || turns[1].objective != "exec-child-followup" {
		t.Fatalf("child turns = %+v, want the spawn then the follow-up objective", turns)
	}
	if !childSawObjective(turns[1].messages, "exec-child") {
		t.Fatalf("follow-up child request did not carry the first run's objective: %+v", turns[1].messages)
	}
	result := followResult.get()
	if !strings.Contains(result, "finished exec-child-followup") || !strings.Contains(result, `"agent_id":"`+id+`"`) {
		t.Fatalf("follow_up result = %q, want the resumed child's output and agent ID", result)
	}
	if strings.Contains(result, "has no session in this process") {
		t.Fatalf("follow_up result = %q, want no ownership rejection", result)
	}
}

// deliveredResult reports whether messages carry the delivered sub-agent
// result envelope for callID. The spawn acknowledgement is a tool message, so
// only the envelope the driver delivers as a user message matches.
func deliveredResult(messages []provider.Message, callID string) bool {
	const envelope = "<steiner-sub-agent-result "
	for _, message := range messages {
		if message.Role != provider.MessageRoleUser {
			continue
		}
		if strings.Contains(message.Content, envelope) && strings.Contains(message.Content, `call_id="`+callID+`"`) {
			return true
		}
	}
	return false
}

// deliveredResultMessage builds the user message the driver appends for one
// delivered sub-agent result.
func deliveredResultMessage(callID string) provider.Message {
	return provider.Message{
		Role: provider.MessageRoleUser,
		Content: agent.RenderSubAgentResultEnvelope(agent.SubAgentCompletion{
			AgentID:          "child-phase-one",
			AgentType:        "explore",
			Status:           "ok",
			ParentCallID:     callID,
			ObjectivePreview: "phase objective",
			Body:             "finished phase objective",
		}),
	}
}

// phaseFollowUpScript is the parent script for
// TestOneshotPhaseFollowUpResumesChildInSamePhase. It reacts to delivered
// results instead of counting turns: a child result can be drained into the
// request after its tool turn or wake a later episode, so the script waits
// through each delivery and calls follow_up once the spawn result is present.
type phaseFollowUpScript struct {
	childID   lockedString // agent ID read from the spawn acknowledgement
	followFor lockedString // agent ID passed to follow_up, once issued
	stalled   lockedString // why the script could not continue
	issued    bool         // set from the provider goroutine only
}

func (s *phaseFollowUpScript) respond(req provider.ChatRequest) provider.ChatResponse {
	ack := toolResultFor(req.Messages, "phase-spawn")
	if ack == "" {
		return toolCallsResponse(subAgentCall("phase-spawn", "phase-child", ""))
	}
	if id := agentIDPattern.FindString(ack); id != "" {
		s.childID.set(id)
	}
	if !deliveredResult(req.Messages, "phase-spawn") {
		// The ack is not the result: end the run so the delivery wakes the
		// episode that can call follow_up.
		return textResponse("phase waiting")
	}
	if s.issued {
		if deliveredResult(req.Messages, "phase-follow") {
			return textResponse("phase done")
		}
		return textResponse("phase waiting for follow-up")
	}
	id := s.childID.get()
	if id == "" {
		s.stalled.set("spawn acknowledgement carried no agent ID, so follow_up was never issued")
		return textResponse("phase waiting")
	}
	s.issued = true
	s.followFor.set(id)
	return toolCallsResponse(followUpCall("phase-follow", id, "phase-child-followup"))
}

// TestOneshotPhaseFollowUpResumesChildInSamePhase drives a real phase runner:
// the phase delegates a child, receives its result through the driver, then
// follow_up resumes that child inside the same phase conversation. The parent
// script reacts to the delivered results, so they may arrive in the request
// after each tool turn or wake a later episode.
func TestOneshotPhaseFollowUpResumesChildInSamePhase(t *testing.T) {
	prov := &scopeScript{}
	script := &phaseFollowUpScript{}
	prov.parentHandler = script.respond

	runner := newScopePhaseRunner(t, prov, delegation.NewSessionStore(), "phase-one")
	result := runScopePhase(t, runner, "phase-one")

	deliveries := subAgentResultMessages(result.Conversation)
	if stalled := script.stalled.get(); stalled != "" {
		t.Fatalf("phase follow_up never issued: %s (%d result messages delivered)", stalled, len(deliveries))
	}
	if followID := script.followFor.get(); followID == "" {
		t.Fatalf("phase script never reached follow_up after a delivered spawn result (%d result messages delivered)", len(deliveries))
	}
	turns := prov.childTurns()
	if len(turns) != 2 || turns[0].objective != "phase-child" || turns[1].objective != "phase-child-followup" {
		t.Fatalf("child turns = %+v, want the spawn then the follow-up objective", turns)
	}
	if !childSawObjective(turns[1].messages, "phase-child") {
		t.Fatalf("follow-up child request did not carry the first run's objective: %+v", turns[1].messages)
	}
	if len(deliveries) != 2 {
		t.Fatalf("%d delivered result messages, want the spawn and the follow-up", len(deliveries))
	}
	if !strings.Contains(deliveries[0].Content, `call_id="phase-spawn"`) || !strings.Contains(deliveries[1].Content, `call_id="phase-follow"`) {
		t.Fatalf("deliveries = %+v, want both call IDs", deliveries)
	}
	if !strings.Contains(deliveries[1].Content, "finished phase-child-followup") {
		t.Fatalf("follow-up delivery = %q, want the resumed child's output", deliveries[1].Content)
	}
	for _, message := range result.Conversation {
		if strings.Contains(message.Content, "has no session in this process") {
			t.Fatalf("phase conversation carries an ownership rejection: %q", message.Content)
		}
	}
}

// phaseScriptStep is one request and its expected answer for
// phaseFollowUpScript.
type phaseScriptStep struct {
	messages []provider.Message
	want     provider.ChatResponse
}

// TestOneshotPhaseFollowUpScriptCoversBothDeliveryTimings pins the parent
// script against both timings the driver produces: a result drained into the
// request after its tool turn, and a result that wakes a later episode.
func TestOneshotPhaseFollowUpScriptCoversBothDeliveryTimings(t *testing.T) {
	user := provider.Message{Role: provider.MessageRoleUser, Content: "run phase-one"}
	spawnAck := provider.Message{Role: provider.MessageRoleTool, ToolCallID: "phase-spawn", Content: `{"agent_id":"child-phase-one"}`}
	followAck := provider.Message{Role: provider.MessageRoleTool, ToolCallID: "phase-follow", Content: `{"agent_id":"child-phase-one"}`}
	spawnResult := deliveredResultMessage("phase-spawn")
	followResult := deliveredResultMessage("phase-follow")
	wait := textResponse("phase waiting")
	waitFollow := textResponse("phase waiting for follow-up")
	spawn := toolCallsResponse(subAgentCall("phase-spawn", "phase-child", ""))
	follow := toolCallsResponse(followUpCall("phase-follow", "child-phase-one", "phase-child-followup"))
	done := textResponse("phase done")

	tests := []struct {
		name  string
		steps []phaseScriptStep
	}{
		{
			name: "results drained in the same episode",
			steps: []phaseScriptStep{
				{messages: []provider.Message{user}, want: spawn},
				{messages: []provider.Message{user, spawnAck, spawnResult}, want: follow},
				{messages: []provider.Message{user, spawnAck, spawnResult, followAck, followResult}, want: done},
			},
		},
		{
			name: "results wake a later episode",
			steps: []phaseScriptStep{
				{messages: []provider.Message{user}, want: spawn},
				{messages: []provider.Message{user, spawnAck}, want: wait},
				{messages: []provider.Message{user, spawnAck, spawnResult}, want: follow},
				{messages: []provider.Message{user, spawnAck, spawnResult, followAck}, want: waitFollow},
				{messages: []provider.Message{user, spawnAck, spawnResult, followAck, followResult}, want: done},
			},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			script := &phaseFollowUpScript{}
			follows := 0
			for i, request := range tc.steps {
				resp := script.respond(provider.ChatRequest{Messages: request.messages})
				if !reflect.DeepEqual(resp, request.want) {
					t.Fatalf("request %d response = %+v, want %+v", i, resp, request.want)
				}
				if calls := resp.Message.ToolCalls; len(calls) == 1 && calls[0].Name == delegation.FollowUpToolName {
					follows++
				}
			}
			if follows != 1 {
				t.Fatalf("follow_up issued %d times, want once", follows)
			}
			if id := script.followFor.get(); id != "child-phase-one" {
				t.Fatalf("follow_up agent ID = %q, want the spawn ack's child-phase-one", id)
			}
			if stalled := script.stalled.get(); stalled != "" {
				t.Fatalf("phase script stalled: %s", stalled)
			}
		})
	}
}

// TestOneshotPhaseFollowUpRefusesPreviousPhaseChild proves the phase boundary.
// Production builds each phase its own child session store and delegation
// scope; this harness shares the store so the first phase's child session is
// still present in the second phase. Only the phase scope can then produce the
// refusal, which makes the assertion stronger than a missing-session check.
func TestOneshotPhaseFollowUpRefusesPreviousPhaseChild(t *testing.T) {
	store := delegation.NewSessionStore()
	id := runSpawnPhase(t, store, "phase-one", "cross-spawn", "cross-child")
	assertFollowUpRefused(t, store, "phase-two", id)
}

// TestOneshotPhaseFollowUpRefusesEarlierAttemptOfSamePhase proves that a
// resumed attempt of one phase is a new conversation too. Production gives the
// attempt a new session, store and supervisor; sharing the store here leaves
// the earlier attempt's child session present, so the new attempt's phase
// scope must refuse it.
func TestOneshotPhaseFollowUpRefusesEarlierAttemptOfSamePhase(t *testing.T) {
	store := delegation.NewSessionStore()
	id := runSpawnPhase(t, store, "phase-one", "retry-spawn", "retry-child")
	assertFollowUpRefused(t, store, "phase-one-retry", id)
}

// runSpawnPhase runs one real phase that delegates a child, then returns the
// agent ID from the acknowledged spawn. The child session is left in store.
func runSpawnPhase(t *testing.T, store *delegation.SessionStore, sessionID, callID, objective string) string {
	t.Helper()
	prov := &scopeScript{}
	var id lockedString
	prov.parent = []func(provider.ChatRequest) provider.ChatResponse{
		step(toolCallsResponse(subAgentCall(callID, objective, ""))),
		// The spawn ack is not the result: end the run so the completion
		// delivery settles the phase after one delivery.
		func(req provider.ChatRequest) provider.ChatResponse {
			id.set(agentIDPattern.FindString(toolResultFor(req.Messages, callID)))
			return textResponse("waiting for the child")
		},
		step(textResponse("phase done")),
	}
	result := runScopePhase(t, newScopePhaseRunner(t, prov, store, sessionID), sessionID)
	if deliveries := subAgentResultMessages(result.Conversation); len(deliveries) != 1 {
		t.Fatalf("%s deliveries = %d, want one delegated result", sessionID, len(deliveries))
	}
	agentID := id.get()
	if agentID == "" {
		t.Fatalf("%s spawn ack carried no agent ID", sessionID)
	}
	if _, ok := store.Get(agentID); !ok {
		t.Fatalf("%s child session left the shared store; the refusal would not exercise the phase scope", sessionID)
	}
	return agentID
}

// assertFollowUpRefused runs one real phase that calls follow_up with agentID.
// It asserts the no-session rejection reaches the model and no child starts.
func assertFollowUpRefused(t *testing.T, store *delegation.SessionStore, sessionID, agentID string) {
	t.Helper()
	prov := &scopeScript{}
	var rejection lockedString
	prov.parent = []func(provider.ChatRequest) provider.ChatResponse{
		func(provider.ChatRequest) provider.ChatResponse {
			return toolCallsResponse(followUpCall("refused-follow", agentID, "refused-followup"))
		},
		func(req provider.ChatRequest) provider.ChatResponse {
			rejection.set(toolResultFor(req.Messages, "refused-follow"))
			return textResponse("follow-up refused")
		},
	}
	runScopePhase(t, newScopePhaseRunner(t, prov, store, sessionID), sessionID)
	if got := rejection.get(); !strings.Contains(got, "has no session in this process") {
		t.Fatalf("follow_up of %q in phase %s = %q, want the no-session rejection", agentID, sessionID, got)
	}
	if turns := prov.childTurns(); len(turns) != 0 {
		t.Fatalf("phase %s child turns = %+v, want no resumed child", sessionID, turns)
	}
}

// newScopePhaseRunner stubs the phase runtime constructor and returns a real
// phase runner over prov, bound to the given child session store and a fresh
// supervisor.
func newScopePhaseRunner(t *testing.T, prov provider.Provider, store *delegation.SessionStore, sessionID string) oneshot.PhaseRunner {
	t.Helper()
	cfg := scopeTestConfig()
	controller := delegation.NewActiveController()
	sup := delegation.NewSupervisor(delegation.SupervisorOptions{MaxParallel: 2, Controller: controller})
	workDir := t.TempDir()
	runtime := cliRuntime{
		cfg:                        cfg,
		provider:                   prov,
		workDir:                    workDir,
		homeDir:                    t.TempDir(),
		events:                     evt.NoopSink{},
		registry:                   runtimeRegistryWithSinkAndMode(cfg, workDir, evt.NoopSink{}, true, nil, nil, nil, nil, withPendingSubAgents(sup)),
		delegationSessionStore:     store,
		delegationActiveController: controller,
		delegationSupervisor:       sup,
	}

	oldBuildPhaseRuntime := buildPhaseRuntime
	t.Cleanup(func() { buildPhaseRuntime = oldBuildPhaseRuntime })
	buildPhaseRuntime = func(context.Context, *cobra.Command, *cliFlags, string, string, string) (cliRuntime, error) {
		return runtime, nil
	}

	cmd := &cobra.Command{}
	cmd.SetContext(context.Background())
	runner, err := newPhaseRunner(context.Background(), cmd, &cliFlags{}, phaseRunnerParams{
		WorkDir:    workDir,
		ModelAlias: "test-model",
		MaxTurns:   20,
		RunMode:    "oneshot",
		SessionID:  sessionID,
	})
	if err != nil {
		t.Fatalf("newPhaseRunner: %v", err)
	}
	return runner
}

// runScopePhase runs one phase with a bounded context and a no-op session save.
func runScopePhase(t *testing.T, runner oneshot.PhaseRunner, sessionID string) oneshot.RunResult {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	result, err := runner.RunPhase(ctx, oneshot.PhaseRunInput{
		Conversation: []agent.Message{{Role: agent.MessageRoleUser, Content: "run " + sessionID}},
		Session: oneshot.PhaseSession{ID: sessionID, Save: func(context.Context, agent.DriverSnapshot) error {
			return nil
		}},
	})
	if err != nil {
		t.Fatalf("RunPhase(%s) error = %v", sessionID, err)
	}
	return result
}
