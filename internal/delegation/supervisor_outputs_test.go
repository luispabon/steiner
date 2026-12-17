package delegation

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"sync"
	"testing"

	"github.com/luispabon/steiner/internal/agent"
	"github.com/luispabon/steiner/internal/tool"
)

// newOutputScope opens a fresh conversation scope for output record tests.
func newOutputScope(s *Supervisor) string {
	return s.newGroupScope(agent.DelegationGroupLedger{Version: agent.DelegationGroupLedgerVersion})
}

// outputsSnapshot returns the scope's ledger, failing when the scope is gone.
func outputsSnapshot(t *testing.T, s *Supervisor, scope string) agent.SubAgentOutputLedger {
	t.Helper()
	ledger, ok := s.SnapshotSubAgentOutputs(scope)
	if !ok {
		t.Fatalf("SnapshotSubAgentOutputs(%q) reported an unknown scope", scope)
	}
	return ledger
}

// recordFor returns the scope's record for one agent ID.
func recordFor(t *testing.T, s *Supervisor, scope, agentID string) (agent.SubAgentOutput, bool) {
	t.Helper()
	for _, record := range outputsSnapshot(t, s, scope).Records {
		if record.AgentID == agentID {
			return record, true
		}
	}
	return agent.SubAgentOutput{}, false
}

// mirrorOf drops the run history so a test can compare the latest-status
// mirror a record keeps for readers that predate Runs.
func mirrorOf(record agent.SubAgentOutput) agent.SubAgentOutput {
	record.Runs = nil
	record.CancelledBeforeStart = 0
	return record
}

// sameRecord compares a record with its expected mirror, ignoring run history.
func sameRecord(record, want agent.SubAgentOutput) bool {
	return reflect.DeepEqual(mirrorOf(record), want)
}

func TestOutputRecordAcceptCompleteAndPublishAsync(t *testing.T) {
	s, sink := newAsyncSupervisor(1)
	scope := newOutputScope(s)
	a := newAsyncChild("a", "")
	a.job.GroupScope = scope
	a.job.Objective = "ship the parser"
	spawnAsync(batchCtx(testBatchID(1)), t, s, a)

	if s.origin == "" {
		t.Fatal("supervisor origin token is empty")
	}
	ledger := outputsSnapshot(t, s, scope)
	if ledger.Version != agent.SubAgentOutputLedgerVersion {
		t.Fatalf("ledger version = %d, want %d", ledger.Version, agent.SubAgentOutputLedgerVersion)
	}
	want := agent.SubAgentOutput{
		AgentID:   "a",
		AgentType: string(AgentTypeExplore),
		Status:    agent.SubAgentOutputPending,
		Objective: "ship the parser",
		BatchID:   testBatchID(1),
		Origin:    s.origin,
	}
	if len(ledger.Records) != 1 || !sameRecord(ledger.Records[0], want) {
		t.Fatalf("accepted records = %+v, want [%+v]", ledger.Records, want)
	}

	close(a.release)
	if batch := recv(t, sink.ch, "completion"); len(batch) != 1 || batch[0].AgentID != "a" {
		t.Fatalf("completion = %+v", batch)
	}
	waitFinished(t, s, "a")
	if record, _ := recordFor(t, s, scope, "a"); record.Status != agent.SubAgentOutputPending || record.Output != "" {
		t.Fatalf("record published before delivery: %+v", record)
	}

	s.MarkDelivered([]string{"call-a"})
	want.Status = string(StatusComplete)
	want.Output = "out-a"
	record, ok := recordFor(t, s, scope, "a")
	if !ok || !sameRecord(record, want) {
		t.Fatalf("delivered record = %+v, %v, want %+v", record, ok, want)
	}
	if _, ok := s.SnapshotSubAgentOutputs(scope); !ok {
		t.Fatal("unreleased scope disappeared after delivery")
	}
}

func TestOutputRecordRejectedEnqueueWritesNone(t *testing.T) {
	t.Run("duplicate active agent id", func(t *testing.T) {
		s, sink := newAsyncSupervisor(2)
		scope := newOutputScope(s)
		a := newAsyncChild("a", "")
		a.job.GroupScope = scope
		spawnAsync(batchCtx(testBatchID(1)), t, s, a)
		duplicate := newAsyncChild("a", "")
		duplicate.job.GroupScope = scope
		if _, _, err := s.Spawn(batchCtx(testBatchID(2)), duplicate.job); !errors.Is(err, ErrAgentAlreadyActive) {
			t.Fatalf("duplicate spawn error = %v, want ErrAgentAlreadyActive", err)
		}
		record, ok := recordFor(t, s, scope, "a")
		if !ok || record.BatchID != testBatchID(1) || record.Status != agent.SubAgentOutputPending {
			t.Fatalf("record after rejected duplicate = %+v, %v", record, ok)
		}
		close(a.release)
		recv(t, sink.ch, "completion")
		waitFinished(t, s, "a")
	})

	t.Run("group reservation", func(t *testing.T) {
		s := NewSupervisor(SupervisorOptions{MaxParallel: 1})
		scope := s.newGroupScope(agent.DelegationGroupLedger{Version: agent.DelegationGroupLedgerVersion, Names: []string{"taken"}})
		job := newAsyncChild("a", "taken")
		job.job.GroupScope = scope
		if _, _, err := s.Spawn(batchCtx(testBatchID(1)), job.job); err == nil {
			t.Fatal("reused group name was accepted")
		}
		if ledger := outputsSnapshot(t, s, scope); len(ledger.Records) != 0 {
			t.Fatalf("rejected enqueue recorded %+v", ledger.Records)
		}
	})

	t.Run("outstanding cap", func(t *testing.T) {
		s, sink := newAsyncSupervisor(1)
		scope := newOutputScope(s)
		a, b := newAsyncChild("a", ""), newAsyncChild("b", "")
		a.job.GroupScope, b.job.GroupScope = scope, scope
		spawnAsync(batchCtx(testBatchID(1)), t, s, a)
		spawnAsync(batchCtx(testBatchID(1)), t, s, b)
		c := newAsyncChild("c", "")
		c.job.GroupScope = scope
		if _, _, err := s.Spawn(batchCtx(testBatchID(1)), c.job); !errors.Is(err, ErrOutstandingCap) {
			t.Fatalf("third spawn error = %v, want ErrOutstandingCap", err)
		}
		ledger := outputsSnapshot(t, s, scope)
		if len(ledger.Records) != 2 || ledger.Records[0].AgentID != "a" || ledger.Records[1].AgentID != "b" {
			t.Fatalf("records after cap rejection = %+v", ledger.Records)
		}
		close(a.release)
		close(b.release)
		recv(t, sink.ch, "first completion")
		recv(t, sink.ch, "second completion")
		waitFinished(t, s, "a")
		waitFinished(t, s, "b")
	})
}

func TestOutputRecordFollowUpReenqueueSupersedes(t *testing.T) {
	s, sink := newAsyncSupervisor(1)
	scope := newOutputScope(s)
	first := newAsyncChild("a", "")
	first.job.GroupScope = scope
	first.job.Objective = "keep this objective"
	spawnAsync(batchCtx(testBatchID(1)), t, s, first)
	close(first.release)
	recv(t, sink.ch, "first completion")
	waitFinished(t, s, "a")
	s.MarkDelivered([]string{"call-a"})
	if record, _ := recordFor(t, s, scope, "a"); record.Status != string(StatusComplete) {
		t.Fatalf("first record = %+v, want a complete record", record)
	}

	// follow_up re-enqueues the agent under its original ID and carried spec.
	second := newAsyncChild("a", "")
	second.job.GroupScope = scope
	second.job.Objective = "keep this objective"
	spawnAsync(batchCtx(testBatchID(2)), t, s, second)
	record, ok := recordFor(t, s, scope, "a")
	want := agent.SubAgentOutput{
		AgentID:   "a",
		AgentType: string(AgentTypeExplore),
		Status:    agent.SubAgentOutputPending,
		Objective: "keep this objective",
		BatchID:   testBatchID(2),
		Origin:    s.origin,
	}
	if !ok || !sameRecord(record, want) {
		t.Fatalf("re-enqueued record = %+v, %v, want %+v", record, ok, want)
	}

	close(second.release)
	recv(t, sink.ch, "second completion")
	waitFinished(t, s, "a")
	s.MarkDelivered([]string{"call-a"})
	want.Status = string(StatusComplete)
	want.Output = "out-a"
	if record, ok := recordFor(t, s, scope, "a"); !ok || !sameRecord(record, want) {
		t.Fatalf("second delivered record = %+v, %v, want %+v", record, ok, want)
	}
}

