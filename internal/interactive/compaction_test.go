package interactive

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"testing"
	"time"

	"github.com/luispabon/steiner/internal/agent"
	"github.com/luispabon/steiner/internal/config"
	"github.com/luispabon/steiner/internal/output"
	"github.com/luispabon/steiner/internal/prompt"
	"github.com/luispabon/steiner/internal/provider"
	"github.com/luispabon/steiner/internal/session"
)

func TestRunManualCompactionEmitsLifecycleAndClearsControllerOnSuccess(t *testing.T) {
	var events []output.Event
	s := mustCompactionSession(t, Dependencies{BaseEvents: output.SinkFunc(func(event output.Event) { events = append(events, event) })})
	ctrl := s.ActiveRunController()
	result, _, _, err := s.runManualCompaction(context.Background(), "test-model", func(context.Context) ([]agent.Message, bool, bool, error) {
		s.events.Emit(output.NewAssistantChunkEventWithSource(1, "chunk", output.ChunkSourceAssistant))
		return []agent.Message{{Role: agent.MessageRoleAssistant, Content: "summary"}}, false, true, nil
	})
	if err != nil || len(result) != 1 {
		t.Fatalf("runManualCompaction() = %#v, %v", result, err)
	}
	if ctrl.HasCancel() {
		t.Fatal("run controller was not cleared")
	}
	if got, want := eventTypes(events), []string{output.EventTypeRunStarted, output.EventTypeContextDiagnostics, output.EventTypeAssistantChunk, output.EventTypeRunFinished}; !reflect.DeepEqual(got, want) {
		t.Fatalf("event types = %v, want %v", got, want)
	}
	started := events[0].Payload.(output.RunStartedEvent)
	if started.Mode != "interactive" || started.Model != "test-model" {
		t.Fatalf("run started = %+v", started)
	}
	finished := events[len(events)-1].Payload.(output.RunFinishedEvent)
	if finished.Reason != "complete" || finished.Error != "" {
		t.Fatalf("run finished = %+v", finished)
	}
}

func TestRunManualCompactionRetainsSteerQueuedWhileActive(t *testing.T) {
	s := mustCompactionSession(t, Dependencies{})
	ctrl := s.ActiveRunController()
	started := make(chan struct{})
	release := make(chan struct{})
	want := agent.SteerMessage{Text: "queued during compaction", Images: []agent.ImageBlock{{MediaType: "image/png", Data: "abc"}}}

	done := make(chan struct{})
	go func() {
		defer close(done)
		_, _, _, _ = s.runManualCompaction(context.Background(), "test-model", func(ctx context.Context) ([]agent.Message, bool, bool, error) {
			close(started)
			select {
			case <-release:
				return []agent.Message{{Role: agent.MessageRoleAssistant, Content: "summary"}}, false, true, nil
			case <-ctx.Done():
				return nil, false, false, ctx.Err()
			}
		})
	}()

	<-started
	ctrl.SteerQueue().Add(want)
	close(release)
	<-done

	if ctrl.HasCancel() {
		t.Fatal("run controller was not released")
	}
	got := ctrl.SteerQueue().Snapshot()
	if !reflect.DeepEqual(got, []agent.SteerMessage{want}) {
		t.Fatalf("queued steers = %+v, want %+v", got, []agent.SteerMessage{want})
	}
}

func TestRunManualCompactionEmitsRunFinishedAndClearsControllerOnError(t *testing.T) {
	var events []output.Event
	s := mustCompactionSession(t, Dependencies{BaseEvents: output.SinkFunc(func(event output.Event) { events = append(events, event) })})
	ctrl := s.ActiveRunController()
	want := agent.SteerMessage{Text: "queued before compaction error"}
	_, _, _, err := s.runManualCompaction(context.Background(), "test-model", func(context.Context) ([]agent.Message, bool, bool, error) {
		ctrl.SteerQueue().Add(want)
		return nil, false, false, errors.New("boom")
	})
	if err == nil || err.Error() != "boom" {
		t.Fatalf("error = %v, want boom", err)
	}
	if ctrl.HasCancel() {
		t.Fatal("run controller was not cleared")
	}
	if got := ctrl.SteerQueue().Snapshot(); !reflect.DeepEqual(got, []agent.SteerMessage{want}) {
		t.Fatalf("queued steers = %+v, want %+v", got, []agent.SteerMessage{want})
	}
	finished := events[len(events)-1].Payload.(output.RunFinishedEvent)
	if finished.Reason != "error" || finished.Error != "boom" {
		t.Fatalf("run finished = %+v", finished)
	}
}

func TestRunManualCompactionCancelsAndClearsController(t *testing.T) {
	s := mustCompactionSession(t, Dependencies{})
	ctrl := s.ActiveRunController()
	started := make(chan struct{})
	want := agent.SteerMessage{Text: "queued before compaction cancellation"}
	go func() { <-started; ctrl.Interrupt() }()
	_, _, _, err := s.runManualCompaction(context.Background(), "test-model", func(ctx context.Context) ([]agent.Message, bool, bool, error) {
		close(started)
		ctrl.SteerQueue().Add(want)
		<-ctx.Done()
		return nil, false, false, ctx.Err()
	})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("error = %v, want context.Canceled", err)
	}
	if ctrl.HasCancel() {
		t.Fatal("run controller was not cleared")
	}
	if got := ctrl.SteerQueue().Snapshot(); !reflect.DeepEqual(got, []agent.SteerMessage{want}) {
		t.Fatalf("queued steers = %+v, want %+v", got, []agent.SteerMessage{want})
	}
}

