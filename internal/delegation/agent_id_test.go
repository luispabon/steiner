package delegation

import (
	"errors"
	"math"
	"strings"
	"sync"
	"testing"
)

// setAgentSeqForTesting seeds a supervisor's child ID sequence.
func setAgentSeqForTesting(t *testing.T, s *Supervisor, value uint64) {
	t.Helper()
	storeAgentSeq(s, value)
}

func storeAgentSeq(s *Supervisor, value uint64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.agentSeq = value
}

// resetProcessHashForTesting resets the process hash, allowing tests to simulate
// a new process. This is unexported and only for testing.
func resetProcessHashForTesting() {
	processHashMu.Lock()
	defer processHashMu.Unlock()
	processHashValue = ""
}

// TestSupervisorSequenceIsLocal verifies each supervisor epoch mints its own
// child IDs from child-1, so two runtimes never share a sequence.
func TestSupervisorSequenceIsLocal(t *testing.T) {
	t.Parallel()
	first := NewSupervisor(SupervisorOptions{MaxParallel: 1})
	second := NewSupervisor(SupervisorOptions{MaxParallel: 1})

	if got := first.ReserveAgentID(SubAgentToolName); got != "child-1" {
		t.Fatalf("first supervisor reserve = %q, want child-1", got)
	}
	if got := second.ReserveAgentID(SubAgentToolName); got != "child-1" {
		t.Fatalf("second supervisor first reserve = %q, want child-1", got)
	}
	if got := first.ReserveAgentID(SubAgentToolName); got != "child-2" {
		t.Fatalf("first supervisor second reserve = %q, want child-2", got)
	}
}

// TestReplacementEpochStartsFreshState verifies the conversation-reset
// contract at the delegation layer. An accepted clear replaces the session's
// delegation epoch with one built by newDelegationRuntime
// (cmd/steiner/interactive_session_delegation.go) from NewSupervisor,
// NewSessionStore and NewAdvisorBudgetStore. The replacement must number
// children from child-1 and own empty stores, while the retired epoch keeps its
// state for results still referencing it.
func TestReplacementEpochStartsFreshState(t *testing.T) {
	t.Parallel()
	retiredSupervisor := NewSupervisor(SupervisorOptions{MaxParallel: 1})
	retiredSessions := NewSessionStore()
	retiredBudgets := NewAdvisorBudgetStore()
	if !retiredSessions.Save(&ChildSession{Spec: Spec{AgentID: "child-1"}}) {
		t.Fatal("retired SessionStore.Save() = false, want true")
	}
	retiredBudget := retiredBudgets.StateFor("child-1")
	if got := retiredSupervisor.ReserveAgentID(SubAgentToolName); got != "child-1" {
		t.Fatalf("retired supervisor first reserve = %q, want child-1", got)
	}

	replacementSupervisor := NewSupervisor(SupervisorOptions{MaxParallel: 1})
	replacementSessions := NewSessionStore()
	replacementBudgets := NewAdvisorBudgetStore()

	if got := replacementSupervisor.ReserveAgentID(SubAgentToolName); got != "child-1" {
		t.Errorf("replacement supervisor first reserve = %q, want child-1", got)
	}
	if got := replacementSessions.Count(); got != 0 {
		t.Errorf("replacement SessionStore.Count() = %d, want 0", got)
	}
	if got, ok := replacementSessions.Get("child-1"); ok || got != nil {
		t.Errorf("replacement SessionStore.Get(child-1) = %#v, %t, want nil, false", got, ok)
	}
	if got := replacementBudgets.StateFor("child-1"); got == retiredBudget {
		t.Error("replacement AdvisorBudgetStore reused the retired epoch's budget state")
	}

	if got := retiredSupervisor.ReserveAgentID(SubAgentToolName); got != "child-2" {
		t.Errorf("retired supervisor second reserve = %q, want child-2", got)
	}
	if _, ok := retiredSessions.Get("child-1"); !ok {
		t.Error("replacement dropped the retired epoch's stored session")
	}
	if got := retiredBudgets.StateFor("child-1"); got != retiredBudget {
		t.Error("replacement replaced the retired epoch's budget state")
	}
}

