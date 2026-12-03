package delegation

import (
	"context"
	"errors"
	"reflect"
	"testing"

	"github.com/luispabon/steiner/internal/agent"
	"github.com/luispabon/steiner/internal/config"
	"github.com/luispabon/steiner/internal/tool"
)

func TestOutputHistoryRecordsStartedRuns(t *testing.T) {
	s, sink := newAsyncSupervisor(1)
	scope := newOutputScope(s)

	first := newAsyncChild("a", "")
	first.job.GroupScope = scope
	first.job.StartRun = func() (uint64, bool) { return 1, true }
	spawnAsync(batchCtx(testBatchID(1)), t, s, first)
	waitClosed(t, first.started, "first run start")

	record, ok := recordFor(t, s, scope, "a")
	if !ok || len(record.Runs) != 1 {
		t.Fatalf("record after start = %+v, %v; want one started run", record, ok)
	}
	if run := record.Runs[0]; run.Seq != 1 || run.Status != agent.SubAgentOutputPending || run.Output != "" || run.Message != "" {
		t.Fatalf("started run = %+v, want pending run 1 with no output", run)
	}

	close(first.release)
	recv(t, sink.ch, "first completion")
	waitFinished(t, s, "a")
	s.MarkDelivered([]string{"call-a"})
	record, _ = recordFor(t, s, scope, "a")
	if run := record.Runs[0]; run.Seq != 1 || run.Status != agent.SubAgentOutputComplete || run.Output != "out-a" {
		t.Fatalf("delivered run = %+v, want complete run 1 with its output", run)
	}

	// A follow-up starts run 2 and fails, while run 1 stays inheritable history.
	second := newAsyncChild("a", "")
	second.job.GroupScope = scope
	second.job.StartRun = func() (uint64, bool) { return 2, true }
	second.job.Message = "make the parser stricter"
	second.job.ContextFrom = []string{"child-9"}
	second.job.Execute = func(context.Context) (tool.ExecutionResult, error) {
		close(second.started)
		<-second.release
		return tool.ExecutionResult{}, errors.New("child crashed")
	}
	spawnAsync(batchCtx(testBatchID(2)), t, s, second)
	waitClosed(t, second.started, "second run start")
	record, _ = recordFor(t, s, scope, "a")
	if len(record.Runs) != 2 {
		t.Fatalf("runs after follow-up start = %+v, want two", record.Runs)
	}
	if run := record.Runs[1]; run.Seq != 2 || run.Message != "make the parser stricter" || !reflect.DeepEqual(run.ContextFrom, []string{"child-9"}) || run.Status != agent.SubAgentOutputPending {
		t.Fatalf("follow-up run = %+v, want pending run 2 carrying its request", run)
	}

	close(second.release)
	recv(t, sink.ch, "second completion")
	waitFinished(t, s, "a")
	s.MarkDelivered([]string{"call-a"})
	record, _ = recordFor(t, s, scope, "a")
	if len(record.Runs) != 2 {
		t.Fatalf("runs after failure = %+v, want two", record.Runs)
	}
	if run := record.Runs[1]; run.Status != string(StatusFailed) || run.Output != "" || run.Message != "make the parser stricter" {
		t.Fatalf("failed run = %+v, want a failed run with no output and its message", run)
	}
	if run := record.Runs[0]; run.Status != agent.SubAgentOutputComplete || run.Output != "out-a" {
		t.Fatalf("earlier run = %+v, want history preserved", run)
	}
	if record.Status != string(StatusFailed) || record.Output != "" {
		t.Fatalf("mirror after failure = %+v, want the failed run with no output", record)
	}
}

func TestOutputHistoryNeverStartedCancellationIsBounded(t *testing.T) {
	s, sink := newAsyncSupervisor(1)
	scope := newOutputScope(s)
	running := newAsyncChild("a", "")
	running.job.GroupScope = scope
	running.job.StartRun = func() (uint64, bool) { return 1, true }
	spawnAsync(batchCtx(testBatchID(1)), t, s, running)
	waitClosed(t, running.started, "running child start")

	for want := 1; want <= 2; want++ {
		queued := newAsyncChild("b", "")
		queued.job.GroupScope = scope
		queued.job.Message = "text that must not be stored"
		spawnAsync(batchCtx(testBatchID(uint64(want+1))), t, s, queued)
		if got := s.CancelAgent("b", false, CancelCauseUser); got != CancelAccepted {
			t.Fatalf("CancelAgent(b) = %v, want CancelAccepted", got)
		}
		recv(t, sink.ch, "queued cancellation")
		s.MarkDelivered([]string{"call-b"})

		record, ok := recordFor(t, s, scope, "b")
		if !ok {
			t.Fatalf("queued cancellation %d left no record", want)
		}
		if len(record.Runs) != 0 {
			t.Fatalf("queued cancellation %d recorded runs: %+v", want, record.Runs)
		}
		if record.CancelledBeforeStart != want {
			t.Fatalf("queued cancellation %d count = %d, want %d", want, record.CancelledBeforeStart, want)
		}
		if record.Status != string(StatusCancelled) || record.Output != "" {
			t.Fatalf("queued cancellation %d mirror = %+v, want cancelled with no output", want, record)
		}
	}
	close(running.release)
	recv(t, sink.ch, "running completion")
	waitFinished(t, s, "a")
}