// TestRunManualCompactionEmitsSkippedBeforeRunFinishedWhenNotApplied proves a
// manual compaction that applies no stage, fails, or is cancelled emits one
// skipped compaction diagnostic before RunFinished, clearing the compacting state
// the run started with.
func TestRunManualCompactionEmitsSkippedBeforeRunFinishedWhenNotApplied(t *testing.T) {
	tests := []struct {
		name       string
		run        func(ctx context.Context, ctrl *ActiveRunController) ([]agent.Message, bool, bool, error)
		wantReason string
	}{
		{
			name: "not applied without error",
			run: func(context.Context, *ActiveRunController) ([]agent.Message, bool, bool, error) {
				return nil, false, false, nil
			},
			wantReason: "complete",
		},
		{
			name: "error",
			run: func(context.Context, *ActiveRunController) ([]agent.Message, bool, bool, error) {
				return nil, false, false, errors.New("boom")
			},
			wantReason: "error",
		},
		{
			name: "cancelled",
			run: func(ctx context.Context, ctrl *ActiveRunController) ([]agent.Message, bool, bool, error) {
				ctrl.Interrupt()
				<-ctx.Done()
				return nil, false, false, ctx.Err()
			},
			wantReason: "cancelled",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var events []output.Event
			s := mustCompactionSession(t, Dependencies{BaseEvents: output.SinkFunc(func(event output.Event) { events = append(events, event) })})
			_, _, applied, _ := s.runManualCompaction(context.Background(), "test-model", func(ctx context.Context) ([]agent.Message, bool, bool, error) {
				return tt.run(ctx, s.ActiveRunController())
			})
			if applied {
				t.Fatal("applied = true, want false")
			}
			want := []string{output.EventTypeRunStarted, output.EventTypeContextDiagnostics, output.EventTypeContextDiagnostics, output.EventTypeRunFinished}
			if got := eventTypes(events); !reflect.DeepEqual(got, want) {
				t.Fatalf("event types = %v, want %v", got, want)
			}
			if got := output.ContextDiagnosticSeverity(events[2].Payload); got != "skipped" {
				t.Fatalf("severity before RunFinished = %q, want skipped", got)
			}
			finished := events[len(events)-1].Payload.(output.RunFinishedEvent)
			if finished.Reason != tt.wantReason {
				t.Fatalf("run finished reason = %q, want %q", finished.Reason, tt.wantReason)
			}
		})
	}
}

func TestManualCompactionSkipsSingleTurnConversation(t *testing.T) {
	var events []output.Event
	s := mustCompactionSession(t, Dependencies{BaseEvents: output.SinkFunc(func(event output.Event) { events = append(events, event) })})
	s.SetConversation([]agent.Message{{Role: agent.MessageRoleUser, Content: "request"}, {Role: agent.MessageRoleAssistant, Content: "answer"}})
	compactAndWait(t, s, "")
	var reports int
	for _, event := range events {
		switch event.Type {
		case output.EventTypeContextReport:
			reports++
		case output.EventTypeConversationState:
		default:
			t.Fatalf("unexpected event %#v", event)
		}
	}
	if reports != 1 {
		t.Fatalf("events = %#v, want one context report", events)
	}
}

func TestManualCompactionHasSourceUsesAssistantCycles(t *testing.T) {
	assistantToolCycle := []agent.Message{
		{Role: agent.MessageRoleAssistant, ToolCalls: []agent.ToolCall{{ID: "call_1", Name: "read"}}},
		{Role: agent.MessageRoleTool, ToolCallID: "call_1"},
	}
	tests := []struct {
		name       string
		messages   []agent.Message
		wantSource bool
	}{
		{name: "empty", wantSource: false},
		{name: "lone user", messages: []agent.Message{{Role: agent.MessageRoleUser}}, wantSource: false},
		{name: "user and assistant", messages: []agent.Message{{Role: agent.MessageRoleUser}, {Role: agent.MessageRoleAssistant}}, wantSource: false},
		{name: "user and tool", messages: []agent.Message{{Role: agent.MessageRoleUser}, {Role: agent.MessageRoleTool}}, wantSource: false},
		{name: "one assistant tool cycle", messages: assistantToolCycle, wantSource: false},
		{
			name: "one user with multiple assistant tool cycles",
			messages: append([]agent.Message{{Role: agent.MessageRoleUser}}, append(assistantToolCycle, []agent.Message{
				{Role: agent.MessageRoleAssistant, Content: "final"},
			}...)...),
			wantSource: true,
		},
		{
			name:       "two user turns",
			messages:   twoTurnConversation(),
			wantSource: true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := manualCompactionHasSource(tt.messages); got != tt.wantSource {
				t.Fatalf("manualCompactionHasSource() = %v, want %v", got, tt.wantSource)
			}
		})
	}
}

