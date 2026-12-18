package delegation

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/luispabon/steiner/internal/agent"
	"github.com/luispabon/steiner/internal/config"
	"github.com/luispabon/steiner/internal/evt"
	"github.com/luispabon/steiner/internal/provider"
	"github.com/luispabon/steiner/internal/tool"
)

// runRequestsEqualIgnoringFuncFields compares two RunRequest values for
// equality, ignoring func-typed fields (e.g. ParallelClassOf, DrainInbox):
// reflect.DeepEqual on func values reports non-nil funcs as unequal even when
// both come from the same struct copy, which would otherwise make this
// comparison spuriously fail once a request always carries a non-nil
// ParallelClassOf.
func runRequestsEqualIgnoringFuncFields(a, b agent.RunRequest) bool {
	a.ParallelClassOf = nil
	b.ParallelClassOf = nil
	a.DrainInbox = nil
	b.DrainInbox = nil
	a.PendingSubAgents = nil
	b.PendingSubAgents = nil
	a.TurnBudgetNotice = nil
	b.TurnBudgetNotice = nil
	return reflect.DeepEqual(a, b)
}

type mockRunner struct {
	runFunc func(context.Context, agent.RunRequest) (agent.RunState, error)
}

func (m *mockRunner) Run(ctx context.Context, req agent.RunRequest) (agent.RunState, error) {
	return m.runFunc(ctx, req)
}

type noopEventSink struct{}

func (noopEventSink) Emit(evt.Event) {}

type stubProvider struct {
	name string
}

func (stubProvider) ChatCompletion(context.Context, provider.ChatRequest) (provider.ChatResponse, error) {
	return provider.ChatResponse{}, nil
}

func (stubProvider) StreamChatCompletion(context.Context, provider.ChatRequest) (<-chan provider.ChatChunk, error) {
	return nil, nil
}

func (stubProvider) SupportsUsageStats() bool { return false }

func successRunState() agent.RunState {
	return agent.RunState{
		Conversation: []agent.Message{
			{Role: agent.MessageRoleAssistant, Content: "task result"},
		},
		TurnCount:  1,
		TokenCount: 100,
		StopReason: agent.StopReasonComplete,
	}
}

// minimalDeps returns a SpecializedToolDeps suitable for unit tests.
// It uses a noop event sink, stub provider, empty registry, and a
// configurable mock runner.
func minimalDeps(runner AgentRunner) SpecializedToolDeps {
	return SpecializedToolDeps{
		SubAgentHandlerDeps: SubAgentHandlerDeps{
			SubAgentCfg: config.SubAgentConfig{MaxFollowUps: 100, MaxParallel: 4},
			Provider:    stubProvider{},
			ParentReg:   tool.NewRegistry(),
			Runner:      runner,
			Events:      noopEventSink{},
			WorkDir:     "/tmp/work",
		},
		ModelResolver: nil,
	}
}

// validStructuredTask returns a valid structured task input suitable for testing.
// The objective and context are set to the provided taskDescription; deliverable,
// constraints, success_criteria, and checks use standard defaults.
func validStructuredTask(taskDescription string) map[string]any {
	return map[string]any{
		"objective":        taskDescription,
		"context":          "Context for " + taskDescription,
		"deliverable":      "Deliverable for " + taskDescription,
		"constraints":      []any{},
		"success_criteria": []any{},
		"checks":           []any{},
	}
}

// subAgentTask returns a valid sub-agent task input for the given agent type.
func subAgentTask(agentType AgentType, taskDescription string) map[string]any {
	task := validStructuredTask(taskDescription)
	task["type"] = string(agentType)
	return task
}

// subAgentTaskWithImageID returns a valid sub-agent task input for vision with image_id.
func subAgentTaskWithImageID(taskDescription, imageID string) map[string]any {
	task := validStructuredTask(taskDescription)
	task["type"] = string(AgentTypeVision)
	task["image_id"] = imageID
	return task
}

func TestAssembleTaskContent(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name     string
		input    structuredBrief
		wantText string
	}{
		{
			name: "all fields present",
			input: structuredBrief{
				Objective:       "Find and fix the bug",
				Ctx:             "The bug is in main.go",
				Deliverable:     "A patched main.go file",
				Constraints:     []string{"No breaking changes", "Must pass tests"},
				SuccessCriteria: []string{"Bug no longer occurs", "All tests pass"},
				Checks:          []string{"go test ./...", "go vet ./..."},
			},
			wantText: `## Objective

Find and fix the bug

## Context

The bug is in main.go

## Deliverable

A patched main.go file

## Constraints

- No breaking changes
- Must pass tests

## Success criteria

- Bug no longer occurs
- All tests pass

## Checks

- go test ./...
- go vet ./...`,
		},
		{
			name: "empty optional arrays omitted",
			input: structuredBrief{
				Objective:       "Objective",
				Ctx:             "Context",
				Deliverable:     "Deliverable",
				Constraints:     []string{},
				SuccessCriteria: []string{},
				Checks:          []string{},
			},
			wantText: `## Objective

Objective

## Context

Context

## Deliverable

Deliverable`,
		},
		{
			name: "only constraints present",
			input: structuredBrief{
				Objective:       "Objective",
				Ctx:             "Context",
				Deliverable:     "Deliverable",
				Constraints:     []string{"Constraint 1", "Constraint 2"},
				SuccessCriteria: []string{},
				Checks:          []string{},
			},
			wantText: `## Objective

Objective

## Context

Context

## Deliverable

Deliverable

## Constraints

- Constraint 1
- Constraint 2`,
		},
		{
			name: "only success_criteria present",
			input: structuredBrief{
				Objective:       "Objective",
				Ctx:             "Context",
				Deliverable:     "Deliverable",
				Constraints:     []string{},
				SuccessCriteria: []string{"Criteria 1"},
				Checks:          []string{},
			},
			wantText: `## Objective

Objective

## Context

Context

## Deliverable

Deliverable

## Success criteria

- Criteria 1`,
		},
		{
			name: "only checks present",
			input: structuredBrief{
				Objective:       "Objective",
				Ctx:             "Context",
				Deliverable:     "Deliverable",
				Constraints:     []string{},
				SuccessCriteria: []string{},
				Checks:          []string{"go test ./..."},
			},
			wantText: `## Objective

Objective

## Context

Context

## Deliverable

Deliverable

## Checks

- go test ./...`,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := assembleTaskContent(tt.input)
			if got != tt.wantText {
				t.Errorf("assembleTaskContent() =\n%q\nwant\n%q", got, tt.wantText)
			}
		})
	}
}

type recordingEventSink struct {
	mu     sync.Mutex
	events []evt.Event
}

func (s *recordingEventSink) Emit(event evt.Event) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.events = append(s.events, event)
}

func (s *recordingEventSink) Events() []evt.Event {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]evt.Event(nil), s.events...)
}

func waitingEvents(events []evt.Event) []evt.Event {
	var waiting []evt.Event
	for _, event := range events {
		if event.Type == evt.EventTypeDelegationCacheWaiting {
			waiting = append(waiting, event)
		}
	}
	return waiting
}

func TestSpecializedHandler_DispatchGateLeaderWrapsEvents(t *testing.T) {
	t.Parallel()
	var capturedReq agent.RunRequest
	events := &recordingEventSink{}
	var runCount int
	deps := minimalDeps(&mockRunner{runFunc: func(_ context.Context, req agent.RunRequest) (agent.RunState, error) {
		runCount++
		if runCount == 1 {
			capturedReq = req
			if _, ok := req.Events.(*dispatchReleaseSink); !ok {
				t.Errorf("req.Events=%T, want *dispatchReleaseSink", req.Events)
			}
			req.Events.Emit(evt.NewAPIResponseEvent(nil, nil, "stop", nil))
		}
		return agent.RunState{}, nil
	}})
	deps.Events = events
	deps.CacheKeyStore = NewCacheKeyStore()
	deps.LSPEnabled = true

	handler := newSpecializedHandler(AgentTypeExplore, deps)
	if _, err := handler(context.Background(), validStructuredTask("explore")); err != nil {
		t.Fatalf("handler returned error: %v", err)
	}

	if capturedReq.Events == nil {
		t.Fatal("runner did not capture req.Events")
	}
	if !strings.Contains(capturedReq.Prompt.PromptOverrides.SystemSuffix, "## Code intelligence (LSP)") {
		t.Fatalf("child system suffix = %q, want LSP guidance", capturedReq.Prompt.PromptOverrides.SystemSuffix)
	}
	if got := waitingEvents(events.Events()); len(got) != 0 {
		t.Fatalf("leader emitted %d waiting events, want none", len(got))
	}
	started := startedEvents(events.Events())
	if len(started) != 1 {
		t.Fatalf("started events = %d, want 1", len(started))
	}
	payload, ok := started[0].Payload.(evt.DelegationStartedEvent)
	if !ok {
		t.Fatalf("started payload = %T, want DelegationStartedEvent", started[0].Payload)
	}
	if payload.AgentType != string(AgentTypeExplore) {
		t.Errorf("started AgentType = %q, want %q", payload.AgentType, AgentTypeExplore)
	}
	if started[0].Scope.AgentID == "" || started[0].Scope.AgentType != string(AgentTypeExplore) {
		t.Errorf("started scope = %+v, want agent ID and type %q", started[0].Scope, AgentTypeExplore)
	}
}

func startedEvents(events []evt.Event) []evt.Event {
	var started []evt.Event
	for _, event := range events {
		if event.Type == evt.EventTypeDelegationStarted {
			started = append(started, event)
		}
	}
	return started
}

func TestSpecializedHandler_CancelledBeforeDispatchCleansToolCallTrace(t *testing.T) {
	const agentID = "child-cancelled-before-dispatch"

	controller := NewActiveController()
	sup := NewSupervisor(SupervisorOptions{MaxParallel: 1, Controller: controller})
	traces := sup.traceStore()

	var traceWriter *toolCallTraceWriter
	events := evt.SinkFunc(func(event evt.Event) {
		if event.Type != evt.EventTypeDelegationStarted {
			return
		}
		traces.mu.Lock()
		traceWriter = traces.active[agentID]
		traces.mu.Unlock()
		controller.CancelAgent(agentID)
	})
	deps := minimalDeps(&mockRunner{runFunc: func(_ context.Context, _ agent.RunRequest) (agent.RunState, error) {
		t.Fatal("runner called after cancellation before dispatch")
		return agent.RunState{}, nil
	}})
	deps.Events = events
	deps.ActiveController = controller
	deps.Supervisor = sup
	deps.WorkDir = t.TempDir()

	ctx := agent.WithDelegationAgentID(context.Background(), agentID)
	raw, err := SubAgentToolDef(deps, nil).Handler(ctx, subAgentTask(AgentTypeExplore, "explore"))
	if err != nil {
		t.Fatalf("handler returned error: %v", err)
	}
	result, ok := raw.(tool.ExecutionResult)
	if !ok {
		t.Fatalf("handler returned %T, want tool.ExecutionResult", raw)
	}
	delegationResult, ok := result.Value.(Result)
	if !ok {
		t.Fatalf("result.Value is %T, want Result", result.Value)
	}
	if delegationResult.Status != StatusCancelled {
		t.Errorf("result status = %q, want %q", delegationResult.Status, StatusCancelled)
	}
	if traceWriter == nil {
		t.Fatal("trace writer was not registered before cancellation")
	}

	traces.mu.Lock()
	_, registered := traces.active[agentID]
	traces.mu.Unlock()
	if registered {
		t.Error("cancelled child trace writer remains registered")
	}
	if _, err := traceWriter.file.Stat(); err == nil {
		t.Error("trace writer file Stat succeeded after close")
	}
}

