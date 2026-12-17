package delegation

import (
	"context"
	"os"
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

func lifecycleTestStructuredTask(objective string) map[string]any {
	return map[string]any{
		"objective":        objective,
		"context":          "context",
		"deliverable":      "deliverable",
		"constraints":      []any{},
		"success_criteria": []any{},
		"checks":           []any{},
	}
}

func TestSpecializedCodeHandlerRegistersWorktreeAndUnregisters(t *testing.T) {
	t.Parallel()
	repo := setupTestRepo(t)

	controller := NewActiveController()
	var calls int
	runner := &mockRunner{runFunc: func(_ context.Context, _ agent.RunRequest) (agent.RunState, error) {
		if calls == 0 {
			ids := controller.ActiveAgentIDs()
			if len(ids) != 1 {
				t.Errorf("active agents during code run = %v, want one", ids)
			} else {
				worktree, ok := controller.WorktreeFor(ids[0])
				if !ok || worktree.Path == "" || worktree.Branch == "" {
					t.Errorf("active code worktree = %+v, %t, want path and branch", worktree, ok)
				}
				typeValue, ok := controller.TypeFor(ids[0])
				if !ok || typeValue != AgentTypeCode {
					t.Errorf("active code type = %q, %t, want %q, true", typeValue, ok, AgentTypeCode)
				}
			}
		}
		calls++
		return successRunState(), nil
	}}
	deps := minimalDeps(runner)
	deps.ActiveController = controller
	deps.WorkDir = repo

	if _, err := newSpecializedHandler(AgentTypeCode, deps)(context.Background(), lifecycleTestStructuredTask("implement")); err != nil {
		t.Fatalf("handler returned error: %v", err)
	}
	if ids := controller.ActiveAgentIDs(); len(ids) != 0 {
		t.Errorf("active agents after code completion = %v, want none", ids)
	}
}

func TestFollowUpCodeHandlerRegistersSessionWorktreeAndUnregisters(t *testing.T) {
	t.Parallel()
	repo := setupTestRepo(t)
	runCmd(t, repo, "git", "checkout", "-b", "delegate/session-worktree")

	store := NewSessionStore()
	store.Save(&ChildSession{
		Spec: Spec{AgentID: "code-follow-up", AgentType: AgentTypeCode, Task: "continue"},
		Request: agent.RunRequest{
			Prompt: promptWithConversation("initial"),
			Tools:  []provider.ToolSpec{{Function: provider.ToolFunctionSpec{Name: "mutate"}}},
		},
		Conversation: []agent.Message{{Role: agent.MessageRoleAssistant, Content: "initial"}},
		Remediation: &RemediationConfig{
			WorktreePath:   repo,
			ExpectedBranch: "delegate/session-worktree",
			IsDirty:        func(context.Context) ([]string, error) { return nil, nil },
			Head:           func(context.Context) (string, error) { return "head", nil },
			Committed:      func(context.Context, string, []string) (bool, error) { return true, nil },
		},
	})

	controller := NewActiveController()
	var calls int
	runner := &mockRunner{runFunc: func(_ context.Context, _ agent.RunRequest) (agent.RunState, error) {
		if calls == 0 {
			ids := controller.ActiveAgentIDs()
			if len(ids) != 1 {
				t.Errorf("active agents during follow-up = %v, want one", ids)
			} else {
				worktree, ok := controller.WorktreeFor(ids[0])
				if !ok || worktree != (CodeWorktree{Path: repo, Branch: "delegate/session-worktree"}) {
					t.Errorf("active follow-up worktree = %+v, %t, want session worktree", worktree, ok)
				}
			}
		}
		calls++
		return successRunState(), nil
	}}
	handler := NewFollowUpHandler(SubAgentHandlerDeps{
		SubAgentCfg:      config.SubAgentConfig{MaxTurns: 2, MaxTokens: 20, MaxFollowUps: 100},
		SessionStore:     store,
		ActiveController: controller,
		Runner:           runner,
	})

	if _, err := handler(context.Background(), map[string]any{"agent_id": "code-follow-up", "message": "continue"}); err != nil {
		t.Fatalf("handler returned error: %v", err)
	}
	if ids := controller.ActiveAgentIDs(); len(ids) != 0 {
		t.Errorf("active agents after follow-up = %v, want none", ids)
	}
}

func TestSpecializedHandlerCacheWaitingCancellationReturnsCancelled(t *testing.T) {
	store := NewCacheKeyStore()
	store.testWaitTimeout = time.Second
	key, err := store.KeyFor(AgentTypeExplore, provider.NewPromptCacheKey)
	if err != nil {
		t.Fatalf("mint cache key: %v", err)
	}
	_, release, _ := store.beginDispatch(key)
	defer release(evt.DelegationCacheReleaseLeaderExited)

	controller := NewActiveController()
	events := &recordingEventSink{}
	var runnerCalls atomic.Int32
	runner := &mockRunner{runFunc: func(_ context.Context, _ agent.RunRequest) (agent.RunState, error) {
		runnerCalls.Add(1)
		return successRunState(), nil
	}}
	deps := minimalDeps(runner)
	deps.ActiveController = controller
	deps.CacheKeyStore = store
	deps.Events = events

	type handlerResult struct {
		value any
		err   error
	}
	resultCh := make(chan handlerResult, 1)
	go func() {
		ctx := agent.WithDelegationAgentID(context.Background(), "cancelled-child")
		value, err := newSpecializedHandler(AgentTypeExplore, deps)(ctx, lifecycleTestStructuredTask("wait"))
		resultCh <- handlerResult{value: value, err: err}
	}()

	deadline := time.NewTimer(time.Second)
	defer deadline.Stop()
	for {
		active := controller.ActiveAgentIDs()
		waiting := waitingEvents(events.Events())
		if len(active) == 1 && len(waiting) == 1 {
			break
		}
		select {
		case <-deadline.C:
			t.Fatal("timed out waiting for active cache-waiting child")
		case <-time.After(time.Millisecond):
		}
	}
	if !controller.CancelAgent("cancelled-child") {
		t.Fatal("CancelAgent returned false for active child")
	}

	var result handlerResult
	select {
	case result = <-resultCh:
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for cancelled handler")
	}
	if result.err != nil {
		t.Fatalf("handler returned error: %v", result.err)
	}
	toolResult, ok := result.value.(tool.ExecutionResult)
	if !ok {
		t.Fatalf("handler result type = %T, want tool.ExecutionResult", result.value)
	}
	delegationResult, ok := toolResult.Value.(Result)
	if !ok {
		t.Fatalf("result value type = %T, want Result", toolResult.Value)
	}
	if delegationResult.Status != StatusCancelled || delegationResult.SessionResumable {
		t.Errorf("cancelled result = %+v, want cancelled and non-resumable", delegationResult)
	}
	if runnerCalls.Load() != 0 {
		t.Errorf("runner calls = %d, want 0", runnerCalls.Load())
	}
	if len(controller.ActiveAgentIDs()) != 0 {
		t.Errorf("active agents after cancellation = %v, want none", controller.ActiveAgentIDs())
	}

	var stopped bool
	for _, event := range events.Events() {
		if event.Type != evt.EventTypeStopReason {
			continue
		}
		payload, ok := event.Payload.(evt.StopReasonEvent)
		if ok && payload.Reason == "cancelled" && event.Scope.AgentID == "cancelled-child" && event.Scope.AgentType == string(AgentTypeExplore) {
			stopped = true
		}
	}
	if !stopped {
		t.Error("missing scoped cancelled StopReasonEvent")
	}
	completions := cancelledCompletionEvents(events.Events(), "cancelled-child")
	if len(completions) != 1 {
		t.Fatalf("cancelled completion events = %d, want 1", len(completions))
	}
	payload, ok := completions[0].Payload.(evt.DelegationCompleteEvent)
	if !ok {
		t.Fatalf("completion payload = %T, want DelegationCompleteEvent", completions[0].Payload)
	}
	if payload.Status != string(StatusCancelled) {
		t.Errorf("completion status = %q, want %q", payload.Status, StatusCancelled)
	}
	if want := (evt.DelegationOccurrence{AgentID: "cancelled-child"}); payload.DelegationOccurrence != want {
		t.Errorf("completion occurrence = %+v, want %+v", payload.DelegationOccurrence, want)
	}
	if completions[0].Scope.AgentID != "cancelled-child" || completions[0].Scope.AgentType != string(AgentTypeExplore) {
		t.Errorf("completion scope = %+v, want explore child scope", completions[0].Scope)
	}
}

// TestSpecializedHandlerDequeuedCancellationRecordsStartedRun pins the start
// boundary: a run starts when the supervisor dequeues it, so a cancel before the
// runner is dispatched closes its history entry and keeps the allocated run
// sequence instead of counting as a cancellation before start.
func TestSpecializedHandlerDequeuedCancellationRecordsStartedRun(t *testing.T) {
	gates := NewCacheKeyStore()
	gates.testWaitTimeout = time.Second
	key, err := gates.KeyFor(AgentTypeExplore, provider.NewPromptCacheKey)
	if err != nil {
		t.Fatalf("mint cache key: %v", err)
	}
	_, release, _ := gates.beginDispatch(key)
	defer release(evt.DelegationCacheReleaseLeaderExited)

	store := NewSessionStore()
	controller := NewActiveController()
	events := &recordingEventSink{}
	var runnerCalls atomic.Int32
	deps := minimalDeps(&mockRunner{runFunc: func(_ context.Context, _ agent.RunRequest) (agent.RunState, error) {
		runnerCalls.Add(1)
		return successRunState(), nil
	}})
	deps.CacheKeyStore = gates
	deps.SessionStore = store
	deps.ActiveController = controller
	deps.Events = events
	deps.SubAgentCfg.MaxParallel = 1
	deps.Supervisor = NewSupervisor(SupervisorOptions{MaxParallel: 1, Controller: controller})
	scope := newOutputScope(deps.Supervisor)
	deps.GroupScope = scope

	errs := make(chan error, 1)
	go func() {
		ctx := agent.WithDelegationAgentID(context.Background(), "dequeued-child")
		_, err := newSpecializedHandler(AgentTypeExplore, deps)(ctx, lifecycleTestStructuredTask("wait"))
		errs <- err
	}()

	deadline := time.NewTimer(5 * time.Second)
	defer deadline.Stop()
	for {
		active := controller.ActiveAgentIDs()
		waiting := waitingEvents(events.Events())
		if len(active) == 1 && len(waiting) == 1 {
			break
		}
		select {
		case <-deadline.C:
			t.Fatal("timed out waiting for the dequeued child at the dispatch gate")
		case <-time.After(time.Millisecond):
		}
	}
	if got := deps.Supervisor.CancelAgent("dequeued-child", false, CancelCauseUser); got != CancelAccepted {
		t.Fatalf("CancelAgent = %v, want CancelAccepted", got)
	}
	select {
	case err := <-errs:
		if err != nil {
			t.Fatalf("handler returned error: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for the cancelled handler")
	}
	if got := runnerCalls.Load(); got != 0 {
		t.Fatalf("runner calls = %d, want 0", got)
	}

	record, ok := recordFor(t, deps.Supervisor, scope, "dequeued-child")
	if !ok || len(record.Runs) != 1 {
		t.Fatalf("record = %+v, %v; want one started run", record, ok)
	}
	if run := record.Runs[0]; run.Seq != 1 || run.Status != string(StatusCancelled) || run.Output != "" {
		t.Fatalf("cancelled run = %+v, want run 1 cancelled with no output", run)
	}
	if record.Status != string(StatusCancelled) || record.CancelledBeforeStart != 0 {
		t.Fatalf("record mirror = %+v, want cancelled with no before-start count", record)
	}

	session, ok := store.Get("dequeued-child")
	if !ok || session.RunSeq != 1 {
		t.Fatalf("stored session = %+v, %v; want the allocated run sequence 1", session, ok)
	}
	if seq, ok := store.StartRun("dequeued-child"); !ok || seq != 2 {
		t.Fatalf("next StartRun = %d, %v; want 2 so the sequence is not reused", seq, ok)
	}
}

// cancelledCompletionEvents returns the terminal completion events for agentID.
func cancelledCompletionEvents(events []evt.Event, agentID string) []evt.Event {
	var completions []evt.Event
	for _, event := range events {
		if event.Type != evt.EventTypeDelegationComplete {
			continue
		}
		payload, ok := event.Payload.(evt.DelegationCompleteEvent)
		if !ok || payload.AgentID != agentID {
			continue
		}
		completions = append(completions, event)
	}
	return completions
}

func TestQueuedSpecializedCancellationEmitsTerminalComplete(t *testing.T) {
	events := &recordingEventSink{}
	sup, sink := newAsyncSupervisor(1)
	blocker := newAsyncChild("blocker", "")
	spawnAsync(context.Background(), t, sup, blocker)
	<-blocker.started

	deps := minimalDeps(&mockRunner{runFunc: func(context.Context, agent.RunRequest) (agent.RunState, error) {
		t.Error("cancelled queued child ran the runner")
		return successRunState(), nil
	}})
	deps.AsyncSubAgents = true
	deps.Supervisor = sup
	deps.Events = events

	batch := testBatchID(9)
	ctx := context.WithValue(agent.WithToolBatchID(context.Background(), batch), tool.ExecutionCallIDKey{}, "call-queued")
	ctx = agent.WithDelegationAgentID(ctx, "queued-child")
	got, err := newSpecializedHandler(AgentTypeExplore, deps)(ctx, lifecycleTestStructuredTask("queued"))
	if err != nil {
		t.Fatalf("handler returned error: %v", err)
	}
	result, ok := got.(tool.ExecutionResult)
	if !ok || result.DelegationAdmission == nil || result.DelegationAdmission.AgentID != "queued-child" {
		t.Fatalf("handler result = %#v, want accepted queued-child admission", got)
	}
	if got := sup.CancelAgent("queued-child", false, CancelCauseUser); got != CancelAccepted {
		t.Fatalf("cancel outcome = %v, want %v", got, CancelAccepted)
	}
	recv(t, sink.ch, "cancelled completion")

	completions := cancelledCompletionEvents(events.Events(), "queued-child")
	if len(completions) != 1 {
		t.Fatalf("cancelled completion events = %d, want 1", len(completions))
	}
	payload, ok := completions[0].Payload.(evt.DelegationCompleteEvent)
	if !ok {
		t.Fatalf("completion payload = %T, want DelegationCompleteEvent", completions[0].Payload)
	}
	if payload.Status != string(StatusCancelled) {
		t.Errorf("completion status = %q, want %q", payload.Status, StatusCancelled)
	}
	want := evt.DelegationOccurrence{CallID: "call-queued", BatchID: batch, AgentID: "queued-child"}
	if payload.DelegationOccurrence != want {
		t.Errorf("completion occurrence = %+v, want %+v", payload.DelegationOccurrence, want)
	}
	if completions[0].Scope.AgentID != "queued-child" || completions[0].Scope.AgentType != string(AgentTypeExplore) {
		t.Errorf("completion scope = %+v, want explore child scope", completions[0].Scope)
	}

	close(blocker.release)
	recv(t, sink.ch, "blocker completion")
}

func TestQueuedShutdownCancellationEmitsTerminalComplete(t *testing.T) {
	events := &recordingEventSink{}
	sup, _ := newAsyncSupervisor(1)
	blocker := newAsyncChild("blocker", "")
	spawnAsync(context.Background(), t, sup, blocker)
	<-blocker.started

	deps := minimalDeps(&mockRunner{runFunc: func(context.Context, agent.RunRequest) (agent.RunState, error) {
		t.Error("shutdown-cancelled queued child ran the runner")
		return successRunState(), nil
	}})
	deps.AsyncSubAgents = true
	deps.Supervisor = sup
	deps.Events = events

	batch := testBatchID(11)
	ctx := context.WithValue(agent.WithToolBatchID(context.Background(), batch), tool.ExecutionCallIDKey{}, "call-shutdown")
	ctx = agent.WithDelegationAgentID(ctx, "shutdown-child")
	got, err := newSpecializedHandler(AgentTypeExplore, deps)(ctx, lifecycleTestStructuredTask("shutdown"))
	if err != nil {
		t.Fatalf("handler returned error: %v", err)
	}
	result, ok := got.(tool.ExecutionResult)
	if !ok || result.DelegationAdmission == nil || result.DelegationAdmission.AgentID != "shutdown-child" {
		t.Fatalf("handler result = %#v, want accepted shutdown-child admission", got)
	}

	sup.Shutdown(context.Background(), CancelCauseSystem)

	completions := cancelledCompletionEvents(events.Events(), "shutdown-child")
	if len(completions) != 1 {
		t.Fatalf("cancelled completion events = %d, want 1", len(completions))
	}
	payload, ok := completions[0].Payload.(evt.DelegationCompleteEvent)
	if !ok {
		t.Fatalf("completion payload = %T, want DelegationCompleteEvent", completions[0].Payload)
	}
	if payload.Status != string(StatusCancelled) {
		t.Errorf("completion status = %q, want %q", payload.Status, StatusCancelled)
	}
	want := evt.DelegationOccurrence{CallID: "call-shutdown", BatchID: batch, AgentID: "shutdown-child"}
	if payload.DelegationOccurrence != want {
		t.Errorf("completion occurrence = %+v, want %+v", payload.DelegationOccurrence, want)
	}
	if completions[0].Scope.AgentID != "shutdown-child" || completions[0].Scope.AgentType != string(AgentTypeExplore) {
		t.Errorf("completion scope = %+v, want explore child scope", completions[0].Scope)
	}
}

// codeCacheCancelSink cancels the target child with discard synchronously while
// its cache-waiting event is emitted, which is before the dispatch gate starts
// its wait. Real worktree provisioning cannot outrun the gate timeout this way.
type codeCacheCancelSink struct {
	*recordingEventSink
	controller *ActiveController
	agentID    string
	once       sync.Once
	worktree   CodeWorktree
	worktreeOK bool
	outcome    CancelOutcome
}

func (s *codeCacheCancelSink) Emit(event evt.Event) {
	s.recordingEventSink.Emit(event)
	if event.Type != evt.EventTypeDelegationCacheWaiting {
		return
	}
	payload, ok := event.Payload.(evt.DelegationCacheWaitingEvent)
	if !ok || payload.AgentID != s.agentID {
		return
	}
	s.once.Do(func() {
		s.worktree, s.worktreeOK = s.controller.WorktreeFor(s.agentID)
		s.outcome = s.controller.CancelAgentWithDiscard(s.agentID, true)
	})
}

// cancelledCodeHandlerTimeout bounds the cancelled handler wait. Real git
// worktree provisioning before the waiting event is slow on Windows, so the
// bound is generous: it only guards against a hang.
const cancelledCodeHandlerTimeout = 30 * time.Second

func TestSpecializedCodeCacheWaitingCancellationDiscardsAfterCompletion(t *testing.T) {
	repo := setupTestRepo(t)

	store := NewCacheKeyStore()
	store.testWaitTimeout = time.Second
	key, err := store.KeyFor(AgentTypeCode, provider.NewPromptCacheKey)
	if err != nil {
		t.Fatalf("mint cache key: %v", err)
	}
	_, release, _ := store.beginDispatch(key)
	defer release(evt.DelegationCacheReleaseLeaderExited)

	controller := NewActiveController()
	sessions := NewSessionStore()
	const agentID = "cache-waiting-code"
	events := &codeCacheCancelSink{recordingEventSink: &recordingEventSink{}, controller: controller, agentID: agentID}
	var runnerCalls atomic.Int32
	runner := &mockRunner{runFunc: func(_ context.Context, _ agent.RunRequest) (agent.RunState, error) {
		runnerCalls.Add(1)
		return successRunState(), nil
	}}
	deps := minimalDeps(runner)
	deps.ActiveController = controller
	deps.CacheKeyStore = store
	deps.SessionStore = sessions
	deps.Events = events
	deps.WorkDir = repo

	resultCh := make(chan error, 1)
	go func() {
		ctx := agent.WithDelegationAgentID(context.Background(), agentID)
		_, err := newSpecializedHandler(AgentTypeCode, deps)(ctx, lifecycleTestStructuredTask("wait"))
		resultCh <- err
	}()

	var handlerErr error
	select {
	case handlerErr = <-resultCh:
	case <-time.After(cancelledCodeHandlerTimeout):
		t.Fatal("timed out waiting for the cancelled code handler")
	}
	if handlerErr != nil {
		t.Fatalf("handler returned error: %v", handlerErr)
	}
	if got := events.outcome; got != CancelAccepted {
		t.Fatalf("targeted code cancellation with discard = %v, want %v", got, CancelAccepted)
	}
	if !events.worktreeOK {
		t.Fatal("waiting event observed before worktree registration")
	}
	worktree := events.worktree
	if worktree.Path == "" || worktree.Branch == "" {
		t.Fatalf("captured worktree = %+v, want path and branch", worktree)
	}
	if runnerCalls.Load() != 0 {
		t.Fatalf("runner calls = %d, want 0", runnerCalls.Load())
	}
	if _, ok := sessions.Get(agentID); ok {
		t.Fatal("cancelled code session remained resumable")
	}
	sessions.Save(&ChildSession{Spec: Spec{AgentID: agentID}})
	if _, ok := sessions.Get(agentID); ok {
		t.Fatal("cancelled code session was not tombstoned")
	}
	if _, err := os.Stat(worktree.Path); !os.IsNotExist(err) {
		t.Fatalf("code worktree stat = %v, want not exist", err)
	}
	if branchExists(t, repo, worktree.Branch) {
		t.Fatalf("code branch %q still exists", worktree.Branch)
	}
	disposals := disposalEvents(events.Events())
	if len(disposals) != 1 {
		t.Fatalf("disposal events = %d, want one", len(disposals))
	}
	payload := disposals[0].Payload.(evt.DelegationWorktreeDisposalEvent)
	if !payload.Removed || payload.Error != "" || disposals[0].Scope.AgentID != agentID || disposals[0].Scope.AgentType != string(AgentTypeCode) {
		t.Fatalf("disposal event = %+v scope=%+v, want successful scoped disposal", payload, disposals[0].Scope)
	}
}

func TestFollowUpInvalidatedSessionCannotResume(t *testing.T) {
	t.Parallel()
	store := NewSessionStore()
	store.Save(&ChildSession{Spec: Spec{AgentID: "invalidated", AgentType: AgentTypeReview, Task: "review"}})
	store.Invalidate("invalidated")

	handler := NewFollowUpHandler(SubAgentHandlerDeps{SessionStore: store})
	if _, err := handler(context.Background(), map[string]any{"agent_id": "invalidated", "message": "resume"}); err == nil {
		t.Fatal("follow-up succeeded for invalidated session")
	}
	if _, ok := store.Get("invalidated"); ok {
		t.Fatal("invalidated session became available")
	}
}
