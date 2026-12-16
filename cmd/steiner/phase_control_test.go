package main

import (
	"context"
	"errors"
	"io"
	"slices"
	"sync"
	"testing"

	"github.com/spf13/cobra"

	"github.com/luispabon/steiner/internal/agent"
	"github.com/luispabon/steiner/internal/delegation"
	"github.com/luispabon/steiner/internal/interactive"
	"github.com/luispabon/steiner/internal/oneshot"
	"github.com/luispabon/steiner/internal/output"
	"github.com/luispabon/steiner/internal/tui"
)

// cliPhaseBackground is a BackgroundAgents fake for the retained CLI phase
// driver integration tests.
type cliPhaseBackground struct {
	mu      sync.Mutex
	pending []agent.PendingSubAgent
}

func (b *cliPhaseBackground) addPending(id string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.pending = append(b.pending, agent.PendingSubAgent{AgentID: id, AgentType: "code", State: agent.SubAgentRunning})
}

func (b *cliPhaseBackground) Pending() []agent.PendingSubAgent {
	b.mu.Lock()
	defer b.mu.Unlock()
	return slices.Clone(b.pending)
}

func (b *cliPhaseBackground) HasPending() bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return len(b.pending) > 0
}

func (b *cliPhaseBackground) MarkDelivered(ids []string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.pending = slices.DeleteFunc(b.pending, func(p agent.PendingSubAgent) bool {
		return slices.Contains(ids, "call-"+p.AgentID)
	})
}

func (b *cliPhaseBackground) Ledger() []agent.SubAgentLedgerEntry { return nil }

// cliPhaseHost builds a PhaseDriverHost backed by the real CLI run record for
// the retained CLI phase driver integration tests.
func cliPhaseHost(bg agent.BackgroundAgents, run agent.DriverRunFunc) interactive.PhaseDriverHost {
	rec := &driverRunRecord{}
	return interactive.PhaseDriverHost{
		Run: func(ctx context.Context, in agent.DriverRunInput) (agent.DriverRunOutput, error) {
			out, err := run(ctx, in)
			rec.record(runResult{TokenCount: out.TokenCount, StopReason: out.StopReason}, err)
			return out, err
		},
		SetRunFailure: func(f func(error)) { rec.onFailure = f },
		RunFailure:    rec.runFailure,
		RunTotals:     rec.totals,
		Background:    bg,
		Shutdown:      func(context.Context, delegation.CancelCause) {},
	}
}

func TestQuitJoinsTUIOneshotAndShutsPhaseDownBeforePrune(t *testing.T) {
	stubTeaProgram(t)
	var order orderLog
	started := make(chan struct{})
	host := cliPhaseHost(&cliPhaseBackground{}, func(ctx context.Context, in agent.DriverRunInput) (agent.DriverRunOutput, error) {
		close(started)
		<-ctx.Done()
		return agent.DriverRunOutput{Conversation: in.Conversation}, ctx.Err()
	})
	host.Shutdown = func(context.Context, delegation.CancelCause) { order.add("phase-shutdown") }
	in := oneshot.PhaseRunInput{
		Conversation: []agent.Message{{Role: agent.MessageRoleUser, Content: "do the phase"}},
		Session: oneshot.PhaseSession{
			ID: "phase-session",
			Save: func(context.Context, agent.DriverSnapshot) error {
				order.add("phase-save")
				return nil
			},
		},
	}

	sess, err := interactive.NewSession(interactive.Dependencies{})
	if err != nil {
		t.Fatalf("NewSession: %v", err)
	}
	sess.RunBackground(func(ctx context.Context) {
		_, runErr := interactive.RunPhaseOnDriver(ctx, in, host)
		if !errors.Is(runErr, context.Canceled) {
			t.Errorf("phase error = %v, want context.Canceled", runErr)
		}
		order.add("orchestrator-exit")
	})
	<-started

	plan := tui.NewWorktreeCleanupPlan(nil, func(context.Context) (int, error) {
		order.add("prune")
		return 1, nil
	})
	plan.Request()
	cmd := &cobra.Command{}
	cmd.SetContext(context.Background())
	cmd.SetOut(io.Discard)
	cmd.SetErr(io.Discard)
	rt := &cliRuntime{
		events:          output.NoopSink{},
		worktreeCleanup: plan,
		closeFn:         func() error { order.add("close-runtime"); return nil },
	}
	if err := runInteractiveSession(cmd, sess, nil, rt); err != nil {
		t.Fatalf("runInteractiveSession error = %v", err)
	}

	got := order.snapshot()
	shutdown, exit, prune := slices.Index(got, "phase-shutdown"), slices.Index(got, "orchestrator-exit"), slices.Index(got, "prune")
	if shutdown < 0 || exit < 0 || prune < 0 || shutdown > exit || exit > prune {
		t.Fatalf("order = %v, want phase-shutdown, orchestrator-exit, then prune", got)
	}
}