func TestSpecializedHandler_DeferredGateReleaseUnblocksFollower(t *testing.T) {
	t.Parallel()
	store := NewCacheKeyStore()
	leaderStarted := make(chan struct{})
	followerWaiting := make(chan struct{})
	followerCalled := make(chan struct{})
	leaderExit := make(chan struct{})
	var leaderExitOnce sync.Once
	var runCount atomic.Int32
	var waitingOnce sync.Once
	deps := minimalDeps(&mockRunner{runFunc: func(_ context.Context, _ agent.RunRequest) (agent.RunState, error) {
		if runCount.Add(1) == 1 {
			close(leaderStarted)
			<-leaderExit
			return agent.RunState{}, nil
		}
		close(followerCalled)
		return agent.RunState{}, nil
	}})
	deps.CacheKeyStore = store
	deps.Events = evt.SinkFunc(func(event evt.Event) {
		if event.Type == evt.EventTypeDelegationCacheWaiting {
			waitingOnce.Do(func() { close(followerWaiting) })
		}
	})
	defer leaderExitOnce.Do(func() { close(leaderExit) })

	handler := newSpecializedHandler(AgentTypeExplore, deps)
	leaderDone := make(chan error, 1)
	go func() {
		_, err := handler(context.Background(), validStructuredTask("leader"))
		leaderDone <- err
	}()
	select {
	case <-leaderStarted:
	case <-time.After(time.Second):
		t.Fatal("leader did not reach runner")
	}

	followerDone := make(chan error, 1)
	go func() {
		_, err := handler(context.Background(), validStructuredTask("follower"))
		followerDone <- err
	}()
	select {
	case <-followerWaiting:
	case <-time.After(time.Second):
		t.Fatal("follower did not enter dispatch gate")
	}
	select {
	case <-followerCalled:
		t.Fatal("follower ran before leader exit")
	default:
	}

	leaderExitOnce.Do(func() { close(leaderExit) })
	select {
	case <-followerCalled:
	case <-time.After(time.Second):
		t.Fatal("deferred leader release did not unblock follower")
	}
	select {
	case err := <-leaderDone:
		if err != nil {
			t.Fatalf("leader returned error: %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("leader did not exit")
	}
	select {
	case err := <-followerDone:
		if err != nil {
			t.Fatalf("follower returned error: %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("follower did not exit")
	}
}

func TestSpecializedHandler_DispatchGateFollowerWaits(t *testing.T) {
	store := NewCacheKeyStore()
	key, err := store.KeyFor(AgentTypeExplore, provider.NewPromptCacheKey)
	if err != nil {
		t.Fatalf("mint cache key: %v", err)
	}
	_, release, _ := store.beginDispatch(key)
	defer release(evt.DelegationCacheReleaseLeaderExited)

	events := &recordingEventSink{}
	runCalled := make(chan struct{}, 2)
	runner := &mockRunner{runFunc: func(_ context.Context, req agent.RunRequest) (agent.RunState, error) {
		if _, ok := req.Events.(*dispatchReleaseSink); ok {
			t.Error("follower req.Events was wrapped in *dispatchReleaseSink")
		}
		runCalled <- struct{}{}
		return agent.RunState{}, nil
	}}
	deps := minimalDeps(runner)
	deps.Events = events
	deps.CacheKeyStore = store

	ctx := context.WithValue(context.Background(), tool.ExecutionCallIDKey{}, "call_X")
	ctx = agent.WithDelegationAgentID(ctx, "child-follower")
	handler := newSpecializedHandler(AgentTypeExplore, deps)
	done := make(chan error, 1)
	go func() {
		_, err := handler(ctx, validStructuredTask("explore"))
		done <- err
	}()

	deadline := time.NewTimer(time.Second)
	defer deadline.Stop()
	var waiting []evt.Event
	for len(waiting) == 0 {
		select {
		case <-deadline.C:
			t.Fatal("timed out waiting for DelegationCacheWaitingEvent")
		case <-time.After(time.Millisecond):
			waiting = waitingEvents(events.Events())
		}
	}
	if len(waiting) != 1 {
		t.Fatalf("got %d waiting events, want one", len(waiting))
	}
	payload, ok := waiting[0].Payload.(evt.DelegationCacheWaitingEvent)
	if !ok {
		t.Fatalf("waiting payload=%T, want output.DelegationCacheWaitingEvent", waiting[0].Payload)
	}
	if payload.AgentID != "child-follower" {
		t.Errorf("waiting AgentID=%q, want %q", payload.AgentID, "child-follower")
	}
	if payload.CallID != "call_X" {
		t.Errorf("waiting CallID=%q, want %q", payload.CallID, "call_X")
	}
	if payload.DeadlineUnixNano <= time.Now().UnixNano() {
		t.Errorf("waiting deadline=%d is not in the future", payload.DeadlineUnixNano)
	}
	select {
	case <-runCalled:
		t.Fatal("follower spawned before gate release")
	default:
	}

	release(evt.DelegationCacheReleaseLeaderExited)
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("handler returned error: %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for follower handler")
	}
}

type dispatchGateEventSink struct {
	recordingEventSink
	waiting      chan struct{}
	once         sync.Once
	order        *atomic.Int32
	waitingOrder *atomic.Int32
}

func (s *dispatchGateEventSink) Emit(event evt.Event) {
	s.recordingEventSink.Emit(event)
	if event.Type == evt.EventTypeDelegationCacheWaiting {
		if s.order != nil && s.waitingOrder != nil {
			s.waitingOrder.Store(s.order.Add(1))
		}
		s.once.Do(func() { close(s.waiting) })
	}
}

func TestSpecializedHandler_DispatchGateTimeoutFallbackDispatchesFollower(t *testing.T) {
	t.Parallel()
	store := NewCacheKeyStore()
	store.testWaitTimeout = 20 * time.Millisecond
	leaderStarted := make(chan struct{})
	leaderRelease := make(chan struct{})
	followerDispatched := make(chan struct{})
	var calls atomic.Int32
	var order atomic.Int32
	var waitingOrder atomic.Int32
	events := &dispatchGateEventSink{
		waiting:      make(chan struct{}),
		order:        &order,
		waitingOrder: &waitingOrder,
	}
	runner := &mockRunner{runFunc: func(_ context.Context, _ agent.RunRequest) (agent.RunState, error) {
		switch calls.Add(1) {
		case 1:
			close(leaderStarted)
			<-leaderRelease
		case 2:
			order.Store(order.Add(1))
			close(followerDispatched)
		}
		return agent.RunState{}, nil
	}}
	deps := minimalDeps(runner)
	deps.Events = events
	deps.CacheKeyStore = store

	handler := newSpecializedHandler(AgentTypeExplore, deps)
	leaderDone := make(chan error, 1)
	go func() {
		_, err := handler(context.Background(), validStructuredTask("leader"))
		leaderDone <- err
	}()
	select {
	case <-leaderStarted:
	case <-time.After(time.Second):
		t.Fatal("leader did not reach runner")
	}

	followerDone := make(chan error, 1)
	go func() {
		_, err := handler(context.Background(), validStructuredTask("follower"))
		followerDone <- err
	}()
	select {
	case <-events.waiting:
	case <-time.After(time.Second):
		t.Fatal("follower did not emit DelegationCacheWaitingEvent")
	}
	select {
	case <-followerDispatched:
	case <-time.After(time.Second):
		t.Fatal("follower did not dispatch after gate timeout")
	}
	if waitingOrder.Load() >= order.Load() {
		t.Fatalf("follower dispatch order = %d, waiting event order = %d, want waiting first", order.Load(), waitingOrder.Load())
	}
	select {
	case err := <-followerDone:
		if err != nil {
			t.Fatalf("follower returned error: %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("follower handler did not finish")
	}
	close(leaderRelease)
	select {
	case err := <-leaderDone:
		if err != nil {
			t.Fatalf("leader returned error: %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("leader handler did not finish")
	}
}

func TestSpecializedHandler_DispatchGateNilStore(t *testing.T) {
	t.Parallel()
	var capturedReq agent.RunRequest
	events := &recordingEventSink{}
	deps := minimalDeps(&mockRunner{runFunc: func(_ context.Context, req agent.RunRequest) (agent.RunState, error) {
		capturedReq = req
		return agent.RunState{}, nil
	}})
	deps.Events = events
	deps.CacheKeyStore = nil

	handler := newSpecializedHandler(AgentTypeExplore, deps)
	if _, err := handler(context.Background(), validStructuredTask("explore")); err != nil {
		t.Fatalf("handler returned error: %v", err)
	}
	if _, ok := capturedReq.Events.(*dispatchReleaseSink); ok {
		t.Error("nil store wrapped req.Events in *dispatchReleaseSink")
	}
	if got := waitingEvents(events.Events()); len(got) != 0 {
		t.Fatalf("nil store emitted %d waiting events, want none", len(got))
	}
}

func TestSpecializedHandler_RegisterFailureCleansCodeWorktree(t *testing.T) {
	repo := setupTestRepo(t)

	controller := NewActiveController()
	const agentID = "duplicate-code"
	if _, err := registerChild(controller, agentID, context.Background(), AgentTypeCode, CodeWorktree{}); err != nil {
		t.Fatalf("pre-register agent: %v", err)
	}

	deps := minimalDeps(&mockRunner{runFunc: func(_ context.Context, _ agent.RunRequest) (agent.RunState, error) {
		t.Fatal("runner called after duplicate registration")
		return agent.RunState{}, nil
	}})
	deps.ActiveController = controller
	deps.WorkDir = repo
	events := &recordingEventSink{}
	deps.Events = events

	_, err := newSpecializedHandler(AgentTypeCode, deps)(agent.WithDelegationAgentID(context.Background(), agentID), validStructuredTask("duplicate"))
	if !errors.Is(err, ErrAgentAlreadyActive) {
		t.Fatalf("handler error = %v, want ErrAgentAlreadyActive", err)
	}
	worktrees, err := ListCodeWorktrees(context.Background(), repo)
	if err != nil {
		t.Fatalf("list worktrees: %v", err)
	}
	if len(worktrees) != 0 {
		t.Fatalf("worktrees after register failure = %#v, want none", worktrees)
	}
	eventList := events.Events()
	if len(eventList) != 1 || eventList[0].Type != evt.EventTypeDelegationAccepted {
		t.Fatalf("events after register failure = %+v, want one accepted event", eventList)
	}
}

func TestSpecializedHandler_RegisterFailureDoesNotCreateNonCodeWorktree(t *testing.T) {
	controller := NewActiveController()
	const agentID = "duplicate-explore"
	if _, err := registerChild(controller, agentID, context.Background(), AgentTypeExplore, CodeWorktree{}); err != nil {
		t.Fatalf("pre-register agent: %v", err)
	}
	deps := minimalDeps(&mockRunner{runFunc: func(_ context.Context, _ agent.RunRequest) (agent.RunState, error) {
		t.Fatal("runner called after duplicate registration")
		return agent.RunState{}, nil
	}})
	deps.ActiveController = controller

	_, err := newSpecializedHandler(AgentTypeExplore, deps)(agent.WithDelegationAgentID(context.Background(), agentID), validStructuredTask("duplicate"))
	if !errors.Is(err, ErrAgentAlreadyActive) {
		t.Fatalf("handler error = %v, want ErrAgentAlreadyActive", err)
	}
}

func TestSubAgentToolDef_Schema(t *testing.T) {
	t.Parallel()
	deps := minimalDeps(&mockRunner{runFunc: func(_ context.Context, _ agent.RunRequest) (agent.RunState, error) {
		return successRunState(), nil
	}})

	def := SubAgentToolDef(deps, nil)

	if def.Name != SubAgentToolName {
		t.Errorf("Name=%q, want %q", def.Name, SubAgentToolName)
	}
	if def.Description == "" {
		t.Error("Description is empty")
	}
	if def.Handler == nil {
		t.Fatal("Handler is nil")
	}

	schemaType, ok := def.ParameterSchema["type"].(string)
	if !ok || schemaType != "object" {
		t.Errorf("schema type=%v, want 'object'", def.ParameterSchema["type"])
	}

	props, ok := def.ParameterSchema["properties"].(map[string]any)
	if !ok {
		t.Fatal("properties missing from schema")
	}

	// All sub-agent tools must have the type field plus six structured task fields.
	requiredFields := []string{"type", "objective", "context", "deliverable", "constraints", "success_criteria", "checks"}
	for _, field := range requiredFields {
		if _, has := props[field]; !has {
			t.Errorf("schema properties missing field %q", field)
		}
	}

	// image_id is always present in properties but not required.
	if _, hasImageID := props["image_id"]; !hasImageID {
		t.Error("schema missing 'image_id'")
	}

	contextFrom, ok := props["context_from"].(map[string]any)
	if !ok {
		t.Fatal("schema missing 'context_from'")
	}
	if contextFrom["type"] != "array" {
		t.Errorf("context_from type = %v, want array", contextFrom["type"])
	}
	if items, ok := contextFrom["items"].(map[string]any); !ok || items["type"] != "string" {
		t.Errorf("context_from items = %v, want string items", contextFrom["items"])
	}
	if contextFrom["description"] == "" {
		t.Error("context_from description is empty")
	}
	description, _ := contextFrom["description"].(string)
	for _, want := range []string{
		"complete responses verbatim in order",
		"follow-up requests between them",
		"The first reference to an agent sends its whole history; a later reference to the same receiver sends only runs started since its earlier copy.",
		"pending or undelivered run",
		"no complete response",
		"included with a warning",
		"Total size is capped",
	} {
		if !strings.Contains(description, want) {
			t.Errorf("context_from description is missing %q: %s", want, description)
		}
	}

	worktreeFrom, ok := props["worktree_from"].(map[string]any)
	if !ok {
		t.Fatal("schema missing 'worktree_from'")
	}
	if worktreeFrom["type"] != "string" {
		t.Errorf("worktree_from type = %v, want string", worktreeFrom["type"])
	}
	worktreeFromDescription, _ := worktreeFrom["description"].(string)
	for _, want := range []string{
		"Optional ID of a code or documentor agent whose result you received",
		"supported types run with that worktree as project root: explore, evaluate, review, sanity_check",
		"source follow_up is rejected while the borrower runs or queues",
		"reports revision and tree changes",
		"no worktree_path to merge",
	} {
		if !strings.Contains(worktreeFromDescription, want) {
			t.Errorf("worktree_from description is missing %q: %s", want, worktreeFromDescription)
		}
	}

	required, ok := def.ParameterSchema["required"].([]any)
	if !ok {
		t.Fatal("required missing from schema")
	}

	// Required fields should be exactly the seven structured task fields.
	gotRequired := make(map[string]bool, len(required))
	for _, r := range required {
		name, ok := r.(string)
		if !ok {
			t.Fatalf("required entry %v is not a string", r)
		}
		gotRequired[name] = true
	}
	wantRequired := map[string]bool{
		"type": true, "objective": true, "context": true, "deliverable": true,
		"constraints": true, "success_criteria": true, "checks": true,
	}
	for name := range wantRequired {
		if !gotRequired[name] {
			t.Errorf("required fields missing %q", name)
		}
	}
	for name := range gotRequired {
		if !wantRequired[name] {
			t.Errorf("required fields has unexpected %q", name)
		}
	}

	// Verify the type enum has every agent type.
	typeField, ok := props["type"].(map[string]any)
	if !ok {
		t.Fatal("type field is not a map")
	}
	enumVals, ok := typeField["enum"].([]any)
	if !ok {
		t.Fatal("type field missing enum")
	}

	wantEnum := make([]any, 0, len(AllAgentTypes()))
	for _, at := range AllAgentTypes() {
		wantEnum = append(wantEnum, string(at))
	}
	if !reflect.DeepEqual(enumVals, wantEnum) {
		t.Errorf("type enum = %v, want %v in AllAgentTypes order", enumVals, wantEnum)
	}
}

func TestSubAgentToolDef_ExcludeTypes(t *testing.T) {
	t.Parallel()
	deps := minimalDeps(&mockRunner{runFunc: func(_ context.Context, _ agent.RunRequest) (agent.RunState, error) {
		return successRunState(), nil
	}})

	excludeTypes := []AgentType{AgentTypeResearch, AgentTypeVision}
	def := SubAgentToolDef(deps, excludeTypes)

	props, _ := def.ParameterSchema["properties"].(map[string]any)
	typeField, _ := props["type"].(map[string]any)
	enumVals, _ := typeField["enum"].([]any)

	excludedSet := map[AgentType]bool{AgentTypeResearch: true, AgentTypeVision: true}
	wantEnum := make([]any, 0, len(AllAgentTypes())-len(excludedSet))
	for _, at := range AllAgentTypes() {
		if !excludedSet[at] {
			wantEnum = append(wantEnum, string(at))
		}
	}
	if !reflect.DeepEqual(enumVals, wantEnum) {
		t.Errorf("type enum = %v, want %v (remaining types in AllAgentTypes order)", enumVals, wantEnum)
	}
}

func TestSubAgentToolDef_SchemaIsDeterministic(t *testing.T) {
	t.Parallel()
	deps := minimalDeps(&mockRunner{runFunc: func(_ context.Context, _ agent.RunRequest) (agent.RunState, error) {
		return successRunState(), nil
	}})

	tests := []struct {
		name         string
		excludeTypes []AgentType
	}{
		{name: "no excludes", excludeTypes: nil},
		{name: "with excludes", excludeTypes: []AgentType{AgentTypeResearch, AgentTypeVision}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			def1 := SubAgentToolDef(deps, tt.excludeTypes)
			def2 := SubAgentToolDef(deps, tt.excludeTypes)

			b1, err := json.Marshal(def1.ParameterSchema)
			if err != nil {
				t.Fatalf("marshal schema 1: %v", err)
			}
			b2, err := json.Marshal(def2.ParameterSchema)
			if err != nil {
				t.Fatalf("marshal schema 2: %v", err)
			}
			if !bytes.Equal(b1, b2) {
				t.Errorf("schema marshal not deterministic:\n%s\nvs\n%s", b1, b2)
			}
			props1, _ := def1.ParameterSchema["properties"].(map[string]any)
			props2, _ := def2.ParameterSchema["properties"].(map[string]any)
			if !reflect.DeepEqual(props1["worktree_from"], props2["worktree_from"]) {
				t.Errorf("worktree_from schema differs between builds:\n%v\nvs\n%v", props1["worktree_from"], props2["worktree_from"])
			}
		})
	}
}

func TestSubAgentDispatch_Errors(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name         string
		excludeTypes []AgentType
		input        map[string]any
		wantErr      string
	}{
		{
			name:    "missing type",
			input:   validStructuredTask("t"),
			wantErr: "sub_agent: type is required and must be non-empty",
		},
		{
			name: "whitespace type",
			input: func() map[string]any {
				task := validStructuredTask("t")
				task["type"] = "   "
				return task
			}(),
			wantErr: "sub_agent: type is required and must be non-empty",
		},
		{
			name:    "unknown type",
			input:   subAgentTask(AgentType("bogus"), "t"),
			wantErr: `sub_agent: unknown or unavailable type "bogus"; valid types:`,
		},
		{
			name:         "excluded type",
			excludeTypes: []AgentType{AgentTypeVision},
			input:        subAgentTask(AgentTypeVision, "t"),
			wantErr:      `sub_agent: type "vision" is unavailable; valid types:`,
		},
		{
			name:    "vision missing image_id",
			input:   subAgentTask(AgentTypeVision, "t"),
			wantErr: `sub_agent: type is "vision" but image_id is missing or empty`,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var runCalled bool
			runner := &mockRunner{runFunc: func(_ context.Context, _ agent.RunRequest) (agent.RunState, error) {
				runCalled = true
				return successRunState(), nil
			}}
			def := SubAgentToolDef(minimalDeps(runner), tt.excludeTypes)

			_, err := def.Handler(context.Background(), tt.input)
			if err == nil {
				t.Fatal("expected error, got nil")
			}
			if !strings.Contains(err.Error(), tt.wantErr) {
				t.Errorf("error = %q, want substring %q", err.Error(), tt.wantErr)
			}
			if runCalled {
				t.Error("runner was invoked despite validation failure")
			}
		})
	}
}

func TestSpecializedHandler_EmptyTask(t *testing.T) {
	t.Parallel()
	runner := &mockRunner{runFunc: func(_ context.Context, _ agent.RunRequest) (agent.RunState, error) {
		return agent.RunState{}, nil
	}}

	for _, agentType := range AllAgentTypes() {
		agentType := agentType
		t.Run(string(agentType), func(t *testing.T) {
			// Skip Vision (requires image_id) and worktree-isolated types (require a
			// git repository) as they have special requirements.
			if agentType == AgentTypeVision || UsesWorktree(agentType) {
				t.Skip("vision and worktree-isolated agents require special setup; tested separately")
			}
			def := SubAgentToolDef(minimalDeps(runner), nil)

			_, err := def.Handler(context.Background(), map[string]any{
				"type": string(agentType),
			})
			if err == nil {
				t.Error("expected error for missing fields")
			}

			// Test with empty objective
			_, err = def.Handler(context.Background(), map[string]any{
				"type":             string(agentType),
				"objective":        "",
				"context":          "context",
				"deliverable":      "deliverable",
				"constraints":      []any{},
				"success_criteria": []any{},
				"checks":           []any{},
			})
			if err == nil {
				t.Error("expected error for empty objective")
			}
			if !strings.Contains(err.Error(), "objective") {
				t.Errorf("error %q should mention 'objective'", err.Error())
			}

			// Test with blank objective (whitespace only)
			_, err = def.Handler(context.Background(), map[string]any{
				"type":             string(agentType),
				"objective":        "   ",
				"context":          "context",
				"deliverable":      "deliverable",
				"constraints":      []any{},
				"success_criteria": []any{},
				"checks":           []any{},
			})
			if err == nil {
				t.Error("expected error for blank objective after trim")
			}

			// Test with empty context
			_, err = def.Handler(context.Background(), map[string]any{
				"type":             string(agentType),
				"objective":        "objective",
				"context":          "",
				"deliverable":      "deliverable",
				"constraints":      []any{},
				"success_criteria": []any{},
				"checks":           []any{},
			})
			if err == nil {
				t.Error("expected error for empty context")
			}
			if !strings.Contains(err.Error(), "context") {
				t.Errorf("error %q should mention 'context'", err.Error())
			}

			// Test with empty deliverable
			_, err = def.Handler(context.Background(), map[string]any{
				"type":             string(agentType),
				"objective":        "objective",
				"context":          "context",
				"deliverable":      "",
				"constraints":      []any{},
				"success_criteria": []any{},
				"checks":           []any{},
			})
			if err == nil {
				t.Error("expected error for empty deliverable")
			}
			if !strings.Contains(err.Error(), "deliverable") {
				t.Errorf("error %q should mention 'deliverable'", err.Error())
			}

			// Test with valid structured task should succeed
			_, err = def.Handler(context.Background(), subAgentTask(agentType, "test"))
			if err != nil {
				t.Errorf("valid structured task returned error: %v", err)
			}
		})
	}
}

func TestSpecializedHandler_UsesTypeSystemPrompt(t *testing.T) {
	t.Parallel()
	// Verify that the handler builds the child RunRequest with the correct
	// system prompt for the agent type. Code now uses the shared base prompt,
	// so this test stays focused on the types that still supply explicit
	// overrides.
	for _, agentType := range []AgentType{AgentTypeExplore, AgentTypeResearch, AgentTypeEvaluate, AgentTypeSanityCheck, AgentTypeReview} {
		agentType := agentType
		t.Run(string(agentType), func(t *testing.T) {
			var capturedReq agent.RunRequest
			runner := &mockRunner{runFunc: func(_ context.Context, req agent.RunRequest) (agent.RunState, error) {
				capturedReq = req
				return successRunState(), nil
			}}

			deps := minimalDeps(runner)
			def := SubAgentToolDef(deps, nil)

			_, err := def.Handler(context.Background(), subAgentTask(agentType, "test task"))
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}

			// The system prompt from AgentSystemPrompt should appear in the
			// assembled prompt. It is set as a PromptOverride, so it appears
			// in PromptOverrides.System.
			expectedPrompt := AgentSystemPrompt(agentType)
			got := capturedReq.Prompt.PromptOverrides.System
			if got != expectedPrompt {
				t.Errorf("PromptOverrides.System=%q, want prompt for agent type %q", got, agentType)
			}
		})
	}
}

func TestSpecializedHandler_UsesTypeAllowedTools(t *testing.T) {
	t.Parallel()
	// Verify that the handler restricts child registries to the per-type allowlist.
	// We register all allowed tools in the parent registry and confirm that
	// only the expected tools reach the child. For the worktree types this run
	// also pins the prompt-context flags, so TestSpecializedHandlerSkipProjectContext
	// does not provision a second worktree for them.
	for _, agentType := range AllAgentTypes() {
		agentType := agentType
		t.Run(string(agentType), func(t *testing.T) {
			allowedTools := AgentAllowedTools(agentType)
			if len(allowedTools) == 0 {
				t.Skip("agent type has empty allowlist; skipping")
			}
			if agentType == AgentTypeVision {
				// Vision requires an ImageStore with a real image; covered by TestVisionHandler_*.
				t.Skip("vision handler requires ImageStore setup; tested separately")
			}

			// Build parent registry with all allowed tools plus an extra one.
			allDefs := make([]tool.ToolDef, 0, len(allowedTools)+1)
			for _, name := range allowedTools {
				allDefs = append(allDefs, tool.ToolDef{Name: name, Description: name})
			}
			allDefs = append(allDefs, tool.ToolDef{Name: "not_allowed", Description: "not allowed"})

			var capturedReq agent.RunRequest
			runner := &mockRunner{runFunc: func(_ context.Context, req agent.RunRequest) (agent.RunState, error) {
				capturedReq = req
				return successRunState(), nil
			}}

			deps := SpecializedToolDeps{
				SubAgentHandlerDeps: SubAgentHandlerDeps{
					SubAgentCfg: config.SubAgentConfig{MaxFollowUps: 100},
					Provider:    stubProvider{},
					ParentReg:   tool.NewRegistry(allDefs...),
					Runner:      runner,
					Events:      noopEventSink{},
					WorkDir:     "/tmp/work",
				},
				ModelResolver: nil,
			}
			if UsesWorktree(agentType) {
				repo := setupTestRepo(t)
				deps.WorkDir = repo
			}
			def := SubAgentToolDef(deps, nil)

			_, err := def.Handler(context.Background(), subAgentTask(agentType, "test task"))
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}

			// The child's visible tools must exactly match the type's allowlist.
			gotNames := make(map[string]bool, len(capturedReq.Tools))
			for _, ts := range capturedReq.Tools {
				gotNames[ts.Function.Name] = true
			}
			wantNames := make(map[string]bool, len(allowedTools))
			for _, name := range allowedTools {
				wantNames[name] = true
			}
			for name := range wantNames {
				if !gotNames[name] {
					t.Errorf("child tools missing allowed tool %q", name)
				}
			}
			for name := range gotNames {
				if !wantNames[name] {
					t.Errorf("child tools contain unexpected tool %q", name)
				}
			}

			// Code and documentor are the only types that provision a real
			// worktree, so this single handler run also covers their full
			// project context flags.
			if UsesWorktree(agentType) {
				if capturedReq.Prompt.SkipProjectContext {
					t.Errorf("%s: SkipProjectContext = true, want false", agentType)
				}
				if capturedReq.Prompt.SkipAgents {
					t.Errorf("%s: SkipAgents = true, want false", agentType)
				}
			}
		})
	}
}

func TestSpecializedHandler_ReturnsExecutionResult(t *testing.T) {
	t.Parallel()
	deps := minimalDeps(&mockRunner{runFunc: func(_ context.Context, _ agent.RunRequest) (agent.RunState, error) {
		return successRunState(), nil
	}})
	def := SubAgentToolDef(deps, nil)

	raw, err := def.Handler(context.Background(), subAgentTask(AgentTypeExplore, "explore something"))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if _, ok := raw.(tool.ExecutionResult); !ok {
		t.Errorf("handler returned %T, want tool.ExecutionResult", raw)
	}
}

func TestSpecializedHandler_UsesPerTypeModel(t *testing.T) {
	t.Parallel()
	// Configure a model alias for a specific agent type.
	// Provide a ModelResolver that records whether it was called and with what alias.
	// Verify that the handler uses the resolved model.
	agentType := AgentTypeExplore
	expectedModelAlias := "custom-model"
	resolverCalled := false
	var resolverCalledWith string
	var capturedReq agent.RunRequest

	testProvider := stubProvider{}
	testModel := provider.ResolvedModel{
		Alias:           expectedModelAlias,
		BackendModelID:  "backend-custom-model",
		EffectiveLimits: provider.EffectiveLimits{ContextWindow: 8000, MaxOutputTokens: 2000},
	}

	modelResolver := func(alias string) (provider.Provider, provider.ResolvedModel, error) {
		resolverCalled = true
		resolverCalledWith = alias
		return testProvider, testModel, nil
	}

	runner := &mockRunner{runFunc: func(_ context.Context, req agent.RunRequest) (agent.RunState, error) {
		capturedReq = req
		return successRunState(), nil
	}}

	deps := SpecializedToolDeps{
		SubAgentHandlerDeps: SubAgentHandlerDeps{
			Provider:      stubProvider{},
			ParentReg:     tool.NewRegistry(),
			Runner:        runner,
			Events:        noopEventSink{},
			WorkDir:       "/tmp/work",
			ResolvedModel: provider.ResolvedModel{BackendModelID: "parent-model"},
		},
		ModelResolver: modelResolver,
		AgentModels: map[string]string{
			string(agentType): expectedModelAlias,
		},
	}

	def := SubAgentToolDef(deps, nil)
	_, err := def.Handler(context.Background(), subAgentTask(AgentTypeExplore, "test task"))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	if !resolverCalled {
		t.Error("ModelResolver was not called")
	}
	if resolverCalledWith != expectedModelAlias {
		t.Errorf("ModelResolver called with %q, want %q", resolverCalledWith, expectedModelAlias)
	}
	if capturedReq.ResolvedModel.Alias != expectedModelAlias {
		t.Errorf("child RunRequest ResolvedModel.Alias=%q, want %q", capturedReq.ResolvedModel.Alias, expectedModelAlias)
	}
}

func TestSpecializedHandler_FallsBackWithoutModelConfig(t *testing.T) {
	t.Parallel()
	// No Agents entry for the agent type: use the selected profile default.
	const defaultAlias = "profile-default"
	resolverCalledWith := ""
	resolvedModel := provider.ResolvedModel{Alias: defaultAlias, BackendModelID: "profile-model"}

	modelResolver := func(alias string) (provider.Provider, provider.ResolvedModel, error) {
		resolverCalledWith = alias
		return stubProvider{}, resolvedModel, nil
	}

	var capturedReq agent.RunRequest
	runner := &mockRunner{runFunc: func(_ context.Context, req agent.RunRequest) (agent.RunState, error) {
		capturedReq = req
		return successRunState(), nil
	}}

	deps := SpecializedToolDeps{
		SubAgentHandlerDeps: SubAgentHandlerDeps{
			Provider:      stubProvider{},
			ParentReg:     tool.NewRegistry(),
			Runner:        runner,
			Events:        noopEventSink{},
			WorkDir:       "/tmp/work",
			ResolvedModel: provider.ResolvedModel{BackendModelID: "parent-model"},
		},
		ModelResolver: modelResolver,
		AgentModels:   map[string]string{}, // No entry for agentType
		DefaultModel:  defaultAlias,
	}

	def := SubAgentToolDef(deps, nil)
	_, err := def.Handler(context.Background(), subAgentTask(AgentTypeExplore, "test task"))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	if resolverCalledWith != defaultAlias {
		t.Errorf("ModelResolver called with %q, want %q", resolverCalledWith, defaultAlias)
	}
	if capturedReq.ResolvedModel.Alias != resolvedModel.Alias {
		t.Errorf("child RunRequest ResolvedModel.Alias=%q, want %q", capturedReq.ResolvedModel.Alias, resolvedModel.Alias)
	}
	if capturedReq.ResolvedModel.BackendModelID != resolvedModel.BackendModelID {
		t.Errorf("child RunRequest ResolvedModel.BackendModelID=%q, want %q", capturedReq.ResolvedModel.BackendModelID, resolvedModel.BackendModelID)
	}
}

func TestSpecializedHandler_FallsBackWithNilResolver(t *testing.T) {
	t.Parallel()
	// Agents entry exists with a model alias, but ModelResolver is nil.
	// Should fall back to parent model without error.
	agentType := AgentTypeExplore
	var capturedReq agent.RunRequest
	parentModel := provider.ResolvedModel{BackendModelID: "parent-model"}

	runner := &mockRunner{runFunc: func(_ context.Context, req agent.RunRequest) (agent.RunState, error) {
		capturedReq = req
		return successRunState(), nil
	}}

	deps := SpecializedToolDeps{
		SubAgentHandlerDeps: SubAgentHandlerDeps{
			Provider:      stubProvider{},
			ParentReg:     tool.NewRegistry(),
			Runner:        runner,
			Events:        noopEventSink{},
			WorkDir:       "/tmp/work",
			ResolvedModel: parentModel,
		},
		ModelResolver: nil,
		AgentModels: map[string]string{
			string(agentType): "some-alias",
		},
	}

	def := SubAgentToolDef(deps, nil)
	_, err := def.Handler(context.Background(), subAgentTask(AgentTypeExplore, "test task"))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	if capturedReq.ResolvedModel.BackendModelID != parentModel.BackendModelID {
		t.Errorf("child RunRequest BackendModelID=%q, want %q", capturedReq.ResolvedModel.BackendModelID, parentModel.BackendModelID)
	}
}

func TestSpecializedHandler_EmptyModelConfigUsesProfileDefault(t *testing.T) {
	t.Parallel()
	const defaultAlias = "profile-default"
	var resolverCalledWith string
	var capturedReq agent.RunRequest
	modelResolver := func(alias string) (provider.Provider, provider.ResolvedModel, error) {
		resolverCalledWith = alias
		return stubProvider{}, provider.ResolvedModel{Alias: alias, BackendModelID: "profile-model"}, nil
	}
	runner := &mockRunner{runFunc: func(_ context.Context, req agent.RunRequest) (agent.RunState, error) {
		capturedReq = req
		return successRunState(), nil
	}}
	deps := minimalDeps(runner)
	deps.ModelResolver = modelResolver
	deps.AgentModels = map[string]string{string(AgentTypeExplore): ""}
	deps.DefaultModel = defaultAlias

	if _, err := SubAgentToolDef(deps, nil).Handler(context.Background(), subAgentTask(AgentTypeExplore, "test task")); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if resolverCalledWith != defaultAlias {
		t.Errorf("ModelResolver called with %q, want %q", resolverCalledWith, defaultAlias)
	}
	if capturedReq.ResolvedModel.BackendModelID != "profile-model" {
		t.Errorf("child RunRequest ResolvedModel.BackendModelID=%q, want profile-model", capturedReq.ResolvedModel.BackendModelID)
	}
}

func TestSpecializedHandler_ProfileDefaultResolverError(t *testing.T) {
	t.Parallel()
	const defaultAlias = "bad-profile-default"
	expectedErr := fmt.Errorf("profile default unavailable")
	deps := minimalDeps(&mockRunner{runFunc: func(_ context.Context, _ agent.RunRequest) (agent.RunState, error) {
		return successRunState(), nil
	}})
	deps.ModelResolver = func(alias string) (provider.Provider, provider.ResolvedModel, error) {
		if alias != defaultAlias {
			t.Errorf("ModelResolver alias = %q, want %q", alias, defaultAlias)
		}
		return nil, provider.ResolvedModel{}, expectedErr
	}
	deps.DefaultModel = defaultAlias

	_, err := SubAgentToolDef(deps, nil).Handler(context.Background(), subAgentTask(AgentTypeExplore, "test task"))
	if err == nil {
		t.Fatal("expected profile default resolution error")
	}
	if !strings.Contains(err.Error(), defaultAlias) || !strings.Contains(err.Error(), expectedErr.Error()) {
		t.Fatalf("error = %q, want alias and resolver error", err)
	}
}

func TestResolveModel_VisionEmptyAliasUsesProfileDefault(t *testing.T) {
	t.Parallel()
	var resolved string
	deps := minimalDeps(nil)
	deps.ModelResolver = func(alias string) (provider.Provider, provider.ResolvedModel, error) {
		resolved = alias
		return stubProvider{}, provider.ResolvedModel{Alias: alias, BackendModelID: "profile-model"}, nil
	}
	deps.DefaultModel = "profile-default"

	_, gotModel, err := resolveModel(AgentTypeVision, deps)
	if err != nil {
		t.Fatalf("resolveModel() error = %v", err)
	}
	if resolved != "profile-default" {
		t.Fatalf("resolved alias = %q, want profile default", resolved)
	}
	if gotModel.BackendModelID != "profile-model" {
		t.Fatalf("resolved model = %#v, want profile default model", gotModel)
	}
}

func TestResolveModel_VisionExplicitAliasWinsOverProfileDefault(t *testing.T) {
	t.Parallel()
	var resolved string
	deps := minimalDeps(nil)
	deps.ModelResolver = func(alias string) (provider.Provider, provider.ResolvedModel, error) {
		resolved = alias
		return stubProvider{}, provider.ResolvedModel{Alias: alias}, nil
	}
	deps.AgentModels = map[string]string{string(AgentTypeVision): "vision-model"}
	deps.DefaultModel = "profile-default"

	if _, _, err := resolveModel(AgentTypeVision, deps); err != nil {
		t.Fatalf("resolveModel() error = %v", err)
	}
	if resolved != "vision-model" {
		t.Fatalf("resolved alias = %q, want explicit vision assignment", resolved)
	}
}

func TestResolveModel_VisionInheritedDefaultResolverError(t *testing.T) {
	t.Parallel()
	expectedErr := errors.New("vision model unavailable")
	deps := minimalDeps(nil)
	deps.ModelResolver = func(string) (provider.Provider, provider.ResolvedModel, error) {
		return nil, provider.ResolvedModel{}, expectedErr
	}
	deps.DefaultModel = "missing-vision-default"

	_, _, err := resolveModel(AgentTypeVision, deps)
	if err == nil {
		t.Fatal("expected inherited vision model resolution error")
	}
	for _, want := range []string{string(AgentTypeVision), "missing-vision-default", expectedErr.Error()} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("error = %q, want %q", err, want)
		}
	}
}