func TestOutputRecordBlockingPublishesOnReturn(t *testing.T) {
	s := NewSupervisor(SupervisorOptions{MaxParallel: 1})
	scope := newOutputScope(s)
	a := newAsyncChild("a", "")
	a.job.GroupScope = scope
	a.job.Objective = "blocking objective"
	resultCh := make(chan spawnResult, 1)
	go func() {
		result, err := s.SpawnAndWait(batchCtx(testBatchID(3)), a.job)
		resultCh <- spawnResult{result: result, err: err}
	}()
	waitClosed(t, a.started, "blocking child start")
	if record, _ := recordFor(t, s, scope, "a"); record.Status != agent.SubAgentOutputPending {
		t.Fatalf("record before return = %+v, want pending", record)
	}
	close(a.release)
	got := recv(t, resultCh, "blocking result")
	if got.err != nil {
		t.Fatalf("SpawnAndWait error = %v", got.err)
	}
	dr, ok := got.result.Value.(Result)
	if !ok {
		t.Fatalf("blocking result value = %T, want Result", got.result.Value)
	}
	record, ok := recordFor(t, s, scope, "a")
	if !ok {
		t.Fatal("blocking run left no output record")
	}
	if record.Status != string(StatusComplete) || record.BatchID != testBatchID(3) || record.Objective != "blocking objective" {
		t.Fatalf("blocking record = %+v", record)
	}
	if want := dr.ProjectToolResult().Output; record.Output != want {
		t.Fatalf("blocking record output = %q, want %q", record.Output, want)
	}
}

func TestOutputRecordHeldUntilDelivered(t *testing.T) {
	s, sink := newAsyncSupervisor(2)
	a := newAsyncChild("a", "g")
	spawnAsync(batchCtx(testBatchID(1)), t, s, a)
	scope := a.job.GroupScope
	waitClosed(t, a.started, "a started")
	close(a.release)
	waitFinished(t, s, "a")
	sink.none(t)
	if record, _ := recordFor(t, s, scope, "a"); record.Status != agent.SubAgentOutputPending {
		t.Fatalf("held completion published early: %+v", record)
	}

	s.SealGroupBatch(scope, testBatchID(1))
	if batch := recv(t, sink.ch, "group completion"); len(batch) != 1 || batch[0].AgentID != "a" {
		t.Fatalf("group completion = %+v", batch)
	}
	if record, _ := recordFor(t, s, scope, "a"); record.Status != agent.SubAgentOutputPending || record.Output != "" {
		t.Fatalf("posted completion published before delivery: %+v", record)
	}

	s.MarkDelivered([]string{"call-a"})
	record, ok := recordFor(t, s, scope, "a")
	if !ok || record.Status != string(StatusComplete) || record.Output != "out-a" {
		t.Fatalf("delivered group record = %+v, %v", record, ok)
	}
}

func TestOutputRecordClearDoesNotPublish(t *testing.T) {
	s, sink := newAsyncSupervisor(1)
	a := newAsyncChild("a", "g")
	spawnAsync(batchCtx(testBatchID(1)), t, s, a)
	scope := a.job.GroupScope
	waitClosed(t, a.started, "a started")
	close(a.release)
	waitFinished(t, s, "a")
	if remaining := s.ClearFinishedSubAgents(scope); remaining != 0 {
		t.Fatalf("ClearFinishedSubAgents = %d, want 0", remaining)
	}
	sink.none(t)
	if record, _ := recordFor(t, s, scope, "a"); record.Status != agent.SubAgentOutputPending || record.Output != "" {
		t.Fatalf("clear published the record: %+v", record)
	}
	s.MarkDelivered([]string{"call-a"})
	if record, _ := recordFor(t, s, scope, "a"); record.Status != agent.SubAgentOutputPending || record.Output != "" {
		t.Fatalf("late delivery published a cleared record: %+v", record)
	}
}

func TestOutputRecordDroppedWithScope(t *testing.T) {
	s, sink := newAsyncSupervisor(1)
	scope, release := s.OpenGroupScope(agent.DelegationGroupLedger{Version: agent.DelegationGroupLedgerVersion})
	a := newAsyncChild("a", "")
	a.job.GroupScope = scope
	spawnAsync(batchCtx(testBatchID(1)), t, s, a)
	close(a.release)
	recv(t, sink.ch, "completion")
	waitFinished(t, s, "a")

	release()
	if _, ok := s.SnapshotSubAgentOutputs(scope); !ok {
		t.Fatal("released scope dropped while a record was still unacknowledged")
	}
	s.MarkDelivered([]string{"call-a"})
	if _, ok := s.SnapshotSubAgentOutputs(scope); ok {
		t.Fatal("scope retained its output records after the last acknowledgment")
	}
}

func TestSeedSubAgentOutputsReplacesRecordsAndRaisesSequence(t *testing.T) {
	s := NewSupervisor(SupervisorOptions{MaxParallel: 1})
	scope := newOutputScope(s)
	id := func(seq uint64) string { return fmt.Sprintf("child-%d", seq) }

	s.SeedSubAgentOutputs(scope, agent.SubAgentOutputLedger{
		Version:      agent.SubAgentOutputLedgerVersion,
		LastAgentSeq: 12,
		Records: []agent.SubAgentOutput{
			{AgentID: id(9), Status: agent.SubAgentOutputPending},
			{AgentID: id(4), Status: string(StatusComplete), Output: "restored"},
		},
	})
	got := outputsSnapshot(t, s, scope)
	if got.LastAgentSeq != 12 {
		t.Fatalf("seeded LastAgentSeq = %d, want 12", got.LastAgentSeq)
	}
	if len(got.Records) != 2 || got.Records[0].AgentID != id(4) || got.Records[1].AgentID != id(9) {
		t.Fatalf("seeded records = %+v", got.Records)
	}
	if got.Records[0].Output != "restored" {
		t.Fatalf("restored output = %q", got.Records[0].Output)
	}
	if got.Records[1].Status != agent.SubAgentOutputLost {
		t.Fatalf("seeded pending status = %q, want the lost completion status", got.Records[1].Status)
	}
	if next := s.ReserveAgentID(SubAgentToolName); next != id(13) {
		t.Fatalf("next agent ID = %q, want %q", next, id(13))
	}

	s.SeedSubAgentOutputs(scope, agent.SubAgentOutputLedger{
		Version:      agent.SubAgentOutputLedgerVersion,
		LastAgentSeq: 2,
		Records:      []agent.SubAgentOutput{{AgentID: id(2), Status: agent.SubAgentOutputPending}},
	})
	got = outputsSnapshot(t, s, scope)
	if len(got.Records) != 1 || got.Records[0].AgentID != id(2) {
		t.Fatalf("records after reseed = %+v", got.Records)
	}
	if got.Records[0].Status != agent.SubAgentOutputLost {
		t.Fatalf("reseeded pending status = %q, want the lost completion status", got.Records[0].Status)
	}
	if got.LastAgentSeq != 13 {
		t.Fatalf("lower seed lowered the sequence to %d, want 13", got.LastAgentSeq)
	}

	s.SeedSubAgentOutputs(scope, agent.SubAgentOutputLedger{
		Version:      agent.SubAgentOutputLedgerVersion,
		LastAgentSeq: 3,
		Records:      []agent.SubAgentOutput{{AgentID: id(20), Status: agent.SubAgentOutputPending}},
	})
	if got := outputsSnapshot(t, s, scope).LastAgentSeq; got != 20 {
		t.Fatalf("record sequence did not raise the sequence: %d, want 20", got)
	}

	// A scope this runtime does not hold seeds no records and no sequence: the
	// receiver stays at 20 and the next reservation is child-21.
	s.SeedSubAgentOutputs("unknown-scope", agent.SubAgentOutputLedger{LastAgentSeq: 25})
	if _, ok := s.SnapshotSubAgentOutputs("unknown-scope"); ok {
		t.Fatal("seed created an unknown scope")
	}
	if next := s.ReserveAgentID(SubAgentToolName); next != id(21) {
		t.Fatalf("reserve after unknown-scope seed = %q, want %q", next, id(21))
	}
}

