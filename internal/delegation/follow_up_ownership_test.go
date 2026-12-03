package delegation

import (
	"context"
	"strings"
	"testing"

	"github.com/luispabon/steiner/internal/agent"
	"github.com/luispabon/steiner/internal/config"
	"github.com/luispabon/steiner/internal/tool"
)

// seedFollowUpOutput replaces a scope's output records with one record, for
// tests that place a record in another scope or under another process.
func seedFollowUpOutput(t *testing.T, s *Supervisor, scope string, record agent.SubAgentOutput) {
	t.Helper()
	s.SeedSubAgentOutputs(scope, agent.SubAgentOutputLedger{
		Version: agent.SubAgentOutputLedgerVersion,
		Records: []agent.SubAgentOutput{record},
	})
}

// seedOwnedFollowUpOutput records agentID as accepted by this supervisor in the
// scope, so follow_up resumes a session a test saved directly.
func seedOwnedFollowUpOutput(t *testing.T, s *Supervisor, scope, agentID string) {
	t.Helper()
	seedFollowUpOutput(t, s, scope, agent.SubAgentOutput{
		AgentID: agentID,
		Status:  string(StatusComplete),
		Origin:  s.origin,
	})
}

// followUpOwnershipDeps returns blocking follow_up deps bound to one scope.
func followUpOwnershipDeps(store *SessionStore, s *Supervisor, scope string, runs *int) SubAgentHandlerDeps {
	return SubAgentHandlerDeps{
		SubAgentCfg:  config.SubAgentConfig{MaxTurns: 3, MaxTokens: 30, MaxFollowUps: 10, MaxParallel: 1},
		SessionStore: store,
		Supervisor:   s,
		GroupScope:   scope,
		Runner: &mockRunner{runFunc: func(_ context.Context, req agent.RunRequest) (agent.RunState, error) {
			(*runs)++
			return agent.RunState{Conversation: req.SourceConversation, TurnCount: 2, StopReason: agent.StopReasonComplete}, nil
		}},
	}
}

func TestFollowUpRequiresAgentOwnedByScopeAndProcess(t *testing.T) {
	for _, tc := range []struct {
		name   string
		wantOK bool
		seed   func(t *testing.T, s *Supervisor, scope, otherScope string)
	}{
		{
			name:   "same scope and origin resumes",
			wantOK: true,
			seed:   func(t *testing.T, s *Supervisor, scope, _ string) { seedOwnedFollowUpOutput(t, s, scope, "warm") },
		},
		{
			name: "record in another scope rejects",
			seed: func(t *testing.T, s *Supervisor, _, otherScope string) {
				seedOwnedFollowUpOutput(t, s, otherScope, "warm")
			},
		},
		{
			name: "foreign origin rejects",
			seed: func(t *testing.T, s *Supervisor, scope, _ string) {
				seedFollowUpOutput(t, s, scope, agent.SubAgentOutput{AgentID: "warm", Status: string(StatusComplete), Origin: "another-process"})
			},
		},
		{name: "missing record rejects"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			store := NewSessionStore()
			store.Save(followUpGroupSession("warm"))
			s := NewSupervisor(SupervisorOptions{MaxParallel: 1})
			scope := s.newGroupScope(agent.DelegationGroupLedger{Version: agent.DelegationGroupLedgerVersion})
			otherScope := s.newGroupScope(agent.DelegationGroupLedger{Version: agent.DelegationGroupLedgerVersion})
			if tc.seed != nil {
				tc.seed(t, s, scope, otherScope)
			}
			runs := 0
			handler := NewFollowUpHandler(followUpOwnershipDeps(store, s, scope, &runs))

			result, err := handler(context.Background(), map[string]any{"agent_id": "warm", "message": "continue"})
			if !tc.wantOK {
				if err == nil || !strings.Contains(err.Error(), "has no session in this process") {
					t.Fatalf("follow_up error = %v, want the no-session rejection", err)
				}
				if runs != 0 {
					t.Fatalf("runner calls = %d, want 0 when the agent is not owned", runs)
				}
				return
			}
			if err != nil {
				t.Fatalf("follow_up error = %v", err)
			}
			if _, ok := result.(tool.ExecutionResult); !ok {
				t.Fatalf("result = %T, want tool.ExecutionResult", result)
			}
			if runs != 1 {
				t.Fatalf("runner calls = %d, want 1", runs)
			}
			if record, ok := recordFor(t, s, scope, "warm"); !ok || record.Origin != s.origin {
				t.Fatalf("record after resume = %+v, %v, want this supervisor's origin", record, ok)
			}
		})
	}
}

func TestFollowUpKeepsOwnershipAcrossSeededScopes(t *testing.T) {
	for _, mode := range []string{"reload", "fork"} {
		t.Run(mode, func(t *testing.T) {
			store := NewSessionStore()
			store.Save(followUpGroupSession("warm"))
			s := NewSupervisor(SupervisorOptions{MaxParallel: 1})
			source := s.newGroupScope(agent.DelegationGroupLedger{Version: agent.DelegationGroupLedgerVersion})
			// A pending record is normalized to lost on seed, but its origin is kept.
			seedFollowUpOutput(t, s, source, agent.SubAgentOutput{AgentID: "warm", Status: agent.SubAgentOutputPending, Origin: s.origin})
			ledger, ok := s.SnapshotSubAgentOutputs(source)
			if !ok {
				t.Fatal("source scope disappeared")
			}
			if mode == "fork" {
				ledger = ledger.Clone()
			}

			next := s.newGroupScope(agent.DelegationGroupLedger{Version: agent.DelegationGroupLedgerVersion})
			s.SeedSubAgentOutputs(next, ledger)
			runs := 0
			handler := NewFollowUpHandler(followUpOwnershipDeps(store, s, next, &runs))
			if _, err := handler(context.Background(), map[string]any{"agent_id": "warm", "message": "continue"}); err != nil {
				t.Fatalf("follow_up after %s error = %v", mode, err)
			}
			if runs != 1 {
				t.Fatalf("runner calls = %d, want 1", runs)
			}
			if record, ok := recordFor(t, s, next, "warm"); !ok || record.Origin != s.origin || record.Status != string(StatusComplete) {
				t.Fatalf("record after resume = %+v, %v, want this supervisor's complete record", record, ok)
			}
			if record, _ := recordFor(t, s, source, "warm"); record.Status != agent.SubAgentOutputLost {
				t.Fatalf("source record = %+v, want the seeded lost status untouched", record)
			}
		})
	}
}