func TestManualCompactionAllowsMultipleAssistantCyclesInSingleTurn(t *testing.T) {
	var gotConversation []agent.Message
	runner := &runExecutorFunc{compact: func(_ context.Context, conversation []agent.Message, _ []provider.ToolSpec) ([]agent.Message, error) {
		gotConversation = cloneMessages(conversation)
		return []agent.Message{{Role: agent.MessageRoleAssistant, Content: "summary"}}, nil
	}}
	s := mustCompactionSession(t, Dependencies{Runner: runner})
	s.SetConversation([]agent.Message{
		{Role: agent.MessageRoleUser, Content: "request"},
		{Role: agent.MessageRoleAssistant, ToolCalls: []agent.ToolCall{{ID: "call_1", Name: "read"}}},
		{Role: agent.MessageRoleTool, ToolCallID: "call_1", Content: "result"},
		{Role: agent.MessageRoleAssistant, Content: "final"},
	})

	compactAndWait(t, s, "")
	if got, want := len(gotConversation), 4; got != want {
		t.Fatalf("Compact conversation length = %d, want %d", got, want)
	}
	if got, want := s.Conversation()[0].Content, "summary"; got != want {
		t.Fatalf("conversation[0] = %q, want %q", got, want)
	}
}

func TestManualCompactionUsesRunnerCompact(t *testing.T) {
	var gotConversation []agent.Message
	runner := &runExecutorFunc{compact: func(_ context.Context, conversation []agent.Message, _ []provider.ToolSpec) ([]agent.Message, error) {
		gotConversation = cloneMessages(conversation)
		return []agent.Message{{Role: agent.MessageRoleAssistant, Content: "summary"}}, nil
	}}
	s := mustCompactionSession(t, Dependencies{Runner: runner, SkillNames: []string{"skill-a"}})
	s.skills.Set("skill-a", true)
	s.SetConversation(twoTurnConversation())
	compactAndWait(t, s, "focus on auth")
	if got, want := runner.compactSteering, "focus on auth"; got != want {
		t.Fatalf("Compact steering = %q, want %q", got, want)
	}
	if len(gotConversation) != 4 {
		t.Fatalf("Compact conversation length = %d, want 4", len(gotConversation))
	}
	if s.Conversation()[0].Content != "summary" {
		t.Fatal("conversation was not replaced by compact result")
	}
}

func TestHandleManualCompactionPassesSteeringToRunner(t *testing.T) {
	const marker = "focus on auth handoff"
	runner := &runExecutorFunc{}
	s := mustCompactionSession(t, Dependencies{Runner: runner})
	s.SetConversation(twoTurnConversation())

	if err := s.Handle(context.Background(), TriggerManualCompaction{Steering: marker}); err != nil {
		t.Fatalf("Handle() error = %v", err)
	}
	if !s.WaitRuns(context.Background()) {
		t.Fatal("WaitRuns() returned false, want compaction run to finish")
	}
	if got := runner.compactSteering; got != marker {
		t.Fatalf("Compact steering = %q, want %q", got, marker)
	}
}

func TestManualCompactionPassesSnapshotToolsToRunner(t *testing.T) {
	var gotTools []provider.ToolSpec
	runner := &runExecutorFunc{compact: func(_ context.Context, _ []agent.Message, tools []provider.ToolSpec) ([]agent.Message, error) {
		gotTools = provider.CloneTools(tools)
		return []agent.Message{{Role: agent.MessageRoleAssistant, Content: "summary"}}, nil
	}}
	s := mustCompactionSession(t, Dependencies{Runner: runner})
	s.SnapshotStore().Store(RequestContextSnapshot{Tools: []provider.ToolSpec{{Function: provider.ToolFunctionSpec{Name: "read"}}}})
	s.SetConversation(twoTurnConversation())
	compactAndWait(t, s, "")
	if len(gotTools) != 1 || gotTools[0].Function.Name != "read" {
		t.Fatalf("Compact tools = %#v", gotTools)
	}
}

func TestManualCompactionUsesParentSnapshotToolsAfterChildRequest(t *testing.T) {
	parentTools := []provider.ToolSpec{
		{Function: provider.ToolFunctionSpec{Name: "read"}},
		{Function: provider.ToolFunctionSpec{Name: "bash"}},
	}
	childTools := []provider.ToolSpec{{Function: provider.ToolFunctionSpec{Name: "read"}}}

	var gotTools []provider.ToolSpec
	runner := &runExecutorFunc{compact: func(_ context.Context, _ []agent.Message, tools []provider.ToolSpec) ([]agent.Message, error) {
		gotTools = provider.CloneTools(tools)
		return []agent.Message{{Role: agent.MessageRoleAssistant, Content: "summary"}}, nil
	}}
	s := mustCompactionSession(t, Dependencies{Runner: runner})

	// Real APIRequestEvent flow through the session's snapshot sink: a parent
	// request followed by a scoped child request whose tool set is restricted.
	s.EventSink().Emit(output.NewAPIRequestEvent("parent-model", nil, parentTools, nil, nil, prompt.ModelTokenBudget{}, 0, 0))
	childEvent := output.WithAgentScope(output.NewAPIRequestEvent("child-model", nil, childTools, nil, nil, prompt.ModelTokenBudget{}, 0, 0), "child-1")
	childEvent = output.WithAgentTypeScope(childEvent, "code")
	s.EventSink().Emit(childEvent)

	s.SetConversation(twoTurnConversation())
	compactAndWait(t, s, "")

	if !reflect.DeepEqual(gotTools, parentTools) {
		t.Fatalf("Compact tools = %#v, want the parent tools %#v", gotTools, parentTools)
	}
	// The parent snapshot still describes the parent request, so manual
	// compaction reuses its tools even after a child request.
	snapshot, ok := s.SnapshotStore().ParentSnapshot()
	if !ok || snapshot.AgentID != "" || snapshot.Model != "parent-model" {
		t.Fatalf("parent snapshot = %#v (ok=%v), want parent attribution preserved", snapshot, ok)
	}
}