// TestSeedSubAgentOutputsRaisesMintedIDFloor seeds saved records whose
// sequences run past LastAgentSeq and checks the next minted ID clears both.
func TestSeedSubAgentOutputsRaisesMintedIDFloor(t *testing.T) {
	s := NewSupervisor(SupervisorOptions{MaxParallel: 1})
	scope := newOutputScope(s)
	saved := []string{"child-6", "child-4"}
	records := make([]agent.SubAgentOutput, 0, len(saved))
	for _, id := range saved {
		records = append(records, agent.SubAgentOutput{AgentID: id, Status: string(StatusComplete), Output: "saved"})
	}
	s.SeedSubAgentOutputs(scope, agent.SubAgentOutputLedger{
		Version:      agent.SubAgentOutputLedgerVersion,
		LastAgentSeq: 3,
		Records:      records,
	})

	next := s.ReserveAgentID(SubAgentToolName)
	nextSeq, ok := ParseAgentSeq(next)
	if !ok {
		t.Fatalf("minted agent ID %q does not parse", next)
	}
	if nextSeq <= 3 {
		t.Fatalf("minted agent ID %q does not exceed seeded LastAgentSeq 3", next)
	}
	for _, id := range saved {
		seq, _ := ParseAgentSeq(id)
		if nextSeq <= seq {
			t.Fatalf("minted agent ID %q does not exceed saved record %q", next, id)
		}
	}
}

// TestSeedSubAgentOutputsKeepsUnpublishedReservations verifies a ledger seed
// raises this supervisor's sequence without replaying an ID it already
// reserved but has not published, and without rewinding on a lower floor.
func TestSeedSubAgentOutputsKeepsUnpublishedReservations(t *testing.T) {
	s := NewSupervisor(SupervisorOptions{MaxParallel: 1})
	scope := newOutputScope(s)
	if got := s.ReserveAgentID(SubAgentToolName); got != "child-1" {
		t.Fatalf("reserve before seed = %q, want child-1", got)
	}

	s.SeedSubAgentOutputs(scope, agent.SubAgentOutputLedger{
		Version:      agent.SubAgentOutputLedgerVersion,
		LastAgentSeq: 5,
		Records:      []agent.SubAgentOutput{{AgentID: "child-5", Status: string(StatusComplete), Output: "saved"}},
	})
	if got := s.ReserveAgentID(SubAgentToolName); got != "child-6" {
		t.Fatalf("reserve after seed = %q, want child-6", got)
	}

	s.SeedSubAgentOutputs(scope, agent.SubAgentOutputLedger{
		Version:      agent.SubAgentOutputLedgerVersion,
		LastAgentSeq: 2,
	})
	if got := s.ReserveAgentID(SubAgentToolName); got != "child-7" {
		t.Fatalf("reserve after lower seed = %q, want child-7", got)
	}
}

// TestSeedSubAgentOutputsRaisesOnlyItsReceiver verifies a seeded ledger raises
// only the supervisor that received it, so a replacement runtime still starts
// at child-1.
func TestSeedSubAgentOutputsRaisesOnlyItsReceiver(t *testing.T) {
	restored := NewSupervisor(SupervisorOptions{MaxParallel: 1})
	scope := newOutputScope(restored)
	restored.SeedSubAgentOutputs(scope, agent.SubAgentOutputLedger{
		Version:      agent.SubAgentOutputLedgerVersion,
		LastAgentSeq: 12,
	})

	replacement := NewSupervisor(SupervisorOptions{MaxParallel: 1})
	if got := replacement.ReserveAgentID(SubAgentToolName); got != "child-1" {
		t.Fatalf("replacement reserve = %q, want child-1", got)
	}
	if got := restored.ReserveAgentID(SubAgentToolName); got != "child-13" {
		t.Fatalf("restored reserve = %q, want child-13", got)
	}
}

func TestSeedSubAgentOutputsNormalizesPendingRecordsToLost(t *testing.T) {
	s := NewSupervisor(SupervisorOptions{MaxParallel: 1})
	scope := newOutputScope(s)

	s.SeedSubAgentOutputs(scope, agent.SubAgentOutputLedger{
		Version:      agent.SubAgentOutputLedgerVersion,
		LastAgentSeq: 30,
		Records: []agent.SubAgentOutput{
			{AgentID: "child-31", AgentType: "code", Status: agent.SubAgentOutputPending, Objective: "pending work", BatchID: "batch-9", Origin: "dead-process", Output: "stale"},
			{AgentID: "child-32", AgentType: "explore", Status: string(StatusComplete), Output: "done"},
			{AgentID: "child-33", AgentType: "review", Status: string(StatusFailed), Output: "failed text"},
			{AgentID: "child-34", AgentType: "evaluate", Status: string(StatusCancelled)},
		},
	})

	pending, ok := recordFor(t, s, scope, "child-31")
	if !ok {
		t.Fatal("seeded pending record is missing")
	}
	wantPending := agent.SubAgentOutput{
		AgentID:   "child-31",
		AgentType: "code",
		Status:    agent.SubAgentOutputLost,
		Objective: "pending work",
		BatchID:   "batch-9",
		Origin:    "dead-process",
	}
	if !reflect.DeepEqual(pending, wantPending) {
		t.Fatalf("normalized pending record = %+v, want %+v", pending, wantPending)
	}
	if record, _ := recordFor(t, s, scope, "child-32"); record.Status != string(StatusComplete) || record.Output != "done" {
		t.Fatalf("complete record changed: %+v", record)
	}
	if record, _ := recordFor(t, s, scope, "child-33"); record.Status != string(StatusFailed) || record.Output != "failed text" {
		t.Fatalf("failed record changed: %+v", record)
	}
	if record, _ := recordFor(t, s, scope, "child-34"); record.Status != string(StatusCancelled) {
		t.Fatalf("cancelled record changed: %+v", record)
	}

	s.mu.Lock()
	outputRuns := len(s.scopes[scope].outputRuns)
	s.mu.Unlock()
	if outputRuns != 0 {
		t.Fatalf("seeded scope holds %d live run generations, want 0 so nothing can publish", outputRuns)
	}
}

func TestSeedSubAgentOutputsReenqueuedAgentPublishesOverLostRecord(t *testing.T) {
	s, sink := newAsyncSupervisor(1)
	scope := newOutputScope(s)

	s.SeedSubAgentOutputs(scope, agent.SubAgentOutputLedger{
		Version: agent.SubAgentOutputLedgerVersion,
		Records: []agent.SubAgentOutput{{
			AgentID:   "child-77",
			AgentType: string(AgentTypeExplore),
			Status:    agent.SubAgentOutputPending,
			Objective: "resumed work",
		}},
	})
	seeded, _ := recordFor(t, s, scope, "child-77")
	if seeded.Status != agent.SubAgentOutputLost {
		t.Fatalf("seeded status = %q, want lost", seeded.Status)
	}

	a := newAsyncChild("child-77", "")
	a.job.GroupScope = scope
	a.job.Objective = "resumed work"
	spawnAsync(batchCtx(testBatchID(2)), t, s, a)
	record, _ := recordFor(t, s, scope, "child-77")
	if record.Status != agent.SubAgentOutputPending || record.BatchID != testBatchID(2) || record.Objective != "resumed work" {
		t.Fatalf("re-enqueued record = %+v, want a fresh pending record", record)
	}

	close(a.release)
	recv(t, sink.ch, "re-enqueued completion")
	waitFinished(t, s, "child-77")
	s.MarkDelivered([]string{"call-child-77"})
	record, _ = recordFor(t, s, scope, "child-77")
	if record.Status != string(StatusComplete) || record.Output != "out-child-77" {
		t.Fatalf("published record = %+v, want the re-enqueued result", record)
	}
}

func TestSnapshotSubAgentOutputsSortedAndScopeIsolated(t *testing.T) {
	s := NewSupervisor(SupervisorOptions{MaxParallel: 1})
	first := newOutputScope(s)
	second := newOutputScope(s)
	s.SeedSubAgentOutputs(first, agent.SubAgentOutputLedger{
		Version: agent.SubAgentOutputLedgerVersion,
		Records: []agent.SubAgentOutput{
			{AgentID: "child-10", Status: agent.SubAgentOutputPending},
			{AgentID: "notes", Status: agent.SubAgentOutputPending},
			{AgentID: "child-2", Status: string(StatusFailed)},
			{AgentID: "child-x", Status: agent.SubAgentOutputPending},
		},
	})
	want := []string{"child-2", "child-10", "child-x", "notes"}
	for attempt := 0; attempt < 3; attempt++ {
		ledger := outputsSnapshot(t, s, first)
		var got []string
		for _, record := range ledger.Records {
			got = append(got, record.AgentID)
		}
		if len(got) != len(want) {
			t.Fatalf("snapshot %d records = %v, want %v", attempt, got, want)
		}
		for i := range want {
			if got[i] != want[i] {
				t.Fatalf("snapshot %d order = %v, want %v", attempt, got, want)
			}
		}
	}
	ledger := outputsSnapshot(t, s, first)
	ledger.Records[0].Output = "mutated"
	if record, _ := recordFor(t, s, first, "child-2"); record.Output != "" {
		t.Fatalf("snapshot mutation reached the store: %+v", record)
	}

	if got := outputsSnapshot(t, s, second); len(got.Records) != 0 {
		t.Fatalf("second scope sees %+v", got.Records)
	}
	a := newAsyncChild("child-1", "")
	a.job.GroupScope = second
	ticket, _, err := s.Spawn(batchCtx(testBatchID(1)), a.job)
	if err != nil || ticket.AgentID != "child-1" {
		t.Fatalf("Spawn(%q) = %+v, %v", "child-1", ticket, err)
	}
	if _, ok := recordFor(t, s, first, "child-1"); ok {
		t.Fatal("record from one scope is visible in another")
	}
	if _, ok := recordFor(t, s, second, "child-1"); !ok {
		t.Fatal("accepted record missing from its own scope")
	}
	close(a.release)
	waitFinished(t, s, "child-1")
}