// TestMintAgentID_UniqueUnderRace verifies that concurrent calls on one
// supervisor produce unique IDs with no data races. Run with -race.
func TestMintAgentID_UniqueUnderRace(t *testing.T) {
	t.Parallel()
	s := NewSupervisor(SupervisorOptions{MaxParallel: 1})
	const n = 200
	results := make([]string, n)
	errs := make([]error, n)
	var wg sync.WaitGroup
	wg.Add(n)
	for i := 0; i < n; i++ {
		i := i
		go func() {
			defer wg.Done()
			results[i], errs[i] = s.mintAgentID()
		}()
	}
	wg.Wait()

	seen := make(map[string]struct{}, n)
	for i, id := range results {
		if errs[i] != nil {
			t.Fatalf("mintAgentID() error: %v", errs[i])
		}
		if !strings.HasPrefix(id, "child-") {
			t.Errorf("id %q missing child- prefix", id)
		}
		if _, dup := seen[id]; dup {
			t.Fatalf("duplicate id %q", id)
		}
		seen[id] = struct{}{}
	}
}

// TestMintAgentIDExhaustion verifies the last valid ID mints once and later
// mints fail without moving the sequence, so no earlier child ID is reused.
func TestMintAgentIDExhaustion(t *testing.T) {
	t.Parallel()
	s := NewSupervisor(SupervisorOptions{MaxParallel: 1})
	setAgentSeqForTesting(t, s, math.MaxUint64-1)

	id, err := s.mintAgentID()
	if err != nil {
		t.Fatalf("last mint error = %v, want nil", err)
	}
	if want := "child-18446744073709551615"; id != want {
		t.Fatalf("last mint = %q, want %q", id, want)
	}

	for i := 0; i < 3; i++ {
		id, err := s.mintAgentID()
		if !errors.Is(err, errAgentIDExhausted) {
			t.Fatalf("mint %d error = %v, want errAgentIDExhausted", i, err)
		}
		if id != "" {
			t.Fatalf("mint %d = %q, want empty", i, id)
		}
	}
	if got := s.ReserveAgentID(SubAgentToolName); got != "" {
		t.Fatalf("ReserveAgentID at exhaustion = %q, want empty", got)
	}
}

// TestMintAgentIDExhaustedUnderRace verifies concurrent mints at the boundary
// produce exactly one last valid ID and fail the rest without wrapping. Run
// with -race.
func TestMintAgentIDExhaustedUnderRace(t *testing.T) {
	t.Parallel()
	s := NewSupervisor(SupervisorOptions{MaxParallel: 1})
	setAgentSeqForTesting(t, s, math.MaxUint64-1)
	const n = 200
	ids := make([]string, n)
	errs := make([]error, n)
	var wg sync.WaitGroup
	wg.Add(n)
	for i := 0; i < n; i++ {
		i := i
		go func() {
			defer wg.Done()
			ids[i], errs[i] = s.mintAgentID()
		}()
	}
	wg.Wait()

	minted := 0
	for i := range ids {
		if errs[i] == nil {
			minted++
			if want := "child-18446744073709551615"; ids[i] != want {
				t.Errorf("successful mint = %q, want %q", ids[i], want)
			}
			continue
		}
		if !errors.Is(errs[i], errAgentIDExhausted) {
			t.Errorf("mint %d error = %v, want errAgentIDExhausted", i, errs[i])
		}
		if ids[i] != "" {
			t.Errorf("failed mint %d = %q, want empty", i, ids[i])
		}
	}
	if minted != 1 {
		t.Errorf("minted %d IDs at the boundary, want 1", minted)
	}
}