func TestResolveModel_ReadsCurrentEffectiveAssignmentsPerCall(t *testing.T) {
	t.Parallel()
	for _, agentType := range []AgentType{AgentTypeCode, AgentTypeDocumentor, AgentTypeVision} {
		t.Run(string(agentType), func(t *testing.T) {
			var resolved []string
			deps := minimalDeps(nil)
			deps.ModelResolver = func(alias string) (provider.Provider, provider.ResolvedModel, error) {
				resolved = append(resolved, alias)
				return stubProvider{}, provider.ResolvedModel{Alias: alias}, nil
			}
			deps.AgentModels = map[string]string{string(agentType): "static-" + string(agentType)}
			deps.DefaultModel = "static-default"
			effective := config.EffectiveModelAssignments{
				SubAgents:    map[string]string{string(agentType): "first-" + string(agentType)},
				DefaultModel: "first-default",
			}
			deps.CurrentEffectiveAssignments = func() config.EffectiveModelAssignments { return effective }

			if _, _, err := resolveModel(agentType, deps); err != nil {
				t.Fatalf("first resolveModel(%s) error = %v", agentType, err)
			}
			// A later profile switch changes both the per-type alias and the fallback.
			effective = config.EffectiveModelAssignments{DefaultModel: "second-default"}
			if _, _, err := resolveModel(agentType, deps); err != nil {
				t.Fatalf("second resolveModel(%s) error = %v", agentType, err)
			}

			if want := []string{"first-" + string(agentType), "second-default"}; !slices.Equal(resolved, want) {
				t.Fatalf("resolved aliases = %v, want %v", resolved, want)
			}
		})
	}
}

