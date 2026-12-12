package delegation

import (
	"context"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/luispabon/steiner/internal/agent"
	"github.com/luispabon/steiner/internal/output"
	"github.com/luispabon/steiner/internal/tool"
)

func TestVisionHandler_DeferredGateReleaseUnblocksFollower(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	imgPath := filepath.Join(dir, "test.png")
	if err := os.WriteFile(imgPath, []byte("fake-png-content"), 0o600); err != nil {
		t.Fatalf("write temp image: %v", err)
	}
	store := agent.NewImageStore(dir)
	ref := store.Register(imgPath, "image/png", 10, 20, 15)
	cache := NewCacheKeyStore()
	leaderStarted := make(chan struct{})
	followerWaiting := make(chan struct{})
	followerCalled := make(chan struct{})
	leaderExit := make(chan struct{})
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
	deps.ImageStore = store
	deps.CacheKeyStore = cache
	deps.Events = output.SinkFunc(func(event output.Event) {
		if event.Type == output.EventTypeDelegationCacheWaiting {
			waitingOnce.Do(func() { close(followerWaiting) })
		}
	})
	input := map[string]any{"objective": "describe", "context": "background", "deliverable": "description", "constraints": []any{}, "success_criteria": []any{}, "checks": []any{}, "image_id": ref.ID}
	handler := newVisionHandler(deps)
	leaderDone := make(chan error, 1)
	go func() { _, err := handler(context.Background(), input); leaderDone <- err }()
	select {
	case <-leaderStarted:
	case <-time.After(time.Second):
		t.Fatal("leader did not reach runner")
	}
	followerDone := make(chan error, 1)
	go func() { _, err := handler(context.Background(), input); followerDone <- err }()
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
	close(leaderExit)
	select {
	case <-followerCalled:
	case <-time.After(time.Second):
		t.Fatal("deferred leader release did not unblock follower")
	}
	for name, done := range map[string]chan error{"leader": leaderDone, "follower": followerDone} {
		select {
		case err := <-done:
			if err != nil {
				t.Fatalf("%s returned error: %v", name, err)
			}
		case <-time.After(time.Second):
			t.Fatalf("%s did not exit", name)
		}
	}
}

func TestVisionHandler_DispatchGateLeaderWrapsEvents(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	imgPath := filepath.Join(dir, "test.png")
	if err := os.WriteFile(imgPath, []byte("fake-png-content"), 0o600); err != nil {
		t.Fatalf("write temp image: %v", err)
	}
	store := agent.NewImageStore(dir)
	ref := store.Register(imgPath, "image/png", 10, 20, 15)

	var capturedReq agent.RunRequest
	var runCount int
	events := &recordingEventSink{}
	deps := minimalDeps(&mockRunner{runFunc: func(_ context.Context, req agent.RunRequest) (agent.RunState, error) {
		runCount++
		if runCount == 1 {
			capturedReq = req
			if _, ok := req.Events.(*dispatchReleaseSink); !ok {
				t.Errorf("req.Events=%T, want *dispatchReleaseSink", req.Events)
			}
			req.Events.Emit(output.NewAPIResponseEvent(nil, nil, "stop", nil))
		}
		return agent.RunState{}, nil
	}})
	deps.Events = events
	deps.ImageStore = store
	deps.CacheKeyStore = NewCacheKeyStore()

	handler := newVisionHandler(deps)
	input := map[string]any{
		"objective":        "describe image",
		"context":          "background",
		"deliverable":      "description",
		"constraints":      []any{},
		"success_criteria": []any{},
		"checks":           []any{},
		"image_id":         ref.ID,
	}
	if _, err := handler(context.Background(), input); err != nil {
		t.Fatalf("handler returned error: %v", err)
	}
	if capturedReq.Events == nil {
		t.Fatal("runner did not capture req.Events")
	}
	if got := waitingEvents(events.Events()); len(got) != 0 {
		t.Fatalf("leader emitted %d waiting events, want none", len(got))
	}
	started := startedEvents(events.Events())
	if len(started) != 1 {
		t.Fatalf("started events = %d, want 1", len(started))
	}
	payload, ok := started[0].Payload.(output.DelegationStartedEvent)
	if !ok {
		t.Fatalf("started payload = %T, want DelegationStartedEvent", started[0].Payload)
	}
	if payload.AgentType != string(AgentTypeVision) || started[0].Scope.AgentID == "" || started[0].Scope.AgentType != string(AgentTypeVision) {
		t.Errorf("started type/scope = %q/%+v, want %q and agent scope", payload.AgentType, started[0].Scope, AgentTypeVision)
	}
}

