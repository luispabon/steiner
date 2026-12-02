package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/luispabon/steiner/internal/output"
	"github.com/luispabon/steiner/internal/prompt"

	"github.com/luispabon/steiner/internal/provider"
	"github.com/luispabon/steiner/internal/tool"
)

type parallelTestExecutor struct {
	fn func(context.Context, string) (any, error)
}

func (e parallelTestExecutor) Execute(ctx context.Context, name, _ string, _ map[string]any) (any, error) {
	return e.fn(ctx, name)
}

func parallelCalls(names ...string) provider.ChatResponse {
	calls := make([]provider.ToolCall, len(names))
	for i, name := range names {
		calls[i] = provider.ToolCall{ID: name, Name: name}
	}
	return provider.ChatResponse{Message: provider.Message{ToolCalls: calls}}
}

func runParallel(t *testing.T, req RunRequest, names ...string) RunState {
	t.Helper()
	req.Events = output.NoopSink{}
	p := newTurnProgressor(req, prompt.AssemblyOptions{}, nil)
	return p.executeToolCalls(context.Background(), RunState{Lineage: newConversationLineage(nil)}, parallelCalls(names...)).State
}

func parallelContents(state RunState) []string {
	var out []string
	for _, msg := range state.Conversation {
		if msg.Role == MessageRoleTool {
			out = append(out, msg.Content)
		}
	}
	return out
}

func TestExecuteToolCalls_ParallelReversedCompletionAppliesInOrder(t *testing.T) {
	entered := make(chan string, 2)
	allowA := make(chan struct{})
	releaseB := make(chan struct{})
	bDone := make(chan struct{})
	executor := parallelTestExecutor{fn: func(ctx context.Context, name string) (any, error) {
		entered <- name
		release := allowA
		if name == "b" {
			release = releaseB
		}
		select {
		case <-release:
			if name == "b" {
				close(bDone)
			}
			return name, nil
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}}
	var events []output.Event
	p := newTurnProgressor(RunRequest{Executor: executor, ParallelClassOf: func(string) ParallelClass { return ParallelClassTool }, MaxParallelTools: 2, Events: output.SinkFunc(func(e output.Event) { events = append(events, e) })}, prompt.AssemblyOptions{}, nil)
	done := make(chan RunState, 1)
	go func() {
		done <- p.executeToolCalls(context.Background(), RunState{Lineage: newConversationLineage(nil)}, parallelCalls("a", "b")).State
	}()
	got := make([]string, 2)
	timeout := time.After(5 * time.Second)
	for i := 0; i < 2; i++ {
		select {
		case got[i] = <-entered:
		case <-timeout:
			t.Fatal("both calls did not enter within timeout")
		}
	}
	if (got[0] != "a" && got[0] != "b") || got[0] == got[1] {
		t.Fatalf("entered calls = %v, want both calls", got)
	}
	close(releaseB)
	select {
	case <-bDone:
	case <-time.After(5 * time.Second):
		t.Fatal("b did not finish before a was released")
	}
	close(allowA)
	var state RunState
	select {
	case state = <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("executeToolCalls did not complete within timeout")
	}
	if got := parallelContents(state); !equalStrings(got, []string{"a", "b"}) {
		t.Fatalf("contents = %v, want [a b]", got)
	}
}

func TestUndispatchedDelegationOutcomesCarryRejectedMetadata(t *testing.T) {
	classifier := func(name string) ParallelClass {
		if strings.HasPrefix(name, "delegate") {
			return ParallelClassDelegation
		}
		return ParallelClassTool
	}
	t.Run("serial remaining calls", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		var events []output.Event
		req := RunRequest{
			Executor:        parallelTestExecutor{fn: func(context.Context, string) (any, error) { cancel(); return nil, context.Canceled }},
			ParallelClassOf: classifier, MaxParallelDelegations: 1,
			Events: output.SinkFunc(func(event output.Event) { events = append(events, event) }),
		}
		p := newTurnProgressor(req, prompt.AssemblyOptions{}, nil)
		state := p.executeToolCalls(ctx, cancelDrainState("first", "delegate-waiting"), parallelCalls("first", "delegate-waiting")).State
		assertRejectedDelegationMessage(t, state, "delegate-waiting")
		assertRejectedFinishedEvent(t, events, "delegate-waiting")
	})
	t.Run("parallel gate waiting calls", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		entered := make(chan string, 2)
		var events []output.Event
		req := RunRequest{
			Executor: parallelTestExecutor{fn: func(ctx context.Context, name string) (any, error) {
				entered <- name
				<-ctx.Done()
				return nil, ctx.Err()
			}},
			ParallelClassOf: classifier, MaxParallelDelegations: 2,
			Events: output.SinkFunc(func(event output.Event) { events = append(events, event) }),
		}
		p := newTurnProgressor(req, prompt.AssemblyOptions{}, nil)
		done := make(chan RunState, 1)
		go func() {
			done <- p.executeToolCalls(ctx, cancelDrainState("delegate-first", "delegate-second", "delegate-waiting"), parallelCalls("delegate-first", "delegate-second", "delegate-waiting")).State
		}()
		for range 2 {
			select {
			case <-entered:
			case <-time.After(5 * time.Second):
				t.Fatal("parallel delegation calls did not occupy both slots")
			}
		}
		cancel()
		var state RunState
		select {
		case state = <-done:
		case <-time.After(5 * time.Second):
			t.Fatal("tool calls did not finish after cancellation")
		}
		assertRejectedDelegationMessage(t, state, "delegate-waiting")
		assertRejectedFinishedEvent(t, events, "delegate-waiting")
	})
}

func assertRejectedDelegationMessage(t *testing.T, state RunState, callID string) {
	t.Helper()
	for _, msg := range state.Conversation {
		if msg.ToolCallID == callID {
			if msg.DelegationAdmission == nil || msg.DelegationAdmission.Status != tool.DelegationAdmissionRejected {
				t.Fatalf("message admission = %#v", msg.DelegationAdmission)
			}
			return
		}
	}
	t.Fatalf("tool message for %s missing, conversation=%#v lineage=%#v", callID, state.Conversation, state.Lineage.FullMessages())
}

func assertRejectedFinishedEvent(t *testing.T, events []output.Event, callID string) {
	t.Helper()
	for _, event := range events {
		if event.Type == output.EventTypeToolCallFinished {
			payload := event.Payload.(output.ToolCallFinishedEvent)
			if payload.CallID == callID {
				if payload.DelegationAdmission == nil || payload.DelegationAdmission.Status != tool.DelegationAdmissionRejected {
					t.Fatalf("finished event admission = %#v", payload.DelegationAdmission)
				}
				return
			}
		}
	}
	t.Fatalf("finished event for %s missing", callID)
}

func TestExecuteToolCalls_NilParallelToolIsSerial(t *testing.T) {
	var order []string
	state := runParallel(t, RunRequest{Executor: parallelTestExecutor{fn: func(_ context.Context, name string) (any, error) {
		order = append(order, name)
		return name, nil
	}}}, "a", "b")
	if !equalStrings(order, []string{"a", "b"}) || !equalStrings(parallelContents(state), []string{"a", "b"}) {
		t.Fatalf("order=%v contents=%v, want serial call order and results", order, parallelContents(state))
	}
}

func TestExecuteToolCalls_MaxParallelOneHasSerialEvents(t *testing.T) {
	var events []output.Event
	req := RunRequest{Executor: parallelTestExecutor{fn: func(_ context.Context, name string) (any, error) { return name, nil }}, ParallelClassOf: func(string) ParallelClass { return ParallelClassTool }, MaxParallelTools: 1, Events: output.SinkFunc(func(e output.Event) { events = append(events, e) })}
	p := newTurnProgressor(req, prompt.AssemblyOptions{}, nil)
	p.executeToolCalls(context.Background(), RunState{Lineage: newConversationLineage(nil)}, parallelCalls("a", "b"))
	want := []string{output.EventTypeToolCallStarted, output.EventTypeToolCallFinished, output.EventTypeToolCallStarted, output.EventTypeToolCallFinished}
	if got := eventTypes(events); !equalStrings(got, want) {
		t.Fatalf("events = %v, want serial sequence %v", got, want)
	}
}