func TestManualCompactionWithoutParentSnapshotPassesNilTools(t *testing.T) {
	called := false
	var gotTools []provider.ToolSpec
	runner := &runExecutorFunc{compact: func(_ context.Context, _ []agent.Message, tools []provider.ToolSpec) ([]agent.Message, error) {
		called = true
		gotTools = tools
		return []agent.Message{{Role: agent.MessageRoleAssistant, Content: "summary"}}, nil
	}}
	s := mustCompactionSession(t, Dependencies{Runner: runner})
	s.SetConversation(twoTurnConversation())
	compactAndWait(t, s, "")
	if !called {
		t.Fatal("Compact was not called")
	}
	if gotTools != nil {
		t.Fatalf("Compact tools = %#v, want nil with no parent snapshot", gotTools)
	}
}

// TestManualCompactionAfterLoadPassesNilSnapshotTools pins that loading a
// session discards the in-process request snapshots, so a manual compaction
// afterwards runs without snapshot tools: the recorded parent request belonged
// to the replaced conversation, not the loaded one.
func TestManualCompactionAfterLoadPassesNilSnapshotTools(t *testing.T) {
	t.Parallel()

	const sessionID = "loaded-session"
	mockStore := newMockSessionStore()
	mockStore.loadedSessions[sessionID] = session.Session{
		ID:    sessionID,
		Title: "Loaded Session",
		Model: "test-model",
		Lineage: agent.ConversationLineage{
			Generations:      []agent.ConversationGeneration{{ID: 1, Messages: twoTurnConversation()}},
			NextGenerationID: 2,
		},
	}

	called := false
	var gotTools []provider.ToolSpec
	runner := &runExecutorFunc{compact: func(_ context.Context, _ []agent.Message, tools []provider.ToolSpec) ([]agent.Message, error) {
		called = true
		gotTools = tools
		return []agent.Message{{Role: agent.MessageRoleAssistant, Content: "summary"}}, nil
	}}
	s := testNewSession(t, Dependencies{Runner: runner, SessionStore: mockStore})
	s.SnapshotStore().Store(RequestContextSnapshot{Tools: []provider.ToolSpec{{Function: provider.ToolFunctionSpec{Name: "read"}}}})

	if err := s.Handle(context.Background(), LoadSession{SessionID: sessionID}); err != nil {
		t.Fatalf("Handle(LoadSession) = %v, want nil", err)
	}

	compactAndWait(t, s, "")

	if !called {
		t.Fatal("Compact was not called")
	}
	if gotTools != nil {
		t.Fatalf("Compact tools = %#v, want nil after a session load cleared the snapshots", gotTools)
	}
}

func TestManualCompactionPersistsCompactSessionWithoutFollowupPrompt(t *testing.T) {
	const modelID = "openrouter/test-model"
	store, err := session.NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	conversation := twoTurnConversation()
	lineage := agent.ConversationLineage{Generations: []agent.ConversationGeneration{{ID: 1, Messages: cloneMessages(conversation)}}, NextGenerationID: 2}
	initial, err := session.NewSession(modelID, lineage)
	if err != nil {
		t.Fatal(err)
	}
	initial.ID, initial.Title = "persisted", "Persist me"
	if err := store.Save(initial); err != nil {
		t.Fatal(err)
	}
	runner := &runExecutorFunc{compact: func(context.Context, []agent.Message, []provider.ToolSpec) ([]agent.Message, error) {
		return []agent.Message{{Role: agent.MessageRoleAssistant, Content: "summary"}}, nil
	}}
	s := mustCompactionSession(t, Dependencies{Runner: runner, SessionStore: store, Config: config.Config{Models: config.ModelsConfig{Effective: config.EffectiveModelAssignments{DefaultModel: "test"}, Definitions: map[string]config.ModelConfig{"test": {ID: modelID}}}}})
	s.mu.Lock()
	s.sessionID, s.sessionTitle = initial.ID, initial.Title
	s.mu.Unlock()
	seedConversation(s, conversation, lineage)
	compactAndWait(t, s, "")
	loaded, err := store.Load(initial.ID)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.ID != initial.ID || loaded.Model != modelID || loaded.Title != initial.Title {
		t.Fatalf("loaded session = %+v", loaded)
	}
	if !reflect.DeepEqual(loaded.Lineage.FullMessages(), s.Conversation()) {
		t.Fatal("persisted conversation differs")
	}
}

// lineageRecordingRunner is a runExecutor that also compacts against the run's
// lineage, and records the lineage it was given.
type lineageRecordingRunner struct {
	runExecutorFunc
	lineage agent.ConversationLineage
	// lastMainRequest is the last main request the compaction was given.
	lastMainRequest agent.LastMainRequest
	// clearState is reported back as the summary clearing the backend state.
	clearState bool
	// notApplied reports back that no compaction stage applied.
	notApplied bool
	// err is returned from the compaction when set.
	err error
}

func (r *lineageRecordingRunner) CompactWithLineage(_ context.Context, conversation []agent.Message, lineage agent.ConversationLineage, lastMainRequest agent.LastMainRequest, _ []provider.ToolSpec, _ string) ([]agent.Message, bool, bool, error) {
	r.lineage = lineage
	r.lastMainRequest = lastMainRequest
	return conversation, r.clearState, !r.notApplied, r.err
}