func TestVisionHandler_CancelledBeforeDispatchCleansTraceWriter(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	imgPath := filepath.Join(dir, "test.png")
	if err := os.WriteFile(imgPath, []byte("fake-png-content"), 0o600); err != nil {
		t.Fatalf("write temp image: %v", err)
	}
	store := agent.NewImageStore(dir)
	ref := store.Register(imgPath, "image/png", 10, 20, 15)

	controller := NewActiveController()
	var runCount atomic.Int32
	startedAgentID := ""
	deps := minimalDeps(&mockRunner{runFunc: func(context.Context, agent.RunRequest) (agent.RunState, error) {
		runCount.Add(1)
		return agent.RunState{}, nil
	}})
	deps.WorkDir = dir
	deps.ImageStore = store
	deps.ActiveController = controller
	sup := NewSupervisor(SupervisorOptions{MaxParallel: 1, Controller: controller})
	deps.Supervisor = sup
	deps.Events = output.SinkFunc(func(event output.Event) {
		if event.Type == output.EventTypeDelegationStarted {
			startedAgentID = event.Scope.AgentID
			controller.CancelAgent(startedAgentID)
		}
	})

	input := map[string]any{
		"objective":        "describe image",
		"context":          "background",
		"deliverable":      "description",
		"constraints":      []any{},
		"success_criteria": []any{},
		"checks":           []any{},
		"image_id":         ref.ID,
	}
	if _, err := newVisionHandler(deps)(context.Background(), input); err != nil {
		t.Fatalf("handler returned error: %v", err)
	}
	if startedAgentID == "" {
		t.Fatal("started event did not include agent ID")
	}
	if got := runCount.Load(); got != 0 {
		t.Fatalf("runner called %d times, want 0", got)
	}
	if got := sup.traceStore().fields(startedAgentID); got != nil {
		t.Fatalf("trace fields(%q) = %v, want nil", startedAgentID, got)
	}
}

func TestVisionHandler_ContextFromAppendsSection(t *testing.T) {
	dir := t.TempDir()
	imgPath := filepath.Join(dir, "test.png")
	if err := os.WriteFile(imgPath, []byte("fake-png-content"), 0o600); err != nil {
		t.Fatalf("write temp image: %v", err)
	}
	store := agent.NewImageStore(dir)
	ref := store.Register(imgPath, "image/png", 10, 20, 15)
	s := NewSupervisor(SupervisorOptions{MaxParallel: 1})
	scope := newOutputScope(s)
	record := completeRecord("child-2", "explore", "the image shows a cat")
	putOutputRecord(t, s, scope, record)

	var captured agent.RunRequest
	deps := minimalDeps(&mockRunner{runFunc: func(_ context.Context, req agent.RunRequest) (agent.RunState, error) {
		captured = req
		return successRunState(), nil
	}})
	deps.ImageStore = store
	deps.Supervisor = s
	deps.GroupScope = scope

	input := contextFromTestInput()
	input["image_id"] = ref.ID
	input["context_from"] = []any{"child-2"}
	res, err := newVisionHandler(deps)(batchCtx(testBatchID(9)), input)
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
	if run := recorded.Runs[0]; run.Message != "" || !reflect.DeepEqual(run.ContextFrom, []string{"child-2"}) {
		t.Fatalf("initial run = %+v, want no message and the validated references", run)
	}
}

func TestVisionHandler_ContextFromFailureSkipsDispatch(t *testing.T) {
	dir := t.TempDir()
	imgPath := filepath.Join(dir, "test.png")
	if err := os.WriteFile(imgPath, []byte("fake-png-content"), 0o600); err != nil {
		t.Fatalf("write temp image: %v", err)
	}
	store := agent.NewImageStore(dir)
	ref := store.Register(imgPath, "image/png", 10, 20, 15)

	deps := minimalDeps(&mockRunner{runFunc: func(_ context.Context, _ agent.RunRequest) (agent.RunState, error) {
		t.Fatal("runner called after a context_from rejection")
		return agent.RunState{}, nil
	}})
	deps.ImageStore = store
	s := NewSupervisor(SupervisorOptions{MaxParallel: 1})
	deps.Supervisor = s
	deps.GroupScope = newOutputScope(s)

	input := contextFromTestInput()
	input["image_id"] = ref.ID
	input["context_from"] = []any{"child-9"}
	_, err := newVisionHandler(deps)(batchCtx(testBatchID(9)), input)
	if err == nil || !strings.Contains(err.Error(), "sub_agent: context_from rejected, nothing was dispatched:") {
		t.Fatalf("handler error = %v, want a context_from rejection", err)
	}
	if !tool.IsModelGuidance(err) {
		t.Fatal("context_from rejection is not model guidance")
	}
	if s.HasPending() {
		t.Fatal("context_from rejection enqueued a child")
	}
}
