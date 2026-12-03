package main

import (
	"context"
	"testing"
	"time"

	"github.com/spf13/cobra"

	"github.com/luispabon/steiner/internal/agent"
	"github.com/luispabon/steiner/internal/delegation"
	"github.com/luispabon/steiner/internal/oneshot"
	"github.com/luispabon/steiner/internal/output"
	"github.com/luispabon/steiner/internal/provider"
)

// TestRunPhasePersistsSubAgentOutputs drives a real phase delegation and proves
// the driver snapshots the phase's own delegation scope into the session save.
func TestRunPhasePersistsSubAgentOutputs(t *testing.T) {
	prov := newAsyncScript("solo")
	prov.parent = []func(provider.ChatRequest) provider.ChatResponse{
		step(toolCallsResponse(subAgentCall("call-solo", "solo", ""))),
	}

	cfg := testRuntimeConfig("test-model")
	cfg.SubAgent.Enabled = true
	cfg.SubAgent.MaxParallel = 1
	cfg.SubAgent.MaxFollowUps = 4
	model := cfg.Models.Definitions["test-model"]
	model.Advanced.Limits.ContextWindow = 200_000
	model.Advanced.Limits.MaxOutputTokens = 4096
	cfg.Models.Definitions["test-model"] = model
	cfg.Limits.MaxTurns = 20
	cfg.Limits.MaxTokens = 1_000_000

	workDir := t.TempDir()
	controller := delegation.NewActiveController()
	sup := delegation.NewSupervisor(delegation.SupervisorOptions{MaxParallel: 1, Controller: controller})

	orig := buildPhaseRuntime
	t.Cleanup(func() { buildPhaseRuntime = orig })
	buildPhaseRuntime = func(context.Context, *cobra.Command, *cliFlags, string, string, string) (cliRuntime, error) {
		return cliRuntime{
			cfg:                        cfg,
			provider:                   prov,
			workDir:                    workDir,
			homeDir:                    t.TempDir(),
			events:                     output.NoopSink{},
			delegationSessionStore:     delegation.NewSessionStore(),
			delegationActiveController: controller,
			delegationSupervisor:       sup,
			registry:                   runtimeRegistryWithSinkAndMode(cfg, workDir, output.NoopSink{}, true, nil, nil, nil, nil, withPendingSubAgents(sup)),
		}, nil
	}

	cmd := &cobra.Command{}
	cmd.SetContext(context.Background())
	runner, err := newPhaseRunner(context.Background(), cmd, &cliFlags{}, phaseRunnerParams{
		WorkDir:    workDir,
		ModelAlias: "test-model",
		MaxTurns:   20,
		RunMode:    "oneshot",
		SessionID:  "oneshot-phase",
	})
	if err != nil {
		t.Fatalf("newPhaseRunner: %v", err)
	}

	var saved []agent.DriverSnapshot
	done := make(chan error, 1)
	go func() {
		_, runErr := runner.RunPhase(context.Background(), oneshot.PhaseRunInput{
			Conversation: []agent.Message{{Role: agent.MessageRoleUser, Content: "delegate once"}},
			Session: oneshot.PhaseSession{
				ID: "phase",
				Save: func(_ context.Context, snap agent.DriverSnapshot) error {
					saved = append(saved, snap)
					return nil
				},
			},
		})
		done <- runErr
	}()

	recvStarted(t, prov, "solo")
	prov.release("solo")
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("RunPhase: %v", err)
		}
	case <-time.After(15 * time.Second):
		t.Fatal("phase did not finish")
	}

	if len(saved) == 0 {
		t.Fatal("no driver snapshot was saved")
	}
	found := false
	for _, snap := range saved {
		for _, record := range snap.OutputLedger.Records {
			if record.Status == string(delegation.StatusComplete) && record.Output == "finished solo" {
				found = true
			}
		}
	}
	if !found {
		t.Fatalf("saved output ledgers = %+v, want a complete record with the child output", saved)
	}
}