// TestManualCompactionPassesDriverLineageToLineageRunner proves a manual
// compaction hands the driver's live lineage, backend state included, to the
// executor seam rather than rebuilding an empty lineage.
func TestManualCompactionPassesDriverLineageToLineageRunner(t *testing.T) {
	conv := twoTurnConversation()
	lineage := agent.ConversationLineage{
		Generations:      []agent.ConversationGeneration{{ID: 1, Messages: conv, BackendState: []byte(`{"provider":"claude_subscription","version":1}`)}},
		NextGenerationID: 2,
	}
	runner := &lineageRecordingRunner{}
	s := mustCompactionSession(t, Dependencies{Runner: runner})
	drv := agent.NewConversationDriver(agent.DriverOptions{}, conv, lineage)
	if _, _, err := s.manualCompaction(drv, "")(context.Background(), conv); err != nil {
		t.Fatalf("manualCompaction() error = %v", err)
	}
	if !reflect.DeepEqual(runner.lineage.Generations, lineage.Generations) {
		t.Fatalf("runner lineage = %+v, want the driver lineage %+v", runner.lineage.Generations, lineage.Generations)
	}
}

// TestManualCompactionClearsGenerationStateWhenProviderClears proves a summary
// that clears backend state drops it from the driver's old generation, and that
// the new generation starts empty.
func TestManualCompactionClearsGenerationStateWhenProviderClears(t *testing.T) {
	conv := twoTurnConversation()
	lineage := agent.ConversationLineage{
		Generations:      []agent.ConversationGeneration{{ID: 1, Messages: conv, BackendState: []byte(`{"version":1}`)}},
		NextGenerationID: 2,
	}
	runner := &lineageRecordingRunner{clearState: true}
	s := mustCompactionSession(t, Dependencies{Runner: runner})
	drv := agent.NewConversationDriver(agent.DriverOptions{}, conv, lineage)
	_, got, err := s.manualCompaction(drv, "")(context.Background(), conv)
	if err != nil {
		t.Fatalf("manualCompaction() error = %v", err)
	}
	if len(got.Generations) != 2 {
		t.Fatalf("generations = %d, want the old generation and a new one", len(got.Generations))
	}
	for _, gen := range got.Generations {
		if gen.BackendState != nil {
			t.Errorf("generation %d kept backend state %s, want none after the clear", gen.ID, gen.BackendState)
		}
	}
}

// TestManualCompactionNotAppliedWithoutClearPreservesLineage proves a
// compaction that applies no stage and reports no clear leaves the conversation
// and lineage untouched and emits the skipped diagnostic, so a no-op never
// advances the lineage.
func TestManualCompactionNotAppliedWithoutClearPreservesLineage(t *testing.T) {
	conv := twoTurnConversation()
	lineage := agent.ConversationLineage{
		Generations:      []agent.ConversationGeneration{{ID: 1, Messages: conv, BackendState: []byte(`{"version":1}`)}},
		NextGenerationID: 2,
	}
	var events []output.Event
	runner := &lineageRecordingRunner{notApplied: true}
	s := mustCompactionSession(t, Dependencies{Runner: runner, BaseEvents: output.SinkFunc(func(event output.Event) { events = append(events, event) })})
	drv := agent.NewConversationDriver(agent.DriverOptions{}, conv, lineage)
	gotConv, gotLineage, err := s.manualCompaction(drv, "")(context.Background(), conv)
	if err != nil {
		t.Fatalf("manualCompaction() error = %v", err)
	}
	if !reflect.DeepEqual(gotLineage, lineage) {
		t.Fatalf("lineage = %+v, want the unchanged %+v", gotLineage, lineage)
	}
	if !reflect.DeepEqual(gotConv, conv) {
		t.Fatalf("conversation = %+v, want the unchanged %+v", gotConv, conv)
	}
	if got := skippedCompactionDiagnostics(events); got != 1 {
		t.Fatalf("skipped compaction diagnostics = %d, want 1", got)
	}
	finished := events[len(events)-1].Payload.(output.RunFinishedEvent)
	if finished.Reason != "complete" || finished.Error != "" {
		t.Fatalf("run finished = %+v, want a complete run", finished)
	}
}

// TestManualCompactionNotAppliedWithClearDropsBackendState proves a compaction
// that applied no stage but reported the provider cleared backend state drops
// that state without changing the conversation or generation IDs.
func TestManualCompactionNotAppliedWithClearDropsBackendState(t *testing.T) {
	conv := twoTurnConversation()
	lineage := agent.ConversationLineage{
		Generations:      []agent.ConversationGeneration{{ID: 1, Messages: conv, BackendState: []byte(`{"version":1}`)}},
		NextGenerationID: 2,
	}
	var events []output.Event
	runner := &lineageRecordingRunner{clearState: true, notApplied: true}
	s := mustCompactionSession(t, Dependencies{Runner: runner, BaseEvents: output.SinkFunc(func(event output.Event) { events = append(events, event) })})
	drv := agent.NewConversationDriver(agent.DriverOptions{}, conv, lineage)
	gotConv, gotLineage, err := s.manualCompaction(drv, "")(context.Background(), conv)
	if err != nil {
		t.Fatalf("manualCompaction() error = %v", err)
	}
	if !reflect.DeepEqual(gotConv, conv) {
		t.Fatalf("conversation = %+v, want the unchanged %+v", gotConv, conv)
	}
	if len(gotLineage.Generations) != 1 || gotLineage.NextGenerationID != 2 {
		t.Fatalf("lineage = %+v, want the same single generation and next ID", gotLineage)
	}
	gen := gotLineage.Generations[0]
	if gen.ID != 1 || !reflect.DeepEqual(gen.Messages, conv) {
		t.Fatalf("generation = %+v, want generation 1 with the unchanged messages", gen)
	}
	if gen.BackendState != nil {
		t.Fatalf("backend state = %s, want it dropped after the clear", gen.BackendState)
	}
	if got := skippedCompactionDiagnostics(events); got != 1 {
		t.Fatalf("skipped compaction diagnostics = %d, want 1", got)
	}
	finished := events[len(events)-1].Payload.(output.RunFinishedEvent)
	if finished.Reason != "complete" || finished.Error != "" {
		t.Fatalf("run finished = %+v, want a complete run", finished)
	}
}