func TestResolveModel_NilCurrentEffectiveAssignmentsUsesStaticAssignments(t *testing.T) {
	t.Parallel()
	for _, agentType := range []AgentType{AgentTypeCode, AgentTypeDocumentor} {
		t.Run(string(agentType), func(t *testing.T) {
			var resolved []string
			deps := minimalDeps(nil)
			deps.ModelResolver = func(alias string) (provider.Provider, provider.ResolvedModel, error) {
				resolved = append(resolved, alias)
				return stubProvider{}, provider.ResolvedModel{Alias: alias}, nil
			}
			deps.AgentModels = map[string]string{string(agentType): "static-" + string(agentType)}
			deps.DefaultModel = "static-default"

			if _, _, err := resolveModel(agentType, deps); err != nil {
				t.Fatalf("resolveModel(%s) error = %v", agentType, err)
			}
			if _, _, err := resolveModel(AgentTypeReview, deps); err != nil {
				t.Fatalf("resolveModel(review) error = %v", err)
			}

			if want := []string{"static-" + string(agentType), "static-default"}; !slices.Equal(resolved, want) {
				t.Fatalf("resolved aliases = %v, want %v", resolved, want)
			}
		})
	}
}

func TestSpecializedHandler_ModelResolverError(t *testing.T) {
	t.Parallel()
	// ModelResolver returns an error.
	// Handler should return that error.
	agentType := AgentTypeExplore
	expectedAlias := "bad-model"
	expectedErr := fmt.Errorf("model not found")

	modelResolver := func(_ string) (provider.Provider, provider.ResolvedModel, error) {
		return nil, provider.ResolvedModel{}, expectedErr
	}

	runner := &mockRunner{runFunc: func(_ context.Context, _ agent.RunRequest) (agent.RunState, error) {
		return successRunState(), nil
	}}

	deps := SpecializedToolDeps{
		SubAgentHandlerDeps: SubAgentHandlerDeps{
			Provider:      stubProvider{},
			ParentReg:     tool.NewRegistry(),
			Runner:        runner,
			Events:        noopEventSink{},
			WorkDir:       "/tmp/work",
			ResolvedModel: provider.ResolvedModel{BackendModelID: "parent-model"},
		},
		ModelResolver: modelResolver,
		AgentModels: map[string]string{
			string(agentType): expectedAlias,
		},
	}

	def := SubAgentToolDef(deps, nil)
	_, err := def.Handler(context.Background(), subAgentTask(AgentTypeExplore, "test task"))
	if err == nil {
		t.Fatal("expected error from ModelResolver")
	}
	if !strings.Contains(err.Error(), string(agentType)) {
		t.Errorf("error %q should mention agent type %q", err.Error(), agentType)
	}
	if !strings.Contains(err.Error(), expectedAlias) {
		t.Errorf("error %q should mention model alias %q", err.Error(), expectedAlias)
	}
}

func TestSpecializedHandler_SavesChildSession(t *testing.T) {
	store := NewSessionStore()
	state := agent.RunState{
		Conversation: []agent.Message{
			{
				Role:    agent.MessageRoleAssistant,
				Content: "exploring",
				ToolCalls: []agent.ToolCall{
					{ID: "call-1", Name: "read", Arguments: map[string]any{"path": "main.go"}},
				},
			},
		},
		TurnCount:  1,
		TokenCount: 17,
		StopReason: agent.StopReasonComplete,
	}

	var (
		capturedReq    agent.RunRequest
		capturedReqSet bool
	)
	deps := SpecializedToolDeps{
		SubAgentHandlerDeps: SubAgentHandlerDeps{
			SubAgentCfg: config.SubAgentConfig{MaxFollowUps: 100},
			Provider:    stubProvider{},
			ParentReg:   tool.NewRegistry(),
			Runner: &mockRunner{runFunc: func(_ context.Context, req agent.RunRequest) (agent.RunState, error) {
				if !capturedReqSet {
					capturedReq = req
					capturedReqSet = true
				}
				return state, nil
			}},
			Events:       noopEventSink{},
			WorkDir:      "/tmp/work",
			SessionStore: store,
		},
	}

	def := SubAgentToolDef(deps, nil)
	_, err := def.Handler(agent.WithDelegationAgentID(context.Background(), "child-specialized"), subAgentTask(AgentTypeExplore, "inspect code"))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	session, ok := store.Get("child-specialized")
	if !ok {
		t.Fatal("child session was not saved")
	}
	if session.Spec.AgentID != "child-specialized" {
		t.Fatalf("Spec.AgentID = %q, want %q", session.Spec.AgentID, "child-specialized")
	}
	// Spec.Task is the assembled markdown from the structured task, which should include the objective.
	if !strings.Contains(session.Spec.Task, "inspect code") {
		t.Fatalf("Spec.Task = %q, should contain 'inspect code'", session.Spec.Task)
	}
	if session.Spec.SystemPrompt != AgentSystemPrompt(AgentTypeExplore) {
		t.Fatalf("Spec.SystemPrompt = %q, want %q", session.Spec.SystemPrompt, AgentSystemPrompt(AgentTypeExplore))
	}
	if !runRequestsEqualIgnoringFuncFields(session.Request, capturedReq) {
		t.Fatal("saved request does not match child run request")
	}
	if capturedReq.TurnBudgetNotice == nil {
		t.Fatal("expected TurnBudgetNotice to be set on the dispatched child run request")
	}
	if !reflect.DeepEqual(session.Conversation, state.Conversation) {
		t.Fatalf("Conversation = %#v, want %#v", session.Conversation, state.Conversation)
	}
	if session.TurnCount != state.TurnCount {
		t.Fatalf("TurnCount = %d, want %d", session.TurnCount, state.TurnCount)
	}
	if session.TokenCount != state.TokenCount {
		t.Fatalf("TokenCount = %d, want %d", session.TokenCount, state.TokenCount)
	}
	if session.ToolCallCount != 1 {
		t.Fatalf("ToolCallCount = %d, want 1", session.ToolCallCount)
	}
}

func TestVisionToolDef_Schema(t *testing.T) {
	t.Parallel()
	deps := minimalDeps(&mockRunner{runFunc: func(_ context.Context, _ agent.RunRequest) (agent.RunState, error) {
		return successRunState(), nil
	}})
	def := SubAgentToolDef(deps, nil)

	schema, ok := def.ParameterSchema["properties"].(map[string]any)
	if !ok {
		t.Fatal("ParameterSchema missing 'properties' map")
	}

	// Vision must have all six structured task fields plus image_id.
	requiredFields := []string{"objective", "context", "deliverable", "constraints", "success_criteria", "checks"}
	for _, field := range requiredFields {
		if _, has := schema[field]; !has {
			t.Errorf("vision schema missing required field %q", field)
		}
	}

	if _, hasImageID := schema["image_id"]; !hasImageID {
		t.Error("vision schema missing 'image_id' property")
	}

	contextFrom, ok := schema["context_from"].(map[string]any)
	if !ok {
		t.Fatal("vision schema missing 'context_from' property")
	}
	if contextFrom["type"] != "array" {
		t.Errorf("context_from type = %v, want array", contextFrom["type"])
	}
	if items, ok := contextFrom["items"].(map[string]any); !ok || items["type"] != "string" {
		t.Errorf("context_from items = %v, want string items", contextFrom["items"])
	}

	required, ok := def.ParameterSchema["required"].([]any)
	if !ok {
		t.Fatal("ParameterSchema missing 'required' slice")
	}
	requiredSet := make(map[string]bool, len(required))
	for _, r := range required {
		if s, ok := r.(string); ok {
			requiredSet[s] = true
		}
	}
	for _, field := range requiredFields {
		if !requiredSet[field] {
			t.Errorf("%q must be required in schema", field)
		}
	}
	// image_id is present but not required in schema; handler enforces it for type=vision
	if requiredSet["image_id"] {
		t.Error("'image_id' must NOT be in required array (conditionally required by handler)")
	}
	if requiredSet["context_from"] {
		t.Error("'context_from' must NOT be in required array")
	}
	// Should have 7 required fields: type + 6 task fields (image_id is not required)
	if len(requiredSet) != 7 {
		t.Errorf("schema has %d required fields, want 7 (type + 6 task fields)", len(requiredSet))
	}
}

func TestVisionToolDef_DescriptionMentionsFollowUp(t *testing.T) {
	t.Parallel()
	// Updated: SubAgentToolDef is a unified tool for all types.
	// The follow_up guidance was vision-specific (reusing agent_id for follow-up questions
	// about the same cached image). The unified tool description doesn't repeat type-specific
	// guidance; that's in the type enum descriptions. Verify the unified description
	// mentions the type parameter for agent-specific behavior.
	deps := minimalDeps(&mockRunner{runFunc: func(_ context.Context, _ agent.RunRequest) (agent.RunState, error) {
		return successRunState(), nil
	}})
	def := SubAgentToolDef(deps, nil)

	if !strings.Contains(def.Description, "type") {
		t.Errorf("sub_agent tool description should reference the 'type' parameter, got: %q", def.Description)
	}
}

func TestVisionToolSkippedWithoutModel(t *testing.T) {
	t.Parallel()
	// When the vision model is not configured, SubAgentToolDef should
	// exclude vision from the type enum.
	deps := minimalDeps(&mockRunner{runFunc: func(_ context.Context, _ agent.RunRequest) (agent.RunState, error) {
		return successRunState(), nil
	}})
	// SubAgentCfg.Agents has no "vision" entry → model is empty.
	def := SubAgentToolDef(deps, []AgentType{AgentTypeVision})

	if def.Name != SubAgentToolName {
		t.Errorf("tool name=%q, want %q", def.Name, SubAgentToolName)
	}

	props, _ := def.ParameterSchema["properties"].(map[string]any)
	typeField, _ := props["type"].(map[string]any)
	enumVals, _ := typeField["enum"].([]any)

	// Vision should not be in the enum
	for _, val := range enumVals {
		if val == string(AgentTypeVision) {
			t.Error("vision should be excluded from type enum")
		}
	}
}

func TestVisionHandler_UnknownImageID(t *testing.T) {
	t.Parallel()
	store := agent.NewImageStore(t.TempDir())
	deps := SpecializedToolDeps{
		SubAgentHandlerDeps: SubAgentHandlerDeps{
			SubAgentCfg: config.SubAgentConfig{MaxFollowUps: 100},
			Provider:    stubProvider{},
			ParentReg:   tool.NewRegistry(),
			Runner: &mockRunner{runFunc: func(_ context.Context, _ agent.RunRequest) (agent.RunState, error) {
				return successRunState(), nil
			}},
			Events:  noopEventSink{},
			WorkDir: "/tmp/work",
		},
		ImageStore: store,
	}
	def := SubAgentToolDef(deps, nil)

	input := subAgentTaskWithImageID("describe the image", "img-99")
	_, err := def.Handler(context.Background(), input)
	if err == nil {
		t.Fatal("expected error for unknown image_id")
	}
	if !strings.Contains(err.Error(), "img-99") {
		t.Errorf("error %q should mention the image_id", err.Error())
	}
}

func TestVisionHandler_ReadsImageAndInjectsIntoSpec(t *testing.T) {
	t.Parallel()
	// Write a small fake image file and register it in the ImageStore.
	dir := t.TempDir()
	imgPath := filepath.Join(dir, "test.png")
	imgContent := []byte("fake-png-content")
	if err := os.WriteFile(imgPath, imgContent, 0o600); err != nil {
		t.Fatalf("write temp image: %v", err)
	}

	store := agent.NewImageStore(dir)
	ref := store.Register(imgPath, "image/png", 100, 200, len(imgContent))

	var capturedReq agent.RunRequest
	runner := &mockRunner{runFunc: func(_ context.Context, req agent.RunRequest) (agent.RunState, error) {
		capturedReq = req
		return successRunState(), nil
	}}

	deps := SpecializedToolDeps{
		SubAgentHandlerDeps: SubAgentHandlerDeps{
			SubAgentCfg: config.SubAgentConfig{MaxFollowUps: 100},
			Provider:    stubProvider{},
			ParentReg:   tool.NewRegistry(tool.ToolDef{Name: "read", Description: "read"}),
			Runner:      runner,
			Events:      noopEventSink{},
			WorkDir:     dir,
		},
		ImageStore: store,
	}
	def := SubAgentToolDef(deps, nil)

	input := subAgentTaskWithImageID("describe what you see", ref.ID)
	raw, err := def.Handler(context.Background(), input)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	// Result must be a tool.ExecutionResult.
	if _, ok := raw.(tool.ExecutionResult); !ok {
		t.Fatalf("handler returned %T, want tool.ExecutionResult", raw)
	}

	// The child RunRequest prompt must include the image in the first user message.
	if len(capturedReq.Prompt.Conversation) == 0 {
		t.Fatal("child prompt conversation is empty")
	}
	firstMsg := capturedReq.Prompt.Conversation[0]
	if len(firstMsg.Images) != 1 {
		t.Fatalf("first message has %d images, want 1", len(firstMsg.Images))
	}
	wantEncoded := base64.StdEncoding.EncodeToString(imgContent)
	gotImage := firstMsg.Images[0]
	if gotImage.Data != wantEncoded {
		t.Errorf("image data = %q, want base64-encoded %q", gotImage.Data, wantEncoded)
	}
	if gotImage.MediaType != "image/png" {
		t.Errorf("image media type = %q, want %q", gotImage.MediaType, "image/png")
	}
	if gotImage.Width != 100 || gotImage.Height != 200 {
		t.Errorf("image dimensions = %dx%d, want 100x200", gotImage.Width, gotImage.Height)
	}

	// Verify the host result keeps the exact child output.
	execResult, _ := raw.(tool.ExecutionResult)
	dr, ok := execResult.Value.(Result)
	if !ok {
		t.Fatalf("ExecutionResult.Value is %T, want Result", execResult.Value)
	}
	if dr.Output != "task result" {
		t.Errorf("result output %q, want exact child output", dr.Output)
	}
}