func TestOriginTokenIsPerSupervisor(t *testing.T) {
	a := NewSupervisor(SupervisorOptions{MaxParallel: 1})
	b := NewSupervisor(SupervisorOptions{MaxParallel: 1})
	if a.origin == "" || b.origin == "" {
		t.Fatalf("origin tokens = %q, %q", a.origin, b.origin)
	}
	if a.origin == b.origin {
		t.Fatalf("two supervisors share origin token %q", a.origin)
	}
}

func TestOutputRecordsConcurrentAcceptPublishSnapshot(t *testing.T) {
	s, sink := newAsyncSupervisor(4)
	scope := newOutputScope(s)
	const count = 8
	children := make([]*asyncChild, count)
	start := make(chan struct{})
	var spawns sync.WaitGroup
	for i := range children {
		children[i] = newAsyncChild(fmt.Sprintf("child-%d", i+1), "")
		children[i].job.GroupScope = scope
		spawns.Add(1)
		go func(child *asyncChild) {
			defer spawns.Done()
			<-start
			if _, _, err := s.Spawn(batchCtx(testBatchID(1)), child.job); err != nil {
				t.Errorf("Spawn(%s): %v", child.job.AgentID, err)
			}
		}(children[i])
	}

	stop := make(chan struct{})
	var observers sync.WaitGroup
	observers.Add(2)
	go func() {
		defer observers.Done()
		for {
			select {
			case <-stop:
				return
			default:
				if _, ok := s.SnapshotSubAgentOutputs(scope); !ok {
					t.Error("scope disappeared while records were live")
					return
				}
			}
		}
	}()
	go func() {
		defer observers.Done()
		calls := make([]string, 0, count)
		for _, child := range children {
			calls = append(calls, child.job.ParentCallID)
		}
		for {
			select {
			case <-stop:
				return
			default:
				s.MarkDelivered(calls)
			}
		}
	}()

	close(start)
	spawns.Wait()
	states := make([]*jobState, count)
	for i, child := range children {
		states[i] = jobFor(s, child.job.AgentID)
		if states[i] == nil {
			t.Fatalf("job state for %s missing before completion", child.job.AgentID)
		}
	}
	for _, child := range children {
		close(child.release)
	}
	for range children {
		recv(t, sink.ch, "concurrent completion")
	}
	for _, state := range states {
		waitClosed(t, state.done, "concurrent child completion")
	}
	close(stop)
	observers.Wait()
	s.MarkDelivered([]string{"call-child-1", "call-child-2", "call-child-3", "call-child-4", "call-child-5", "call-child-6", "call-child-7", "call-child-8"})

	ledger := outputsSnapshot(t, s, scope)
	if len(ledger.Records) != count {
		t.Fatalf("final records = %+v, want %d", ledger.Records, count)
	}
	for i, record := range ledger.Records {
		wantID := fmt.Sprintf("child-%d", i+1)
		if record.AgentID != wantID {
			t.Fatalf("record %d = %q, want %q", i, record.AgentID, wantID)
		}
		if record.Status != string(StatusComplete) || record.Output != "out-"+wantID {
			t.Fatalf("record %s = %+v, want a complete out-%s", wantID, record, wantID)
		}
	}
}

// enqueueBlocking starts a blocking run without a waiter and returns its state
// once the child's Execute has begun.
func enqueueBlocking(t *testing.T, s *Supervisor, scope string, child *asyncChild, batchID string) *jobState {
	t.Helper()
	child.job.GroupScope = scope
	if _, err := s.enqueue(batchCtx(batchID), child.job, true); err != nil {
		t.Fatalf("enqueue blocking run %s: %v", child.job.AgentID, err)
	}
	waitClosed(t, child.started, child.job.AgentID+" start")
	state := jobFor(s, child.job.AgentID)
	if state == nil {
		t.Fatalf("blocking state for %s missing", child.job.AgentID)
	}
	return state
}

// finishBlocking releases a blocking child and waits for its state to finish.
func finishBlocking(t *testing.T, s *Supervisor, child *asyncChild) {
	t.Helper()
	close(child.release)
	waitFinished(t, s, child.job.AgentID)
}

// settleBlocking replays SpawnAndWait's locked tail for a blocking state.
func settleBlocking(t *testing.T, s *Supervisor, state *jobState) {
	t.Helper()
	s.mu.Lock()
	_, _ = s.settleBlockingLocked(state)
	s.mu.Unlock()
}

// TestOutputRecordRunGeneration pins which run may publish a record: the latest
// accepted run does, a cleared run is not revoked, a superseded run is silent,
// and seeding the scope drops every pending generation.
func TestOutputRecordRunGeneration(t *testing.T) {
	t.Run("cleared without superseding publishes", func(t *testing.T) {
		s := NewSupervisor(SupervisorOptions{MaxParallel: 1})
		scope := newOutputScope(s)
		first := newAsyncChild("a", "")
		state := enqueueBlocking(t, s, scope, first, testBatchID(1))
		finishBlocking(t, s, first)
		if remaining := s.ClearFinishedSubAgents(scope); remaining != 0 {
			t.Fatalf("ClearFinishedSubAgents = %d, want 0", remaining)
		}
		if jobFor(s, "a") != nil {
			t.Fatal("cleared blocking state retained")
		}
		settleBlocking(t, s, state)
		record, ok := recordFor(t, s, scope, "a")
		if !ok || record.Status != string(StatusComplete) || record.BatchID != testBatchID(1) || record.Output != "out-a" {
			t.Fatalf("cleared blocking record = %+v, %v", record, ok)
		}
	})

	t.Run("superseded run does not publish", func(t *testing.T) {
		s := NewSupervisor(SupervisorOptions{MaxParallel: 1})
		scope := newOutputScope(s)
		first := newAsyncChild("a", "")
		stale := enqueueBlocking(t, s, scope, first, testBatchID(1))
		finishBlocking(t, s, first)
		if remaining := s.ClearFinishedSubAgents(scope); remaining != 0 {
			t.Fatalf("ClearFinishedSubAgents = %d, want 0", remaining)
		}
		second := newAsyncChild("a", "")
		second.job.Objective = "second objective"
		fresh := enqueueBlocking(t, s, scope, second, testBatchID(2))
		settleBlocking(t, s, stale)
		record, ok := recordFor(t, s, scope, "a")
		if !ok || record.Status != agent.SubAgentOutputPending || record.BatchID != testBatchID(2) || record.Objective != "second objective" || record.Output != "" {
			t.Fatalf("stale run published over the newer record: %+v, %v", record, ok)
		}
		if jobFor(s, "a") != fresh {
			t.Fatal("stale settlement removed the newer blocking state")
		}
		finishBlocking(t, s, second)
		settleBlocking(t, s, fresh)
		record, ok = recordFor(t, s, scope, "a")
		if !ok || record.Status != string(StatusComplete) || record.BatchID != testBatchID(2) || record.Output != "out-a" {
			t.Fatalf("latest run record = %+v, %v", record, ok)
		}
	})

	t.Run("new run cleared after supersede still does not", func(t *testing.T) {
		s := NewSupervisor(SupervisorOptions{MaxParallel: 1})
		scope := newOutputScope(s)
		first := newAsyncChild("a", "")
		stale := enqueueBlocking(t, s, scope, first, testBatchID(1))
		finishBlocking(t, s, first)
		if remaining := s.ClearFinishedSubAgents(scope); remaining != 0 {
			t.Fatalf("first ClearFinishedSubAgents = %d, want 0", remaining)
		}
		second := newAsyncChild("a", "")
		second.job.Objective = "second objective"
		fresh := enqueueBlocking(t, s, scope, second, testBatchID(2))
		finishBlocking(t, s, second)
		if remaining := s.ClearFinishedSubAgents(scope); remaining != 0 {
			t.Fatalf("second ClearFinishedSubAgents = %d, want 0", remaining)
		}
		settleBlocking(t, s, stale)
		record, ok := recordFor(t, s, scope, "a")
		if !ok || record.Status != agent.SubAgentOutputPending || record.BatchID != testBatchID(2) {
			t.Fatalf("stale run published over a cleared newer run: %+v, %v", record, ok)
		}
		settleBlocking(t, s, fresh)
		record, ok = recordFor(t, s, scope, "a")
		if !ok || record.Status != string(StatusComplete) || record.BatchID != testBatchID(2) || record.Output != "out-a" {
			t.Fatalf("cleared latest run record = %+v, %v", record, ok)
		}
	})

	t.Run("seed drops stale run generations", func(t *testing.T) {
		s := NewSupervisor(SupervisorOptions{MaxParallel: 1})
		scope := newOutputScope(s)
		first := newAsyncChild("a", "")
		stale := enqueueBlocking(t, s, scope, first, testBatchID(1))
		finishBlocking(t, s, first)
		if remaining := s.ClearFinishedSubAgents(scope); remaining != 0 {
			t.Fatalf("ClearFinishedSubAgents = %d, want 0", remaining)
		}
		s.SeedSubAgentOutputs(scope, agent.SubAgentOutputLedger{
			Version: agent.SubAgentOutputLedgerVersion,
			Records: []agent.SubAgentOutput{{
				AgentID:   "a",
				AgentType: string(AgentTypeExplore),
				Status:    agent.SubAgentOutputPending,
				Objective: "seeded objective",
				BatchID:   "seeded-batch",
			}},
		})
		settleBlocking(t, s, stale)
		record, ok := recordFor(t, s, scope, "a")
		if !ok || record.Status != agent.SubAgentOutputLost || record.Objective != "seeded objective" || record.BatchID != "seeded-batch" || record.Output != "" {
			t.Fatalf("stale run changed the seeded record: %+v, %v", record, ok)
		}

		// A run accepted after the seed gets a fresh generation and publishes.
		third := newAsyncChild("a", "")
		third.job.Objective = "post-seed objective"
		fresh := enqueueBlocking(t, s, scope, third, testBatchID(3))
		finishBlocking(t, s, third)
		settleBlocking(t, s, fresh)
		record, ok = recordFor(t, s, scope, "a")
		if !ok || record.Status != string(StatusComplete) || record.Objective != "post-seed objective" || record.BatchID != testBatchID(3) || record.Output != "out-a" {
			t.Fatalf("post-seed run record = %+v, %v", record, ok)
		}
	})
}