// TestManualCompactionErrorWithClearLeavesStateUnchanged proves an error forces
// cleared false: the runner's clear report is ignored, the lineage and
// conversation stay as they were, and the run finishes with the error. This
// test pins current behavior, not a desired guarantee: an error discards the
// runner's clear report.
func TestManualCompactionErrorWithClearLeavesStateUnchanged(t *testing.T) {
	conv := twoTurnConversation()
	lineage := agent.ConversationLineage{
		Generations:      []agent.ConversationGeneration{{ID: 1, Messages: conv, BackendState: []byte(`{"version":1}`)}},
		NextGenerationID: 2,
	}
	var events []output.Event
	runner := &lineageRecordingRunner{clearState: true, err: errors.New("boom")}
	s := mustCompactionSession(t, Dependencies{Runner: runner, BaseEvents: output.SinkFunc(func(event output.Event) { events = append(events, event) })})
	drv := agent.NewConversationDriver(agent.DriverOptions{}, conv, lineage)
	gotConv, gotLineage, err := s.manualCompaction(drv, "")(context.Background(), conv)
	if err != nil {
		t.Fatalf("manualCompaction() error = %v, want nil because the run reports it as an event", err)
	}
	if !reflect.DeepEqual(gotLineage, lineage) {
		t.Fatalf("lineage = %+v, want the unchanged %+v", gotLineage, lineage)
	}
	if !reflect.DeepEqual(gotConv, conv) {
		t.Fatalf("conversation = %+v, want the unchanged %+v", gotConv, conv)
	}
	finished, ok := lastRunFinishedEvent(events)
	if !ok {
		t.Fatal("no run finished event")
	}
	if finished.Reason != "error" || finished.Error != "boom" {
		t.Fatalf("run finished = %+v, want the run's error", finished)
	}
}

// retiredBackendStateError marks its error as a request that retired the
// backend state it was issued against. provider.BackendStateRetired detects the
// marker structurally, so this local type pins the same contract as the
// provider's own marker without depending on its unexported constructor.
type retiredBackendStateError struct{ err error }

func (e *retiredBackendStateError) Error() string { return e.err.Error() }

func (e *retiredBackendStateError) Unwrap() error { return e.err }

func (e *retiredBackendStateError) BackendStateRetired() bool { return true }

// TestManualCompactionRetiredBackendStateClearsStateOnError proves an error that
// confirms the provider retired the backend state drops that state, keeping the
// conversation and generation IDs as they were. A cancellation must still clear
// the state without emitting a compaction error.
func TestManualCompactionRetiredBackendStateClearsStateOnError(t *testing.T) {
	tests := []struct {
		name       string
		retired    error
		wantReason string
		wantError  string
		wantStops  int
	}{
		{
			name:       "error",
			retired:    &retiredBackendStateError{err: errors.New("boom")},
			wantReason: "error",
			wantError:  "boom",
			wantStops:  1,
		},
		{
			name:       "cancelled",
			retired:    &retiredBackendStateError{err: fmt.Errorf("summary: %w", context.Canceled)},
			wantReason: "cancelled",
			wantError:  "summary: context canceled",
			wantStops:  0,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			conv := twoTurnConversation()
			lineage := agent.ConversationLineage{
				Generations:      []agent.ConversationGeneration{{ID: 1, Messages: conv, BackendState: []byte(`{"version":1}`)}},
				NextGenerationID: 2,
			}
			var events []output.Event
			runner := &lineageRecordingRunner{err: tt.retired}
			s := mustCompactionSession(t, Dependencies{Runner: runner, BaseEvents: output.SinkFunc(func(event output.Event) { events = append(events, event) })})
			drv := agent.NewConversationDriver(agent.DriverOptions{}, conv, lineage)
			gotConv, gotLineage, err := s.manualCompaction(drv, "")(context.Background(), conv)
			if err != nil {
				t.Fatalf("manualCompaction() error = %v, want nil because the run reports it as an event", err)
			}
			if !reflect.DeepEqual(gotConv, conv) {
				t.Fatalf("conversation = %+v, want the unchanged %+v", gotConv, conv)
			}
			if len(gotLineage.Generations) != 1 || gotLineage.NextGenerationID != 2 {
				t.Fatalf("lineage = %+v, want the same single generation and next ID", gotLineage)
			}
			gen := gotLineage.Generations[0]
			if gen.ID != 1 || !reflect.DeepEqual(gen.Messages, conv) {
				t.Fatalf("generation = %+v, want generation 1 with the unchanged messages", gen)
			}
			if gen.BackendState != nil {
				t.Fatalf("backend state = %s, want it dropped after the retirement", gen.BackendState)
			}
			finished, ok := lastRunFinishedEvent(events)
			if !ok {
				t.Fatal("no run finished event")
			}
			if finished.Reason != tt.wantReason || finished.Error != tt.wantError {
				t.Fatalf("run finished = %+v, want reason %q and error %q", finished, tt.wantReason, tt.wantError)
			}
			if stops := eventsOfType(events, output.EventTypeStopReason); len(stops) != tt.wantStops {
				t.Fatalf("stop reason events = %d, want %d: %+v", len(stops), tt.wantStops, stops)
			}
		})
	}
}

