package delegation

import (
	"errors"
	"math"
	"strings"
	"sync"
	"testing"
)

// mintAgentID returns a freshly minted child ID, failing the test on error.
func mintAgentID(t *testing.T) string {
	t.Helper()
	id, err := generateAgentID()
	if err != nil {
		t.Fatalf("generateAgentID() error: %v", err)
	}
	return id
}

// setAgentCounterForTesting moves the global counter to value and restores the
// original value when the test ends.
func setAgentCounterForTesting(t *testing.T, value uint64) {
	t.Helper()
	original := agentCounter.Load()
	agentCounter.Store(value)
	t.Cleanup(func() { agentCounter.Store(original) })
}

func TestResetAgentCounterForTesting(t *testing.T) {
	mintAgentID(t)
	mintAgentID(t)
	resetAgentCounterForTesting()
	if got := mintAgentID(t); got != "child-1" {
		t.Errorf("generateAgentID() after reset = %q, want child-1", got)
	}
}

func TestResetForNewConversation(t *testing.T) {
	tests := []struct {
		name           string
		sessions       *SessionStore
		budgets        *AdvisorBudgetStore
		wantSessionCnt int
		wantBudgetCnt  int
	}{
		{
			name:           "resets conversation state",
			sessions:       NewSessionStore(),
			budgets:        NewAdvisorBudgetStore(),
			wantSessionCnt: 0,
			wantBudgetCnt:  0,
		},
		{
			name: "nil safe",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			resetAgentCounterForTesting()
			if tt.sessions != nil {
				if !tt.sessions.Save(&ChildSession{Spec: Spec{AgentID: "child-1"}}) {
					t.Fatal("SessionStore.Save() = false, want true")
				}
			}
			if tt.budgets != nil {
				tt.budgets.StateFor("child-1")
			}
			if got := mintAgentID(t); got != "child-1" {
				t.Fatalf("generateAgentID() before reset = %q, want child-1", got)
			}

			ResetForNewConversation(tt.sessions, tt.budgets)

			if tt.sessions != nil && tt.sessions.Count() != tt.wantSessionCnt {
				t.Errorf("SessionStore.Count() = %d, want %d", tt.sessions.Count(), tt.wantSessionCnt)
			}
			if tt.budgets != nil && len(tt.budgets.states) != tt.wantBudgetCnt {
				t.Errorf("AdvisorBudgetStore states = %d, want %d", len(tt.budgets.states), tt.wantBudgetCnt)
			}
			if got := mintAgentID(t); got != "child-2" {
				t.Errorf("generateAgentID() after ResetForNewConversation = %q, want child-2 (counter must survive /clear)", got)
			}
		})
	}
}