func TestExecuteToolCalls_UnboundedBatchAllInFlight(t *testing.T) {
	const n = 4
	var entered int32
	barrier := make(chan struct{})
	executor := parallelTestExecutor{fn: func(ctx context.Context, name string) (any, error) {
		atomic.AddInt32(&entered, 1)
		select {
		case <-barrier:
			return name, nil
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}}
	p := newTurnProgressor(RunRequest{Executor: executor, ParallelClassOf: func(string) ParallelClass { return ParallelClassTool }, MaxParallelTools: n}, prompt.AssemblyOptions{}, nil)
	done := make(chan RunState, 1)
	go func() {
		done <- p.executeToolCalls(context.Background(), RunState{Lineage: newConversationLineage(nil)}, parallelCalls("a", "b", "c", "d")).State
	}()
	runtime.Gosched()
	if !waitForAtomic(t, &entered, n) {
		return
	}
	close(barrier)
	if got := parallelContents(<-done); len(got) != n {
		t.Fatalf("results=%v, want %d", got, n)
	}
}

func waitForAtomic(t *testing.T, value *int32, want int32) bool {
	t.Helper()
	for i := 0; i < 100000; i++ {
		if atomic.LoadInt32(value) >= want {
			return true
		}
		runtime.Gosched()
	}
	t.Fatalf("counter did not reach %d, got %d", want, atomic.LoadInt32(value))
	return false
}

func TestExecuteToolCalls_MixedEligibleRunsPreserveOrder(t *testing.T) {
	var mu sync.Mutex
	var entered []string
	release := make(chan struct{})
	executor := parallelTestExecutor{fn: func(_ context.Context, name string) (any, error) {
		mu.Lock()
		runtime.Gosched()
		entered = append(entered, name)
		mu.Unlock()
		if name == "a" || name == "b" {
			<-release
		}
		return name, nil
	}}
	p := newTurnProgressor(RunRequest{Executor: executor, ParallelClassOf: func(name string) ParallelClass {
		if name != "x" {
			return ParallelClassTool
		}
		return ParallelClassNone
	}, MaxParallelTools: 2}, prompt.AssemblyOptions{}, nil)
	done := make(chan RunState, 1)
	go func() {
		done <- p.executeToolCalls(context.Background(), RunState{Lineage: newConversationLineage(nil)}, parallelCalls("a", "b", "x", "c")).State
	}()
	for i := 0; i < 100000; i++ {
		mu.Lock()
		count := len(entered)
		mu.Unlock()
		runtime.Gosched()
		if count == 2 {
			break
		}
		if i == 99999 {
			t.Fatalf("eligible calls did not overlap: entered=%v", entered)
		}
	}
	close(release)
	state := <-done
	if got := parallelContents(state); !equalStrings(got, []string{"a", "b", "x", "c"}) {
		t.Fatalf("contents=%v", got)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(entered) < 3 || entered[2] != "x" {
		t.Fatalf("executor order=%v, want x after eligible run", entered)
	}
}

func TestParallelRunLength_ReadsBreakOnNonParallelSafeName(t *testing.T) {
	readOnly := func(name string) ParallelClass {
		if name == "read" || name == "grep" {
			return ParallelClassTool
		}
		return ParallelClassNone
	}
	calls := parallelCalls("read", "read", "mutate", "read").Message.ToolCalls
	p := newTurnProgressor(RunRequest{ParallelClassOf: readOnly, MaxParallelTools: 2}, prompt.AssemblyOptions{}, nil)

	if got := p.parallelRunLength(calls, 0); got != 2 {
		t.Fatalf("parallelRunLength(0) = %d, want 2 (reads batch, mutate is not parallel-safe)", got)
	}
	if got := p.parallelRunLength(calls, 2); got != 1 {
		t.Fatalf("parallelRunLength(2) = %d, want 1 (mutate always runs alone)", got)
	}
	if got := p.parallelRunLength(calls, 3); got != 1 {
		t.Fatalf("parallelRunLength(3) = %d, want 1 (trailing lone read)", got)
	}
}

func TestExecuteToolCalls_GrepBatchExecutesConcurrently(t *testing.T) {
	const n = 4
	var maxInFlight, inFlight int32
	barrier := make(chan struct{})
	executor := parallelTestExecutor{fn: func(_ context.Context, name string) (any, error) {
		current := atomic.AddInt32(&inFlight, 1)
		for {
			old := atomic.LoadInt32(&maxInFlight)
			if current <= old || atomic.CompareAndSwapInt32(&maxInFlight, old, current) {
				break
			}
		}
		<-barrier
		atomic.AddInt32(&inFlight, -1)
		return name, nil
	}}
	p := newTurnProgressor(RunRequest{Executor: executor, ParallelClassOf: func(name string) ParallelClass {
		if name == "grep" {
			return ParallelClassTool
		}
		return ParallelClassNone
	}, MaxParallelTools: n}, prompt.AssemblyOptions{}, nil)
	done := make(chan RunState, 1)
	go func() {
		done <- p.executeToolCalls(context.Background(), RunState{Lineage: newConversationLineage(nil)}, parallelCalls("grep", "grep", "grep", "grep")).State
	}()
	if !waitForAtomic(t, &inFlight, n) {
		return
	}
	close(barrier)
	if got := parallelContents(<-done); len(got) != n {
		t.Fatalf("results=%v, want %d", got, n)
	}
	if atomic.LoadInt32(&maxInFlight) != n {
		t.Fatalf("max in-flight=%d, want %d (all grep calls run concurrently)", maxInFlight, n)
	}
}

func TestExecuteToolCalls_MiddleWorkflowHandoffStopsLaterResults(t *testing.T) {
	entered := make(chan string, 3)
	middleDone := make(chan struct{})
	executor := parallelTestExecutor{fn: func(_ context.Context, name string) (any, error) {
		entered <- name
		if name != "stop" {
			<-middleDone
			return name, nil
		}
		seen := map[string]bool{}
		for !seen["a"] || !seen["c"] {
			seen[<-entered] = true
		}
		close(middleDone)
		return tool.WorkflowHandoffAccepted{Transition: tool.WorkflowHandoffTransition{Next: "implement"}}, nil
	}}
	p := newTurnProgressor(RunRequest{Executor: executor, ParallelClassOf: func(string) ParallelClass { return ParallelClassTool }, MaxParallelTools: 3}, prompt.AssemblyOptions{}, nil)
	done := make(chan turnOutcome, 1)
	go func() {
		done <- p.executeToolCalls(context.Background(), RunState{Lineage: newConversationLineage(nil)}, parallelCalls("a", "stop", "c"))
	}()
	var outcome turnOutcome
	select {
	case outcome = <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("batch did not complete concurrently")
	}
	if !outcome.Stop || outcome.State.StopReason != StopReasonWorkflowHandoff || !equalStrings(parallelContents(outcome.State), []string{"a"}) {
		t.Fatalf("stop=%v reason=%q contents=%v", outcome.Stop, outcome.State.StopReason, parallelContents(outcome.State))
	}
}

func TestExecuteToolCalls_CancelledBatchExitsAllExecutors(t *testing.T) {
	var inFlight int32
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	executor := parallelTestExecutor{fn: func(ctx context.Context, _ string) (any, error) {
		atomic.AddInt32(&inFlight, 1)
		defer atomic.AddInt32(&inFlight, -1)
		<-ctx.Done()
		return nil, ctx.Err()
	}}
	p := newTurnProgressor(RunRequest{Executor: executor, ParallelClassOf: func(string) ParallelClass { return ParallelClassTool }, MaxParallelTools: 2}, prompt.AssemblyOptions{}, nil)
	done := make(chan turnOutcome, 1)
	go func() {
		done <- p.executeToolCalls(ctx, RunState{Lineage: newConversationLineage(nil)}, parallelCalls("a", "b", "c", "d"))
	}()
	if !waitForAtomic(t, &inFlight, 2) {
		return
	}
	cancel()
	outcome := <-done
	if atomic.LoadInt32(&inFlight) != 0 || !outcome.Stop || len(outcome.State.Conversation) != 0 {
		t.Fatalf("inFlight=%d stop=%v conversation=%v", inFlight, outcome.Stop, outcome.State.Conversation)
	}
}

func TestExecuteToolCalls_MaxParallelToolsBounded(t *testing.T) {
	var inFlight, max int32
	barrier := make(chan struct{})
	executor := parallelTestExecutor{fn: func(_ context.Context, name string) (any, error) {
		current := atomic.AddInt32(&inFlight, 1)
		for {
			old := atomic.LoadInt32(&max)
			if current <= old || atomic.CompareAndSwapInt32(&max, old, current) {
				break
			}
		}
		<-barrier
		atomic.AddInt32(&inFlight, -1)
		return name, nil
	}}
	p := newTurnProgressor(RunRequest{Executor: executor, ParallelClassOf: func(string) ParallelClass { return ParallelClassTool }, MaxParallelTools: 2}, prompt.AssemblyOptions{}, nil)
	done := make(chan RunState, 1)
	go func() {
		done <- p.executeToolCalls(context.Background(), RunState{Lineage: newConversationLineage(nil)}, parallelCalls("a", "b", "c", "d")).State
	}()
	if !waitForAtomic(t, &inFlight, 2) {
		return
	}
	if atomic.LoadInt32(&inFlight) > 2 {
		t.Fatalf("in-flight=%d, want <=2", inFlight)
	}
	close(barrier)
	if got := parallelContents(<-done); len(got) != 4 {
		t.Fatalf("results=%v", got)
	}
	if atomic.LoadInt32(&max) > 2 {
		t.Fatalf("max in-flight=%d, want <=2", max)
	}
}

func TestExecuteToolCalls_SiblingFailureIsolation(t *testing.T) {
	entered := make(chan string, 3)
	done := make(chan string, 3)
	middleDone := make(chan struct{})
	executor := parallelTestExecutor{fn: func(_ context.Context, name string) (any, error) {
		entered <- name
		if name == "bad" {
			seen := map[string]bool{}
			for !seen["a"] || !seen["c"] {
				seen[<-entered] = true
			}
			close(middleDone)
			done <- name
			return nil, errors.New("boom")
		}
		<-middleDone
		done <- name
		return name, nil
	}}
	p := newTurnProgressor(RunRequest{Executor: executor, ParallelClassOf: func(string) ParallelClass { return ParallelClassTool }, MaxParallelTools: 3}, prompt.AssemblyOptions{}, nil)
	result := make(chan RunState, 1)
	go func() {
		result <- p.executeToolCalls(context.Background(), RunState{Lineage: newConversationLineage(nil)}, parallelCalls("a", "bad", "c")).State
	}()
	select {
	case state := <-result:
		got := parallelContents(state)
		if len(got) != 3 || got[0] != "a" || !strings.Contains(got[1], "boom") || got[2] != "c" {
			t.Fatalf("contents=%v, want sibling results around tool error", got)
		}
		for range 3 {
			select {
			case <-done:
			case <-time.After(5 * time.Second):
				t.Fatal("sibling did not complete")
			}
		}
	case <-time.After(5 * time.Second):
		t.Fatal("batch did not complete concurrently")
	}
}

func TestExecuteToolCalls_SharedPreBatchSnapshot(t *testing.T) {
	initial := []Message{{Role: MessageRoleUser, Content: "A"}}
	var mu sync.Mutex
	var snapshots [][]provider.Message
	executor := parallelTestExecutor{fn: func(ctx context.Context, name string) (any, error) {
		snapshot, ok := ConversationSnapshotFromContext(ctx)
		if !ok {
			t.Errorf("%s missing snapshot", name)
		}
		mu.Lock()
		snapshots = append(snapshots, snapshot)
		mu.Unlock()
		return name, nil
	}}
	p := newTurnProgressor(RunRequest{Executor: executor, ParallelClassOf: func(string) ParallelClass { return ParallelClassTool }, MaxParallelTools: 2}, prompt.AssemblyOptions{}, nil)
	state := RunState{Conversation: initial, Lineage: newConversationLineage(initial)}
	parentCalls := []ToolCall{
		{ID: "a", Name: "a", Arguments: map[string]any{}},
		{ID: "b", Name: "b", Arguments: map[string]any{}},
	}
	state.Conversation = append(state.Conversation, Message{Role: MessageRoleAssistant, Content: "work", ToolCalls: parentCalls})
	state.Lineage = newConversationLineage(state.Conversation)
	p.executeToolCalls(context.Background(), state, parallelCalls("a", "b"))
	mu.Lock()
	defer mu.Unlock()
	if len(snapshots) != 2 {
		t.Fatalf("snapshot count = %d, want 2", len(snapshots))
	}
	for _, snapshot := range snapshots {
		if len(snapshot) != 2 || len(snapshot[1].ToolCalls) != 2 || snapshot[1].ToolCalls[0].ID != "a" || snapshot[1].ToolCalls[1].ID != "b" {
			t.Fatalf("snapshot=%#v, want raw assistant with all two calls", snapshot)
		}
	}
}
func TestPrepareTurn_SuccessfulFit(t *testing.T) {
	state := RunState{
		TurnCount:    0,
		Conversation: []Message{{Role: MessageRoleUser, Content: "hello"}},
	}
	req := RunRequest{
		ResolvedModel: provider.ResolvedModel{BackendModelID: "test-model"},
		Prompt: prompt.AssemblyOptions{
			Conversation: []provider.Message{{Role: provider.MessageRoleUser, Content: "hello"}},
		},
		ModelBudget: prompt.ModelTokenBudget{
			ContextSize:         4096,
			MaxCompletionTokens: 256,
		},
		Limits:         Limits{MaxTurns: 2},
		Events:         output.NoopSink{},
		PromptCacheKey: "test-session-key",
	}
	p := newTurnProgressor(req, prompt.AssemblyOptions{}, nil)

	assembly, chatRequest, fit, err := p.prepareTurn(context.Background(), state)
	if err != nil {
		t.Fatalf("prepareTurn() error = %v", err)
	}
	if !fit.Fits {
		t.Fatalf("fit.Fits = false, want true")
	}
	if len(assembly.Messages) == 0 {
		t.Fatalf("assembly has no messages")
	}
	if chatRequest.Model != "test-model" {
		t.Fatalf("chatRequest.Model = %q, want %q", chatRequest.Model, "test-model")
	}
	if chatRequest.PromptCacheKey == "" {
		t.Fatalf("chatRequest.PromptCacheKey = empty, want stable session key")
	}
	if chatRequest.MaxTokens != nil {
		t.Fatalf("chatRequest.MaxTokens = %v, want nil for normal turns", *chatRequest.MaxTokens)
	}
	if fit.ShouldCompact {
		t.Fatal("fit.ShouldCompact = true, want false for a small prompt")
	}
}

func TestFinalizeModelCallState_AccumulatesUsageTokens(t *testing.T) {
	req := RunRequest{
		ResolvedModel: provider.ResolvedModel{BackendModelID: "test-model"},
		Events:        output.NoopSink{},
	}
	p := newTurnProgressor(req, prompt.AssemblyOptions{}, nil)

	tests := []struct {
		name  string
		usage *provider.UsageStats
	}{
		{
			name: "first turn usage",
			usage: &provider.UsageStats{
				PromptTokens:             100,
				CompletionTokens:         5,
				CacheReadInputTokens:     20,
				CacheCreationInputTokens: 3,
			},
		},
		{
			name: "second turn usage",
			usage: &provider.UsageStats{
				PromptTokens:             80,
				CompletionTokens:         2,
				CacheReadInputTokens:     15,
				CacheCreationInputTokens: 1,
			},
		},
		{
			name:  "nil usage after accumulation leaves counters unchanged",
			usage: nil,
		},
	}

	state := RunState{}
	wantInput, wantCacheRead, wantCacheCreate := 0, 0, 0
	for i, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			response := provider.ChatResponse{Usage: tc.usage}
			state, _ = p.finalizeModelCallState(state, i+1, response)
			if tc.usage != nil {
				nonCached := tc.usage.PromptTokens - tc.usage.CacheReadInputTokens - tc.usage.CacheCreationInputTokens
				if nonCached < 0 {
					nonCached = 0
				}
				wantInput += nonCached
				wantCacheRead += tc.usage.CacheReadInputTokens
				wantCacheCreate += tc.usage.CacheCreationInputTokens
			}
			if state.InputTokens != wantInput {
				t.Errorf("state.InputTokens = %d, want %d", state.InputTokens, wantInput)
			}
			if state.CacheReadTokens != wantCacheRead {
				t.Errorf("state.CacheReadTokens = %d, want %d", state.CacheReadTokens, wantCacheRead)
			}
			if state.CacheCreateTokens != wantCacheCreate {
				t.Errorf("state.CacheCreateTokens = %d, want %d", state.CacheCreateTokens, wantCacheCreate)
			}
		})
	}
}

func TestPrepareTurn_PromptCacheKeyStableAcrossCalls(t *testing.T) {
	state := RunState{
		TurnCount:    0,
		Conversation: []Message{{Role: MessageRoleUser, Content: "hello"}},
	}
	req := RunRequest{
		ResolvedModel: provider.ResolvedModel{BackendModelID: "test-model"},
		Prompt: prompt.AssemblyOptions{
			Conversation: []provider.Message{{Role: provider.MessageRoleUser, Content: "hello"}},
		},
		ModelBudget: prompt.ModelTokenBudget{
			ContextSize:         4096,
			MaxCompletionTokens: 256,
		},
		Limits:         Limits{MaxTurns: 2},
		Events:         output.NoopSink{},
		PromptCacheKey: "test-session-key",
	}
	p := newTurnProgressor(req, prompt.AssemblyOptions{}, nil)

	_, firstRequest, _, err := p.prepareTurn(context.Background(), state)
	if err != nil {
		t.Fatalf("prepareTurn() first call error = %v", err)
	}
	_, secondRequest, _, err := p.prepareTurn(context.Background(), state)
	if err != nil {
		t.Fatalf("prepareTurn() second call error = %v", err)
	}
	if firstRequest.PromptCacheKey == "" {
		t.Fatal("firstRequest.PromptCacheKey = empty, want stable session key")
	}
	if secondRequest.PromptCacheKey == "" {
		t.Fatal("secondRequest.PromptCacheKey = empty, want stable session key")
	}
	if firstRequest.PromptCacheKey != secondRequest.PromptCacheKey {
		t.Fatalf("prompt cache key changed between calls: %q != %q", firstRequest.PromptCacheKey, secondRequest.PromptCacheKey)
	}
}

func TestPrepareTurn_FitFailure(t *testing.T) {
	state := RunState{
		TurnCount:    0,
		Conversation: []Message{{Role: MessageRoleUser, Content: "hello world this message is too long to fit"}},
	}
	req := RunRequest{
		ResolvedModel: provider.ResolvedModel{BackendModelID: "test-model"},
		Prompt: prompt.AssemblyOptions{
			Conversation: []provider.Message{{Role: provider.MessageRoleUser, Content: "hello world this message is too long to fit"}},
		},
		ModelBudget: prompt.ModelTokenBudget{
			ContextSize:         1,
			MaxCompletionTokens: 1,
		},
		Limits: Limits{MaxTurns: 2},
		Events: output.NoopSink{},
	}
	p := newTurnProgressor(req, prompt.AssemblyOptions{}, nil)

	_, _, fit, err := p.prepareTurn(context.Background(), state)
	if err != nil {
		t.Fatalf("prepareTurn() error = %v", err)
	}

	if fit.Fits {
		t.Fatalf("fit.Fits = true, want false")
	}
	if !fit.ShouldCompact {
		t.Fatal("fit.ShouldCompact = false, want true when the hard prompt limit is exceeded")
	}
}