// skippedCompactionDiagnostics counts the skipped compaction diagnostics in
// events.
func skippedCompactionDiagnostics(events []output.Event) int {
	skipped := 0
	for _, event := range events {
		if event.Type == output.EventTypeContextDiagnostics && output.ContextDiagnosticSeverity(event.Payload) == "skipped" {
			skipped++
		}
	}
	return skipped
}

// lastRunFinishedEvent returns the last RunFinished event in events. A failed
// compaction emits its stop-reason event after RunFinished, so the finished
// event is not always the last one.
func lastRunFinishedEvent(events []output.Event) (output.RunFinishedEvent, bool) {
	var finished output.RunFinishedEvent
	found := false
	for _, event := range events {
		if event.Type == output.EventTypeRunFinished {
			finished, found = event.Payload.(output.RunFinishedEvent), true
		}
	}
	return finished, found
}

// TestManualCompactionPassesDriverLastMainRequest proves a manual compaction
// queued on the live driver hands the driver's last main request to the
// executor as its seed, and that compacting leaves the driver's request,
// timestamp included, unchanged.
func TestManualCompactionPassesDriverLastMainRequest(t *testing.T) {
	conv := twoTurnConversation()
	req := agent.LastMainRequest{At: time.Unix(100, 0), ProviderAlias: "local", BackendModelID: "main-model", PromptCacheKey: "cache-key"}
	runner := &lineageRecordingRunner{}
	s := mustCompactionSession(t, Dependencies{Runner: runner})
	drv := agent.NewConversationDriver(agent.DriverOptions{
		Run: func(context.Context, agent.DriverRunInput) (agent.DriverRunOutput, error) {
			return agent.DriverRunOutput{Conversation: conv, LastMainRequest: req}, nil
		},
	}, conv, agent.ConversationLineage{})
	ctx := context.Background()
	drv.Start(ctx)
	drv.Submit("third", nil, agent.SubmitMeta{})
	if err := drv.WaitQuiescent(ctx); err != nil {
		t.Fatalf("WaitQuiescent() error = %v", err)
	}
	if got := drv.LastMainRequest(); got != req {
		t.Fatalf("driver LastMainRequest = %+v, want %+v", got, req)
	}

	// The compaction runs on the driver goroutine once it is not generating.
	// WaitQuiescent returns only after the queued compaction has run, so a
	// zero seed here means the compaction never reached the executor.
	drv.RequestCompaction(s.manualCompaction(drv, ""), nil)
	if err := drv.WaitQuiescent(ctx); err != nil {
		t.Fatalf("WaitQuiescent() after compaction error = %v", err)
	}
	if runner.lastMainRequest != req {
		t.Errorf("compaction LastMainRequest = %+v, want the driver's %+v", runner.lastMainRequest, req)
	}
	if got := drv.LastMainRequest(); got != req {
		t.Errorf("driver LastMainRequest after compaction = %+v, want %+v", got, req)
	}
	drv.Close(ctx)
}

// TestManualCompactionQueuedWhileRunInFlightReadsLastMainRequestAtExecution
// proves a manual compaction queued while a run is in flight reads the driver's
// last main request when it executes, not when it is built. The in-flight run
// records a newer request, so a read at construction would seed the stale one.
func TestManualCompactionQueuedWhileRunInFlightReadsLastMainRequestAtExecution(t *testing.T) {
	conv := twoTurnConversation()
	first := agent.LastMainRequest{At: time.Unix(100, 0), ProviderAlias: "local", BackendModelID: "first-model", PromptCacheKey: "first-key"}
	second := agent.LastMainRequest{At: time.Unix(200, 0), ProviderAlias: "local", BackendModelID: "second-model", PromptCacheKey: "second-key"}
	inFlight := make(chan struct{})
	release := make(chan struct{})
	runs := 0
	runner := &lineageRecordingRunner{}
	s := mustCompactionSession(t, Dependencies{Runner: runner})
	drv := agent.NewConversationDriver(agent.DriverOptions{
		Run: func(ctx context.Context, _ agent.DriverRunInput) (agent.DriverRunOutput, error) {
			runs++
			if runs == 1 {
				return agent.DriverRunOutput{Conversation: conv, LastMainRequest: first}, nil
			}
			close(inFlight)
			select {
			case <-release:
			case <-ctx.Done():
				return agent.DriverRunOutput{}, ctx.Err()
			}
			return agent.DriverRunOutput{Conversation: conv, LastMainRequest: second}, nil
		},
	}, conv, agent.ConversationLineage{})
	ctx := context.Background()
	drv.Start(ctx)
	defer drv.Close(ctx)

	drv.Submit("first", nil, agent.SubmitMeta{})
	if err := drv.WaitQuiescent(ctx); err != nil {
		t.Fatalf("WaitQuiescent() error = %v", err)
	}
	if got := drv.LastMainRequest(); got != first {
		t.Fatalf("driver LastMainRequest = %+v, want %+v", got, first)
	}

	drv.Submit("second", nil, agent.SubmitMeta{})
	<-inFlight
	drv.RequestCompaction(s.manualCompaction(drv, ""), nil)
	close(release)
	if err := drv.WaitQuiescent(ctx); err != nil {
		t.Fatalf("WaitQuiescent() after compaction error = %v", err)
	}
	if runner.lastMainRequest != second {
		t.Fatalf("compaction LastMainRequest = %+v, want the in-flight run's %+v (not the stale %+v)", runner.lastMainRequest, second, first)
	}
}