func TestOutputRecordCancelledPublishesStatusWithoutOutput(t *testing.T) {
	t.Run("running", func(t *testing.T) {
		s, sink := newAsyncSupervisor(1)
		scope := newOutputScope(s)
		a := newAsyncChild("a", "")
		a.job.GroupScope = scope
		spawnAsync(batchCtx(testBatchID(1)), t, s, a)
		waitClosed(t, a.started, "a started")
		if got := s.CancelAgent("a", false, CancelCauseUser); got != CancelAccepted {
			t.Fatalf("CancelAgent = %v, want CancelAccepted", got)
		}
		if batch := recv(t, sink.ch, "cancelled completion"); len(batch) != 1 || batch[0].Status != string(StatusCancelled) {
			t.Fatalf("cancelled completion = %+v", batch)
		}
		s.MarkDelivered([]string{"call-a"})
		record, ok := recordFor(t, s, scope, "a")
		if !ok || record.Status != string(StatusCancelled) || record.Output != "" {
			t.Fatalf("cancelled record = %+v, %v", record, ok)
		}
	})

	t.Run("queued before start", func(t *testing.T) {
		s, sink := newAsyncSupervisor(1)
		scope := newOutputScope(s)
		a, b := newAsyncChild("a", ""), newAsyncChild("b", "")
		a.job.GroupScope, b.job.GroupScope = scope, scope
		spawnAsync(batchCtx(testBatchID(1)), t, s, a)
		spawnAsync(batchCtx(testBatchID(2)), t, s, b)
		waitClosed(t, a.started, "a started")
		if got := s.CancelAgent("b", false, CancelCauseUser); got != CancelAccepted {
			t.Fatalf("CancelAgent(b) = %v, want CancelAccepted", got)
		}
		if batch := recv(t, sink.ch, "queued cancellation"); len(batch) != 1 || batch[0].AgentID != "b" || batch[0].Status != string(StatusCancelled) {
			t.Fatalf("queued cancellation = %+v", batch)
		}
		s.MarkDelivered([]string{"call-b"})
		record, ok := recordFor(t, s, scope, "b")
		if !ok || record.Status != string(StatusCancelled) || record.Output != "" {
			t.Fatalf("queued cancelled record = %+v, %v", record, ok)
		}
		close(a.release)
		recv(t, sink.ch, "a completion")
		waitFinished(t, s, "a")
	})
}

// putOutputRecord stores one output record directly, bypassing enqueue so
// resolution tests can build arbitrary record states.
func putOutputRecord(t *testing.T, s *Supervisor, scope string, record agent.SubAgentOutput) {
	t.Helper()
	s.mu.Lock()
	defer s.mu.Unlock()
	state := s.scopes[scope]
	if state == nil {
		t.Fatalf("scope %q is unknown", scope)
	}
	state.outputs[record.AgentID] = record
}

// putJobState registers an unacknowledged or acknowledged job state directly.
func putJobState(t *testing.T, s *Supervisor, agentID, scope string, acked bool) {
	t.Helper()
	s.mu.Lock()
	defer s.mu.Unlock()
	s.jobs[agentID] = &jobState{job: ChildJob{AgentID: agentID, GroupScope: scope}, acked: acked}
}

// resolveIDs collects agent IDs from records for compact assertions.
func resolveIDs(records []agent.SubAgentOutput) []string {
	ids := make([]string, len(records))
	for i, record := range records {
		ids[i] = record.AgentID
	}
	return ids
}

func TestResolveOutputsClassifiesEachFailureKind(t *testing.T) {
	s := NewSupervisor(SupervisorOptions{MaxParallel: 1})
	scope := newOutputScope(s)
	other := newOutputScope(s)
	complete := func(id, batch, output string) agent.SubAgentOutput {
		return agent.SubAgentOutput{AgentID: id, AgentType: string(AgentTypeExplore), Status: string(StatusComplete), BatchID: batch, Output: output}
	}
	putOutputRecord(t, s, scope, complete("child-1", testBatchID(1), "one"))
	putOutputRecord(t, s, scope, agent.SubAgentOutput{AgentID: "child-2", AgentType: "explore", Status: agent.SubAgentOutputPending, BatchID: testBatchID(1)})
	putOutputRecord(t, s, scope, agent.SubAgentOutput{AgentID: "child-3", AgentType: "explore", Status: string(StatusFailed), BatchID: testBatchID(1)})
	putOutputRecord(t, s, scope, complete("child-4", testBatchID(9), "four"))
	putOutputRecord(t, s, scope, complete("child-5", testBatchID(1), ""))
	putJobState(t, s, "child-6", scope, false)
	putJobState(t, s, "child-7", other, false)

	ids := []string{"child-1", "child-1", "child-9", "child-6", "child-7", "child-8", "child-2", "child-3", "child-4", "child-5"}
	ok, failures, eligible := s.resolveOutputs(scope, testBatchID(9), "child-9", ids)

	wantFailures := []refFailure{
		{ID: "child-1", Kind: refFailureDuplicate},
		{ID: "child-9", Kind: refFailureSelf},
		{ID: "child-6", Kind: refFailureUnacked},
		{ID: "child-7", Kind: refFailureUnknown},
		{ID: "child-8", Kind: refFailureUnknown},
		{ID: "child-2", Kind: refFailurePending},
		{ID: "child-3", Kind: refFailureNotComplete, Status: string(StatusFailed)},
		{ID: "child-4", Kind: refFailureSameBatch},
		{ID: "child-5", Kind: refFailureEmptyOutput},
	}
	if !reflect.DeepEqual(failures, wantFailures) {
		t.Fatalf("failures = %+v, want %+v", failures, wantFailures)
	}
	if got := resolveIDs(ok); len(got) != 1 || got[0] != "child-1" {
		t.Fatalf("resolved IDs = %v, want [child-1]", got)
	}
	if got := resolveIDs(eligible); len(got) != 1 || got[0] != "child-1" {
		t.Fatalf("eligible IDs = %v, want [child-1]", got)
	}

	ok[0].Output = "mutated"
	if record, _ := recordFor(t, s, scope, "child-1"); record.Output != "one" {
		t.Fatalf("resolved record mutation reached the store: %+v", record)
	}
}