// TestVisionRoutingArgs_PassesHandlerValidation pins the argument shape that
// internal/agent's VisionRoutingArgs builds against the real sub_agent
// dispatch and vision handler validation. internal/agent cannot import
// internal/delegation (import cycle), so this test lives here to catch drift
// between the two sides if either changes independently.
func TestVisionRoutingArgs_PassesHandlerValidation(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	imgPath := filepath.Join(dir, "test.png")
	imgContent := []byte("fake-png-content")
	if err := os.WriteFile(imgPath, imgContent, 0o600); err != nil {
		t.Fatalf("write temp image: %v", err)
	}

	store := agent.NewImageStore(dir)
	ref := store.Register(imgPath, "image/png", 100, 200, len(imgContent))

	runner := &mockRunner{runFunc: func(_ context.Context, _ agent.RunRequest) (agent.RunState, error) {
		return successRunState(), nil
	}}

	deps := SpecializedToolDeps{
		SubAgentHandlerDeps: SubAgentHandlerDeps{
			SubAgentCfg: config.SubAgentConfig{MaxFollowUps: 100},
			Provider:    stubProvider{},
			ParentReg:   tool.NewRegistry(tool.ToolDef{Name: "read", Description: "read"}),
			Runner:      runner,
			Events:      noopEventSink{},
			WorkDir:     dir,
		},
		ImageStore: store,
	}
	def := SubAgentToolDef(deps, nil)

	input := agent.VisionRoutingArgs(ref.ID, "some user request")

	raw, err := def.Handler(context.Background(), input)
	if err != nil {
		t.Fatalf("VisionRoutingArgs rejected by sub_agent validation: %v", err)
	}

	execResult, ok := raw.(tool.ExecutionResult)
	if !ok {
		t.Fatalf("handler returned %T, want tool.ExecutionResult", raw)
	}
	dr, ok := execResult.Value.(Result)
	if !ok {
		t.Fatalf("ExecutionResult.Value is %T, want Result", execResult.Value)
	}
	if dr.Output != "task result" {
		t.Errorf("result output %q, want exact child output from the vision child", dr.Output)
	}
}

func TestSpecializedHandler_SavesSessionForStructuredFailure(t *testing.T) {
	store := NewSessionStore()
	var (
		capturedReq    agent.RunRequest
		capturedReqSet bool
	)
	deps := SpecializedToolDeps{
		SubAgentHandlerDeps: SubAgentHandlerDeps{
			SubAgentCfg: config.SubAgentConfig{MaxFollowUps: 100},
			Provider:    stubProvider{},
			ParentReg:   tool.NewRegistry(),
			Runner: &mockRunner{runFunc: func(_ context.Context, req agent.RunRequest) (agent.RunState, error) {
				if !capturedReqSet {
					capturedReq = req
					capturedReqSet = true
				}
				return agent.RunState{}, context.Canceled
			}},
			Events:       noopEventSink{},
			WorkDir:      "/tmp/work",
			SessionStore: store,
		},
	}

	def := SubAgentToolDef(deps, nil)
	_, err := def.Handler(agent.WithDelegationAgentID(context.Background(), "child-specialized-error"), subAgentTask(AgentTypeExplore, "inspect code"))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	session, ok := store.Get("child-specialized-error")
	if !ok {
		t.Fatal("session was not saved for structured failure")
	}
	if !runRequestsEqualIgnoringFuncFields(session.Request, capturedReq) {
		t.Fatal("saved request does not match child run request")
	}
	if capturedReq.TurnBudgetNotice == nil {
		t.Fatal("expected TurnBudgetNotice to be set on the dispatched child run request")
	}
	if len(session.Conversation) != 0 {
		t.Fatalf("Conversation length = %d, want 0", len(session.Conversation))
	}
	if session.TurnCount != 0 {
		t.Fatalf("TurnCount = %d, want 0", session.TurnCount)
	}
	if session.TokenCount != 0 {
		t.Fatalf("TokenCount = %d, want 0", session.TokenCount)
	}
	if session.ToolCallCount != 0 {
		t.Fatalf("ToolCallCount = %d, want 0", session.ToolCallCount)
	}
}

// TestSubAgentHandlerDepsCarriesSandboxState proves the specialized handler
// forwards the parent's plain sandbox state (SandboxEnabled and writable
// mounts) into the child prompt's sandbox section.
func TestSubAgentHandlerDepsCarriesSandboxState(t *testing.T) {
	var capturedReq agent.RunRequest
	firstCall := true

	deps := SpecializedToolDeps{
		SubAgentHandlerDeps: SubAgentHandlerDeps{
			Provider:              stubProvider{},
			ParentReg:             tool.NewRegistry(tool.ToolDef{Name: "read", Handler: func(_ context.Context, _ map[string]any) (any, error) { return nil, nil }}),
			SubAgentCfg:           config.SubAgentConfig{},
			Events:                noopEventSink{},
			WorkDir:               "/tmp/work",
			SandboxEnabled:        true,
			SandboxWritableMounts: []string{"/host/rw"},
			Runner: &mockRunner{runFunc: func(_ context.Context, req agent.RunRequest) (agent.RunState, error) {
				if firstCall {
					capturedReq = req
					firstCall = false
				}
				return successRunState(), nil
			}},
		},
	}

	def := SubAgentToolDef(deps, nil)
	_, err := def.Handler(agent.WithDelegationAgentID(context.Background(), "child-sandbox-test"), subAgentTask(AgentTypeExplore, "test sandbox state"))
	if err != nil {
		t.Fatalf("handler error: %v", err)
	}

	if !capturedReq.Prompt.SandboxEnabled {
		t.Error("child Prompt.SandboxEnabled=false, want true")
	}
	if want := []string{"/host/rw"}; !slices.Equal(capturedReq.Prompt.SandboxWritableMounts, want) {
		t.Errorf("child Prompt.SandboxWritableMounts=%v, want %v", capturedReq.Prompt.SandboxWritableMounts, want)
	}
}

// TestSubAgentHandlerDepsDisabledSandboxNotCarried proves a disabled (or
// bypassed) parent sandbox leaves the child prompt's sandbox section off.
func TestSubAgentHandlerDepsDisabledSandboxNotCarried(t *testing.T) {
	var capturedReq agent.RunRequest
	firstCall := true

	deps := SpecializedToolDeps{
		SubAgentHandlerDeps: SubAgentHandlerDeps{
			Provider:    stubProvider{},
			ParentReg:   tool.NewRegistry(tool.ToolDef{Name: "read", Handler: func(_ context.Context, _ map[string]any) (any, error) { return nil, nil }}),
			SubAgentCfg: config.SubAgentConfig{MaxFollowUps: 100},
			Events:      noopEventSink{},
			WorkDir:     "/tmp/work",
			// SandboxEnabled defaults to false; no writable mounts configured.
			Runner: &mockRunner{runFunc: func(_ context.Context, req agent.RunRequest) (agent.RunState, error) {
				if firstCall {
					capturedReq = req
					firstCall = false
				}
				return successRunState(), nil
			}},
		},
	}

	def := SubAgentToolDef(deps, nil)
	_, err := def.Handler(agent.WithDelegationAgentID(context.Background(), "child-nil-sandbox"), subAgentTask(AgentTypeExplore, "test disabled sandbox"))
	if err != nil {
		t.Fatalf("handler error: %v", err)
	}

	if capturedReq.Prompt.SandboxEnabled {
		t.Error("child Prompt.SandboxEnabled=true, want false")
	}
	if len(capturedReq.Prompt.SandboxWritableMounts) != 0 {
		t.Errorf("child Prompt.SandboxWritableMounts=%v, want empty", capturedReq.Prompt.SandboxWritableMounts)
	}
}

func TestSpecializedHandlerSkipProjectContext(t *testing.T) {
	t.Parallel()
	// Agents that should skip project context.
	skipTypes := []AgentType{AgentTypeExplore, AgentTypeResearch, AgentTypeSanityCheck}
	// Vision is excluded because it uses newVisionHandler which requires image_id.
	// Agents that should receive full project context. The worktree types
	// (code, documentor) assert these flags in
	// TestSpecializedHandler_UsesTypeAllowedTools, which already runs their
	// real handler and worktree provisioning.
	keepTypes := []AgentType{AgentTypeReview, AgentTypeEvaluate}

	t.Run("lean agents skip project context", func(t *testing.T) {
		for _, agentType := range skipTypes {
			t.Run(string(agentType), func(t *testing.T) {
				var capturedReq agent.RunRequest
				runner := &mockRunner{runFunc: func(_ context.Context, req agent.RunRequest) (agent.RunState, error) {
					capturedReq = req
					return successRunState(), nil
				}}
				deps := minimalDeps(runner)
				def := SubAgentToolDef(deps, nil)

				_, err := def.Handler(context.Background(), subAgentTask(agentType, "test task"))
				if err != nil {
					t.Fatalf("unexpected error: %v", err)
				}

				if !capturedReq.Prompt.SkipProjectContext {
					t.Errorf("%s: SkipProjectContext = false, want true", agentType)
				}
				if capturedReq.Prompt.SkipAgents {
					t.Errorf("%s: SkipAgents = true, want false", agentType)
				}
			})
		}
	})

	t.Run("full agents keep project context", func(t *testing.T) {
		for _, agentType := range keepTypes {
			t.Run(string(agentType), func(t *testing.T) {
				var capturedReq agent.RunRequest
				runner := &mockRunner{runFunc: func(_ context.Context, req agent.RunRequest) (agent.RunState, error) {
					capturedReq = req
					return successRunState(), nil
				}}
				deps := minimalDeps(runner)
				def := SubAgentToolDef(deps, nil)

				_, err := def.Handler(context.Background(), subAgentTask(agentType, "test task"))
				if err != nil {
					t.Fatalf("unexpected error: %v", err)
				}

				if capturedReq.Prompt.SkipProjectContext {
					t.Errorf("%s: SkipProjectContext = true, want false", agentType)
				}
				if capturedReq.Prompt.SkipAgents {
					t.Errorf("%s: SkipAgents = true, want false", agentType)
				}
			})
		}
	})

	t.Run("vision skips agents and project context", func(t *testing.T) {
		dir := t.TempDir()
		imgPath := filepath.Join(dir, "test.png")
		imgContent := []byte("fake-png-content")
		if err := os.WriteFile(imgPath, imgContent, 0o600); err != nil {
			t.Fatalf("write temp image: %v", err)
		}

		store := agent.NewImageStore(dir)
		ref := store.Register(imgPath, "image/png", 100, 200, len(imgContent))

		var capturedReq agent.RunRequest
		runner := &mockRunner{runFunc: func(_ context.Context, req agent.RunRequest) (agent.RunState, error) {
			capturedReq = req
			return successRunState(), nil
		}}
		deps := minimalDeps(runner)
		deps.ImageStore = store
		def := SubAgentToolDef(deps, nil)

		input := subAgentTaskWithImageID("describe the image", ref.ID)
		_, err := def.Handler(context.Background(), input)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}

		if !capturedReq.Prompt.SkipProjectContext {
			t.Errorf("vision: SkipProjectContext = false, want true")
		}
		if !capturedReq.Prompt.SkipAgents {
			t.Errorf("vision: SkipAgents = false, want true")
		}
	})
}

func TestMergedAllowedTools(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name   string
		base   []string
		extras []string
		want   []string
	}{
		{
			name:   "nil base and extras produce empty slice",
			base:   nil,
			extras: nil,
			want:   []string{},
		},
		{
			name:   "extras appended and sorted with base",
			base:   []string{"read", "grep"},
			extras: []string{"bash"},
			want:   []string{"bash", "grep", "read"},
		},
		{
			name:   "duplicates across base and extras removed",
			base:   []string{"read", "bash"},
			extras: []string{"bash", "read"},
			want:   []string{"bash", "read"},
		},
		{
			name:   "unsorted extras sorted with base",
			base:   []string{"glob", "read"},
			extras: []string{"mutate", "bash", "grep"},
			want:   []string{"bash", "glob", "grep", "mutate", "read"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := mergedAllowedTools(tt.base, tt.extras)
			if !slices.Equal(got, tt.want) {
				t.Errorf("mergedAllowedTools(%v, %v) = %v, want %v", tt.base, tt.extras, got, tt.want)
			}
		})
	}

	t.Run("base slice is not mutated", func(t *testing.T) {
		base := []string{"read", "grep", "glob"}
		original := append([]string(nil), base...)
		got := mergedAllowedTools(base, []string{"glob", "bash", "read"})
		if !slices.Equal(base, original) {
			t.Fatalf("base mutated: %v, want %v", base, original)
		}
		got[0] = "mutated"
		if !slices.Equal(base, original) {
			t.Fatalf("mutating merged result changed base: %v, want %v", base, original)
		}
	})
}

func TestSpecializedHandler_ExtraAllowedTools(t *testing.T) {
	mcpTool := "mcp__notes__search"
	parentDefs := []tool.ToolDef{
		{Name: "read", Description: "read"},
		{Name: "grep", Description: "grep"},
		{Name: "bash", Description: "bash"},
		{Name: mcpTool, Description: "search notes", MCP: tool.MCPProvenance{Server: "notes", ToolName: "search"}},
	}

	runHandler := func(t *testing.T, agentType AgentType, extras map[AgentType][]string) (agent.RunRequest, *SessionStore) {
		t.Helper()
		workDir := "/tmp/work"
		if UsesWorktree(agentType) {
			repo := setupTestRepo(t)
			workDir = repo
		}
		store := NewSessionStore()
		var capturedReq agent.RunRequest
		runner := &mockRunner{runFunc: func(_ context.Context, req agent.RunRequest) (agent.RunState, error) {
			capturedReq = req
			return successRunState(), nil
		}}
		deps := SpecializedToolDeps{
			SubAgentHandlerDeps: SubAgentHandlerDeps{
				SubAgentCfg:       config.SubAgentConfig{},
				Provider:          stubProvider{},
				ParentReg:         tool.NewRegistry(parentDefs...),
				Runner:            runner,
				Events:            noopEventSink{},
				WorkDir:           workDir,
				SessionStore:      store,
				ExtraAllowedTools: extras,
			},
			ModelResolver: nil,
		}
		def := SubAgentToolDef(deps, nil)
		if _, err := def.Handler(context.Background(), subAgentTask(agentType, "test task")); err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		return capturedReq, store
	}

	childToolNames := func(req agent.RunRequest) []string {
		names := make([]string, 0, len(req.Tools))
		for _, ts := range req.Tools {
			names = append(names, ts.Function.Name)
		}
		return names
	}

	t.Run("nil extras grants no extra tools", func(t *testing.T) {
		req, _ := runHandler(t, AgentTypeResearch, nil)
		if slices.Contains(childToolNames(req), mcpTool) {
			t.Errorf("research child contains %q with nil extras: %v", mcpTool, childToolNames(req))
		}
	})

	t.Run("empty extras map grants no extra tools", func(t *testing.T) {
		req, _ := runHandler(t, AgentTypeResearch, map[AgentType][]string{})
		if slices.Contains(childToolNames(req), mcpTool) {
			t.Errorf("research child contains %q with empty extras: %v", mcpTool, childToolNames(req))
		}
	})

	t.Run("extra tool granted to research only", func(t *testing.T) {
		extras := map[AgentType][]string{AgentTypeResearch: {mcpTool}}
		researchReq, _ := runHandler(t, AgentTypeResearch, extras)
		if !slices.Contains(childToolNames(researchReq), mcpTool) {
			t.Errorf("research child missing %q: %v", mcpTool, childToolNames(researchReq))
		}
		codeReq, _ := runHandler(t, AgentTypeCode, extras)
		if slices.Contains(childToolNames(codeReq), mcpTool) {
			t.Errorf("code child unexpectedly contains %q: %v", mcpTool, childToolNames(codeReq))
		}
	})

	t.Run("unknown extra tool names are ignored", func(t *testing.T) {
		extras := map[AgentType][]string{AgentTypeResearch: {"mcp__missing__tool"}}
		req, _ := runHandler(t, AgentTypeResearch, extras)
		names := childToolNames(req)
		if slices.Contains(names, "mcp__missing__tool") {
			t.Errorf("child contains unknown extra tool %q: %v", "mcp__missing__tool", names)
		}
		if !slices.Contains(names, "read") {
			t.Errorf("child missing base tool read: %v", names)
		}
	})

	t.Run("merged child tools are sorted and deduplicated", func(t *testing.T) {
		extras := map[AgentType][]string{AgentTypeResearch: {mcpTool, "read", "bash"}}
		req, _ := runHandler(t, AgentTypeResearch, extras)
		names := childToolNames(req)
		want := []string{"bash", "grep", mcpTool, "read"}
		if !slices.Equal(names, want) {
			t.Errorf("child tools = %v, want %v", names, want)
		}
	})

	t.Run("follow-up reuses merged includes from saved session", func(t *testing.T) {
		extras := map[AgentType][]string{AgentTypeResearch: {mcpTool}}
		initialReq, store := runHandler(t, AgentTypeResearch, extras)
		if !slices.Contains(childToolNames(initialReq), mcpTool) {
			t.Fatalf("initial research child missing %q: %v", mcpTool, childToolNames(initialReq))
		}

		var followUpReq agent.RunRequest
		handler := NewFollowUpHandler(SubAgentHandlerDeps{
			SubAgentCfg:  config.SubAgentConfig{MaxFollowUps: 100},
			SessionStore: store,
			Runner: &mockRunner{runFunc: func(_ context.Context, req agent.RunRequest) (agent.RunState, error) {
				followUpReq = req
				return successRunState(), nil
			}},
			Events: noopEventSink{},
		})
		if _, err := handler(context.Background(), map[string]any{
			"agent_id": initialReq.AgentID,
			"message":  "continue",
		}); err != nil {
			t.Fatalf("follow-up error: %v", err)
		}
		if !slices.Contains(childToolNames(followUpReq), mcpTool) {
			t.Errorf("follow-up child missing %q: %v", mcpTool, childToolNames(followUpReq))
		}
	})
}

