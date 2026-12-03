package delegation

import (
	"strings"
	"sync"
	"testing"
)

func TestResetAgentCounterForTesting(t *testing.T) {
	generateAgentID()
	generateAgentID()
	resetAgentCounterForTesting()
	if got := generateAgentID(); got != "child-1" {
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
			if got := generateAgentID(); got != "child-1" {
				t.Fatalf("generateAgentID() before reset = %q, want child-1", got)
			}

			ResetForNewConversation(tt.sessions, tt.budgets)

			if tt.sessions != nil && tt.sessions.Count() != tt.wantSessionCnt {
				t.Errorf("SessionStore.Count() = %d, want %d", tt.sessions.Count(), tt.wantSessionCnt)
			}
			if tt.budgets != nil && len(tt.budgets.states) != tt.wantBudgetCnt {
				t.Errorf("AdvisorBudgetStore states = %d, want %d", len(tt.budgets.states), tt.wantBudgetCnt)
			}
			if got := generateAgentID(); got != "child-2" {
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
	var wg sync.WaitGroup
	wg.Add(n)
	for i := 0; i < n; i++ {
		i := i
		go func() {
			defer wg.Done()
			results[i] = generateAgentID()
		}()
	}
	wg.Wait()

	seen := make(map[string]struct{}, n)
	for _, id := range results {
		if !strings.HasPrefix(id, "child-") {
			t.Errorf("id %q missing child- prefix", id)
		}
		if _, dup := seen[id]; dup {
			t.Fatalf("duplicate id %q", id)
		}
		seen[id] = struct{}{}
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