func TestPrepareTurn_RequestsCompactionAtSeventyPercentUsage(t *testing.T) {
	state := RunState{
		TurnCount:    0,
		Conversation: []Message{{Role: MessageRoleUser, Content: "hello"}},
	}
	req := RunRequest{
		ResolvedModel: provider.ResolvedModel{BackendModelID: "test-model"},
		Prompt: prompt.AssemblyOptions{
			Conversation: []provider.Message{{Role: provider.MessageRoleUser, Content: "hello"}},
		},
		ModelBudget: prompt.ModelTokenBudget{
			ContextSize: 4096,
		},
		Limits: Limits{MaxTurns: 2},
		Events: output.NoopSink{},
	}
	p := newTurnProgressor(req, prompt.AssemblyOptions{}, nil)

	_, _, fit, err := p.prepareTurn(context.Background(), state)
	if err != nil {
		t.Fatalf("prepareTurn() baseline error = %v", err)
	}

	threshReq := req
	threshReq.ModelBudget.ContextSize = int(float64(fit.EstimatedPromptTokens) / 0.70)
	p2 := newTurnProgressor(threshReq, prompt.AssemblyOptions{}, nil)

	_, _, thresholdFit, err := p2.prepareTurn(context.Background(), state)
	if err != nil {
		t.Fatalf("prepareTurn() threshold error = %v", err)
	}
	if !thresholdFit.ShouldCompact {
		t.Fatalf("fit.ShouldCompact = false, want true at >=70%% prompt usage")
	}
	if !thresholdFit.Fits {
		t.Fatalf("fit.Fits = false, want true when the prompt still hard-fits")
	}
}

func TestHandleCompaction_CompactsAndRetries(t *testing.T) {
	providerStub := &fakeProvider{
		responses: []provider.ChatResponse{
			{
				Message: provider.Message{
					Role:    provider.MessageRoleAssistant,
					Content: "compacted summary of the conversation",
				},
				FinishReason: "stop",
			},
		},
	}

	state := RunState{
		TurnCount: 0,
		Conversation: []Message{
			{Role: MessageRoleUser, Content: "hello"},
			{Role: MessageRoleAssistant, Content: "world"},
		},
		Lineage: newConversationLineage([]Message{
			{Role: MessageRoleUser, Content: "hello"},
			{Role: MessageRoleAssistant, Content: "world"},
		}),
	}

	req := RunRequest{
		Provider: providerStub,
		Executor: &fakeExecutor{execute: func(_ context.Context, _ string, _ map[string]any) (any, error) {
			return map[string]any{}, nil
		}},
		ModelBudget: prompt.ModelTokenBudget{
			ContextSize:         10,
			MaxCompletionTokens: 5,
			SummaryMaxTokens:    5,
		},
		Events: output.NoopSink{},
	}

	p := newTurnProgressor(req, prompt.AssemblyOptions{}, func(_ context.Context, _ RunRequest, _ *RunState, _ int, _ *prompt.RequestTokenBudget, _ map[string]bool, _ *int) (bool, bool, string, error) {
		return false, false, "", fmt.Errorf("compaction cannot solve this request: no valid candidates")
	})

	fit := prompt.RequestTokenBudget{
		ContextSize: 10,
		TotalTokens: 100,
		Fits:        false,
	}

	outcome := p.handleCompaction(context.Background(), state, fit)

	if outcome.Error == nil {
		t.Fatal("handleCompaction() error = nil, want non-nil")
	}
	if !strings.Contains(outcome.Error.Error(), "compaction cannot solve this request") {
		t.Fatalf("handleCompaction() error = %q, want irreducible compaction failure", outcome.Error)
	}
	if !outcome.Stop {
		t.Fatalf("outcome.Stop = false, want true")
	}
}

func TestHandleCompaction_ProviderError(t *testing.T) {
	providerStub := &fakeProvider{
		chatFn: func(_ context.Context, _ provider.ChatRequest) (provider.ChatResponse, error) {
			return provider.ChatResponse{}, fmt.Errorf("compaction provider unavailable")
		},
	}

	state := RunState{
		TurnCount: 0,
		Conversation: []Message{
			{Role: MessageRoleUser, Content: "hello"},
			{Role: MessageRoleAssistant, Content: "world"},
		},
		Lineage: newConversationLineage([]Message{
			{Role: MessageRoleUser, Content: "hello"},
			{Role: MessageRoleAssistant, Content: "world"},
		}),
	}

	req := RunRequest{
		Provider: providerStub,
		Executor: &fakeExecutor{execute: func(_ context.Context, _ string, _ map[string]any) (any, error) {
			return map[string]any{}, nil
		}},
		ModelBudget: prompt.ModelTokenBudget{
			ContextSize:         4096,
			MaxCompletionTokens: 256,
			SummaryMaxTokens:    256,
		},
		Events: output.NoopSink{},
	}

	p := newTurnProgressor(req, prompt.AssemblyOptions{}, func(_ context.Context, _ RunRequest, _ *RunState, _ int, _ *prompt.RequestTokenBudget, _ map[string]bool, _ *int) (bool, bool, string, error) {
		return false, false, "", fmt.Errorf("compaction provider unavailable")
	})

	fit := prompt.RequestTokenBudget{
		ContextSize: 4096,
		TotalTokens: 100,
		Fits:        false,
	}

	outcome := p.handleCompaction(context.Background(), state, fit)

	if outcome.Error == nil {
		t.Fatal("handleCompaction() error = nil, want error")
	}
	if !outcome.Stop {
		t.Fatalf("outcome.Stop = false, want true")
	}
}

func TestHandleCompaction_NoCandidate(t *testing.T) {
	state := RunState{
		TurnCount: 0,
		Conversation: []Message{
			{Role: MessageRoleUser, Content: "hello"},
		},
		Lineage: newConversationLineage([]Message{
			{Role: MessageRoleUser, Content: "hello"},
		}),
	}

	req := RunRequest{
		Provider: &fakeProvider{},
		Executor: &fakeExecutor{execute: func(_ context.Context, _ string, _ map[string]any) (any, error) {
			return map[string]any{}, nil
		}},
		ModelBudget: prompt.ModelTokenBudget{
			ContextSize:         4096,
			MaxCompletionTokens: 256,
		},
		Events: output.NoopSink{},
	}

	key := compactionCandidateKey(ConversationCandidate{
		GenerationID: 1,
		View:         ConversationViewFull,
	})
	p := newTurnProgressor(req, prompt.AssemblyOptions{}, func(_ context.Context, _ RunRequest, _ *RunState, _ int, _ *prompt.RequestTokenBudget, _ map[string]bool, _ *int) (bool, bool, string, error) {
		return false, false, "", nil
	})
	p.compactionHistory[key] = true

	fit := prompt.RequestTokenBudget{
		ContextSize: 4096,
		TotalTokens: 100,
		Fits:        false,
	}

	outcome := p.handleCompaction(context.Background(), state, fit)

	if outcome.Error == nil {
		t.Fatal("handleCompaction() error = nil, want error")
	}
	if !strings.Contains(outcome.Error.Error(), "exceeds context window") {
		t.Fatalf("outcome.Error = %q, want 'exceeds context window'", outcome.Error)
	}
	if !outcome.Stop {
		t.Fatalf("outcome.Stop = false, want true")
	}
}

func TestHandleCompaction_SuccessfulCompactionRetries(t *testing.T) {
	state := RunState{
		TurnCount: 0,
		Conversation: []Message{
			{Role: MessageRoleUser, Content: "hello"},
			{Role: MessageRoleAssistant, Content: "world"},
		},
		Lineage: newConversationLineage([]Message{
			{Role: MessageRoleUser, Content: "hello"},
			{Role: MessageRoleAssistant, Content: "world"},
		}),
	}

	req := RunRequest{
		Events: output.NoopSink{},
	}

	compactFn := func(_ context.Context, _ RunRequest, state *RunState, _ int, _ *prompt.RequestTokenBudget, _ map[string]bool, compactionCount *int) (bool, bool, string, error) {
		state.Conversation = []Message{{Role: MessageRoleAssistant, Content: "compacted summary"}}
		state.Lineage = newConversationLineage(state.Conversation)
		*compactionCount++
		return true, true, "", nil
	}
	p := newTurnProgressor(req, prompt.AssemblyOptions{}, compactFn)

	fit := prompt.RequestTokenBudget{
		ContextSize: 10,
		TotalTokens: 100,
		Fits:        false,
	}

	outcome := p.handleCompaction(context.Background(), state, fit)

	if !outcome.Retry {
		t.Fatal("outcome.Retry = false, want true")
	}
	if outcome.Stop {
		t.Fatal("outcome.Stop = true, want false")
	}
	if outcome.Error != nil {
		t.Fatalf("outcome.Error = %v, want nil", outcome.Error)
	}
	if len(outcome.State.Conversation) != 1 || outcome.State.Conversation[0].Content != "compacted summary" {
		t.Fatalf("outcome.State.Conversation = %#v, want single compacted message", outcome.State.Conversation)
	}
	if p.compactionCount != 1 {
		t.Fatalf("p.compactionCount = %d, want 1", p.compactionCount)
	}
}

// TestAdvance_ContextGenerationTracksCompactionCount proves each turn stamps the
// compactions applied so far in the run, so the turn after a compaction reports
// the incremented generation its cache diagnostics carry.
func TestAdvance_ContextGenerationTracksCompactionCount(t *testing.T) {
	compacted := false
	compactFn := func(_ context.Context, _ RunRequest, state *RunState, _ int, _ *prompt.RequestTokenBudget, _ map[string]bool, compactionCount *int) (bool, bool, string, error) {
		if compacted {
			return false, false, "no candidates left", nil
		}
		compacted = true
		state.Conversation = []Message{{Role: MessageRoleAssistant, Content: "compacted summary"}}
		state.Lineage = newConversationLineage(state.Conversation)
		*compactionCount++
		return true, true, "", nil
	}

	calls := 0
	providerStub := &fakeProvider{chatFn: func(context.Context, provider.ChatRequest) (provider.ChatResponse, error) {
		calls++
		return provider.ChatResponse{
			Message:      provider.Message{Role: provider.MessageRoleAssistant, Content: "ok"},
			FinishReason: "stop",
			Usage:        &provider.UsageStats{PromptTokens: 10, CompletionTokens: 1},
		}, nil
	}}
	req := RunRequest{
		Provider: providerStub,
		Executor: &fakeExecutor{},
		Prompt: prompt.AssemblyOptions{
			Conversation:              []provider.Message{{Role: provider.MessageRoleUser, Content: "hello"}},
			ProjectContextBudgetBytes: 128,
		},
		ModelBudget: prompt.ModelTokenBudget{
			ContextSize:               4096,
			MaxCompletionTokens:       256,
			CompactionThresholdTokens: 1,
		},
		ResolvedModel: provider.ResolvedModel{BackendModelID: "test-model"},
		Limits:        Limits{MaxTurns: 2},
		Events:        output.NoopSink{},
	}
	state := RunState{
		Conversation: []Message{{Role: MessageRoleUser, Content: "hello"}},
		Lineage:      newConversationLineage([]Message{{Role: MessageRoleUser, Content: "hello"}}),
	}
	p := newTurnProgressor(req, prompt.AssemblyOptions{}, compactFn)

	first := p.advance(context.Background(), state)
	if !first.Retry {
		t.Fatalf("first advance Retry = false, want a retry after the compaction; outcome = %+v", first)
	}
	if p.compactionCount != 1 {
		t.Fatalf("p.compactionCount = %d, want 1 after the compaction", p.compactionCount)
	}
	if p.request.contextGeneration != 0 {
		t.Fatalf("contextGeneration = %d on the turn issued before the compaction, want 0", p.request.contextGeneration)
	}

	second := p.advance(context.Background(), first.State)
	if second.Error != nil {
		t.Fatalf("second advance error = %v, want nil", second.Error)
	}
	if calls != 1 {
		t.Fatalf("model calls = %d, want 1", calls)
	}
	if p.request.contextGeneration != 1 {
		t.Fatalf("contextGeneration = %d with compactionCount %d, want the turn after the compaction to stamp 1", p.request.contextGeneration, p.compactionCount)
	}
}

func TestPrepareTurn_AssemblyErrorPropagates(t *testing.T) {
	state := RunState{
		TurnCount:    0,
		Conversation: []Message{{Role: MessageRoleUser, Content: "hello"}},
	}
	// Set a project context budget of 0 bytes to avoid assembly errors.
	req := RunRequest{
		ResolvedModel: provider.ResolvedModel{BackendModelID: "test-model"},
		Prompt: prompt.AssemblyOptions{
			Conversation: []provider.Message{{Role: provider.MessageRoleUser, Content: "hello"}},
		},
		ModelBudget: prompt.ModelTokenBudget{
			ContextSize:         4096,
			MaxCompletionTokens: 256,
		},
		Limits: Limits{MaxTurns: 2},
		Events: output.NoopSink{},
	}
	p := newTurnProgressor(req, prompt.AssemblyOptions{}, nil)

	// A canceled context should cause prompt.Assemble to fail.
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	_, _, _, err := p.prepareTurn(ctx, state)
	if err == nil {
		t.Fatal("prepareTurn() error = nil, want error from canceled context")
	}
}