func TestVisionHandler_ExtraAllowedTools(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	imgPath := filepath.Join(dir, "test.png")
	imgContent := []byte("fake-png-content")
	if err := os.WriteFile(imgPath, imgContent, 0o600); err != nil {
		t.Fatalf("write temp image: %v", err)
	}
	store := agent.NewImageStore(dir)
	ref := store.Register(imgPath, "image/png", 100, 200, len(imgContent))

	mcpTool := "mcp__gallery__find"
	var capturedReq agent.RunRequest
	runner := &mockRunner{runFunc: func(_ context.Context, req agent.RunRequest) (agent.RunState, error) {
		capturedReq = req
		return successRunState(), nil
	}}

	deps := SpecializedToolDeps{
		SubAgentHandlerDeps: SubAgentHandlerDeps{
			SubAgentCfg:       config.SubAgentConfig{},
			Provider:          stubProvider{},
			ParentReg:         tool.NewRegistry(tool.ToolDef{Name: "read"}, tool.ToolDef{Name: mcpTool}),
			Runner:            runner,
			Events:            noopEventSink{},
			WorkDir:           dir,
			ExtraAllowedTools: map[AgentType][]string{AgentTypeVision: {mcpTool}},
		},
		ImageStore: store,
	}

	def := SubAgentToolDef(deps, nil)
	input := subAgentTaskWithImageID("describe the image", ref.ID)
	raw, err := def.Handler(context.Background(), input)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if _, ok := raw.(tool.ExecutionResult); !ok {
		t.Fatalf("handler returned %T, want tool.ExecutionResult", raw)
	}

	names := make([]string, 0, len(capturedReq.Tools))
	for _, ts := range capturedReq.Tools {
		names = append(names, ts.Function.Name)
	}
	if want := []string{mcpTool, "read"}; !slices.Equal(names, want) {
		t.Errorf("vision child tools = %v, want %v", names, want)
	}
}

func TestSpecializedHandler_CodeProvisionsWorktree(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	repo := setupTestRepo(t)

	var capturedReq agent.RunRequest
	runCount := 0
	runner := &mockRunner{runFunc: func(_ context.Context, req agent.RunRequest) (agent.RunState, error) {
		// Capture only the first run (the main delegation), not the summary run.
		if runCount == 0 {
			capturedReq = req
		}
		runCount++
		return successRunState(), nil
	}}

	deps := SpecializedToolDeps{
		SubAgentHandlerDeps: SubAgentHandlerDeps{
			SubAgentCfg: config.SubAgentConfig{MaxFollowUps: 100},
			Provider:    stubProvider{},
			ParentReg:   tool.NewRegistry(),
			Runner:      runner,
			Events:      noopEventSink{},
			WorkDir:     repo,
		},
		ModelResolver: nil,
	}

	def := SubAgentToolDef(deps, nil)
	raw, err := def.Handler(ctx, subAgentTask(AgentTypeCode, "implement a feature"))
	if err != nil {
		t.Fatalf("handler error: %v", err)
	}

	result, ok := raw.(tool.ExecutionResult)
	if !ok {
		t.Fatalf("result type = %T, want tool.ExecutionResult", raw)
	}

	delegationResult, ok := result.Value.(Result)
	if !ok {
		t.Fatalf("result.Value type = %T, want Result", result.Value)
	}

	if delegationResult.WorktreePath == "" {
		t.Error("WorktreePath is empty; expected provisioned worktree path")
	}
	if delegationResult.WorktreeBranch == "" {
		t.Error("WorktreeBranch is empty; expected provisioned worktree branch")
	}
	if len(delegationResult.Warnings) != 0 {
		t.Errorf("Warnings = %v, want empty for clean repo", delegationResult.Warnings)
	}

	if capturedReq.Prompt.ProjectRoot != delegationResult.WorktreePath {
		t.Errorf("child ProjectRoot = %q, want %q (the WorktreePath)", capturedReq.Prompt.ProjectRoot, delegationResult.WorktreePath)
	}
	if capturedReq.Prompt.ProjectRoot == repo {
		t.Errorf("child ProjectRoot should not equal parent repo path %q", repo)
	}

	// Verify the child executor's actual working root equals the worktree path.
	// The executor is wrapped in scopedToolExecutor, so unwrap it to reach the real *tool.Executor.
	scopedExec, ok := capturedReq.Executor.(scopedToolExecutor)
	if !ok {
		t.Fatalf("executor type = %T, want scopedToolExecutor", capturedReq.Executor)
	}
	execInner, ok := scopedExec.inner.(*tool.Executor)
	if !ok {
		t.Fatalf("scoped executor inner type = %T, want *tool.Executor", scopedExec.inner)
	}
	execWorkDir := execInner.WorkDir()
	if execWorkDir != delegationResult.WorktreePath {
		t.Errorf("executor WorkDir = %q, want %q (the WorktreePath)", execWorkDir, delegationResult.WorktreePath)
	}
}

// TestSpecializedHandler_CodeWorktreeWorkDirResolvesSymlinkedRoot proves a code
// child provisioned from a symlinked project root gets the canonical worktree
// path as its working root, the spelling Git reports and the one worktree
// comparisons use.
func TestSpecializedHandler_CodeWorktreeWorkDirResolvesSymlinkedRoot(t *testing.T) {
	ctx := context.Background()
	repo := setupTestRepo(t)
	alias := filepath.Join(t.TempDir(), "repo-alias")
	mustWorktreeSymlink(t, repo, alias)

	var capturedReq agent.RunRequest
	runCount := 0
	runner := &mockRunner{runFunc: func(_ context.Context, req agent.RunRequest) (agent.RunState, error) {
		if runCount == 0 {
			capturedReq = req
		}
		runCount++
		return successRunState(), nil
	}}

	deps := SpecializedToolDeps{
		SubAgentHandlerDeps: SubAgentHandlerDeps{
			SubAgentCfg: config.SubAgentConfig{MaxFollowUps: 100},
			Provider:    stubProvider{},
			ParentReg:   tool.NewRegistry(),
			Runner:      runner,
			Events:      noopEventSink{},
			WorkDir:     alias,
		},
	}

	def := SubAgentToolDef(deps, nil)
	raw, err := def.Handler(ctx, subAgentTask(AgentTypeCode, "implement a feature"))
	if err != nil {
		t.Fatalf("handler error: %v", err)
	}
	result, ok := raw.(tool.ExecutionResult)
	if !ok {
		t.Fatalf("result type = %T, want tool.ExecutionResult", raw)
	}
	delegationResult, ok := result.Value.(Result)
	if !ok {
		t.Fatalf("result.Value type = %T, want Result", result.Value)
	}

	wantWorkDir, err := filepath.EvalSymlinks(delegationResult.WorktreePath)
	if err != nil {
		t.Fatalf("resolve worktree path %q: %v", delegationResult.WorktreePath, err)
	}
	resolvedRepo, err := filepath.EvalSymlinks(repo)
	if err != nil {
		t.Fatalf("resolve project root %q: %v", repo, err)
	}
	rel, err := filepath.Rel(resolvedRepo, wantWorkDir)
	if err != nil {
		t.Fatalf("worktree %q is not under project root %q: %v", wantWorkDir, resolvedRepo, err)
	}
	if aliased := filepath.Join(alias, rel); samePath(aliased, wantWorkDir) {
		t.Fatalf("test invariant: symlinked spelling %q equals the canonical path", aliased)
	}

	if capturedReq.Prompt.ProjectRoot != wantWorkDir {
		t.Errorf("child ProjectRoot = %q, want canonical worktree %q", capturedReq.Prompt.ProjectRoot, wantWorkDir)
	}
	scopedExec, ok := capturedReq.Executor.(scopedToolExecutor)
	if !ok {
		t.Fatalf("executor type = %T, want scopedToolExecutor", capturedReq.Executor)
	}
	execInner, ok := scopedExec.inner.(*tool.Executor)
	if !ok {
		t.Fatalf("scoped executor inner type = %T, want *tool.Executor", scopedExec.inner)
	}
	if execWorkDir := execInner.WorkDir(); execWorkDir != wantWorkDir {
		t.Errorf("child executor WorkDir = %q, want canonical worktree %q", execWorkDir, wantWorkDir)
	}
}

// TestSpecializedHandler_CodeCancelledBeforeDispatchRetainsPath verifies that
// a code agent cancelled before dispatch (worktree already provisioned) still
// carries a provider-visible worktree_path — the worktree exists on disk and
// remains inspectable even though the child never ran.
func TestSpecializedHandler_CodeCancelledBeforeDispatchRetainsPath(t *testing.T) {
	const agentID = "child-cbd"

	repo := setupTestRepo(t)

	controller := NewActiveController()

	events := evt.SinkFunc(func(event evt.Event) {
		if event.Type != evt.EventTypeDelegationStarted {
			return
		}
		controller.CancelAgent(agentID)
	})
	deps := minimalDeps(&mockRunner{runFunc: func(_ context.Context, _ agent.RunRequest) (agent.RunState, error) {
		t.Fatal("runner called after cancellation before dispatch")
		return agent.RunState{}, nil
	}})
	deps.Events = events
	deps.ActiveController = controller
	deps.WorkDir = repo

	ctx := agent.WithDelegationAgentID(context.Background(), agentID)
	raw, err := SubAgentToolDef(deps, nil).Handler(ctx, subAgentTask(AgentTypeCode, "implement a feature"))
	if err != nil {
		t.Fatalf("handler returned error: %v", err)
	}
	result, ok := raw.(tool.ExecutionResult)
	if !ok {
		t.Fatalf("handler returned %T, want tool.ExecutionResult", raw)
	}
	delegationResult, ok := result.Value.(Result)
	if !ok {
		t.Fatalf("result.Value is %T, want Result", result.Value)
	}
	if delegationResult.Status != StatusCancelled {
		t.Fatalf("result status = %q, want %q", delegationResult.Status, StatusCancelled)
	}
	if delegationResult.WorktreePath == "" {
		t.Fatal("internal WorktreePath is empty; expected the provisioned worktree to be retained")
	}

	envelope := delegationResult.ProjectToolResult()
	if !strings.HasPrefix(envelope.WorktreePath, ".steiner/worktrees/") {
		t.Fatalf("projected worktree_path = %q for cancelled-before-dispatch result, want to start with .steiner/worktrees/", envelope.WorktreePath)
	}
	if strings.Contains(envelope.WorktreePath, repo) {
		t.Fatalf("projected worktree_path = %q, should not contain absolute project root %q", envelope.WorktreePath, repo)
	}
}

// TestSpecializedHandler_CodeFailedRetainsPath verifies that a code agent
// whose child run terminates with an error still carries the provider-visible
// worktree_path — a failed run's worktree stays on disk so the parent can
// inspect what happened.
func TestSpecializedHandler_CodeFailedRetainsPath(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	repo := setupTestRepo(t)

	runner := &mockRunner{runFunc: func(_ context.Context, _ agent.RunRequest) (agent.RunState, error) {
		return agent.RunState{
			Conversation: []agent.Message{
				{Role: agent.MessageRoleAssistant, Content: "hit an unrecoverable error"},
			},
			TurnCount:  1,
			TokenCount: 50,
			StopReason: agent.StopReasonError,
		}, nil
	}}

	deps := minimalDeps(runner)
	deps.WorkDir = repo

	raw, err := SubAgentToolDef(deps, nil).Handler(ctx, subAgentTask(AgentTypeCode, "implement a feature"))
	if err != nil {
		t.Fatalf("handler error: %v", err)
	}

	result, ok := raw.(tool.ExecutionResult)
	if !ok {
		t.Fatalf("result type = %T, want tool.ExecutionResult", raw)
	}
	delegationResult, ok := result.Value.(Result)
	if !ok {
		t.Fatalf("result.Value type = %T, want Result", result.Value)
	}

	if delegationResult.Status != StatusFailed {
		t.Fatalf("Status = %q, want %q", delegationResult.Status, StatusFailed)
	}
	if delegationResult.WorktreePath == "" {
		t.Fatal("internal WorktreePath is empty; expected the provisioned worktree to be retained on failure")
	}

	envelope := delegationResult.ProjectToolResult()
	if envelope.Status != "failed" {
		t.Fatalf("envelope status = %q, want %q", envelope.Status, "failed")
	}
	if !strings.HasPrefix(envelope.WorktreePath, ".steiner/worktrees/") {
		t.Fatalf("projected worktree_path = %q for failed result, want to start with .steiner/worktrees/", envelope.WorktreePath)
	}
	if strings.Contains(envelope.WorktreePath, repo) {
		t.Fatalf("projected worktree_path = %q, should not contain absolute project root %q", envelope.WorktreePath, repo)
	}
}

func TestSpecializedHandler_CodeWithDirtyTree(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	repo := setupTestRepo(t)

	// Create an untracked file to make the tree dirty.
	dirtyFile := filepath.Join(repo, "dirty.txt")
	if err := os.WriteFile(dirtyFile, []byte("dirty"), 0o644); err != nil {
		t.Fatalf("write dirty file: %v", err)
	}

	runner := &mockRunner{runFunc: func(_ context.Context, _ agent.RunRequest) (agent.RunState, error) {
		return successRunState(), nil
	}}

	deps := SpecializedToolDeps{
		SubAgentHandlerDeps: SubAgentHandlerDeps{
			SubAgentCfg: config.SubAgentConfig{MaxFollowUps: 100},
			Provider:    stubProvider{},
			ParentReg:   tool.NewRegistry(),
			Runner:      runner,
			Events:      noopEventSink{},
			WorkDir:     repo,
		},
		ModelResolver: nil,
	}

	def := SubAgentToolDef(deps, nil)
	raw, err := def.Handler(ctx, subAgentTask(AgentTypeCode, "implement a feature"))
	if err != nil {
		t.Fatalf("handler error: %v", err)
	}

	result := raw.(tool.ExecutionResult)
	delegationResult := result.Value.(Result)

	if len(delegationResult.Warnings) == 0 {
		t.Error("Warnings is empty; expected dirty-tree warning")
	}

	// Verify the warning mentions the dirty file.
	hasWarning := false
	for _, w := range delegationResult.Warnings {
		if strings.Contains(w, "dirty.txt") {
			hasWarning = true
			break
		}
	}
	if !hasWarning {
		t.Errorf("Warnings do not mention dirty.txt: %v", delegationResult.Warnings)
	}

	// Verify that despite the dirty tree, provisioning succeeded.
	if delegationResult.WorktreePath == "" {
		t.Error("WorktreePath is empty; worktree should still be provisioned with dirty tree")
	}
}

