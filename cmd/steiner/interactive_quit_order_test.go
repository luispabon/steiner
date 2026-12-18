package main

import (
	"context"
	"io"
	"slices"
	"testing"

	"github.com/luispabon/steiner/internal/delegation"
	"github.com/luispabon/steiner/internal/evt"
	"github.com/luispabon/steiner/internal/interactive"
	"github.com/luispabon/steiner/internal/tool"
	"github.com/luispabon/steiner/internal/tui"
)

func TestRunQuitSequenceOrder(t *testing.T) {
	var got []string
	step := func(name string) func() { return func() { got = append(got, name) } }
	runQuitSequence(quitSequence{
		cancelBackground:   step("cancelBackground"),
		shutdownDelegation: step("shutdown"),
		awaitRuns:          step("await"),
		closeSession:       step("close"),
		prune:              step("prune"),
		farewell:           step("farewell"),
		closeRuntime:       step("closeRuntime"),
	})
	want := []string{"cancelBackground", "shutdown", "await", "close", "prune", "farewell", "closeRuntime"}
	if !slices.Equal(got, want) {
		t.Fatalf("quit order = %v, want %v", got, want)
	}
}

func TestSessionQuitSequenceSharedOrder(t *testing.T) {
	var order orderLog
	sup := delegation.NewSupervisor(delegation.SupervisorOptions{MaxParallel: 1})
	startShutdownChild(t, sup, "shared-child", shutdownWorktree(t, "shared"), func(ctx context.Context) (tool.ExecutionResult, error) {
		<-ctx.Done()
		order.add("child-stopped")
		return tool.ExecutionResult{}, nil
	})
	plan := tui.NewWorktreeCleanupPlan(nil, func(context.Context) (int, error) {
		order.add("prune")
		return 0, nil
	})
	plan.Request()
	sess, err := interactive.NewSession(interactive.Dependencies{})
	if err != nil {
		t.Fatalf("NewSession: %v", err)
	}
	rt := &cliRuntime{
		events:               evt.NoopSink{},
		delegationSupervisor: sup,
		worktreeCleanup:      plan,
		closeFn:              func() error { order.add("close-runtime"); return nil },
	}

	runQuitSequence(sessionQuitSequence(context.Background(), sess, rt, io.Discard, func() {
		order.add("farewell")
	}))

	want := []string{"child-stopped", "prune", "farewell", "close-runtime"}
	if got := order.snapshot(); !slices.Equal(got, want) {
		t.Fatalf("shared quit order = %v, want %v", got, want)
	}
}

func TestSessionQuitSequenceHeadlessNoFarewellWithCanceledContext(t *testing.T) {
	var order orderLog
	sup := delegation.NewSupervisor(delegation.SupervisorOptions{MaxParallel: 1})
	startShutdownChild(t, sup, "headless-child", shutdownWorktree(t, "headless"), func(ctx context.Context) (tool.ExecutionResult, error) {
		<-ctx.Done()
		order.add("child-stopped")
		return tool.ExecutionResult{}, nil
	})
	plan := tui.NewWorktreeCleanupPlan(nil, func(ctx context.Context) (int, error) {
		if ctx.Err() != nil {
			order.add("prune-canceled")
			return 0, nil
		}
		order.add("prune")
		return 1, nil
	})
	plan.Request()
	sess, err := interactive.NewSession(interactive.Dependencies{})
	if err != nil {
		t.Fatalf("NewSession: %v", err)
	}
	rt := &cliRuntime{
		events:               evt.NoopSink{},
		delegationSupervisor: sup,
		worktreeCleanup:      plan,
		closeFn:              func() error { order.add("close-runtime"); return nil },
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	runQuitSequence(sessionQuitSequence(ctx, sess, rt, nil, nil))

	want := []string{"child-stopped", "prune", "close-runtime"}
	if got := order.snapshot(); !slices.Equal(got, want) {
		t.Fatalf("headless quit order = %v, want %v", got, want)
	}
}