func TestResolveOutputsAckedSameScopeJobResolvesRecord(t *testing.T) {
	s := NewSupervisor(SupervisorOptions{MaxParallel: 1})
	scope := newOutputScope(s)
	putOutputRecord(t, s, scope, agent.SubAgentOutput{
		AgentID: "child-1", AgentType: "explore", Status: string(StatusComplete), BatchID: testBatchID(1), Output: "one",
	})
	putJobState(t, s, "child-1", scope, true)
	ok, failures, _ := s.resolveOutputs(scope, testBatchID(9), "", []string{"child-1"})
	if len(failures) != 0 || len(ok) != 1 || ok[0].Output != "one" {
		t.Fatalf("resolved = %+v, failures = %+v; want the complete record", ok, failures)
	}
}

func TestResolveOutputsScopeIsolation(t *testing.T) {
	s := NewSupervisor(SupervisorOptions{MaxParallel: 1})
	first := newOutputScope(s)
	second := newOutputScope(s)
	putOutputRecord(t, s, second, agent.SubAgentOutput{
		AgentID: "child-1", AgentType: "explore", Status: string(StatusComplete), BatchID: testBatchID(1), Output: "one",
	})
	ok, failures, eligible := s.resolveOutputs(first, testBatchID(9), "", []string{"child-1"})
	if len(ok) != 0 || len(failures) != 1 || failures[0].Kind != refFailureUnknown {
		t.Fatalf("cross-scope resolution = %+v, %+v; want one unknown failure", ok, failures)
	}
	if len(eligible) != 0 {
		t.Fatalf("cross-scope eligible = %+v, want none", eligible)
	}
}

func TestResolveOutputsEligibleEmptyBatchAndSelfExclusion(t *testing.T) {
	s := NewSupervisor(SupervisorOptions{MaxParallel: 1})
	scope := newOutputScope(s)
	putOutputRecord(t, s, scope, agent.SubAgentOutput{
		AgentID: "child-1", AgentType: "explore", Status: string(StatusComplete), BatchID: "", Output: "one",
	})
	putOutputRecord(t, s, scope, agent.SubAgentOutput{
		AgentID: "child-2", AgentType: "code", Status: string(StatusComplete), BatchID: testBatchID(1), Output: "two",
	})

	ok, failures, eligible := s.resolveOutputs(scope, "", "child-2", []string{"child-1"})
	if len(failures) != 0 || len(ok) != 1 || ok[0].AgentID != "child-1" {
		t.Fatalf("empty-batch resolution = %+v, %+v; want child-1 resolved", ok, failures)
	}
	if len(eligible) != 0 {
		t.Fatalf("successful resolution computed eligible = %+v, want none", eligible)
	}

	_, failures, eligible = s.resolveOutputs(scope, "", "child-2", []string{"child-1", "child-unknown"})
	if len(failures) != 1 || failures[0].Kind != refFailureUnknown {
		t.Fatalf("unknown reference failures = %+v, want unknown", failures)
	}
	if got := resolveIDs(eligible); !reflect.DeepEqual(got, []string{"child-1"}) {
		t.Fatalf("eligible IDs = %v, want [child-1] (empty batch passes, self excluded)", got)
	}

	_, failures, _ = s.resolveOutputs(scope, testBatchID(1), "", []string{"child-2"})
	if len(failures) != 1 || failures[0].Kind != refFailureSameBatch {
		t.Fatalf("non-empty same-batch failures = %+v, want sameBatch", failures)
	}
}

func TestResolveOutputsEligibleNewestTwenty(t *testing.T) {
	s := NewSupervisor(SupervisorOptions{MaxParallel: 1})
	scope := newOutputScope(s)
	for i := 1; i <= 25; i++ {
		putOutputRecord(t, s, scope, agent.SubAgentOutput{
			AgentID: fmt.Sprintf("child-%d", i), AgentType: "explore", Status: string(StatusComplete), BatchID: testBatchID(1), Output: fmt.Sprintf("out-%d", i),
		})
	}
	putOutputRecord(t, s, scope, agent.SubAgentOutput{
		AgentID: "child-26", AgentType: "explore", Status: string(StatusComplete), BatchID: testBatchID(9), Output: "same batch",
	})
	putOutputRecord(t, s, scope, agent.SubAgentOutput{
		AgentID: "child-27", AgentType: "explore", Status: string(StatusComplete), BatchID: testBatchID(1), Output: "",
	})
	putOutputRecord(t, s, scope, agent.SubAgentOutput{
		AgentID: "child-28", AgentType: "explore", Status: agent.SubAgentOutputPending, BatchID: testBatchID(1), Output: "pending output",
	})
	putOutputRecord(t, s, scope, agent.SubAgentOutput{
		AgentID: "notes", AgentType: "explore", Status: string(StatusComplete), BatchID: testBatchID(1), Output: "unparsable ID",
	})

	_, _, eligible := s.resolveOutputs(scope, testBatchID(9), "", []string{"child-25", "child-unknown"})
	if len(eligible) != maxEligibleResults {
		t.Fatalf("eligible count = %d, want %d", len(eligible), maxEligibleResults)
	}
	for i, record := range eligible {
		want := fmt.Sprintf("child-%d", 25-i)
		if record.AgentID != want {
			t.Fatalf("eligible[%d] = %q, want %q", i, record.AgentID, want)
		}
	}
}

func TestResolveOutputsEligibleOrderWithUnparsableIDs(t *testing.T) {
	s := NewSupervisor(SupervisorOptions{MaxParallel: 1})
	scope := newOutputScope(s)
	for _, id := range []string{"child-2", "notes", "child-10", "alpha"} {
		putOutputRecord(t, s, scope, agent.SubAgentOutput{
			AgentID: id, AgentType: "explore", Status: string(StatusComplete), BatchID: testBatchID(9), Output: "out-" + id,
		})
	}
	_, failures, eligible := s.resolveOutputs(scope, testBatchID(1), "", []string{"child-unknown"})
	if len(failures) != 1 || failures[0].Kind != refFailureUnknown {
		t.Fatalf("unknown reference failures = %+v, want unknown", failures)
	}
	want := []string{"child-10", "child-2", "notes", "alpha"}
	if got := resolveIDs(eligible); !reflect.DeepEqual(got, want) {
		t.Fatalf("eligible IDs = %v, want %v", got, want)
	}
}

func TestResolveOutputsConcurrentAcceptPublish(t *testing.T) {
	s, sink := newAsyncSupervisor(4)
	scope := newOutputScope(s)
	const count = 4
	children := make([]*asyncChild, count)
	for i := range children {
		children[i] = newAsyncChild(fmt.Sprintf("child-%d", i+1), "")
		children[i].job.GroupScope = scope
		spawnAsync(batchCtx(testBatchID(1)), t, s, children[i])
	}

	stop := make(chan struct{})
	var observers sync.WaitGroup
	observers.Add(1)
	go func() {
		defer observers.Done()
		for {
			select {
			case <-stop:
				return
			default:
				ok, _, _ := s.resolveOutputs(scope, testBatchID(9), "child-99", []string{"child-1", "child-2", "child-3", "child-4"})
				for _, record := range ok {
					if record.Status != string(StatusComplete) || record.Output == "" {
						t.Errorf("resolved an ineligible record: %+v", record)
						return
					}
				}
			}
		}
	}()

	for _, child := range children {
		close(child.release)
	}
	for range children {
		recv(t, sink.ch, "concurrent resolve completion")
	}
	for _, child := range children {
		waitFinished(t, s, child.job.AgentID)
	}
	s.MarkDelivered([]string{"call-child-1", "call-child-2", "call-child-3", "call-child-4"})
	close(stop)
	observers.Wait()

	ok, failures, eligible := s.resolveOutputs(scope, testBatchID(9), "child-99", []string{"child-1", "child-2", "child-3", "child-4", "child-unknown"})
	if len(failures) != 1 || failures[0].Kind != refFailureUnknown || len(ok) != count || len(eligible) != count {
		t.Fatalf("final resolution = %+v, %+v, %+v; want %d complete records", ok, failures, eligible, count)
	}
}