func TestSpecializedHandler_FatalOnProvisioningFailure(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	repo := setupTestRepo(t)
	badRepo := filepath.Join(repo, "nonexistent")

	for _, agentType := range []AgentType{AgentTypeCode, AgentTypeDocumentor} {
		t.Run(string(agentType), func(t *testing.T) {
			runCount := 0
			runner := &mockRunner{runFunc: func(_ context.Context, _ agent.RunRequest) (agent.RunState, error) {
				runCount++
				return successRunState(), nil
			}}
			deps := SpecializedToolDeps{
				SubAgentHandlerDeps: SubAgentHandlerDeps{
					Provider:  stubProvider{},
					ParentReg: tool.NewRegistry(),
					Runner:    runner,
					Events:    noopEventSink{},
					WorkDir:   badRepo,
				},
			}

			def := SubAgentToolDef(deps, nil)
			raw, err := def.Handler(ctx, subAgentTask(agentType, "implement a feature"))
			if err == nil {
				t.Fatal("expected fatal worktree provisioning error")
			}
			if !strings.Contains(err.Error(), "provision worktree") && !strings.Contains(err.Error(), "worktree provisioning") {
				t.Errorf("error %q does not mention worktree provisioning", err)
			}
			if raw != nil {
				t.Errorf("result = %#v, want nil on fatal provisioning failure", raw)
			}
			if runCount != 0 {
				t.Errorf("runner calls = %d, want 0", runCount)
			}
		})
	}
}

func TestApplyCodeWorktreeResult_MergesWarnings(t *testing.T) {
	t.Parallel()
	result := tool.ExecutionResult{Value: Result{
		Warnings: []string{"dirty worktree after failed remediation"},
	}}
	got := applyCodeWorktreeResult(result, CodeWorktree{Path: "/tmp/worktree", Branch: "delegate/test"}, []string{"parent tree was dirty"}, "/tmp")
	delegationResult, ok := got.Value.(Result)
	if !ok {
		t.Fatalf("result.Value type = %T, want Result", got.Value)
	}
	wantWarnings := []string{"parent tree was dirty", "dirty worktree after failed remediation"}
	if !slices.Equal(delegationResult.Warnings, wantWarnings) {
		t.Errorf("Warnings = %v, want %v", delegationResult.Warnings, wantWarnings)
	}
	if delegationResult.WorktreePath != "/tmp/worktree" || delegationResult.WorktreeBranch != "delegate/test" {
		t.Errorf("worktree fields = %q, %q, want %q, %q", delegationResult.WorktreePath, delegationResult.WorktreeBranch, "/tmp/worktree", "delegate/test")
	}
}

func TestSpecializedHandler_NonCodeAgentsNoWorktreeFields(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	runner := &mockRunner{runFunc: func(_ context.Context, _ agent.RunRequest) (agent.RunState, error) {
		return successRunState(), nil
	}}

	for _, agentType := range []AgentType{AgentTypeExplore, AgentTypeResearch, AgentTypeEvaluate, AgentTypeSanityCheck, AgentTypeReview} {
		agentType := agentType
		t.Run(string(agentType), func(t *testing.T) {
			deps := SpecializedToolDeps{
				SubAgentHandlerDeps: SubAgentHandlerDeps{
					SubAgentCfg: config.SubAgentConfig{MaxFollowUps: 100},
					Provider:    stubProvider{},
					ParentReg:   tool.NewRegistry(),
					Runner:      runner,
					Events:      noopEventSink{},
					WorkDir:     "/tmp/work",
				},
				ModelResolver: nil,
			}

			def := SubAgentToolDef(deps, nil)
			raw, err := def.Handler(ctx, subAgentTask(agentType, "test task"))
			if err != nil {
				t.Fatalf("handler error: %v", err)
			}

			result := raw.(tool.ExecutionResult)
			delegationResult := result.Value.(Result)

			if delegationResult.WorktreePath != "" {
				t.Errorf("WorktreePath = %q, want empty for non-code agent", delegationResult.WorktreePath)
			}
			if delegationResult.WorktreeBranch != "" {
				t.Errorf("WorktreeBranch = %q, want empty for non-code agent", delegationResult.WorktreeBranch)
			}
			if len(delegationResult.Warnings) != 0 {
				t.Errorf("Warnings = %v, want empty for non-code agent", delegationResult.Warnings)
			}
		})
	}
}
func TestSpecializedHandler_ParentCallIDFromContext(t *testing.T) {
	t.Parallel()
	sink := &collectingSink{}
	deps := minimalDeps(&mockRunner{runFunc: func(_ context.Context, _ agent.RunRequest) (agent.RunState, error) {
		return successRunState(), nil
	}})
	deps.Events = sink
	ctx := context.WithValue(context.Background(), tool.ExecutionCallIDKey{}, "call_ABC")

	if _, err := SubAgentToolDef(deps, nil).Handler(ctx, subAgentTask(AgentTypeExplore, "inspect")); err != nil {
		t.Fatalf("handler error: %v", err)
	}
	if len(sink.events) == 0 {
		t.Fatal("handler emitted no events")
	}
	var started evt.DelegationStartedEvent
	found := false
	for _, event := range sink.events {
		if candidate, ok := event.Payload.(evt.DelegationStartedEvent); ok {
			started = candidate
			found = true
			break
		}
	}
	if !found {
		t.Fatalf("events contain no DelegationStartedEvent: %v", sink.events)
	}
	if started.CallID != "call_ABC" {
		t.Errorf("started CallID = %q, want call_ABC", started.CallID)
	}
}

func TestVisionHandler_ParentCallIDFromContext(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	imgPath := filepath.Join(dir, "test.png")
	if err := os.WriteFile(imgPath, []byte("fake-png-content"), 0o600); err != nil {
		t.Fatalf("write temp image: %v", err)
	}
	store := agent.NewImageStore(dir)
	ref := store.Register(imgPath, "image/png", 100, 200, 15)
	sink := &collectingSink{}
	deps := minimalDeps(&mockRunner{runFunc: func(_ context.Context, _ agent.RunRequest) (agent.RunState, error) {
		return successRunState(), nil
	}})
	deps.Events = sink
	deps.ImageStore = store
	ctx := context.WithValue(context.Background(), tool.ExecutionCallIDKey{}, "call_VISION")

	if _, err := SubAgentToolDef(deps, nil).Handler(ctx, subAgentTaskWithImageID("describe", ref.ID)); err != nil {
		t.Fatalf("handler error: %v", err)
	}
	if len(sink.events) == 0 {
		t.Fatal("handler emitted no events")
	}
	var started evt.DelegationStartedEvent
	found := false
	for _, event := range sink.events {
		if candidate, ok := event.Payload.(evt.DelegationStartedEvent); ok {
			started = candidate
			found = true
			break
		}
	}
	if !found {
		t.Fatalf("events contain no DelegationStartedEvent: %v", sink.events)
	}
	if started.CallID != "call_VISION" {
		t.Errorf("started CallID = %q, want call_VISION", started.CallID)
	}
}

func TestSpecializedHandler_RegisterFailureClosesTraceWriter(t *testing.T) {
	controller := NewActiveController()
	const agentID = "duplicate-trace"
	if _, err := registerChild(controller, agentID, context.Background(), AgentTypeExplore, CodeWorktree{}); err != nil {
		t.Fatalf("pre-register agent: %v", err)
	}
	deps := minimalDeps(&mockRunner{runFunc: func(_ context.Context, _ agent.RunRequest) (agent.RunState, error) {
		t.Fatal("runner called after duplicate registration")
		return agent.RunState{}, nil
	}})
	deps.ActiveController = controller
	deps.WorkDir = t.TempDir()
	sup := NewSupervisor(SupervisorOptions{MaxParallel: 1, Controller: controller})
	deps.Supervisor = sup

	ctx := agent.WithDelegationAgentID(context.Background(), agentID)
	_, err := newSpecializedHandler(AgentTypeExplore, deps)(ctx, validStructuredTask("duplicate"))
	if !errors.Is(err, ErrAgentAlreadyActive) {
		t.Fatalf("handler error = %v, want ErrAgentAlreadyActive", err)
	}
	if w := sup.traceStore().take(agentID); w != nil {
		w.close()
		t.Fatal("trace writer still registered after register failure; file handle leaked")
	}
}

func TestCheckCodeWorktreeFeasible(t *testing.T) {
	unborn := t.TempDir()
	runCmd(t, unborn, "git", "init")
	tests := []struct {
		name    string
		dir     func(t *testing.T) string
		wantErr error
	}{
		{"committed repo", setupTestRepo, nil},
		{"not a repository", func(t *testing.T) string { return t.TempDir() }, ErrWorktreeProvisioning},
		{"unborn HEAD", func(*testing.T) string { return unborn }, ErrCodeWorktreeRequiresCommit},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := checkCodeWorktreeFeasibleHost(context.Background(), tt.dir(t), HostGitOptions{})
			if tt.wantErr == nil {
				if err != nil {
					t.Fatalf("checkCodeWorktreeFeasibleHost: %v", err)
				}
				return
			}
			if !errors.Is(err, tt.wantErr) {
				t.Fatalf("error = %v, want %v", err, tt.wantErr)
			}
		})
	}
}

func TestDefaultSpecializedSupervisorPublishesAcceptedBeforeLifecycle(t *testing.T) {
	deps := minimalDeps(&mockRunner{runFunc: func(context.Context, agent.RunRequest) (agent.RunState, error) {
		return successRunState(), nil
	}})
	events := &recordingEventSink{}
	deps.Events = events

	if _, err := SubAgentToolDef(deps, nil).Handler(context.Background(), subAgentTask(AgentTypeExplore, "inspect")); err != nil {
		t.Fatalf("handler error: %v", err)
	}

	var lifecycle []string
	for _, event := range events.Events() {
		switch event.Type {
		case evt.EventTypeDelegationAccepted, evt.EventTypeDelegationStarted, evt.EventTypeDelegationComplete:
			lifecycle = append(lifecycle, event.Type)
		}
	}
	want := []string{evt.EventTypeDelegationAccepted, evt.EventTypeDelegationStarted, evt.EventTypeDelegationComplete}
	if !slices.Equal(lifecycle, want) {
		t.Fatalf("lifecycle events = %v, want %v", lifecycle, want)
	}
}

func TestSpecializedHandler_FeasibilityFailureIsSynchronous(t *testing.T) {
	for _, agentType := range []AgentType{AgentTypeCode, AgentTypeDocumentor} {
		t.Run(string(agentType), func(t *testing.T) {
			deps := minimalDeps(&mockRunner{runFunc: func(_ context.Context, _ agent.RunRequest) (agent.RunState, error) {
				t.Fatal("runner called after a worktree feasibility failure")
				return agent.RunState{}, nil
			}})
			deps.WorkDir = t.TempDir()
			events := &recordingEventSink{}
			deps.Events = events
			sup := NewSupervisor(SupervisorOptions{MaxParallel: 1})
			deps.Supervisor = sup

			_, err := newSpecializedHandler(agentType, deps)(context.Background(), validStructuredTask("feasibility"))
			if !errors.Is(err, ErrWorktreeProvisioning) {
				t.Fatalf("handler error = %v, want ErrWorktreeProvisioning", err)
			}
			if sup.HasPending() {
				t.Fatal("feasibility failure must not enqueue a child")
			}
			if got := len(events.Events()); got != 1 {
				t.Fatalf("events = %d, want the single delegation_failed", got)
			}
		})
	}
}

// contextFromTestInput returns a valid structured task whose assembled text
// ends with a Checks section, so placement after the brief is observable.
func contextFromTestInput() map[string]any {
	return map[string]any{
		"objective":        "locate the parser",
		"context":          "the parser moved",
		"deliverable":      "paths",
		"constraints":      []any{"read only"},
		"success_criteria": []any{"paths found"},
		"checks":           []any{"go test ./..."},
	}
}

// contextFromTestTask is the task text contextFromTestInput renders to.
func contextFromTestTask(t *testing.T) string {
	t.Helper()
	brief, err := parseStructuredBrief("sub_agent", contextFromTestInput())
	if err != nil {
		t.Fatalf("parseStructuredBrief: %v", err)
	}
	return assembleTaskContent(brief)
}

func TestSpecializedHandler_ContextFromPlacement(t *testing.T) {
	t.Run("omitted keeps the task byte-identical", func(t *testing.T) {
		var captured agent.RunRequest
		deps := minimalDeps(&mockRunner{runFunc: func(_ context.Context, req agent.RunRequest) (agent.RunState, error) {
			captured = req
			return successRunState(), nil
		}})
		if _, err := newSpecializedHandler(AgentTypeExplore, deps)(context.Background(), contextFromTestInput()); err != nil {
			t.Fatalf("handler error: %v", err)
		}
		if got := captured.Prompt.Conversation[0].Content; got != contextFromTestTask(t) {
			t.Fatalf("task content =\n%q\nwant\n%q", got, contextFromTestTask(t))
		}
	})

	t.Run("referenced result appended after checks", func(t *testing.T) {
		s := NewSupervisor(SupervisorOptions{MaxParallel: 1})
		scope := newOutputScope(s)
		record := completeRecord("child-1", "explore", "found it")
		putOutputRecord(t, s, scope, record)
		var captured agent.RunRequest
		deps := minimalDeps(&mockRunner{runFunc: func(_ context.Context, req agent.RunRequest) (agent.RunState, error) {
			captured = req
			return successRunState(), nil
		}})
		deps.Supervisor = s
		deps.GroupScope = scope
		input := contextFromTestInput()
		input["context_from"] = []any{"child-1"}
		res, err := newSpecializedHandler(AgentTypeExplore, deps)(batchCtx(testBatchID(9)), input)
		if err != nil {
			t.Fatalf("handler error: %v", err)
		}
		want := contextFromTestTask(t) + "\n\n" + inheritedSection(renderInheritedBlocks([]agent.SubAgentOutput{record}))
		if got := captured.Prompt.Conversation[0].Content; got != want {
			t.Fatalf("task content =\n%q\nwant\n%q", got, want)
		}
		execution, ok := res.(tool.ExecutionResult)
		if !ok {
			t.Fatalf("result type = %T, want tool.ExecutionResult", res)
		}
		delegated, ok := execution.Value.(Result)
		if !ok {
			t.Fatalf("result value = %#v, want delegation.Result", execution.Value)
		}
		recorded, ok := recordFor(t, s, scope, delegated.AgentID)
		if !ok || len(recorded.Runs) != 1 {
			t.Fatalf("initial run record = %+v, %v; want one started run", recorded, ok)
		}
		if run := recorded.Runs[0]; run.Message != "" || !reflect.DeepEqual(run.ContextFrom, []string{"child-1"}) {
			t.Fatalf("initial run = %+v, want no message and the validated references", run)
		}
	})
}

func TestSpecializedHandler_ContextFromFailureSkipsDispatch(t *testing.T) {
	deps := minimalDeps(&mockRunner{runFunc: func(_ context.Context, _ agent.RunRequest) (agent.RunState, error) {
		t.Fatal("runner called after a context_from rejection")
		return agent.RunState{}, nil
	}})
	deps.WorkDir = t.TempDir()
	s := NewSupervisor(SupervisorOptions{MaxParallel: 1})
	deps.Supervisor = s
	deps.GroupScope = newOutputScope(s)
	input := contextFromTestInput()
	input["context_from"] = []any{"child-9"}

	_, err := newSpecializedHandler(AgentTypeCode, deps)(batchCtx(testBatchID(9)), input)
	if err == nil || !strings.Contains(err.Error(), "sub_agent: context_from rejected, nothing was dispatched:") {
		t.Fatalf("handler error = %v, want a context_from rejection", err)
	}
	if !tool.IsModelGuidance(err) {
		t.Fatal("context_from rejection is not model guidance")
	}
	if _, statErr := os.Stat(filepath.Join(deps.WorkDir, ".steiner", "worktrees")); !os.IsNotExist(statErr) {
		t.Fatalf("worktree directory status = %v, want it absent", statErr)
	}
	if s.HasPending() {
		t.Fatal("context_from rejection enqueued a child")
	}
}