// TestGenerateAgentID_UniqueUnderRace verifies that concurrent calls produce
// unique IDs with no data races. Run with -race.
func TestGenerateAgentID_UniqueUnderRace(t *testing.T) {
	const n = 200
	results := make([]string, n)
	errs := make([]error, n)
	var wg sync.WaitGroup
	wg.Add(n)
	for i := 0; i < n; i++ {
		i := i
		go func() {
			defer wg.Done()
			results[i], errs[i] = generateAgentID()
		}()
	}
	wg.Wait()

	seen := make(map[string]struct{}, n)
	for i, id := range results {
		if errs[i] != nil {
			t.Fatalf("generateAgentID() error: %v", errs[i])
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

// TestGenerateAgentIDExhaustion verifies the last valid ID mints once and later
// mints fail without moving the counter, so no earlier child ID is reused.
func TestGenerateAgentIDExhaustion(t *testing.T) {
	setAgentCounterForTesting(t, math.MaxUint64-1)

	if got, want := mintAgentID(t), "child-18446744073709551615"; got != want {
		t.Fatalf("last mint = %q, want %q", got, want)
	}
	if got := agentCounter.Load(); got != math.MaxUint64 {
		t.Fatalf("counter = %d after last mint, want %d", got, uint64(math.MaxUint64))
	}

	for i := 0; i < 3; i++ {
		id, err := generateAgentID()
		if !errors.Is(err, errAgentIDExhausted) {
			t.Fatalf("mint %d error = %v, want errAgentIDExhausted", i, err)
		}
		if id != "" {
			t.Fatalf("mint %d = %q, want empty", i, id)
		}
		if got := agentCounter.Load(); got != math.MaxUint64 {
			t.Fatalf("counter = %d after failed mint, want %d", got, uint64(math.MaxUint64))
		}
	}
	if got := ReserveDelegationAgentID(SubAgentToolName); got != "" {
		t.Fatalf("ReserveDelegationAgentID at exhaustion = %q, want empty", got)
	}
}

// TestGenerateAgentIDExhaustedUnderRace verifies concurrent mints at the
// boundary produce exactly one last valid ID and fail the rest without
// wrapping. Run with -race.
func TestGenerateAgentIDExhaustedUnderRace(t *testing.T) {
	const n = 200
	setAgentCounterForTesting(t, math.MaxUint64-1)
	ids := make([]string, n)
	errs := make([]error, n)
	var wg sync.WaitGroup
	wg.Add(n)
	for i := 0; i < n; i++ {
		i := i
		go func() {
			defer wg.Done()
			ids[i], errs[i] = generateAgentID()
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
	if got := agentCounter.Load(); got != math.MaxUint64 {
		t.Errorf("counter = %d after boundary mints, want %d", got, uint64(math.MaxUint64))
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

// TestAdvanceAgentCounterRaisesOnly verifies the counter moves up to a floor
// and never moves down, including for a zero floor.
func TestAdvanceAgentCounterRaisesOnly(t *testing.T) {
	base := agentCounter.Load()
	advanceAgentCounter(base + 5)
	if got := agentCounter.Load(); got != base+5 {
		t.Fatalf("advanceAgentCounter(%d) left counter at %d", base+5, got)
	}
	advanceAgentCounter(base + 3)
	if got := agentCounter.Load(); got != base+5 {
		t.Fatalf("advanceAgentCounter(%d) lowered counter to %d, want %d", base+3, got, base+5)
	}
	advanceAgentCounter(base + 7)
	if got := agentCounter.Load(); got != base+7 {
		t.Fatalf("advanceAgentCounter(%d) left counter at %d", base+7, got)
	}
	advanceAgentCounter(0)
	if got := agentCounter.Load(); got != base+7 {
		t.Fatalf("advanceAgentCounter(0) lowered counter to %d, want %d", got, base+7)
	}
}

// TestAdvanceAgentCounterToMaxExhausts verifies a persisted max floor survives
// advanceAgentCounter, so the next mint fails instead of wrapping to child-1.
func TestAdvanceAgentCounterToMaxExhausts(t *testing.T) {
	setAgentCounterForTesting(t, 0)
	advanceAgentCounter(math.MaxUint64)
	if got := agentCounter.Load(); got != math.MaxUint64 {
		t.Fatalf("counter = %d after advancing to max, want %d", got, uint64(math.MaxUint64))
	}

	id, err := generateAgentID()
	if !errors.Is(err, errAgentIDExhausted) {
		t.Fatalf("mint at max floor error = %v, want errAgentIDExhausted", err)
	}
	if id != "" {
		t.Fatalf("mint at max floor = %q, want empty", id)
	}
	if got := agentCounter.Load(); got != math.MaxUint64 {
		t.Fatalf("counter = %d after failed mint, want %d (max floor must not wrap)", got, uint64(math.MaxUint64))
	}
}

// TestAdvanceAgentCounterConcurrent verifies concurrent advances never lose the
// highest floor. Run with -race.
func TestAdvanceAgentCounterConcurrent(t *testing.T) {
	base := agentCounter.Load()
	const n = 200
	var wg sync.WaitGroup
	wg.Add(n)
	for i := uint64(1); i <= n; i++ {
		floor := base + i
		go func() {
			defer wg.Done()
			advanceAgentCounter(floor)
			if got := agentCounter.Load(); got < floor {
				t.Errorf("counter %d below advanced floor %d", got, floor)
			}
		}()
	}
	wg.Wait()
	if got := agentCounter.Load(); got != base+n {
		t.Errorf("counter = %d after concurrent advances, want %d", got, base+n)
	}
}
