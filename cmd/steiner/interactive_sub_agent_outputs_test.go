package main

import (
	"context"
	"testing"

	"github.com/luispabon/steiner/internal/agent"
	"github.com/luispabon/steiner/internal/delegation"
	"github.com/luispabon/steiner/internal/interactive"
	"github.com/luispabon/steiner/internal/output"
	"github.com/luispabon/steiner/internal/session"
)

// TestInteractiveSessionWiresSubAgentOutputPersistence proves the interactive
// host seeds the delegation supervisor from a loaded session's output ledger
// and snapshots the live scope back into the saved session.
func TestInteractiveSessionWiresSubAgentOutputPersistence(t *testing.T) {
	store, err := session.NewStore(t.TempDir())
	if err != nil {
		t.Fatalf("session.NewStore() error = %v", err)
	}
	const savedID = "saved-outputs"
	if err := store.Save(session.Session{
		ID:    savedID,
		Model: "test-model",
		Lineage: agent.ConversationLineage{
			Generations:      []agent.ConversationGeneration{{ID: 1, Messages: []agent.Message{{Role: agent.MessageRoleUser, Content: "hi"}}}},
			NextGenerationID: 2,
		},
		SubAgentOutputs: &agent.SubAgentOutputLedger{
			Version:      agent.SubAgentOutputLedgerVersion,
			LastAgentSeq: 5000,
			Records:      []agent.SubAgentOutput{{AgentID: "child-5000", AgentType: "code", Status: "complete", Output: "kept"}},
		},
	}); err != nil {
		t.Fatalf("store.Save() error = %v", err)
	}

	sup := delegation.NewSupervisor(delegation.SupervisorOptions{})
	sess, err := buildInteractiveSession(cliRuntime{
		cfg:                  testRuntimeConfig("test-model"),
		events:               output.NoopSink{},
		workDir:              t.TempDir(),
		homeDir:              t.TempDir(),
		sessionStore:         store,
		delegationSupervisor: sup,
	})
	if err != nil {
		t.Fatalf("buildInteractiveSession() error = %v", err)
	}
	if err := sess.Handle(context.Background(), interactive.LoadSession{SessionID: savedID}); err != nil {
		t.Fatalf("load session error = %v", err)
	}

	id := delegation.ReserveDelegationAgentID(delegation.SubAgentToolName)
	seq, ok := delegation.ParseAgentSeq(id)
	if !ok || seq <= 5000 {
		t.Fatalf("minted agent id = %q, want a sequence above the saved 5000", id)
	}

	sess.Close(context.Background())
	saved, err := store.Load(savedID)
	if err != nil {
		t.Fatalf("store.Load() error = %v", err)
	}
	if saved.SubAgentOutputs == nil || len(saved.SubAgentOutputs.Records) != 1 || saved.SubAgentOutputs.Records[0].Output != "kept" {
		t.Fatalf("saved outputs = %+v, want the loaded record", saved.SubAgentOutputs)
	}
}