func TestOutputRecordProjectionFailurePublishesFailed(t *testing.T) {
	s, sink := newAsyncSupervisor(1)
	scope := newOutputScope(s)
	job := ChildJob{
		AgentID:      "a",
		AgentType:    AgentTypeExplore,
		ParentCallID: "call-a",
		GroupScope:   scope,
		Objective:    "unprojectable",
		Execute: func(context.Context) (tool.ExecutionResult, error) {
			return tool.ExecutionResult{Value: "plain value"}, nil
		},
	}
	if _, _, err := s.Spawn(batchCtx(testBatchID(1)), job); err != nil {
		t.Fatalf("Spawn: %v", err)
	}
	if batch := recv(t, sink.ch, "projection failure completion"); len(batch) != 1 || batch[0].Status != string(StatusFailed) {
		t.Fatalf("projection failure completion = %+v", batch)
	}
	waitFinished(t, s, "a")
	s.MarkDelivered([]string{"call-a"})
	record, ok := recordFor(t, s, scope, "a")
	if !ok || record.Status != string(StatusFailed) || record.Output != "" {
		t.Fatalf("failed record = %+v, %v", record, ok)
	}
}

func TestResolveOutputsHistoryEligibility(t *testing.T) {
	completed := func(seq uint64, output string) agent.SubAgentRun {
		return agent.SubAgentRun{Seq: seq, Status: agent.SubAgentOutputComplete, Output: output}
	}
	cases := []struct {
		name      string
		record    agent.SubAgentOutput
		wantKind  refFailureKind
		wantState string
		wantOK    bool
	}{
		{
			name: "legacy complete",
			record: agent.SubAgentOutput{
				AgentID: "child-1", Status: agent.SubAgentOutputComplete, BatchID: testBatchID(1), Output: "one",
			},
			wantOK: true,
		},
		{
			name: "legacy failed",
			record: agent.SubAgentOutput{
				AgentID: "child-1", Status: string(StatusFailed), BatchID: testBatchID(1),
			},
			wantKind:  refFailureNotComplete,
			wantState: string(StatusFailed),
		},
		{
			name: "legacy pending",
			record: agent.SubAgentOutput{
				AgentID: "child-1", Status: agent.SubAgentOutputPending, BatchID: testBatchID(1),
			},
			wantKind: refFailurePending,
		},
		{
			name: "legacy complete empty",
			record: agent.SubAgentOutput{
				AgentID: "child-1", Status: agent.SubAgentOutputComplete, BatchID: testBatchID(1),
			},
			wantKind: refFailureEmptyOutput,
		},
		{
			name: "failed latest keeps earlier complete",
			record: agent.SubAgentOutput{
				AgentID: "child-1", Status: string(StatusFailed), BatchID: testBatchID(1),
				Runs: []agent.SubAgentRun{completed(1, "one"), {Seq: 2, Message: "again", Status: string(StatusFailed)}},
			},
			wantOK: true,
		},
		{
			name: "partial latest keeps earlier complete",
			record: agent.SubAgentOutput{
				AgentID: "child-1", Status: string(StatusPartial), BatchID: testBatchID(1),
				Runs: []agent.SubAgentRun{completed(1, "one"), {Seq: 2, Status: string(StatusPartial)}},
			},
			wantOK: true,
		},
		{
			name: "cancelled aggregate keeps earlier complete",
			record: agent.SubAgentOutput{
				AgentID: "child-1", Status: string(StatusCancelled), BatchID: testBatchID(1), CancelledBeforeStart: 1,
				Runs: []agent.SubAgentRun{completed(1, "one")},
			},
			wantOK: true,
		},
		{
			name: "lost latest keeps earlier complete",
			record: agent.SubAgentOutput{
				AgentID: "child-1", Status: agent.SubAgentOutputLost, BatchID: testBatchID(1),
				Runs: []agent.SubAgentRun{completed(1, "one"), {Seq: 2, Status: agent.SubAgentOutputLost}},
			},
			wantOK: true,
		},
		{
			name: "discarded latest keeps earlier complete",
			record: agent.SubAgentOutput{
				AgentID: "child-1", Status: agent.SubAgentOutputPending, BatchID: testBatchID(1),
				Runs: []agent.SubAgentRun{completed(1, "one"), {Seq: 2, Status: agent.SubAgentOutputDiscarded}},
			},
			wantOK: true,
		},
		{
			name: "empty latest keeps earlier complete",
			record: agent.SubAgentOutput{
				AgentID: "child-1", Status: agent.SubAgentOutputComplete, BatchID: testBatchID(1),
				Runs: []agent.SubAgentRun{completed(1, "one"), completed(2, "")},
			},
			wantOK: true,
		},
		{
			name: "pending latest rejects earlier complete",
			record: agent.SubAgentOutput{
				AgentID: "child-1", Status: agent.SubAgentOutputPending, BatchID: testBatchID(1),
				Runs: []agent.SubAgentRun{completed(1, "one"), {Seq: 2, Status: agent.SubAgentOutputPending}},
			},
			wantKind: refFailurePending,
		},
		{
			name: "same-batch failure rejects earlier complete",
			record: agent.SubAgentOutput{
				AgentID: "child-1", Status: string(StatusFailed), BatchID: testBatchID(9),
				Runs: []agent.SubAgentRun{completed(1, "one"), {Seq: 2, Status: string(StatusFailed)}},
			},
			wantKind: refFailureSameBatch,
		},
		{
			name: "no complete response",
			record: agent.SubAgentOutput{
				AgentID: "child-1", Status: string(StatusFailed), BatchID: testBatchID(1),
				Runs: []agent.SubAgentRun{{Seq: 1, Status: string(StatusPartial)}, {Seq: 2, Status: string(StatusFailed)}},
			},
			wantKind:  refFailureNotComplete,
			wantState: string(StatusFailed),
		},
		{
			name: "empty history without output",
			record: agent.SubAgentOutput{
				AgentID: "child-1", Status: agent.SubAgentOutputComplete, BatchID: testBatchID(1),
				Runs: []agent.SubAgentRun{completed(1, "")},
			},
			wantKind: refFailureEmptyOutput,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s := NewSupervisor(SupervisorOptions{MaxParallel: 1})
			scope := newOutputScope(s)
			putOutputRecord(t, s, scope, tc.record)
			ok, failures, _ := s.resolveOutputs(scope, testBatchID(9), "", []string{"child-1"})
			if tc.wantOK {
				if len(failures) != 0 || len(ok) != 1 || ok[0].AgentID != "child-1" {
					t.Fatalf("resolved = %+v, failures = %+v; want the record resolved", ok, failures)
				}
				return
			}
			if len(ok) != 0 || len(failures) != 1 {
				t.Fatalf("resolved = %+v, failures = %+v; want exactly one failure", ok, failures)
			}
			if failures[0].Kind != tc.wantKind || failures[0].Status != tc.wantState {
				t.Fatalf("failure = %+v, want kind %v with status %q", failures[0], tc.wantKind, tc.wantState)
			}
		})
	}
}

func TestResolveOutputsEligibleIncludesDegradedRecords(t *testing.T) {
	s := NewSupervisor(SupervisorOptions{MaxParallel: 1})
	scope := newOutputScope(s)
	completeRun := func(seq uint64) agent.SubAgentRun {
		return agent.SubAgentRun{Seq: seq, Status: agent.SubAgentOutputComplete, Output: "one"}
	}
	putOutputRecord(t, s, scope, agent.SubAgentOutput{
		AgentID: "child-1", AgentType: "explore", Status: string(StatusFailed), BatchID: testBatchID(1),
		Runs: []agent.SubAgentRun{completeRun(1), {Seq: 2, Status: string(StatusFailed)}},
	})
	putOutputRecord(t, s, scope, agent.SubAgentOutput{
		AgentID: "child-2", AgentType: "explore", Status: agent.SubAgentOutputPending, BatchID: testBatchID(1),
		Runs: []agent.SubAgentRun{completeRun(1), {Seq: 2, Status: agent.SubAgentOutputPending}},
	})
	putOutputRecord(t, s, scope, agent.SubAgentOutput{
		AgentID: "child-3", AgentType: "explore", Status: string(StatusFailed), BatchID: testBatchID(1),
		Runs: []agent.SubAgentRun{{Seq: 1, Status: string(StatusFailed)}},
	})
	putOutputRecord(t, s, scope, agent.SubAgentOutput{
		AgentID: "child-4", AgentType: "explore", Status: agent.SubAgentOutputPending, BatchID: testBatchID(1),
		Runs: []agent.SubAgentRun{completeRun(1), {Seq: 2, Status: agent.SubAgentOutputDiscarded}},
	})
	putOutputRecord(t, s, scope, agent.SubAgentOutput{
		AgentID: "child-5", AgentType: "explore", Status: agent.SubAgentOutputComplete, BatchID: testBatchID(9), Output: "same batch",
	})
	putOutputRecord(t, s, scope, agent.SubAgentOutput{
		AgentID: "child-6", AgentType: "explore", Status: agent.SubAgentOutputComplete, BatchID: testBatchID(1), Output: "self",
	})
	// child-7 holds an unacknowledged job in this scope, so resolution rejects
	// it and the eligible list must too.
	putOutputRecord(t, s, scope, agent.SubAgentOutput{
		AgentID: "child-7", AgentType: "explore", Status: agent.SubAgentOutputComplete, BatchID: testBatchID(1), Output: "unacked",
	})
	putJobState(t, s, "child-7", scope, false)

	_, failures, eligible := s.resolveOutputs(scope, testBatchID(9), "child-6", []string{"child-unknown"})
	if len(failures) != 1 || failures[0].Kind != refFailureUnknown {
		t.Fatalf("failures = %+v, want one unknown failure", failures)
	}
	if got := resolveIDs(eligible); !reflect.DeepEqual(got, []string{"child-4", "child-1"}) {
		t.Fatalf("eligible IDs = %v, want [child-4 child-1] (degraded records newest first)", got)
	}
}