func TestAdvance_AssistantOnlyStops(t *testing.T) {
	providerStub := &fakeProvider{
		responses: []provider.ChatResponse{
			{
				Message: provider.Message{
					Role:    provider.MessageRoleAssistant,
					Content: "hello",
				},
				FinishReason: "stop",
				Usage:        &provider.UsageStats{TotalTokens: 2, CompletionTokens: 2},
			},
		},
	}
	state := RunState{
		TurnCount:    0,
		Conversation: []Message{{Role: MessageRoleUser, Content: "hi"}},
		Lineage:      newConversationLineage([]Message{{Role: MessageRoleUser, Content: "hi"}}),
	}
	req := RunRequest{
		Provider: providerStub,
		Executor: &fakeExecutor{},
		Prompt: prompt.AssemblyOptions{
			Conversation: []provider.Message{
				{Role: provider.MessageRoleUser, Content: "hi"},
			},
			ProjectContextBudgetBytes: 128,
		},
		ModelBudget: prompt.ModelTokenBudget{
			ContextSize:         4096,
			MaxCompletionTokens: 256,
		},
		ResolvedModel: provider.ResolvedModel{BackendModelID: "test-model"},
		Limits:        Limits{MaxTurns: 2},
	}
	var events []output.Event
	req.Events = output.SinkFunc(func(event output.Event) { events = append(events, event) })

	p := newTurnProgressor(req, prompt.AssemblyOptions{}, nil)

	outcome := p.advance(context.Background(), state)

	if !outcome.Stop {
		t.Fatalf("outcome.Stop = false, want true")
	}
	if outcome.State.StopReason != StopReasonComplete {
		t.Fatalf("StopReason = %q, want %q", outcome.State.StopReason, StopReasonComplete)
	}
	if outcome.State.TurnCount != 1 {
		t.Fatalf("TurnCount = %d, want 1", outcome.State.TurnCount)
	}

	got := eventTypes(events)
	wantSequence := []string{
		output.EventTypeModelCallStarted,
		output.EventTypeAPIRequest,
		output.EventTypeAPIResponse,
		output.EventTypeModelCallFinished,
		output.EventTypeAssistantMessage,
	}
	if !containsSequence(got, wantSequence) {
		t.Fatalf("event types = %v, want sequence %v", got, wantSequence)
	}
}