func TestOutputHistoryClearDiscardsOnlyHeldRuns(t *testing.T) {
	t.Run("held completion is discarded", func(t *testing.T) {
		s, _ := newAsyncSupervisor(1)
		scope := newOutputScope(s)
		held := newAsyncChild("h", "g")
		held.job.GroupScope = scope
		held.job.StartRun = func() (uint64, bool) { return 1, true }
		spawnAsync(batchCtx(testBatchID(1)), t, s, held)
		waitClosed(t, held.started, "held child start")
		close(held.release)
		waitFinished(t, s, "h")

		if remaining := s.ClearFinishedSubAgents(scope); remaining != 0 {
			t.Fatalf("ClearFinishedSubAgents = %d, want 0", remaining)
		}
		record, _ := recordFor(t, s, scope, "h")
		if len(record.Runs) != 1 || record.Runs[0].Status != agent.SubAgentOutputDiscarded || record.Runs[0].Output != "" {
			t.Fatalf("held run after clear = %+v, want discarded with no output", record.Runs)
		}
		if record.Status != agent.SubAgentOutputPending {
			t.Fatalf("mirror after clear = %q, want pending", record.Status)
		}
	})

	t.Run("posted completion stays pending", func(t *testing.T) {
		s, sink := newAsyncSupervisor(1)
		scope := newOutputScope(s)
		posted := newAsyncChild("p", "")
		posted.job.GroupScope = scope
		posted.job.StartRun = func() (uint64, bool) { return 1, true }
		spawnAsync(batchCtx(testBatchID(1)), t, s, posted)
		waitClosed(t, posted.started, "posted child start")
		close(posted.release)
		recv(t, sink.ch, "posted completion")
		waitFinished(t, s, "p")

		if remaining := s.ClearFinishedSubAgents(scope); remaining != 0 {
			t.Fatalf("ClearFinishedSubAgents = %d, want 0", remaining)
		}
		record, _ := recordFor(t, s, scope, "p")
		if len(record.Runs) != 1 || record.Runs[0].Status != agent.SubAgentOutputPending {
			t.Fatalf("posted run after clear = %+v, want pending", record.Runs)
		}
	})
}

func TestSeedSubAgentOutputsKeepsRunHistory(t *testing.T) {
	s := NewSupervisor(SupervisorOptions{MaxParallel: 1})
	scope := newOutputScope(s)
	ledger := agent.SubAgentOutputLedger{
		Version: agent.SubAgentOutputLedgerVersion,
		Records: []agent.SubAgentOutput{{
			AgentID:   "child-1",
			AgentType: "code",
			Status:    agent.SubAgentOutputPending,
			Output:    "undelivered text",
			Runs: []agent.SubAgentRun{
				{Seq: 1, Message: "first follow-up", ContextFrom: []string{"child-2"}, Status: agent.SubAgentOutputComplete, Output: "delivered"},
				{Seq: 3, Message: "second follow-up", Status: agent.SubAgentOutputPending, Output: "pending text"},
			},
		}},
	}
	s.SeedSubAgentOutputs(scope, ledger)

	record, ok := recordFor(t, s, scope, "child-1")
	if !ok {
		t.Fatal("seeded record is missing")
	}
	if record.Status != agent.SubAgentOutputLost || record.Output != "" {
		t.Fatalf("seeded mirror = %q/%q, want lost with no output", record.Status, record.Output)
	}
	want := []agent.SubAgentRun{
		{Seq: 1, Message: "first follow-up", ContextFrom: []string{"child-2"}, Status: agent.SubAgentOutputComplete, Output: "delivered"},
		{Seq: 3, Message: "second follow-up", Status: agent.SubAgentOutputLost},
	}
	if !reflect.DeepEqual(record.Runs, want) {
		t.Fatalf("seeded runs = %+v, want %+v", record.Runs, want)
	}

	ledger.Records[0].Runs[0].ContextFrom[0] = "mutated"
	ledger.Records[0].Runs[0].Output = "mutated"
	if record, _ := recordFor(t, s, scope, "child-1"); !reflect.DeepEqual(record.Runs, want) {
		t.Fatalf("seed aliases the caller's ledger: %+v", record.Runs)
	}
}