func TestSpecializedHandler_ContextFromRejectsSameBatchBlockingResult(t *testing.T) {
	s := NewSupervisor(SupervisorOptions{MaxParallel: 1})
	scope := newOutputScope(s)
	runs := 0
	deps := minimalDeps(&mockRunner{runFunc: func(_ context.Context, _ agent.RunRequest) (agent.RunState, error) {
		runs++
		return successRunState(), nil
	}})
	deps.Supervisor = s
	deps.GroupScope = scope
	handler := newSpecializedHandler(AgentTypeExplore, deps)
	ctx := agent.WithDelegationAgentID(batchCtx(testBatchID(9)), "child-1")

	first, err := handler(ctx, contextFromTestInput())
	if err != nil {
		t.Fatalf("first handler error: %v", err)
	}
	result, ok := first.(tool.ExecutionResult)
	if !ok {
		t.Fatalf("first result type = %T, want tool.ExecutionResult", first)
	}
	if dr, ok := result.Value.(Result); !ok || dr.AgentID != "child-1" {
		t.Fatalf("first result value = %#v, want agent child-1", result.Value)
	}

	input := contextFromTestInput()
	input["context_from"] = []any{"child-1"}
	_, err = handler(ctx, input)
	want := "sub_agent: context_from rejected, nothing was dispatched:\n" +
		"child-1 finished in this same response; reference it in a later one\n" +
		"no eligible results"
	if err == nil || err.Error() != want {
		t.Fatalf("second handler error = %v, want %q", err, want)
	}
	if runs != 1 {
		t.Fatalf("runner calls = %d, want 1", runs)
	}
}

// TestSpecializedHandler_ContextFromDeliveredBlockingResultUsableInLaterBatch
// exercises the real blocking SpawnAndWait path: the first call produces and
// delivers a result, and a later tool batch can reference it.
func TestSpecializedHandler_ContextFromDeliveredBlockingResultUsableInLaterBatch(t *testing.T) {
	t.Parallel()
	s := NewSupervisor(SupervisorOptions{MaxParallel: 1})
	scope := newOutputScope(s)
	var captured []agent.RunRequest
	deps := minimalDeps(&mockRunner{runFunc: func(_ context.Context, req agent.RunRequest) (agent.RunState, error) {
		captured = append(captured, req)
		return successRunState(), nil
	}})
	deps.Supervisor = s
	deps.GroupScope = scope
	handler := newSpecializedHandler(AgentTypeExplore, deps)

	first, err := handler(batchCtx(testBatchID(9)), contextFromTestInput())
	if err != nil {
		t.Fatalf("first handler error: %v", err)
	}
	firstResult, ok := first.(tool.ExecutionResult)
	if !ok {
		t.Fatalf("first result type = %T, want tool.ExecutionResult", first)
	}
	delegationResult, ok := firstResult.Value.(Result)
	if !ok || delegationResult.AgentID == "" {
		t.Fatalf("first result value = %#v, want a result with an agent ID", firstResult.Value)
	}
	record, ok := recordFor(t, s, scope, delegationResult.AgentID)
	if !ok || record.Status != string(StatusComplete) || record.Output == "" {
		t.Fatalf("delivered record = %+v, %v; want a complete record with output", record, ok)
	}

	input := contextFromTestInput()
	input["context_from"] = []any{delegationResult.AgentID}
	if _, err := handler(batchCtx(testBatchID(10)), input); err != nil {
		t.Fatalf("second handler error: %v", err)
	}
	if len(captured) != 2 {
		t.Fatalf("runner calls = %d, want 2", len(captured))
	}
	want := contextFromTestTask(t) + "\n\n" + inheritedSection(renderInheritedBlocks([]agent.SubAgentOutput{record}))
	if got := captured[1].Prompt.Conversation[0].Content; got != want {
		t.Fatalf("second task content =\n%q\nwant\n%q", got, want)
	}
}

func TestSpecializedHandler_WorktreeChildReceivesInheritedContext(t *testing.T) {
	t.Parallel()
	for _, agentType := range []AgentType{AgentTypeCode, AgentTypeDocumentor} {
		t.Run(string(agentType), func(t *testing.T) {
			repo := setupTestRepo(t)
			s := NewSupervisor(SupervisorOptions{MaxParallel: 1})
			scope := newOutputScope(s)
			record := completeRecord("child-2", "explore", "worktree guidance")
			putOutputRecord(t, s, scope, record)

			var captured agent.RunRequest
			runs := 0
			deps := minimalDeps(&mockRunner{runFunc: func(_ context.Context, req agent.RunRequest) (agent.RunState, error) {
				if runs == 0 {
					captured = req
				}
				runs++
				return successRunState(), nil
			}})
			deps.WorkDir = repo
			deps.Supervisor = s
			deps.GroupScope = scope
			input := contextFromTestInput()
			input["context_from"] = []any{"child-2"}
			if _, err := newSpecializedHandler(agentType, deps)(batchCtx(testBatchID(9)), input); err != nil {
				t.Fatalf("handler error: %v", err)
			}
			if captured.Prompt.ProjectRoot == repo || captured.Prompt.ProjectRoot == "" {
				t.Fatalf("child ProjectRoot = %q, want a provisioned worktree path", captured.Prompt.ProjectRoot)
			}
			want := contextFromTestTask(t) + "\n\n" + inheritedSection(renderInheritedBlocks([]agent.SubAgentOutput{record}))
			if got := captured.Prompt.Conversation[0].Content; got != want {
				t.Fatalf("worktree child task content =\n%q\nwant\n%q", got, want)
			}
		})
	}
}

func TestSpecializedHandler_WorktreeChildContextFromFailureCreatesNoWorktree(t *testing.T) {
	t.Parallel()
	repo := setupTestRepo(t)
	s := NewSupervisor(SupervisorOptions{MaxParallel: 1})
	scope := newOutputScope(s)
	deps := minimalDeps(&mockRunner{runFunc: func(_ context.Context, _ agent.RunRequest) (agent.RunState, error) {
		t.Fatal("runner called after a context_from rejection")
		return agent.RunState{}, nil
	}})
	deps.WorkDir = repo
	deps.Supervisor = s
	deps.GroupScope = scope
	input := contextFromTestInput()
	input["context_from"] = []any{"child-9"}

	_, err := newSpecializedHandler(AgentTypeCode, deps)(batchCtx(testBatchID(9)), input)
	if err == nil || !strings.Contains(err.Error(), "sub_agent: context_from rejected, nothing was dispatched:") {
		t.Fatalf("handler error = %v, want a context_from rejection", err)
	}
	if _, statErr := os.Stat(filepath.Join(repo, ".steiner", "worktrees")); !os.IsNotExist(statErr) {
		t.Fatalf("worktree directory status = %v, want it absent", statErr)
	}
	if s.HasPending() {
		t.Fatal("context_from rejection enqueued a child")
	}
}

func TestSpecializedHandler_WorktreeFromAssignsBorrowedContract(t *testing.T) {
	t.Parallel()
	repo := setupTestRepo(t)
	wt := plantWorktree(t, repo, "src")
	runner := &mockRunner{runFunc: func(_ context.Context, _ agent.RunRequest) (agent.RunState, error) {
		return successRunState(), nil
	}}
	deps := minimalDeps(runner)
	store := NewSessionStore()
	store.Save(newBorrowTestSession(AgentTypeCode, &RemediationConfig{WorktreePath: wt.Path, ExpectedBranch: wt.Branch}))
	s := NewSupervisor(SupervisorOptions{MaxParallel: 4})
	scope := openTestScope(t, s)
	seedOwnedFollowUpOutput(t, s, scope, "src")
	deps.WorkDir = repo
	deps.SessionStore = store
	deps.Supervisor = s
	deps.GroupScope = scope

	input := subAgentTask(AgentTypeExplore, "inspect the borrowed tree")
	input["worktree_from"] = "  src \t"
	raw, err := SubAgentToolDef(deps, nil).Handler(batchCtx(testBatchID(1)), input)
	if err != nil {
		t.Fatalf("handler error: %v", err)
	}
	result, ok := raw.(tool.ExecutionResult)
	if !ok {
		t.Fatalf("result type = %T, want tool.ExecutionResult", raw)
	}
	delegated, ok := result.Value.(Result)
	if !ok {
		t.Fatalf("result value = %T, want delegation.Result", result.Value)
	}
	session, ok := store.Get(delegated.AgentID)
	if !ok {
		t.Fatalf("child session %q not saved", delegated.AgentID)
	}
	want := &BorrowedWorktree{SourceAgentID: "src", Path: canonicalWorktreePath(wt.Path), Branch: wt.Branch}
	if !reflect.DeepEqual(session.Spec.WorktreeFrom, want) {
		t.Fatalf("Spec.WorktreeFrom = %+v, want %+v", session.Spec.WorktreeFrom, want)
	}
}

func TestSpecializedHandler_WorktreeFromRequiresExplicitInput(t *testing.T) {
	t.Parallel()
	repo := setupTestRepo(t)
	wt := plantWorktree(t, repo, "src")
	runner := &mockRunner{runFunc: func(_ context.Context, _ agent.RunRequest) (agent.RunState, error) {
		return successRunState(), nil
	}}
	deps := minimalDeps(runner)
	store := NewSessionStore()
	store.Save(newBorrowTestSession(AgentTypeCode, &RemediationConfig{WorktreePath: wt.Path, ExpectedBranch: wt.Branch}))
	s := NewSupervisor(SupervisorOptions{MaxParallel: 4})
	scope := openTestScope(t, s)
	seedFollowUpOutput(t, s, scope, agent.SubAgentOutput{
		AgentID: "src", AgentType: string(AgentTypeCode), Status: string(StatusComplete), BatchID: testBatchID(1), Output: "source result", Origin: s.origin,
	})
	deps.WorkDir = repo
	deps.SessionStore = store
	deps.Supervisor = s
	deps.GroupScope = scope

	input := subAgentTask(AgentTypeExplore, "inspect without borrowing")
	input["context_from"] = []any{"src"}
	raw, err := SubAgentToolDef(deps, nil).Handler(batchCtx(testBatchID(2)), input)
	if err != nil {
		t.Fatalf("handler error: %v", err)
	}
	delegated := raw.(tool.ExecutionResult).Value.(Result)
	session, ok := store.Get(delegated.AgentID)
	if !ok {
		t.Fatalf("child session %q not saved", delegated.AgentID)
	}
	if session.Spec.WorktreeFrom != nil {
		t.Fatalf("Spec.WorktreeFrom = %+v, want nil without explicit worktree_from", session.Spec.WorktreeFrom)
	}
}

func TestSpecializedHandler_WorktreeFromRejectionsSkipDispatch(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		prepare func(t *testing.T, deps *SpecializedToolDeps, input map[string]any) context.Context
		wantErr string
	}{
		{
			name: "invalid source",
			prepare: func(t *testing.T, deps *SpecializedToolDeps, input map[string]any) context.Context {
				s := NewSupervisor(SupervisorOptions{MaxParallel: 4})
				deps.Supervisor = s
				deps.GroupScope = openTestScope(t, s)
				deps.SessionStore = NewSessionStore()
				input["worktree_from"] = "ghost"
				return context.Background()
			},
			wantErr: "not an agent in this conversation",
		},
		{
			name: "plan mode precedence",
			prepare: func(_ *testing.T, _ *SpecializedToolDeps, input map[string]any) context.Context {
				input["type"] = string(AgentTypeCode)
				input["worktree_from"] = "ghost"
				return context.WithValue(context.Background(), tool.ExecutionModeKey{}, config.ExecutionModePlan)
			},
			wantErr: "plan mode is active",
		},
		{
			name: "group scope precedence",
			prepare: func(_ *testing.T, _ *SpecializedToolDeps, input map[string]any) context.Context {
				input["group"] = "g"
				input["worktree_from"] = "ghost"
				return context.Background()
			},
			wantErr: `group "g" rejected`,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var runCalled atomic.Bool
			runner := &mockRunner{runFunc: func(context.Context, agent.RunRequest) (agent.RunState, error) {
				runCalled.Store(true)
				return successRunState(), nil
			}}
			deps := minimalDeps(runner)
			input := subAgentTask(AgentTypeExplore, "inspect")
			ctx := tt.prepare(t, &deps, input)
			if _, err := SubAgentToolDef(deps, nil).Handler(ctx, input); err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Fatalf("handler error = %v, want substring %q", err, tt.wantErr)
			} else if deps.Supervisor != nil && deps.Supervisor.HasPending() {
				t.Fatal("rejected worktree_from enqueued a child")
			}
			if runCalled.Load() {
				t.Fatal("runner called after worktree_from rejection")
			}
			if deps.SessionStore != nil && deps.SessionStore.Count() != 0 {
				t.Fatalf("session store count = %d, want 0 after rejection", deps.SessionStore.Count())
			}
		})
	}
}

func TestSpecializedHandler_WorktreeFromInvalidTypeSkipsProvisioning(t *testing.T) {
	t.Parallel()
	repo := setupTestRepo(t)
	wt := plantWorktree(t, repo, "src")
	before, err := ListCodeWorktrees(context.Background(), repo)
	if err != nil {
		t.Fatalf("list worktrees before: %v", err)
	}
	var runCalled atomic.Bool
	runner := &mockRunner{runFunc: func(context.Context, agent.RunRequest) (agent.RunState, error) {
		runCalled.Store(true)
		return successRunState(), nil
	}}
	deps := minimalDeps(runner)
	store := NewSessionStore()
	store.Save(newBorrowTestSession(AgentTypeCode, &RemediationConfig{WorktreePath: wt.Path, ExpectedBranch: wt.Branch}))
	s := NewSupervisor(SupervisorOptions{MaxParallel: 4})
	scope := openTestScope(t, s)
	seedOwnedFollowUpOutput(t, s, scope, "src")
	deps.WorkDir = repo
	deps.SessionStore = store
	deps.Supervisor = s
	deps.GroupScope = scope

	input := subAgentTask(AgentTypeCode, "implement with the borrowed tree")
	input["worktree_from"] = "src"
	_, err = SubAgentToolDef(deps, nil).Handler(batchCtx(testBatchID(1)), input)
	if err == nil || !strings.Contains(err.Error(), "worktree_from is not supported for the code sub-agent") {
		t.Fatalf("handler error = %v, want unsupported borrower rejection", err)
	}
	if !tool.IsModelGuidance(err) {
		t.Error("unsupported borrower rejection is not model guidance")
	}
	if runCalled.Load() {
		t.Fatal("runner called after unsupported worktree_from")
	}
	after, err := ListCodeWorktrees(context.Background(), repo)
	if err != nil {
		t.Fatalf("list worktrees after: %v", err)
	}
	if len(after) != len(before) {
		t.Fatalf("worktree count changed from %d to %d after rejected borrow", len(before), len(after))
	}
	if store.Count() != 1 {
		t.Fatalf("session store count = %d, want only the source session", store.Count())
	}
}

func TestVisionHandler_WorktreeFromRejected(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		value   any
		wantErr []string
	}{
		{
			name:  "source ID",
			value: "child-1",
			wantErr: []string{
				"vision: worktree_from is not supported for the vision sub-agent",
				"explore, evaluate, review, sanity_check",
			},
		},
		{
			name:    "number",
			value:   42,
			wantErr: []string{"vision: worktree_from must be a sub-agent ID string"},
		},
		{
			name:    "empty string",
			value:   "   ",
			wantErr: []string{"vision: worktree_from must be a sub-agent ID string"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var runCalled atomic.Bool
			runner := &mockRunner{runFunc: func(context.Context, agent.RunRequest) (agent.RunState, error) {
				runCalled.Store(true)
				return successRunState(), nil
			}}
			input := subAgentTaskWithImageID("describe", "img-1")
			input["worktree_from"] = tt.value
			_, err := SubAgentToolDef(minimalDeps(runner), nil).Handler(context.Background(), input)
			if err == nil {
				t.Fatal("expected vision worktree_from rejection, got nil")
			}
			if !tool.IsModelGuidance(err) {
				t.Error("vision worktree_from error is not model guidance")
			}
			for _, want := range tt.wantErr {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("error %q missing %q", err.Error(), want)
				}
			}
			if runCalled.Load() {
				t.Fatal("runner called after vision worktree_from rejection")
			}
		})
	}
}