func TestParseAgentSeq(t *testing.T) {
	tests := []struct {
		name string
		id   string
		want uint64
		ok   bool
	}{
		{name: "first id", id: "child-1", want: 1, ok: true},
		{name: "later id", id: "child-42", want: 42, ok: true},
		{name: "max uint64", id: "child-18446744073709551615", want: 18446744073709551615, ok: true},
		{name: "zero", id: "child-0", want: 0, ok: false},
		{name: "leading zero", id: "child-01", want: 0, ok: false},
		{name: "empty number", id: "child-", want: 0, ok: false},
		{name: "negative", id: "child--1", want: 0, ok: false},
		{name: "plus sign", id: "child-+1", want: 0, ok: false},
		{name: "space", id: "child- 1", want: 0, ok: false},
		{name: "trailing junk", id: "child-1x", want: 0, ok: false},
		{name: "overflow", id: "child-18446744073709551616", want: 0, ok: false},
		{name: "other prefix", id: "agent-1", want: 0, ok: false},
		{name: "bare child", id: "child", want: 0, ok: false},
		{name: "upper case prefix", id: "Child-1", want: 0, ok: false},
		{name: "empty", id: "", want: 0, ok: false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, ok := ParseAgentSeq(tt.id)
			if got != tt.want || ok != tt.ok {
				t.Errorf("ParseAgentSeq(%q) = (%d, %t), want (%d, %t)", tt.id, got, ok, tt.want, tt.ok)
			}
		})
	}
}

// TestAdvanceAgentSeqRaisesOnly verifies the sequence moves up to a floor and
// never moves down, including for a zero floor.
func TestAdvanceAgentSeqRaisesOnly(t *testing.T) {
	t.Parallel()
	s := NewSupervisor(SupervisorOptions{MaxParallel: 1})
	s.advanceAgentSeq(5)
	if got := s.agentSeq; got != 5 {
		t.Fatalf("advanceAgentSeq(5) left sequence at %d", got)
	}
	s.advanceAgentSeq(3)
	if got := s.agentSeq; got != 5 {
		t.Fatalf("advanceAgentSeq(3) lowered sequence to %d, want 5", got)
	}
	s.advanceAgentSeq(7)
	if got := s.agentSeq; got != 7 {
		t.Fatalf("advanceAgentSeq(7) left sequence at %d", got)
	}
	s.advanceAgentSeq(0)
	if got := s.agentSeq; got != 7 {
		t.Fatalf("advanceAgentSeq(0) lowered sequence to %d, want 7", got)
	}
}

// TestAdvanceAgentSeqToMaxExhausts verifies a persisted max floor survives
// advanceAgentSeq, so the next mint fails instead of wrapping to child-1.
func TestAdvanceAgentSeqToMaxExhausts(t *testing.T) {
	t.Parallel()
	s := NewSupervisor(SupervisorOptions{MaxParallel: 1})
	s.advanceAgentSeq(math.MaxUint64)
	if got := s.agentSeq; got != math.MaxUint64 {
		t.Fatalf("sequence = %d after advancing to max, want %d", got, uint64(math.MaxUint64))
	}

	id, err := s.mintAgentID()
	if !errors.Is(err, errAgentIDExhausted) {
		t.Fatalf("mint at max floor error = %v, want errAgentIDExhausted", err)
	}
	if id != "" {
		t.Fatalf("mint at max floor = %q, want empty", id)
	}
	if got := s.agentSeq; got != math.MaxUint64 {
		t.Fatalf("sequence = %d after failed mint, want %d (max floor must not wrap)", got, uint64(math.MaxUint64))
	}
}

// TestAdvanceAgentSeqConcurrent verifies concurrent advances never lose the
// highest floor. Run with -race.
func TestAdvanceAgentSeqConcurrent(t *testing.T) {
	t.Parallel()
	s := NewSupervisor(SupervisorOptions{MaxParallel: 1})
	const n = 200
	var wg sync.WaitGroup
	wg.Add(n)
	for i := uint64(1); i <= n; i++ {
		floor := i
		go func() {
			defer wg.Done()
			s.advanceAgentSeq(floor)
		}()
	}
	wg.Wait()
	s.mu.Lock()
	got := s.agentSeq
	s.mu.Unlock()
	if got != n {
		t.Errorf("sequence = %d after concurrent advances, want %d", got, n)
	}
}