func TestSessionStoreStartRunSequence(t *testing.T) {
	store := NewSessionStore()
	if seq, ok := store.StartRun("missing"); ok || seq != 0 {
		t.Fatalf("StartRun(missing) = %d, %v; want no sequence", seq, ok)
	}

	saveChildSession(store, Spec{AgentID: "child-1"}, agent.RunRequest{}, agent.RunState{}, TokenUsage{}, nil)
	for want := uint64(2); want <= 4; want++ {
		if got, ok := store.StartRun("child-1"); !ok || got != want {
			t.Fatalf("StartRun = %d, %v; want %d", got, ok, want)
		}
	}
	session, _ := store.Get("child-1")
	if session.FollowUpCount != 0 || session.RunSeq != 4 {
		t.Fatalf("session = follow-ups %d, run seq %d; want 0 and 4", session.FollowUpCount, session.RunSeq)
	}

	store.Invalidate("child-1")
	if seq, ok := store.StartRun("child-1"); ok || seq != 0 {
		t.Fatalf("StartRun after invalidate = %d, %v; want no sequence", seq, ok)
	}
}

func TestFollowUpRecordsRunMessageAndContextFrom(t *testing.T) {
	store := NewSessionStore()
	store.Save(&ChildSession{
		Spec:         Spec{AgentID: "child-1", AgentType: AgentTypeReview, Task: "inspect code"},
		Request:      agent.RunRequest{Prompt: promptWithConversation("initial task")},
		Conversation: []agent.Message{{Role: agent.MessageRoleUser, Content: "initial task"}, {Role: agent.MessageRoleAssistant, Content: "first answer"}},
		TurnCount:    2,
		RunSeq:       1,
	})
	s, sink := newAsyncSupervisor(1)
	scope := s.newGroupScope(agent.DelegationGroupLedger{Version: agent.DelegationGroupLedgerVersion})
	seedOwnedFollowUpOutput(t, s, scope, "child-1")
	putOutputRecord(t, s, scope, agent.SubAgentOutput{
		AgentID: "child-9", AgentType: "explore", Status: string(StatusComplete), BatchID: testBatchID(1), Output: "earlier findings",
	})
	handler := NewFollowUpHandler(SubAgentHandlerDeps{
		SubAgentCfg:    config.SubAgentConfig{MaxFollowUps: 10, MaxTurns: 3, MaxTokens: 30},
		SessionStore:   store,
		Supervisor:     s,
		AsyncSubAgents: true,
		GroupScope:     scope,
		Runner: &mockRunner{runFunc: func(_ context.Context, req agent.RunRequest) (agent.RunState, error) {
			conversation := append(append([]agent.Message(nil), req.SourceConversation...), agent.Message{Role: agent.MessageRoleAssistant, Content: "auth reviewed"})
			return agent.RunState{Conversation: conversation, TurnCount: 4, StopReason: agent.StopReasonComplete}, nil
		}},
	})
	ctx := context.WithValue(batchCtx(testBatchID(2)), tool.ExecutionCallIDKey{}, "call-follow-up")
	if _, err := handler(ctx, map[string]any{
		"agent_id":     "child-1",
		"message":      "focus on auth",
		"context_from": []any{"child-9"},
	}); err != nil {
		t.Fatalf("follow_up returned error: %v", err)
	}
	recv(t, sink.ch, "follow-up completion")
	waitFinished(t, s, "child-1")

	record, ok := recordFor(t, s, scope, "child-1")
	if !ok || len(record.Runs) != 1 {
		t.Fatalf("follow-up record = %+v, %v; want one started run", record, ok)
	}
	run := record.Runs[0]
	if run.Seq != 2 || run.Message != "focus on auth" || !reflect.DeepEqual(run.ContextFrom, []string{"child-9"}) || run.Status != agent.SubAgentOutputPending {
		t.Fatalf("follow-up run = %+v, want run 2 with the exact message and references", run)
	}

	s.MarkDelivered([]string{"call-follow-up"})
	record, _ = recordFor(t, s, scope, "child-1")
	if run := record.Runs[0]; run.Status != agent.SubAgentOutputComplete || run.Output != "auth reviewed" {
		t.Fatalf("delivered follow-up run = %+v, want its complete output", run)
	}
}