func TestOutputRefEligibilitySharedByResolutionAndEligibility(t *testing.T) {
	completeRun := agent.SubAgentRun{Seq: 1, Status: agent.SubAgentOutputComplete, Output: "one"}
	cases := []struct {
		name      string
		record    agent.SubAgentOutput
		batch     string
		selfID    string
		scopeJob  bool
		acked     bool
		wantOK    bool
		wantKind  refFailureKind
		wantState string
	}{
		{
			name: "complete in another batch",
			record: agent.SubAgentOutput{
				AgentID: "child-1", AgentType: "explore", Status: string(StatusComplete), BatchID: testBatchID(1), Output: "one",
			},
			batch:  testBatchID(9),
			wantOK: true,
		},
		{
			name: "pending latest run",
			record: agent.SubAgentOutput{
				AgentID: "child-1", AgentType: "explore", Status: agent.SubAgentOutputPending, BatchID: testBatchID(1),
				Runs: []agent.SubAgentRun{completeRun, {Seq: 2, Status: agent.SubAgentOutputPending}},
			},
			batch:    testBatchID(9),
			wantKind: refFailurePending,
		},
		{
			name: "same batch",
			record: agent.SubAgentOutput{
				AgentID: "child-1", AgentType: "explore", Status: string(StatusComplete), BatchID: testBatchID(9), Output: "one",
			},
			batch:    testBatchID(9),
			wantKind: refFailureSameBatch,
		},
		{
			name: "complete without output",
			record: agent.SubAgentOutput{
				AgentID: "child-1", AgentType: "explore", Status: string(StatusComplete), BatchID: testBatchID(1),
			},
			batch:    testBatchID(9),
			wantKind: refFailureEmptyOutput,
		},
		{
			name: "failed record",
			record: agent.SubAgentOutput{
				AgentID: "child-1", AgentType: "explore", Status: string(StatusFailed), BatchID: testBatchID(1),
			},
			batch:     testBatchID(9),
			wantKind:  refFailureNotComplete,
			wantState: string(StatusFailed),
		},
		{
			name: "self reference",
			record: agent.SubAgentOutput{
				AgentID: "child-1", AgentType: "explore", Status: string(StatusComplete), BatchID: testBatchID(1), Output: "one",
			},
			batch:    testBatchID(9),
			selfID:   "child-1",
			wantKind: refFailureSelf,
		},
		{
			name: "unacked job in scope",
			record: agent.SubAgentOutput{
				AgentID: "child-1", AgentType: "explore", Status: string(StatusComplete), BatchID: testBatchID(1), Output: "one",
			},
			batch:    testBatchID(9),
			scopeJob: true,
			wantKind: refFailureUnacked,
		},
		{
			name: "acked job in scope",
			record: agent.SubAgentOutput{
				AgentID: "child-1", AgentType: "explore", Status: string(StatusComplete), BatchID: testBatchID(1), Output: "one",
			},
			batch:    testBatchID(9),
			scopeJob: true,
			acked:    true,
			wantOK:   true,
		},
		{
			name: "degraded latest run keeps earlier complete",
			record: agent.SubAgentOutput{
				AgentID: "child-1", AgentType: "explore", Status: string(StatusFailed), BatchID: testBatchID(1),
				Runs: []agent.SubAgentRun{completeRun, {Seq: 2, Status: string(StatusFailed)}},
			},
			batch:  testBatchID(9),
			wantOK: true,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s := NewSupervisor(SupervisorOptions{MaxParallel: 1})
			scope := newOutputScope(s)
			putOutputRecord(t, s, scope, tc.record)
			if tc.scopeJob {
				putJobState(t, s, tc.record.AgentID, scope, tc.acked)
			}
			ok, failures, _ := s.resolveOutputs(scope, tc.batch, tc.selfID, []string{tc.record.AgentID})
			if tc.wantOK {
				if len(failures) != 0 || len(ok) != 1 {
					t.Fatalf("resolved = %+v, failures = %+v; want the record resolved", ok, failures)
				}
			} else if len(ok) != 0 || len(failures) != 1 || failures[0].Kind != tc.wantKind || failures[0].Status != tc.wantState {
				t.Fatalf("resolved = %+v, failures = %+v; want one kind %v failure with status %q", ok, failures, tc.wantKind, tc.wantState)
			}

			// An unknown reference forces the eligible list, which must keep only
			// the records resolution accepts.
			_, _, eligible := s.resolveOutputs(scope, tc.batch, tc.selfID, []string{tc.record.AgentID, "child-unknown"})
			wantEligible := []string{}
			if tc.wantOK {
				wantEligible = []string{tc.record.AgentID}
			}
			if got := resolveIDs(eligible); !reflect.DeepEqual(got, wantEligible) {
				t.Fatalf("eligible IDs = %v, want %v", got, wantEligible)
			}
		})
	}
}

func TestResolveOutputsClonesRunHistory(t *testing.T) {
	s := NewSupervisor(SupervisorOptions{MaxParallel: 1})
	scope := newOutputScope(s)
	putOutputRecord(t, s, scope, agent.SubAgentOutput{
		AgentID: "child-1", AgentType: "explore", Status: agent.SubAgentOutputComplete, BatchID: testBatchID(1), Output: "one",
		Runs: []agent.SubAgentRun{{Seq: 1, Status: agent.SubAgentOutputComplete, Output: "one"}},
	})
	ok, failures, _ := s.resolveOutputs(scope, testBatchID(9), "", []string{"child-1"})
	if len(failures) != 0 || len(ok) != 1 || len(ok[0].Runs) != 1 {
		t.Fatalf("resolved = %+v, failures = %+v; want one record with history", ok, failures)
	}
	ok[0].Runs[0].Output = "mutated"
	ok[0].Runs[0].ContextFrom = append(ok[0].Runs[0].ContextFrom, "child-9")
	if record, _ := recordFor(t, s, scope, "child-1"); record.Runs[0].Output != "one" || len(record.Runs[0].ContextFrom) != 0 {
		t.Fatalf("resolved history mutation reached the store: %+v", record.Runs[0])
	}
}

func TestEligibleOutputsClonesRunHistory(t *testing.T) {
	s := NewSupervisor(SupervisorOptions{MaxParallel: 1})
	scope := newOutputScope(s)
	putOutputRecord(t, s, scope, agent.SubAgentOutput{
		AgentID: "child-1", AgentType: "explore", Status: string(StatusFailed), BatchID: testBatchID(1),
		Runs: []agent.SubAgentRun{
			{Seq: 1, Status: agent.SubAgentOutputComplete, Output: "one", ContextFrom: []string{"child-2"}},
			{Seq: 2, Status: string(StatusFailed)},
		},
	})
	_, failures, eligible := s.resolveOutputs(scope, testBatchID(9), "", []string{"child-unknown"})
	if len(failures) != 1 || len(eligible) != 1 || len(eligible[0].Runs) != 2 {
		t.Fatalf("failures = %+v, eligible = %+v; want one degraded eligible record", failures, eligible)
	}
	eligible[0].Runs[0].Output = "mutated"
	eligible[0].Runs[0].ContextFrom[0] = "mutated"
	record, _ := recordFor(t, s, scope, "child-1")
	if record.Runs[0].Output != "one" || !reflect.DeepEqual(record.Runs[0].ContextFrom, []string{"child-2"}) {
		t.Fatalf("eligible mutation reached the store: %+v", record.Runs[0])
	}
}