func TestAdvance_BackendStateWriteBack(t *testing.T) {
	const stored = `{"session":"old"}`
	tests := []struct {
		name     string
		response provider.ChatResponse
		want     string // stored backend state after the turn; "" means nil
	}{
		{
			name:     "nil response state keeps stored state",
			response: provider.ChatResponse{},
			want:     stored,
		},
		{
			name:     "response state replaces stored state",
			response: provider.ChatResponse{BackendState: json.RawMessage(`{"session":"new"}`)},
			want:     `{"session":"new"}`,
		},
		{
			name:     "explicit clear removes stored state",
			response: provider.ChatResponse{ClearBackendState: true},
			want:     "",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			response := tt.response
			response.Message = provider.Message{Role: provider.MessageRoleAssistant, Content: "hello"}
			providerStub := &fakeProvider{responses: []provider.ChatResponse{response}}
			lineage := newConversationLineage([]Message{{Role: MessageRoleUser, Content: "hi"}})
			lineage.Generations[0].BackendState = json.RawMessage(stored)
			state := RunState{
				Conversation: []Message{{Role: MessageRoleUser, Content: "hi"}},
				Lineage:      lineage,
			}
			req := RunRequest{
				Provider: providerStub,
				Executor: &fakeExecutor{},
				Prompt: prompt.AssemblyOptions{
					Conversation: []provider.Message{
						{Role: provider.MessageRoleUser, Content: "hi"},
					},
					ProjectContextBudgetBytes: 128,
				},
				ModelBudget: prompt.ModelTokenBudget{
					ContextSize:         4096,
					MaxCompletionTokens: 256,
				},
				ResolvedModel: provider.ResolvedModel{BackendModelID: "test-model"},
				Limits:        Limits{MaxTurns: 2},
				Events:        output.SinkFunc(func(output.Event) {}),
			}

			outcome := newTurnProgressor(req, prompt.AssemblyOptions{}, nil).advance(context.Background(), state)

			if outcome.Error != nil {
				t.Fatalf("advance error = %v", outcome.Error)
			}
			if len(providerStub.requests) != 1 {
				t.Fatalf("provider requests = %d, want 1", len(providerStub.requests))
			}
			if got := string(providerStub.requests[0].BackendState); got != stored {
				t.Errorf("request BackendState = %q, want issuing generation state %q", got, stored)
			}
			latest, ok := outcome.State.Lineage.Latest()
			if !ok {
				t.Fatal("lineage has no generations after advance")
			}
			if got := string(latest.BackendState); got != tt.want {
				t.Errorf("stored BackendState = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestAdvance_ToolCallsThenContinue(t *testing.T) {
	providerStub := &fakeProvider{
		responses: []provider.ChatResponse{
			{
				Message: provider.Message{
					Role: provider.MessageRoleAssistant,
					ToolCalls: []provider.ToolCall{
						{ID: "call_1", Name: "read", Arguments: map[string]any{"path": "test.txt"}},
					},
				},
				FinishReason: "tool_calls",
				Usage:        &provider.UsageStats{TotalTokens: 5, CompletionTokens: 5},
			},
		},
	}
	executor := &fakeExecutor{
		execute: func(_ context.Context, _ string, _ map[string]any) (any, error) {
			return map[string]any{"contents": "hello"}, nil
		},
	}
	state := RunState{
		TurnCount:    0,
		Conversation: []Message{{Role: MessageRoleUser, Content: "hi"}},
		Lineage:      newConversationLineage([]Message{{Role: MessageRoleUser, Content: "hi"}}),
	}
	req := RunRequest{
		Provider: providerStub,
		Executor: executor,
		Prompt: prompt.AssemblyOptions{
			Conversation: []provider.Message{
				{Role: provider.MessageRoleUser, Content: "hi"},
			},
			ProjectContextBudgetBytes: 128,
		},
		ModelBudget: prompt.ModelTokenBudget{
			ContextSize:         4096,
			MaxCompletionTokens: 256,
		},
		ResolvedModel: provider.ResolvedModel{BackendModelID: "test-model"},
		Limits:        Limits{MaxTurns: 2},
	}
	var events []output.Event
	req.Events = output.SinkFunc(func(event output.Event) { events = append(events, event) })

	p := newTurnProgressor(req, prompt.AssemblyOptions{}, nil)

	outcome := p.advance(context.Background(), state)

	if outcome.Stop {
		t.Fatalf("outcome.Stop = true, want false")
	}
	if outcome.Retry {
		t.Fatalf("outcome.Retry = true, want false")
	}
	if outcome.Error != nil {
		t.Fatalf("outcome.Error = %v, want nil", outcome.Error)
	}
	if outcome.State.TurnCount != 1 {
		t.Fatalf("TurnCount = %d, want 1", outcome.State.TurnCount)
	}
	if len(outcome.State.Conversation) < 3 {
		t.Fatalf("conversation has %d messages, want at least 3 (user + assistant + tool)", len(outcome.State.Conversation))
	}
	lastMsg := outcome.State.Conversation[len(outcome.State.Conversation)-1]
	if lastMsg.Role != MessageRoleTool {
		t.Fatalf("last message role = %q, want %q", lastMsg.Role, MessageRoleTool)
	}
	if lastMsg.ToolCallID != "call_1" {
		t.Fatalf("tool call id = %q, want %q", lastMsg.ToolCallID, "call_1")
	}
	if lastMsg.Content != `{"contents":"hello"}` {
		t.Fatalf("tool result content = %q, want %q", lastMsg.Content, `{"contents":"hello"}`)
	}

	wantSequence := []string{
		output.EventTypeModelCallStarted,
		output.EventTypeAPIRequest,
		output.EventTypeAPIResponse,
		output.EventTypeModelCallFinished,
		output.EventTypeAssistantMessage,
		output.EventTypeToolCallStarted,
		output.EventTypeToolCallFinished,
	}
	if !containsSequence(eventTypes(events), wantSequence) {
		t.Fatalf("event types = %v, want sequence %v", eventTypes(events), wantSequence)
	}
}

func TestExecuteToolCalls_MultipleCallsInOrder(t *testing.T) {
	executor := &fakeExecutor{
		execute: func(_ context.Context, _ string, args map[string]any) (any, error) {
			return map[string]any{"cmd": args["cmd"]}, nil
		},
	}
	state := RunState{
		TurnCount:    1,
		Conversation: []Message{{Role: MessageRoleUser, Content: "hi"}},
		Lineage:      newConversationLineage([]Message{{Role: MessageRoleUser, Content: "hi"}}),
	}
	req := RunRequest{
		Executor: executor,
		Events:   output.NoopSink{},
	}
	p := newTurnProgressor(req, prompt.AssemblyOptions{}, nil)

	response := provider.ChatResponse{
		Message: provider.Message{
			Role: provider.MessageRoleAssistant,
			ToolCalls: []provider.ToolCall{
				{ID: "call_1", Name: "bash", Arguments: map[string]any{"cmd": "one"}},
				{ID: "call_2", Name: "bash", Arguments: map[string]any{"cmd": "two"}},
				{ID: "call_3", Name: "bash", Arguments: map[string]any{"cmd": "three"}},
			},
		},
		FinishReason: "tool_calls",
	}

	outcome := p.executeToolCalls(context.Background(), state, response)

	if outcome.Stop {
		t.Fatalf("outcome.Stop = true, want false")
	}
	if outcome.Error != nil {
		t.Fatalf("outcome.Error = %v, want nil", outcome.Error)
	}
	if len(executor.calls) != 3 {
		t.Fatalf("executor.calls = %d, want 3", len(executor.calls))
	}
	wantOrder := []string{"one", "two", "three"}
	for i, want := range wantOrder {
		got, _ := executor.calls[i].args["cmd"].(string)
		if got != want {
			t.Fatalf("executor.calls[%d].args[cmd] = %q, want %q", i, got, want)
		}
	}

	var toolMsgs []Message
	for _, m := range outcome.State.Conversation {
		if m.Role == MessageRoleTool {
			toolMsgs = append(toolMsgs, m)
		}
	}
	if len(toolMsgs) != 3 {
		t.Fatalf("tool messages = %d, want 3", len(toolMsgs))
	}
	wantIDs := []string{"call_1", "call_2", "call_3"}
	for i, want := range wantIDs {
		if toolMsgs[i].ToolCallID != want {
			t.Fatalf("toolMsgs[%d].ToolCallID = %q, want %q", i, toolMsgs[i].ToolCallID, want)
		}
	}
	if !strings.Contains(toolMsgs[0].Content, "one") ||
		!strings.Contains(toolMsgs[1].Content, "two") ||
		!strings.Contains(toolMsgs[2].Content, "three") {
		t.Fatalf("tool message contents = %v, want echoed cmd values in order", toolMsgs)
	}
}

func TestExecuteToolCalls_MidLoopStopHaltsRemainingCalls(t *testing.T) {
	executor := &fakeExecutor{
		execute: func(_ context.Context, toolName string, args map[string]any) (any, error) {
			if toolName == "workflow_handoff" {
				return tool.WorkflowHandoffAccepted{
					Transition: tool.WorkflowHandoffTransition{
						Next:   "implement",
						Target: ".steiner/plans/step-2",
					},
				}, nil
			}
			return map[string]any{"cmd": args["cmd"]}, nil
		},
	}
	state := RunState{
		TurnCount:    1,
		Conversation: []Message{{Role: MessageRoleUser, Content: "hi"}},
		Lineage:      newConversationLineage([]Message{{Role: MessageRoleUser, Content: "hi"}}),
	}
	req := RunRequest{
		Executor: executor,
		Events:   output.NoopSink{},
	}
	p := newTurnProgressor(req, prompt.AssemblyOptions{}, nil)

	response := provider.ChatResponse{
		Message: provider.Message{
			Role: provider.MessageRoleAssistant,
			ToolCalls: []provider.ToolCall{
				{ID: "call_1", Name: "bash", Arguments: map[string]any{"cmd": "one"}},
				{ID: "call_2", Name: "workflow_handoff", Arguments: map[string]any{"next": "implement"}},
				{ID: "call_3", Name: "bash", Arguments: map[string]any{"cmd": "three"}},
			},
		},
		FinishReason: "tool_calls",
	}

	outcome := p.executeToolCalls(context.Background(), state, response)

	if !outcome.Stop {
		t.Fatal("outcome.Stop = false, want true")
	}
	if got, want := outcome.State.StopReason, StopReasonWorkflowHandoff; got != want {
		t.Fatalf("StopReason = %q, want %q", got, want)
	}
	if len(executor.calls) != 2 {
		t.Fatalf("executor.calls = %d, want 2 (third call must not execute)", len(executor.calls))
	}
	if executor.calls[0].tool != "bash" || executor.calls[1].tool != "workflow_handoff" {
		t.Fatalf("executor.calls order = %#v, want [bash, workflow_handoff]", executor.calls)
	}

	var toolMsgs []Message
	for _, m := range outcome.State.Conversation {
		if m.Role == MessageRoleTool {
			toolMsgs = append(toolMsgs, m)
		}
	}
	if len(toolMsgs) != 1 {
		t.Fatalf("tool messages = %d, want 1 (only call_1 produced a tool result message)", len(toolMsgs))
	}
	if toolMsgs[0].ToolCallID != "call_1" {
		t.Fatalf("toolMsgs[0].ToolCallID = %q, want call_1", toolMsgs[0].ToolCallID)
	}
}

func TestAdvance_ModelCallCancellation(t *testing.T) {
	providerStub := &fakeProvider{
		chatFn: func(ctx context.Context, _ provider.ChatRequest) (provider.ChatResponse, error) {
			<-ctx.Done()
			return provider.ChatResponse{}, ctx.Err()
		},
	}
	state := RunState{
		TurnCount:    0,
		Conversation: []Message{{Role: MessageRoleUser, Content: "hi"}},
		Lineage:      newConversationLineage([]Message{{Role: MessageRoleUser, Content: "hi"}}),
	}
	req := RunRequest{
		Provider: providerStub,
		Executor: &fakeExecutor{},
		Prompt: prompt.AssemblyOptions{
			Conversation: []provider.Message{
				{Role: provider.MessageRoleUser, Content: "hi"},
			},
			ProjectContextBudgetBytes: 128,
		},
		ModelBudget: prompt.ModelTokenBudget{
			ContextSize:         4096,
			MaxCompletionTokens: 256,
		},
		ResolvedModel: provider.ResolvedModel{BackendModelID: "test-model"},
		Limits:        Limits{MaxTurns: 2},
	}
	var events []output.Event
	req.Events = output.SinkFunc(func(event output.Event) { events = append(events, event) })

	p := newTurnProgressor(req, prompt.AssemblyOptions{}, nil)

	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	outcome := p.advance(ctx, state)

	if !outcome.Stop {
		t.Fatalf("outcome.Stop = false, want true")
	}
	if outcome.State.StopReason != StopReasonCancelled {
		t.Fatalf("StopReason = %q, want %q", outcome.State.StopReason, StopReasonCancelled)
	}
	if outcome.Error != nil {
		t.Fatalf("outcome.Error = %v, want nil", outcome.Error)
	}

	got := eventTypes(events)
	if !containsString(got, output.EventTypeStopReason) {
		t.Fatalf("event types = %v, want stop_reason", got)
	}
}

func TestAdvance_ToolCallCancellation(t *testing.T) {
	providerStub := &fakeProvider{
		responses: []provider.ChatResponse{
			{
				Message: provider.Message{
					Role: provider.MessageRoleAssistant,
					ToolCalls: []provider.ToolCall{
						{ID: "call_1", Name: "read", Arguments: map[string]any{"path": "test.txt"}},
					},
				},
				FinishReason: "tool_calls",
				Usage:        &provider.UsageStats{TotalTokens: 5, CompletionTokens: 5},
			},
		},
	}
	executor := &fakeExecutor{
		execute: func(ctx context.Context, _ string, _ map[string]any) (any, error) {
			cancelFunc := ctx.Value(cancelContextKey{}).(context.CancelFunc)
			cancelFunc()
			return nil, ctx.Err()
		},
	}
	state := RunState{
		TurnCount:    0,
		Conversation: []Message{{Role: MessageRoleUser, Content: "hi"}},
		Lineage:      newConversationLineage([]Message{{Role: MessageRoleUser, Content: "hi"}}),
	}
	req := RunRequest{
		Provider: providerStub,
		Executor: executor,
		Prompt: prompt.AssemblyOptions{
			Conversation: []provider.Message{
				{Role: provider.MessageRoleUser, Content: "hi"},
			},
			ProjectContextBudgetBytes: 128,
		},
		ModelBudget: prompt.ModelTokenBudget{
			ContextSize:         4096,
			MaxCompletionTokens: 256,
		},
		ResolvedModel: provider.ResolvedModel{BackendModelID: "test-model"},
		Limits:        Limits{MaxTurns: 2},
	}
	var events []output.Event
	req.Events = output.SinkFunc(func(event output.Event) { events = append(events, event) })

	p := newTurnProgressor(req, prompt.AssemblyOptions{}, nil)

	ctx, cancel := context.WithCancel(context.Background())
	ctx = context.WithValue(ctx, cancelContextKey{}, cancel)

	outcome := p.advance(ctx, state)

	if !outcome.Stop {
		t.Fatalf("outcome.Stop = false, want true")
	}
	if outcome.State.StopReason != StopReasonCancelled {
		t.Fatalf("StopReason = %q, want %q", outcome.State.StopReason, StopReasonCancelled)
	}
	if outcome.Error != nil {
		t.Fatalf("outcome.Error = %v, want nil", outcome.Error)
	}
	if len(outcome.State.Conversation) != 3 {
		t.Fatalf("len(outcome.State.Conversation) = %d, want user, assistant, and tool messages", len(outcome.State.Conversation))
	}
	if got := outcome.State.Conversation[0]; got.Role != MessageRoleUser || got.Content != "hi" {
		t.Fatalf("cancelled conversation[0] = %#v, want original user message", got)
	}
	if got := outcome.State.Conversation[2]; got.Role != MessageRoleTool || got.ToolCallID != "call_1" {
		t.Fatalf("cancelled conversation[2] = %#v, want paired tool result", got)
	}
	if got := outcome.State.Lineage.FullMessages(); len(got) != 3 || got[2].Role != MessageRoleTool || got[2].ToolCallID != "call_1" {
		t.Fatalf("cancelled lineage = %#v, want replay-safe assistant/tool exchange", got)
	}

	got := eventTypes(events)
	wantSequence := []string{
		output.EventTypeModelCallStarted,
		output.EventTypeAPIRequest,
		output.EventTypeAPIResponse,
		output.EventTypeModelCallFinished,
		output.EventTypeAssistantMessage,
		output.EventTypeToolCallStarted,
		output.EventTypeToolCallFinished,
		output.EventTypeStopReason,
	}
	if !containsSequence(got, wantSequence) {
		t.Fatalf("event types = %v, want sequence %v", got, wantSequence)
	}
}

func TestAdvance_ToolCallFailure(t *testing.T) {
	providerStub := &fakeProvider{
		responses: []provider.ChatResponse{
			{
				Message: provider.Message{
					Role: provider.MessageRoleAssistant,
					ToolCalls: []provider.ToolCall{
						{ID: "call_1", Name: "read", Arguments: map[string]any{"path": "test.txt"}},
					},
				},
				FinishReason: "tool_calls",
				Usage:        &provider.UsageStats{TotalTokens: 5, CompletionTokens: 5},
			},
		},
	}
	executor := &fakeExecutor{
		execute: func(_ context.Context, _ string, _ map[string]any) (any, error) {
			return nil, fmt.Errorf("execution failed")
		},
	}
	state := RunState{
		TurnCount:    0,
		Conversation: []Message{{Role: MessageRoleUser, Content: "hi"}},
		Lineage:      newConversationLineage([]Message{{Role: MessageRoleUser, Content: "hi"}}),
	}
	req := RunRequest{
		Provider: providerStub,
		Executor: executor,
		Prompt: prompt.AssemblyOptions{
			Conversation: []provider.Message{
				{Role: provider.MessageRoleUser, Content: "hi"},
			},
			ProjectContextBudgetBytes: 128,
		},
		ModelBudget: prompt.ModelTokenBudget{
			ContextSize:         4096,
			MaxCompletionTokens: 256,
		},
		ResolvedModel: provider.ResolvedModel{BackendModelID: "test-model"},
		Limits:        Limits{MaxTurns: 2},
	}
	var events []output.Event
	req.Events = output.SinkFunc(func(event output.Event) { events = append(events, event) })

	p := newTurnProgressor(req, prompt.AssemblyOptions{}, nil)

	outcome := p.advance(context.Background(), state)

	if outcome.Stop {
		t.Fatalf("outcome.Stop = true, want false")
	}
	if outcome.Retry {
		t.Fatalf("outcome.Retry = true, want false")
	}
	if outcome.Error != nil {
		t.Fatalf("outcome.Error = %v, want nil", outcome.Error)
	}
	if outcome.State.TurnCount != 1 {
		t.Fatalf("TurnCount = %d, want 1", outcome.State.TurnCount)
	}

	// The tool error should be reflected in the conversation as a tool message.
	if len(outcome.State.Conversation) < 3 {
		t.Fatalf("conversation has %d messages, want at least 3", len(outcome.State.Conversation))
	}
	lastMsg := outcome.State.Conversation[len(outcome.State.Conversation)-1]
	if lastMsg.Role != MessageRoleTool {
		t.Fatalf("last message role = %q, want %q", lastMsg.Role, MessageRoleTool)
	}
	if lastMsg.ToolCallID != "call_1" {
		t.Fatalf("tool call id = %q, want %q", lastMsg.ToolCallID, "call_1")
	}
	if !strings.Contains(lastMsg.Content, "execution failed") {
		t.Fatalf("tool message content = %q, want it to contain %q", lastMsg.Content, "execution failed")
	}

	wantSequence := []string{
		output.EventTypeModelCallStarted,
		output.EventTypeAPIRequest,
		output.EventTypeAPIResponse,
		output.EventTypeModelCallFinished,
		output.EventTypeAssistantMessage,
		output.EventTypeToolCallStarted,
		output.EventTypeToolCallFinished,
	}
	if !containsSequence(eventTypes(events), wantSequence) {
		t.Fatalf("event types = %v, want sequence %v", eventTypes(events), wantSequence)
	}
}

func TestAdvance_WorkflowHandoffAcceptedStopsWithoutToolResult(t *testing.T) {
	providerStub := &fakeProvider{
		responses: []provider.ChatResponse{
			{
				Message: provider.Message{
					Role: provider.MessageRoleAssistant,
					ToolCalls: []provider.ToolCall{
						{ID: "call_1", Name: "workflow_handoff", Arguments: map[string]any{"next": "implement"}},
					},
				},
				FinishReason: "tool_calls",
				Usage:        &provider.UsageStats{TotalTokens: 5, CompletionTokens: 5},
			},
		},
	}
	executor := &fakeExecutor{
		execute: func(_ context.Context, _ string, _ map[string]any) (any, error) {
			return tool.WorkflowHandoffAccepted{
				Transition: tool.WorkflowHandoffTransition{
					Next:   "implement",
					Target: ".steiner/plans/step-2",
				},
			}, nil
		},
	}
	state := RunState{
		TurnCount:    0,
		Conversation: []Message{{Role: MessageRoleUser, Content: "hi"}},
		Lineage:      newConversationLineage([]Message{{Role: MessageRoleUser, Content: "hi"}}),
	}
	req := RunRequest{
		Provider: providerStub,
		Executor: executor,
		Prompt: prompt.AssemblyOptions{
			Conversation: []provider.Message{
				{Role: provider.MessageRoleUser, Content: "hi"},
			},
			ProjectContextBudgetBytes: 128,
		},
		ModelBudget: prompt.ModelTokenBudget{
			ContextSize:         4096,
			MaxCompletionTokens: 256,
		},
		ResolvedModel: provider.ResolvedModel{BackendModelID: "test-model"},
		Limits:        Limits{MaxTurns: 2},
	}
	var events []output.Event
	req.Events = output.SinkFunc(func(event output.Event) { events = append(events, event) })

	p := newTurnProgressor(req, prompt.AssemblyOptions{}, nil)

	outcome := p.advance(context.Background(), state)

	if !outcome.Stop {
		t.Fatal("outcome.Stop = false, want true")
	}
	if got, want := outcome.State.StopReason, StopReasonWorkflowHandoff; got != want {
		t.Fatalf("StopReason = %q, want %q", got, want)
	}
	if outcome.State.WorkflowHandoff == nil {
		t.Fatal("WorkflowHandoff = nil, want transition")
	}
	if got := outcome.State.WorkflowHandoff.Target; got != ".steiner/plans/step-2" {
		t.Fatalf("WorkflowHandoff.Target = %q, want .steiner/plans/step-2", got)
	}
	if len(outcome.State.Conversation) != 2 {
		t.Fatalf("conversation length = %d, want 2 (user + assistant tool call only)", len(outcome.State.Conversation))
	}
	if got := outcome.State.Conversation[len(outcome.State.Conversation)-1].Role; got != MessageRoleAssistant {
		t.Fatalf("last role = %q, want assistant", got)
	}
	wantSequence := []string{
		output.EventTypeModelCallStarted,
		output.EventTypeAPIRequest,
		output.EventTypeAPIResponse,
		output.EventTypeModelCallFinished,
		output.EventTypeAssistantMessage,
		output.EventTypeToolCallStarted,
		output.EventTypeToolCallFinished,
		output.EventTypeStopReason,
	}
	if !containsSequence(eventTypes(events), wantSequence) {
		t.Fatalf("event types = %v, want sequence %v", eventTypes(events), wantSequence)
	}
}

func TestAdvance_FitFailureThenCompaction(t *testing.T) {
	providerStub := &fakeProvider{
		responses: []provider.ChatResponse{
			{
				Message: provider.Message{
					Role:    provider.MessageRoleAssistant,
					Content: "compacted summary of the conversation",
				},
				FinishReason: "stop",
			},
		},
	}

	state := RunState{
		TurnCount: 0,
		Conversation: []Message{
			{Role: MessageRoleUser, Content: "hello"},
			{Role: MessageRoleAssistant, Content: "world"},
		},
		Lineage: newConversationLineage([]Message{
			{Role: MessageRoleUser, Content: "hello"},
			{Role: MessageRoleAssistant, Content: "world"},
		}),
	}

	req := RunRequest{
		Provider: providerStub,
		Executor: &fakeExecutor{execute: func(_ context.Context, _ string, _ map[string]any) (any, error) {
			return map[string]any{}, nil
		}},
		ModelBudget: prompt.ModelTokenBudget{
			ContextSize:         1,
			MaxCompletionTokens: 1,
			SummaryMaxTokens:    1,
		},
		Prompt: prompt.AssemblyOptions{
			Conversation: []provider.Message{
				{Role: provider.MessageRoleUser, Content: "hello"},
				{Role: provider.MessageRoleAssistant, Content: "world"},
			},
		},
		Limits: Limits{MaxTurns: 2},
	}

	compactFn := func(_ context.Context, _ RunRequest, _ *RunState, _ int, _ *prompt.RequestTokenBudget, _ map[string]bool, _ *int) (bool, bool, string, error) {
		return false, false, "", fmt.Errorf("compaction cannot solve this request: no valid candidates")
	}
	p := newTurnProgressor(req, prompt.AssemblyOptions{}, compactFn)
	outcome := p.advance(context.Background(), state)

	// Compaction should signal retry: the outer loop should retry the turn
	// with the (skipped candidate) state.
	if outcome.Retry {
		t.Fatalf("outcome.Retry = true, want false")
	}
	if !outcome.Stop {
		t.Fatalf("outcome.Stop = false, want true")
	}
	if outcome.Error == nil {
		t.Fatal("outcome.Error = nil, want error")
	}
	if !strings.Contains(outcome.Error.Error(), "compaction cannot solve this request") {
		t.Fatalf("outcome.Error = %q, want irreducible compaction failure", outcome.Error)
	}
}

func TestAdvance_FitFailureNoCompactionCandidate(t *testing.T) {
	state := RunState{
		TurnCount: 0,
		Conversation: []Message{
			{Role: MessageRoleUser, Content: "hello"},
		},
		Lineage: newConversationLineage([]Message{
			{Role: MessageRoleUser, Content: "hello"},
		}),
	}

	req := RunRequest{
		Provider: &fakeProvider{},
		Executor: &fakeExecutor{execute: func(_ context.Context, _ string, _ map[string]any) (any, error) {
			return map[string]any{}, nil
		}},
		ModelBudget: prompt.ModelTokenBudget{
			ContextSize:         1,
			MaxCompletionTokens: 1,
		},
		Prompt: prompt.AssemblyOptions{
			Conversation: []provider.Message{
				{Role: provider.MessageRoleUser, Content: "hello"},
			},
		},
		Limits: Limits{MaxTurns: 2},
	}

	key := compactionCandidateKey(ConversationCandidate{
		GenerationID: 1,
		View:         ConversationViewFull,
	})
	compactFn := func(_ context.Context, _ RunRequest, _ *RunState, _ int, _ *prompt.RequestTokenBudget, _ map[string]bool, _ *int) (bool, bool, string, error) {
		return false, false, "", nil
	}
	p := newTurnProgressor(req, prompt.AssemblyOptions{}, compactFn)
	p.compactionHistory[key] = true
	outcome := p.advance(context.Background(), state)

	if !outcome.Stop {
		t.Fatalf("outcome.Stop = false, want true")
	}
	if outcome.Error == nil {
		t.Fatal("outcome.Error = nil, want error")
	}
	if !strings.Contains(outcome.Error.Error(), "exceeds context window") {
		t.Fatalf("outcome.Error = %q, want 'exceeds context window'", outcome.Error)
	}
	if outcome.State.StopReason != StopReasonError {
		t.Fatalf("StopReason = %q, want %q", outcome.State.StopReason, StopReasonError)
	}
}

func TestAdvance_DetectedReasoningEchoBack_AssistantOnlyTurn(t *testing.T) {
	providerStub := &fakeProvider{
		responses: []provider.ChatResponse{
			{
				Message: provider.Message{
					Role:             provider.MessageRoleAssistant,
					Content:          "final answer",
					ReasoningContent: "step by step thinking",
				},
				FinishReason: "stop",
				Usage:        &provider.UsageStats{TotalTokens: 5, CompletionTokens: 5},
			},
		},
	}
	state := RunState{
		TurnCount:    0,
		Conversation: []Message{{Role: MessageRoleUser, Content: "hi"}},
		Lineage:      newConversationLineage([]Message{{Role: MessageRoleUser, Content: "hi"}}),
	}
	req := RunRequest{
		Provider: providerStub,
		Executor: &fakeExecutor{},
		Prompt: prompt.AssemblyOptions{
			Conversation:              []provider.Message{{Role: provider.MessageRoleUser, Content: "hi"}},
			ProjectContextBudgetBytes: 128,
		},
		ModelBudget: prompt.ModelTokenBudget{
			ContextSize:         4096,
			MaxCompletionTokens: 256,
		},
		ResolvedModel: provider.ResolvedModel{BackendModelID: "test-model", ReasoningEchoBack: false},
		Limits:        Limits{MaxTurns: 2},
		Events:        output.NoopSink{},
	}

	p := newTurnProgressor(req, prompt.AssemblyOptions{}, nil)

	outcome := p.advance(context.Background(), state)

	if !p.request.ResolvedModel.ReasoningEchoBack {
		t.Fatal("ReasoningEchoBack = false, want true when model returns reasoning_content")
	}
	if !outcome.Stop {
		t.Fatal("outcome.Stop = false, want true for assistant-only turn")
	}
}

func TestAdvance_DetectedReasoningEchoBack_NotSetWhenAlreadyEnabled(t *testing.T) {
	providerStub := &fakeProvider{
		responses: []provider.ChatResponse{
			{
				Message: provider.Message{
					Role:             provider.MessageRoleAssistant,
					Content:          "final answer",
					ReasoningContent: "step by step thinking",
				},
				FinishReason: "stop",
				Usage:        &provider.UsageStats{TotalTokens: 5, CompletionTokens: 5},
			},
		},
	}
	state := RunState{
		TurnCount:    0,
		Conversation: []Message{{Role: MessageRoleUser, Content: "hi"}},
		Lineage:      newConversationLineage([]Message{{Role: MessageRoleUser, Content: "hi"}}),
	}
	req := RunRequest{
		Provider: providerStub,
		Executor: &fakeExecutor{},
		Prompt: prompt.AssemblyOptions{
			Conversation:              []provider.Message{{Role: provider.MessageRoleUser, Content: "hi"}},
			ProjectContextBudgetBytes: 128,
		},
		ModelBudget: prompt.ModelTokenBudget{
			ContextSize:         4096,
			MaxCompletionTokens: 256,
		},
		// ReasoningEchoBack already enabled — flag must NOT be set.
		ResolvedModel: provider.ResolvedModel{BackendModelID: "test-model", ReasoningEchoBack: true},
		Limits:        Limits{MaxTurns: 2},
		Events:        output.NoopSink{},
	}

	p := newTurnProgressor(req, prompt.AssemblyOptions{}, nil)

	_ = p.advance(context.Background(), state)

	if !p.request.ResolvedModel.ReasoningEchoBack {
		t.Fatal("ReasoningEchoBack was toggled off, want it to remain true")
	}
}

func TestPrepareTurn_SetsIncludeEmptyReasoningFromResolvedModel(t *testing.T) {
	tests := []struct {
		name              string
		reasoningEchoBack bool
		wantIncludeEmpty  bool
	}{
		{
			name:              "sets IncludeEmptyReasoning when ReasoningEchoBack is true",
			reasoningEchoBack: true,
			wantIncludeEmpty:  true,
		},
		{
			name:              "clears IncludeEmptyReasoning when ReasoningEchoBack is false",
			reasoningEchoBack: false,
			wantIncludeEmpty:  false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			state := RunState{
				TurnCount:    0,
				Conversation: []Message{{Role: MessageRoleUser, Content: "hello"}},
			}
			req := RunRequest{
				ResolvedModel: provider.ResolvedModel{
					BackendModelID:    "test-model",
					ReasoningEchoBack: tt.reasoningEchoBack,
				},
				Prompt: prompt.AssemblyOptions{
					Conversation: []provider.Message{{Role: provider.MessageRoleUser, Content: "hello"}},
				},
				ModelBudget: prompt.ModelTokenBudget{
					ContextSize:         4096,
					MaxCompletionTokens: 256,
				},
				Limits: Limits{MaxTurns: 2},
				Events: output.NoopSink{},
			}
			p := newTurnProgressor(req, prompt.AssemblyOptions{}, nil)

			_, chatRequest, _, err := p.prepareTurn(context.Background(), state)
			if err != nil {
				t.Fatalf("prepareTurn() error = %v", err)
			}
			if chatRequest.IncludeEmptyReasoning != tt.wantIncludeEmpty {
				t.Fatalf("IncludeEmptyReasoning = %v, want %v", chatRequest.IncludeEmptyReasoning, tt.wantIncludeEmpty)
			}
		})
	}
}

func TestPrepareTurn_SetsReasoningFromResolvedModel(t *testing.T) {
	tests := []struct {
		name            string
		effectiveEffort string
		wantReasoning   *provider.ReasoningRequest
	}{
		{
			name:            "nil reasoning when effective effort empty",
			effectiveEffort: "",
			wantReasoning:   nil,
		},
		{
			name:            "reasoning set when effective effort explicit",
			effectiveEffort: "low",
			wantReasoning:   &provider.ReasoningRequest{Effort: "low"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			state := RunState{
				TurnCount:    0,
				Conversation: []Message{{Role: MessageRoleUser, Content: "hello"}},
			}
			req := RunRequest{
				ResolvedModel: provider.ResolvedModel{
					BackendModelID:           "test-model",
					ReasoningEffectiveEffort: tt.effectiveEffort,
				},
				Prompt: prompt.AssemblyOptions{
					Conversation: []provider.Message{{Role: provider.MessageRoleUser, Content: "hello"}},
				},
				ModelBudget: prompt.ModelTokenBudget{
					ContextSize:         4096,
					MaxCompletionTokens: 256,
				},
				Limits: Limits{MaxTurns: 2},
				Events: output.NoopSink{},
			}
			p := newTurnProgressor(req, prompt.AssemblyOptions{}, nil)

			_, chatRequest, _, err := p.prepareTurn(context.Background(), state)
			if err != nil {
				t.Fatalf("prepareTurn() error = %v", err)
			}
			if tt.wantReasoning == nil {
				if chatRequest.Reasoning != nil {
					t.Fatalf("Reasoning = %+v, want nil", chatRequest.Reasoning)
				}
				return
			}
			if chatRequest.Reasoning == nil || *chatRequest.Reasoning != *tt.wantReasoning {
				t.Fatalf("Reasoning = %+v, want %+v", chatRequest.Reasoning, tt.wantReasoning)
			}
		})
	}
}

func TestConversationSnapshotFromContextReturnsClonedSnapshot(t *testing.T) {
	original := []provider.Message{{Role: provider.MessageRoleUser, Content: "hello"}}

	ctx := WithConversationSnapshot(context.Background(), original)
	got, ok := ConversationSnapshotFromContext(ctx)
	if !ok {
		t.Fatal("ConversationSnapshotFromContext() ok = false, want true")
	}
	if len(got) != 1 || got[0].Content != "hello" {
		t.Fatalf("ConversationSnapshotFromContext() = %#v, want original content", got)
	}

	got[0].Content = "mutated"
	again, ok := ConversationSnapshotFromContext(ctx)
	if !ok {
		t.Fatal("ConversationSnapshotFromContext() second ok = false, want true")
	}
	if again[0].Content != "hello" {
		t.Fatalf("ConversationSnapshotFromContext() returned shared data %q, want %q", again[0].Content, "hello")
	}
}

func TestExecuteSingleToolCallSetsConversationSnapshot(t *testing.T) {
	var snapshot []provider.Message
	executor := &fakeExecutor{
		execute: func(ctx context.Context, _ string, _ map[string]any) (any, error) {
			var ok bool
			snapshot, ok = ConversationSnapshotFromContext(ctx)
			if !ok {
				t.Fatal("ConversationSnapshotFromContext() ok = false, want true during tool execution")
			}
			return map[string]any{"ok": true}, nil
		},
	}

	state := RunState{
		TurnCount: 1,
		Conversation: []Message{
			{Role: MessageRoleUser, Content: "hi"},
			{
				Role:    MessageRoleAssistant,
				Content: "checking the file first",
				ToolCalls: []ToolCall{{
					ID:   "call-1",
					Name: "bash",
					Arguments: map[string]any{
						"cmd": "pwd",
					},
				}},
			},
		},
	}
	state.Lineage = newConversationLineage(state.Conversation)

	req := RunRequest{
		Executor:       executor,
		ContextManager: NewContextStateManager(),
		Events:         output.NoopSink{},
	}
	p := newTurnProgressor(req, prompt.AssemblyOptions{}, nil)
	call := provider.ToolCall{ID: "call-1", Name: "bash", Arguments: map[string]any{"cmd": "pwd"}}
	_, outcome := p.executeSingleToolCall(context.Background(), state, 1, call)
	if outcome.Stop {
		t.Fatalf("executeSingleToolCall() stop = true, want false")
	}

	want := []provider.Message{
		{Role: provider.MessageRoleUser, Content: "hi"},
		{
			Role:      provider.MessageRoleAssistant,
			Content:   "checking the file first",
			ToolCalls: []provider.ToolCall{{ID: "call-1", Name: "bash", Arguments: map[string]any{"cmd": "pwd"}}},
		},
	}
	if fmt.Sprintf("%#v", snapshot) != fmt.Sprintf("%#v", want) {
		t.Fatalf("tool snapshot = %#v, want %#v", snapshot, want)
	}
}

func TestAdvance_DetectedReasoningEchoBack_NotSetWhenNoReasoningContent(t *testing.T) {
	providerStub := &fakeProvider{
		responses: []provider.ChatResponse{
			{
				Message: provider.Message{
					Role:    provider.MessageRoleAssistant,
					Content: "final answer",
				},
				FinishReason: "stop",
				Usage:        &provider.UsageStats{TotalTokens: 3, CompletionTokens: 3},
			},
		},
	}
	state := RunState{
		TurnCount:    0,
		Conversation: []Message{{Role: MessageRoleUser, Content: "hi"}},
		Lineage:      newConversationLineage([]Message{{Role: MessageRoleUser, Content: "hi"}}),
	}
	req := RunRequest{
		Provider: providerStub,
		Executor: &fakeExecutor{},
		Prompt: prompt.AssemblyOptions{
			Conversation:              []provider.Message{{Role: provider.MessageRoleUser, Content: "hi"}},
			ProjectContextBudgetBytes: 128,
		},
		ModelBudget: prompt.ModelTokenBudget{
			ContextSize:         4096,
			MaxCompletionTokens: 256,
		},
		ResolvedModel: provider.ResolvedModel{BackendModelID: "test-model"},
		Limits:        Limits{MaxTurns: 2},
		Events:        output.NoopSink{},
	}

	p := newTurnProgressor(req, prompt.AssemblyOptions{}, nil)

	_ = p.advance(context.Background(), state)

	if p.request.ResolvedModel.ReasoningEchoBack {
		t.Fatal("ReasoningEchoBack = true, want false when no reasoning_content in response")
	}
}

// TestAdvance_DetectedReasoningEchoBack_PersistsAcrossAdvanceCalls verifies
// that when the model returns reasoning_content on the first advance call
// (which also returns tool calls), the progressor enables ReasoningEchoBack
// and preserves it on the second advance call. The second call's chat request
// must have IncludeEmptyReasoning=true, proving the flag propagates.
func TestAdvance_DetectedReasoningEchoBack_PersistsAcrossAdvanceCalls(t *testing.T) {
	providerStub := &fakeProvider{
		responses: []provider.ChatResponse{
			{
				Message: provider.Message{
					Role:             provider.MessageRoleAssistant,
					ReasoningContent: "step by step thinking",
					ToolCalls: []provider.ToolCall{
						{ID: "call_1", Name: "bash", Arguments: map[string]any{"command": "echo hi"}},
					},
				},
				FinishReason: "tool_calls",
				Usage:        &provider.UsageStats{TotalTokens: 5, CompletionTokens: 5},
			},
			{
				Message: provider.Message{
					Role:    provider.MessageRoleAssistant,
					Content: "done",
				},
				FinishReason: "stop",
				Usage:        &provider.UsageStats{TotalTokens: 2, CompletionTokens: 2},
			},
		},
	}
	executor := &fakeExecutor{
		execute: func(_ context.Context, _ string, _ map[string]any) (any, error) {
			return map[string]any{"output": "hi"}, nil
		},
	}
	state := RunState{
		TurnCount:    0,
		Conversation: []Message{{Role: MessageRoleUser, Content: "run something"}},
		Lineage:      newConversationLineage([]Message{{Role: MessageRoleUser, Content: "run something"}}),
	}
	req := RunRequest{
		Provider: providerStub,
		Executor: executor,
		Prompt: prompt.AssemblyOptions{
			Conversation: []provider.Message{
				{Role: provider.MessageRoleUser, Content: "run something"},
			},
			ProjectContextBudgetBytes: 128,
		},
		ModelBudget: prompt.ModelTokenBudget{
			ContextSize:         4096,
			MaxCompletionTokens: 256,
		},
		ResolvedModel: provider.ResolvedModel{BackendModelID: "test-model", ReasoningEchoBack: false},
		Limits:        Limits{MaxTurns: 4},
		Tools: []provider.ToolSpec{
			{Type: "function", Function: provider.ToolFunctionSpec{Name: "bash", Description: "run shell", Parameters: map[string]any{"type": "object"}}},
		},
		Events: output.NoopSink{},
	}

	p := newTurnProgressor(req, prompt.AssemblyOptions{}, nil)

	// First advance: model returns reasoning_content + tool call.
	// Echo-back should be auto-detected and enabled.
	outcome1 := p.advance(context.Background(), state)

	if !p.request.ResolvedModel.ReasoningEchoBack {
		t.Fatal("ReasoningEchoBack = false after first advance, want true")
	}
	if outcome1.Stop {
		t.Fatal("outcome1.Stop = true, want false because turn has tool calls")
	}
	if outcome1.Error != nil {
		t.Fatalf("outcome1.Error = %v, want nil", outcome1.Error)
	}

	state2 := outcome1.State

	// Second advance: assistant-only, stops.
	outcome2 := p.advance(context.Background(), state2)

	if !p.request.ResolvedModel.ReasoningEchoBack {
		t.Fatal("ReasoningEchoBack = false after second advance, want true (preserved)")
	}
	if !outcome2.Stop {
		t.Fatal("outcome2.Stop = false, want true for assistant-only turn")
	}
	if outcome2.Error != nil {
		t.Fatalf("outcome2.Error = %v, want nil", outcome2.Error)
	}

	// Verify the second chat request had IncludeEmptyReasoning=true,
	// proving echo-back was enabled for the subsequent turn.
	if len(providerStub.requests) < 2 {
		t.Fatalf("provider got %d requests, want at least 2", len(providerStub.requests))
	}
	if !providerStub.requests[1].IncludeEmptyReasoning {
		t.Fatal("second request IncludeEmptyReasoning = false, want true")
	}
}

// TestAdvance_VisionLatchRetryDoesNotPanic drives advance() through the
// unknown-model-400 vision discovery path end to end. Before the fix,
// executeModelCall's {Retry: true, response: nil} outcome fell through
// advance()'s Error/Stop check and dereferenced the nil response, panicking.
// The model here has no prior vision capability derived (as if unlisted in
// models.dev), so the first turn's image-bearing request 400s, latches the
// model incapable, and must retry instead of crashing; the second turn must
// then strip/route the images and complete normally.
func TestAdvance_VisionLatchRetryDoesNotPanic(t *testing.T) {
	vc := NewVisionCapabilities(false)
	providerStub := &fakeProvider{
		chatFn: func(_ context.Context, req provider.ChatRequest) (provider.ChatResponse, error) {
			if requestHasImages(req.Messages) {
				return provider.ChatResponse{}, &provider.HTTPError{StatusCode: 400, Status: "400 Bad Request", Body: "image input is not supported for this model"}
			}
			return provider.ChatResponse{
				Message:      provider.Message{Role: provider.MessageRoleAssistant, Content: "ok"},
				FinishReason: "stop",
				Usage:        &provider.UsageStats{TotalTokens: 2, CompletionTokens: 2},
			}, nil
		},
	}

	convo := []Message{{
		Role:    MessageRoleUser,
		Content: "look at this",
		Images:  []ImageBlock{{ID: "img-1", MediaType: "image/png", Data: "abc"}},
	}}
	state := RunState{
		TurnCount:    0,
		Conversation: convo,
		Lineage:      newConversationLineage(convo),
	}
	req := RunRequest{
		Provider: providerStub,
		Executor: &fakeExecutor{},
		ModelBudget: prompt.ModelTokenBudget{
			ContextSize:         4096,
			MaxCompletionTokens: 256,
		},
		ResolvedModel:      provider.ResolvedModel{BackendModelID: "test-model", Alias: "test-model"},
		Limits:             Limits{MaxTurns: 2},
		VisionCapabilities: vc,
		Events:             output.NoopSink{},
	}
	p := newTurnProgressor(req, prompt.AssemblyOptions{}, nil)

	outcome := p.advance(context.Background(), state)
	if outcome.Error != nil {
		t.Fatalf("first advance() error = %v, want nil", outcome.Error)
	}
	if !outcome.Retry {
		t.Fatalf("first advance() Retry = false, want true")
	}
	if outcome.Stop {
		t.Fatalf("first advance() Stop = true, want false")
	}
	if vc.Get("test-model") != VisionIncapable {
		t.Fatalf("model not latched incapable after first advance()")
	}

	outcome = p.advance(context.Background(), outcome.State)
	if outcome.Error != nil {
		t.Fatalf("second advance() error = %v, want nil", outcome.Error)
	}
	if !outcome.Stop {
		t.Fatalf("second advance() Stop = false, want true")
	}
	if outcome.State.StopReason != StopReasonComplete {
		t.Fatalf("StopReason = %q, want %q", outcome.State.StopReason, StopReasonComplete)
	}
}

func TestPrepareTurn_SetsLastBudget(t *testing.T) {
	state := RunState{
		TurnCount:    0,
		Conversation: []Message{{Role: MessageRoleUser, Content: "hello"}},
	}
	req := RunRequest{
		ResolvedModel: provider.ResolvedModel{BackendModelID: "test-model"},
		Prompt: prompt.AssemblyOptions{
			Conversation: []provider.Message{{Role: provider.MessageRoleUser, Content: "hello"}},
		},
		ModelBudget: prompt.ModelTokenBudget{
			ContextSize:         4096,
			MaxCompletionTokens: 256,
		},
		Limits:         Limits{MaxTurns: 2},
		Events:         output.NoopSink{},
		PromptCacheKey: "test-session-key",
	}
	p := newTurnProgressor(req, prompt.AssemblyOptions{}, nil)

	_, _, fit, err := p.prepareTurn(context.Background(), state)
	if err != nil {
		t.Fatalf("prepareTurn() error = %v", err)
	}
	if p.lastBudget == nil {
		t.Fatal("p.lastBudget = nil, want non-nil")
	}
	if p.lastBudget.EstimatedPromptTokens <= 0 {
		t.Fatalf("p.lastBudget.EstimatedPromptTokens = %d, want > 0", p.lastBudget.EstimatedPromptTokens)
	}
	if p.lastBudget.ContextSize != 4096 {
		t.Fatalf("p.lastBudget.ContextSize = %d, want 4096", p.lastBudget.ContextSize)
	}
	if p.lastBudget.TotalTokens <= 0 {
		t.Fatalf("p.lastBudget.TotalTokens = %d, want > 0", p.lastBudget.TotalTokens)
	}
	// fit is the returned copy, not the stored pointer; verify they match.
	if p.lastBudget.EstimatedPromptTokens != fit.EstimatedPromptTokens {
		t.Fatalf("lastBudget.EstimatedPromptTokens = %d, fit.EstimatedPromptTokens = %d", p.lastBudget.EstimatedPromptTokens, fit.EstimatedPromptTokens)
	}
}

func TestCalibratedToolDeltaRoundsAndFallsBackForZeroRaw(t *testing.T) {
	tests := []struct {
		name                           string
		delta, previousRaw, calibrated int
		want                           int
	}{
		{name: "ratio rounds", delta: 5, previousRaw: 9, calibrated: 5, want: 3},
		{name: "zero raw uses raw delta", delta: 7, previousRaw: 0, calibrated: 5, want: 7},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := calibratedToolDelta(tc.delta, tc.previousRaw, tc.calibrated); got != tc.want {
				t.Fatalf("calibratedToolDelta(%d, %d, %d) = %d, want %d", tc.delta, tc.previousRaw, tc.calibrated, got, tc.want)
			}
		})
	}
}

func TestExecuteSingleToolCall_EmitsUpdatedBudgetEvent(t *testing.T) {
	var events []output.Event
	sink := output.SinkFunc(func(e output.Event) {
		events = append(events, e)
	})

	executor := &fakeExecutor{
		execute: func(_ context.Context, _ string, _ map[string]any) (any, error) {
			return map[string]any{"ok": true, "content": "some tool output with meaningful content for token estimation"}, nil
		},
	}

	state := RunState{
		TurnCount: 0,
		Conversation: []Message{
			{Role: MessageRoleUser, Content: "hi"},
			{Role: MessageRoleAssistant, Content: "check", ToolCalls: []ToolCall{{
				ID: "call-1", Name: "bash", Arguments: map[string]any{"cmd": "echo hi"},
			}}},
		},
	}
	state.Lineage = newConversationLineage(state.Conversation)

	req := RunRequest{
		Executor:       executor,
		ContextManager: NewContextStateManager(),
		Events:         sink,
		ResolvedModel:  provider.ResolvedModel{BackendModelID: "test-model"},
		Prompt: prompt.AssemblyOptions{
			Conversation: []provider.Message{{Role: provider.MessageRoleUser, Content: "hi"}},
		},
		ModelBudget: prompt.ModelTokenBudget{
			ContextSize:         4096,
			MaxCompletionTokens: 256,
		},
		Limits:         Limits{MaxTurns: 2},
		PromptCacheKey: "test-session-key",
	}
	p := newTurnProgressor(req, prompt.AssemblyOptions{}, nil)

	_, _, _, err := p.prepareTurn(context.Background(), state)
	if err != nil {
		t.Fatalf("prepareTurn() error = %v", err)
	}

	// Capture the initial budget event from prepareTurn.
	var initialBudget *output.ContextBudgetEvent
	for _, e := range events {
		if be, ok := output.AsContextBudgetEvent(e.Payload); ok {
			initialBudget = &be
		}
	}
	if initialBudget == nil {
		t.Fatal("no ContextBudgetEvent emitted from prepareTurn")
	}

	// Clear events so we only capture executeSingleToolCall events.
	events = nil

	basePromptTokens := 1000
	baseRawPromptTokens := 2000
	p.lastBudget.RawEstimatedPromptTokens = baseRawPromptTokens
	p.lastBudget.EstimatedPromptTokens = basePromptTokens
	p.lastBudget.PromptUsage = float64(p.lastBudget.EstimatedPromptTokens) / float64(p.lastBudget.ContextSize)
	call := provider.ToolCall{ID: "call-1", Name: "bash", Arguments: map[string]any{"cmd": "echo hi"}}
	_, outcome := p.executeSingleToolCall(context.Background(), state, 1, call)
	if outcome.Stop {
		t.Fatalf("executeSingleToolCall() stop = true, want false")
	}

	var toolBudget *output.ContextBudgetEvent
	for _, e := range events {
		if be, ok := output.AsContextBudgetEvent(e.Payload); ok {
			toolBudget = &be
		}
	}
	if toolBudget == nil {
		t.Fatal("no ContextBudgetEvent emitted after executeSingleToolCall")
	}
	if toolBudget.PromptTokens <= basePromptTokens {
		t.Fatalf("tool budget PromptTokens = %d, want > base %d", toolBudget.PromptTokens, basePromptTokens)
	}
	if toolBudget.RawPromptTokens <= baseRawPromptTokens {
		t.Fatalf("tool budget RawPromptTokens = %d, want > base %d", toolBudget.RawPromptTokens, baseRawPromptTokens)
	}
	if toolBudget.PromptTokens-basePromptTokens >= toolBudget.RawPromptTokens-baseRawPromptTokens {
		t.Fatalf("tool budget calibrated delta = %d, want less than raw delta = %d", toolBudget.PromptTokens-basePromptTokens, toolBudget.RawPromptTokens-baseRawPromptTokens)
	}
	basePercent := 100 * float64(basePromptTokens) / float64(p.lastBudget.ContextSize)
	if toolBudget.ContextUsagePercent <= basePercent {
		t.Fatalf("tool budget ContextUsagePercent = %f, want > base %f", toolBudget.ContextUsagePercent, basePercent)
	}
}

func TestExecuteSingleToolCall_SkipsBudgetUpdateWhenNoContextSize(t *testing.T) {
	var events []output.Event
	sink := output.SinkFunc(func(e output.Event) {
		events = append(events, e)
	})

	executor := &fakeExecutor{
		execute: func(_ context.Context, _ string, _ map[string]any) (any, error) {
			return map[string]any{"ok": true, "content": "some output"}, nil
		},
	}

	state := RunState{
		TurnCount: 1,
		Conversation: []Message{
			{Role: MessageRoleUser, Content: "hi"},
			{Role: MessageRoleAssistant, Content: "check", ToolCalls: []ToolCall{{
				ID: "call-1", Name: "bash", Arguments: map[string]any{"cmd": "echo hi"},
			}}},
		},
	}
	state.Lineage = newConversationLineage(state.Conversation)

	req := RunRequest{
		Executor:       executor,
		ContextManager: NewContextStateManager(),
		Events:         sink,
		ResolvedModel:  provider.ResolvedModel{BackendModelID: "test-model"},
	}
	p := newTurnProgressor(req, prompt.AssemblyOptions{}, nil)

	// Set lastBudget manually with ContextSize = 0 so the guard triggers.
	p.lastBudget = &prompt.RequestTokenBudget{ContextSize: 0, EstimatedPromptTokens: 100}

	events = nil

	call := provider.ToolCall{ID: "call-1", Name: "bash", Arguments: map[string]any{"cmd": "echo hi"}}
	_, outcome := p.executeSingleToolCall(context.Background(), state, 1, call)
	if outcome.Stop {
		t.Fatalf("executeSingleToolCall() stop = true, want false")
	}

	for _, e := range events {
		if _, ok := output.AsContextBudgetEvent(e.Payload); ok {
			t.Fatal("unexpected ContextBudgetEvent emitted when ContextSize=0")
		}
	}
}

func TestExecuteSingleToolCall_MultipleCallsIncrementCumulatively(t *testing.T) {
	var events []output.Event
	sink := output.SinkFunc(func(e output.Event) {
		events = append(events, e)
	})

	callCount := 0
	executor := &fakeExecutor{
		execute: func(_ context.Context, _ string, _ map[string]any) (any, error) {
			callCount++
			return map[string]any{"ok": true, "content": fmt.Sprintf("tool output number %d with enough text to exceed one token", callCount)}, nil
		},
	}

	state := RunState{
		TurnCount: 0,
		Conversation: []Message{
			{Role: MessageRoleUser, Content: "hi"},
			{Role: MessageRoleAssistant, Content: "check", ToolCalls: []ToolCall{{
				ID: "call-1", Name: "bash", Arguments: map[string]any{"cmd": "echo hi"},
			}}},
		},
	}
	state.Lineage = newConversationLineage(state.Conversation)

	req := RunRequest{
		Executor:       executor,
		ContextManager: NewContextStateManager(),
		Events:         sink,
		ResolvedModel:  provider.ResolvedModel{BackendModelID: "test-model"},
		Prompt: prompt.AssemblyOptions{
			Conversation: []provider.Message{{Role: provider.MessageRoleUser, Content: "hi"}},
		},
		ModelBudget: prompt.ModelTokenBudget{
			ContextSize:         4096,
			MaxCompletionTokens: 256,
		},
		Limits:         Limits{MaxTurns: 2},
		PromptCacheKey: "test-session-key",
	}
	p := newTurnProgressor(req, prompt.AssemblyOptions{}, nil)

	_, _, _, err := p.prepareTurn(context.Background(), state)
	if err != nil {
		t.Fatalf("prepareTurn() error = %v", err)
	}

	// Clear events from prepareTurn.
	events = nil

	call1 := provider.ToolCall{ID: "call-1", Name: "bash", Arguments: map[string]any{"cmd": "echo first"}}
	_, outcome1 := p.executeSingleToolCall(context.Background(), state, 1, call1)
	if outcome1.Stop {
		t.Fatalf("first executeSingleToolCall() stop = true, want false")
	}

	var afterFirst *output.ContextBudgetEvent
	for _, e := range events {
		if be, ok := output.AsContextBudgetEvent(e.Payload); ok {
			afterFirst = &be
		}
	}
	if afterFirst == nil {
		t.Fatal("no ContextBudgetEvent after first tool call")
	}

	events = nil

	call2 := provider.ToolCall{ID: "call-2", Name: "bash", Arguments: map[string]any{"cmd": "echo second"}}
	_, outcome2 := p.executeSingleToolCall(context.Background(), state, 1, call2)
	if outcome2.Stop {
		t.Fatalf("second executeSingleToolCall() stop = true, want false")
	}

	var afterSecond *output.ContextBudgetEvent
	for _, e := range events {
		if be, ok := output.AsContextBudgetEvent(e.Payload); ok {
			afterSecond = &be
		}
	}
	if afterSecond == nil {
		t.Fatal("no ContextBudgetEvent after second tool call")
	}

	if afterSecond.PromptTokens <= afterFirst.PromptTokens {
		t.Fatalf("second call PromptTokens = %d, want > first call PromptTokens = %d", afterSecond.PromptTokens, afterFirst.PromptTokens)
	}
}

func TestPrepareTurn_ResetsLastBudget(t *testing.T) {
	state := RunState{
		TurnCount:    0,
		Conversation: []Message{{Role: MessageRoleUser, Content: "hello"}},
	}
	req := RunRequest{
		ResolvedModel: provider.ResolvedModel{BackendModelID: "test-model"},
		Prompt: prompt.AssemblyOptions{
			Conversation: []provider.Message{{Role: provider.MessageRoleUser, Content: "hello"}},
		},
		ModelBudget: prompt.ModelTokenBudget{
			ContextSize:         4096,
			MaxCompletionTokens: 256,
		},
		Limits:         Limits{MaxTurns: 2},
		Events:         output.NoopSink{},
		PromptCacheKey: "test-session-key",
	}
	p := newTurnProgressor(req, prompt.AssemblyOptions{}, nil)

	// First prepareTurn.
	_, _, _, err := p.prepareTurn(context.Background(), state)
	if err != nil {
		t.Fatalf("first prepareTurn() error = %v", err)
	}
	if p.lastBudget == nil {
		t.Fatal("p.lastBudget = nil after first prepareTurn")
	}
	firstPtr := p.lastBudget

	// Second prepareTurn with a different turn count.
	state.TurnCount = 1
	_, _, _, err = p.prepareTurn(context.Background(), state)
	if err != nil {
		t.Fatalf("second prepareTurn() error = %v", err)
	}
	if p.lastBudget == nil {
		t.Fatal("p.lastBudget = nil after second prepareTurn")
	}
	if p.lastBudget == firstPtr {
		t.Fatal("p.lastBudget was not reset; same pointer as before")
	}
	if p.lastBudget.EstimatedPromptTokens <= 0 {
		t.Fatalf("p.lastBudget.EstimatedPromptTokens = %d, want > 0 after reset", p.lastBudget.EstimatedPromptTokens)
	}
}

func TestParallelRunLength_ZeroMaxParallelToolsForcesSerialization(t *testing.T) {
	calls := parallelCalls("read", "read", "grep").Message.ToolCalls
	p := newTurnProgressor(RunRequest{ParallelClassOf: func(string) ParallelClass { return ParallelClassTool }, MaxParallelTools: 0}, prompt.AssemblyOptions{}, nil)

	if got := p.parallelRunLength(calls, 0); got != 1 {
		t.Fatalf("parallelRunLength(0) = %d, want 1 (MaxParallelTools: 0 forces serial), received a batch when MaxParallelTools <= 1", got)
	}
}

func TestParallelRunLength_ClassChangeBreaksRun(t *testing.T) {
	calls := parallelCalls("grep", "grep", "code", "grep").Message.ToolCalls
	classifier := func(name string) ParallelClass {
		if name == "code" {
			return ParallelClassDelegation
		}
		if name == "grep" {
			return ParallelClassTool
		}
		return ParallelClassNone
	}
	p := newTurnProgressor(RunRequest{ParallelClassOf: classifier, MaxParallelTools: 2, MaxParallelDelegations: 2}, prompt.AssemblyOptions{}, nil)

	if got := p.parallelRunLength(calls, 0); got != 2 {
		t.Fatalf("parallelRunLength(0) = %d, want 2 (two greps of same tool class)", got)
	}
	if got := p.parallelRunLength(calls, 2); got != 1 {
		t.Fatalf("parallelRunLength(2) = %d, want 1 (code is delegation class, breaks run from tool class)", got)
	}
	if got := p.parallelRunLength(calls, 3); got != 1 {
		t.Fatalf("parallelRunLength(3) = %d, want 1 (single grep after delegation class break)", got)
	}
}

func TestExecuteToolCalls_SeparateLimitsForDelegationAndToolClasses(t *testing.T) {
	var delegationInFlight, toolInFlight, maxDelegationInFlight, maxToolInFlight int32
	barrier := make(chan struct{})
	entered := make(chan string, 5)
	executor := parallelTestExecutor{fn: func(_ context.Context, name string) (any, error) {
		if name == "code" {
			atomic.AddInt32(&delegationInFlight, 1)
			defer atomic.AddInt32(&delegationInFlight, -1)
			for {
				old := atomic.LoadInt32(&maxDelegationInFlight)
				current := atomic.LoadInt32(&delegationInFlight)
				if current <= old || atomic.CompareAndSwapInt32(&maxDelegationInFlight, old, current) {
					break
				}
			}
		} else {
			atomic.AddInt32(&toolInFlight, 1)
			defer atomic.AddInt32(&toolInFlight, -1)
			for {
				old := atomic.LoadInt32(&maxToolInFlight)
				current := atomic.LoadInt32(&toolInFlight)
				if current <= old || atomic.CompareAndSwapInt32(&maxToolInFlight, old, current) {
					break
				}
			}
		}
		entered <- name
		<-barrier
		return name, nil
	}}
	classifier := func(name string) ParallelClass {
		if name == "code" {
			return ParallelClassDelegation
		}
		if name == "grep" {
			return ParallelClassTool
		}
		return ParallelClassNone
	}
	p := newTurnProgressor(RunRequest{Executor: executor, ParallelClassOf: classifier, MaxParallelTools: 4, MaxParallelDelegations: 1, Events: output.NoopSink{}}, prompt.AssemblyOptions{}, nil)
	done := make(chan RunState, 1)
	go func() {
		done <- p.executeToolCalls(context.Background(), RunState{Lineage: newConversationLineage(nil)}, parallelCalls("grep", "grep", "code", "code", "grep")).State
	}()
	for i := 0; i < 2; i++ {
		select {
		case name := <-entered:
			if name != "grep" {
				t.Fatalf("entered call %q before first grep batch completed", name)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("first grep batch did not enter")
		}
	}
	close(barrier)
	<-done
	if got := atomic.LoadInt32(&maxToolInFlight); got != 2 {
		t.Fatalf("max tool-class in-flight = %d, want 2 (two greps in first run)", got)
	}
	if got := atomic.LoadInt32(&maxDelegationInFlight); got != 1 {
		t.Fatalf("max delegation-class in-flight = %d, want 1 (max_parallel_delegations: 1)", got)
	}
}

// statefulTestProvider is a fakeProvider that also implements
// provider.StatefulTranscript, for the compaction guard tests.
type statefulTestProvider struct {
	*fakeProvider
}

func (statefulTestProvider) StatefulTranscript() bool { return true }

func TestHandleCompaction_StatefulTranscript(t *testing.T) {
	tests := []struct {
		name string
		fit  prompt.RequestTokenBudget
	}{
		{
			name: "fits continues without compacting",
			fit:  prompt.RequestTokenBudget{ContextSize: 10, TotalTokens: 8, Fits: true},
		},
		{
			name: "does not fit stops",
			fit:  prompt.RequestTokenBudget{ContextSize: 10, TotalTokens: 100, Fits: false},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			stub := &statefulTestProvider{fakeProvider: &fakeProvider{}}
			compactCalls := 0
			req := RunRequest{
				Provider:    stub,
				Events:      output.NoopSink{},
				ModelBudget: prompt.ModelTokenBudget{ContextSize: 10, MaxCompletionTokens: 5, SummaryMaxTokens: 5},
			}
			p := newTurnProgressor(req, prompt.AssemblyOptions{}, func(_ context.Context, _ RunRequest, _ *RunState, _ int, _ *prompt.RequestTokenBudget, _ map[string]bool, _ *int) (bool, bool, string, error) {
				compactCalls++
				return true, true, "", nil
			})

			outcome := p.handleCompaction(context.Background(), RunState{TurnCount: 1}, tt.fit)

			if compactCalls != 0 {
				t.Fatalf("compactFn calls = %d, want 0", compactCalls)
			}
			if tt.fit.Fits {
				if outcome.Error != nil || outcome.Stop || outcome.Retry {
					t.Fatalf("outcome = %+v, want plain continue", outcome)
				}
				return
			}
			if outcome.Error == nil {
				t.Fatal("outcome.Error = nil, want non-nil")
			}
			if !errors.Is(outcome.Error, errStatefulCompaction) {
				t.Fatalf("outcome.Error = %v, want wrapping errStatefulCompaction", outcome.Error)
			}
			if !outcome.Stop {
				t.Fatal("outcome.Stop = false, want true")
			}
		})
	}
}