func mustCompactionSession(t *testing.T, deps Dependencies) *Session {
	t.Helper()
	s, err := NewSession(deps)
	if err != nil {
		t.Fatal(err)
	}
	return s
}
func twoTurnConversation() []agent.Message {
	return []agent.Message{{Role: agent.MessageRoleUser, Content: "first"}, {Role: agent.MessageRoleAssistant, Content: "answer"}, {Role: agent.MessageRoleUser, Content: "second"}, {Role: agent.MessageRoleAssistant, Content: "answer"}}
}
func eventTypes(events []output.Event) []string {
	types := make([]string, len(events))
	for i, event := range events {
		types[i] = event.Type
	}
	return types
}

// TestManualCompactionSummaryNoteSurvivesIntoSummaryPrefix proves the history
// note a compaction appends to its summary reaches the new generation's
// SummaryPrefix unchanged, so later turns keep the pointer to the archive.
func TestManualCompactionSummaryNoteSurvivesIntoSummaryPrefix(t *testing.T) {
	t.Parallel()

	const archivePath = "/home/user/.config/steiner/sessions/sess-1/history.md"
	note := agent.HistoryNoteMarker + " Conversation before this summary is archived at " + archivePath + " (markdown, oldest first, tool results omitted). If a detail you need is missing from this summary, grep that file and read the matching lines."
	summary := "Summary of the earlier work.\n\n" + note
	compacted := []agent.Message{
		{Role: agent.MessageRoleSummary, Content: summary},
		{Role: agent.MessageRoleUser, Content: "new"},
	}
	runner := &runExecutorFunc{compact: func(context.Context, []agent.Message, []provider.ToolSpec) ([]agent.Message, error) {
		return cloneMessages(compacted), nil
	}}
	s := mustCompactionSession(t, Dependencies{Runner: runner, Config: config.Config{Models: config.ModelsConfig{Effective: config.EffectiveModelAssignments{DefaultModel: "test"}, Definitions: map[string]config.ModelConfig{"test": {ID: "test"}}}}})
	conversation := twoTurnConversation()
	seedConversation(s, conversation, agent.ConversationLineage{
		Generations:      []agent.ConversationGeneration{{ID: 1, Messages: cloneMessages(conversation)}},
		NextGenerationID: 2,
	})

	compactAndWait(t, s, "")

	s.mu.RLock()
	defer s.mu.RUnlock()
	if len(s.lineage.Generations) != 2 {
		t.Fatalf("generations = %d, want 2 (old + new)", len(s.lineage.Generations))
	}
	gen2 := s.lineage.Generations[1]
	if len(gen2.SummaryPrefix) != 1 {
		t.Fatalf("generation 2 SummaryPrefix = %+v, want the summary only", gen2.SummaryPrefix)
	}
	if got := gen2.SummaryPrefix[0].Content; got != summary {
		t.Fatalf("SummaryPrefix content = %q, want the full note-bearing summary %q", got, summary)
	}
}

func TestManualCompactionPreservesLineageAndAddsNewGeneration(t *testing.T) {
	t.Parallel()

	compacted := []agent.Message{
		{Role: agent.MessageRoleSummary, Content: "summary"},
		{Role: agent.MessageRoleUser, Content: "new"},
	}
	runner := &runExecutorFunc{compact: func(context.Context, []agent.Message, []provider.ToolSpec) ([]agent.Message, error) {
		return cloneMessages(compacted), nil
	}}
	s := mustCompactionSession(t, Dependencies{Runner: runner, Config: config.Config{Models: config.ModelsConfig{Effective: config.EffectiveModelAssignments{DefaultModel: "test"}, Definitions: map[string]config.ModelConfig{"test": {ID: "test"}}}}})
	conversation := twoTurnConversation()
	seedConversation(s, conversation, agent.ConversationLineage{
		Generations:      []agent.ConversationGeneration{{ID: 1, Messages: cloneMessages(conversation)}},
		NextGenerationID: 2,
	})

	compactAndWait(t, s, "")

	s.mu.RLock()
	defer s.mu.RUnlock()

	if len(s.lineage.Generations) != 2 {
		t.Fatalf("generations = %d, want 2 (old + new)", len(s.lineage.Generations))
	}
	if s.lineage.NextGenerationID != 3 {
		t.Errorf("NextGenerationID = %d, want 3", s.lineage.NextGenerationID)
	}
	if gen1 := s.lineage.Generations[0]; !reflect.DeepEqual(gen1.Messages, conversation) {
		t.Errorf("generation 1 messages = %+v, want the pre-compaction conversation", gen1.Messages)
	}
	gen2 := s.lineage.Generations[1]
	if len(gen2.SummaryPrefix) != 1 || gen2.SummaryPrefix[0].Role != agent.MessageRoleSummary {
		t.Errorf("generation 2 SummaryPrefix = %+v, want summary", gen2.SummaryPrefix)
	}
	if len(gen2.Messages) != 1 || gen2.Messages[0].Content != "new" {
		t.Errorf("generation 2 messages = %+v, want new message", gen2.Messages)
	}
	if got := s.conversation; len(got) != 2 || got[0].Content != "summary" || got[1].Content != "new" {
		t.Errorf("conversation = %+v, want [summary, new]", got)
	}
}
