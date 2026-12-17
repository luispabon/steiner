package oneshot

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/luispabon/steiner/internal/output"
)

// newPhaseLoopFixture builds the manifest store, lock, planning dir with plan
// artifacts, and orchestrator that runPhaseLoop needs to complete phases.
func newPhaseLoopFixture(t *testing.T, factory PhaseRunnerFactory) (*Orchestrator, *ManifestStore, *RunLock, string, string, *[]output.Event) {
	t.Helper()
	dir := setupGitRepo(t)
	identity := RunIdentity{ID: "abc123", Slug: "build-parser"}
	lock, err := acquireRunLock(dir, identity, time.Hour)
	if err != nil {
		t.Fatalf("acquireRunLock: %v", err)
	}
	t.Cleanup(func() { _ = lock.Release() })

	planningPath := identity.PlanningPath(dir)
	if err := os.MkdirAll(planningPath, 0o755); err != nil {
		t.Fatalf("create planning dir: %v", err)
	}
	for name, content := range map[string]string{"overview.md": "overview\n", "plan.yaml": "steps: []\n"} {
		if err := os.WriteFile(filepath.Join(planningPath, name), []byte(content), 0o644); err != nil {
			t.Fatalf("write plan artifact %s: %v", name, err)
		}
	}

	var events []output.Event
	o := &Orchestrator{
		deps: Dependencies{
			Config:        configWithEffectiveModels("fallback-model", nil),
			Events:        output.SinkFunc(func(event output.Event) { events = append(events, event) }),
			RunnerFactory: factory,
			SessionStore:  &recordingSessionStore{},
		},
		heartbeatInterval: time.Hour,
	}
	return o, NewManifestStore(identity.ManifestPath(dir)), lock, dir, planningPath, &events
}

func TestRunPhaseLoopSkipsDonePhasesAndKeepsTransitions(t *testing.T) {
	manifest := Manifest{
		RunID:           "run-1",
		Branch:          "oneshot/build-parser-abc123",
		PhaseStatuses:   map[Phase]PhaseStatus{PhasePlan: PhaseStatusDone},
		PhaseSessionIDs: map[Phase]string{},
	}
	stub := &phaseRunnerStub{writePlan: true}
	factory := &recordingRunnerFactory{runners: map[Phase]*phaseRunnerStub{
		PhasePlan:      stub,
		PhaseImplement: stub,
		PhaseReview:    stub,
	}}
	o, store, lock, worktreePath, planningPath, events := newPhaseLoopFixture(t, factory)
	factory.planningPath = planningPath

	err := o.runPhaseLoop(phaseLoopParams{
		InterruptCtx: context.Background(),
		Store:        store,
		Manifest:     &manifest,
		Lock:         lock,
		WorktreePath: worktreePath,
		PlanningPath: planningPath,
		StartFrom:    PhasePlan,
		SkipDone:     true,
	})
	if err != nil {
		t.Fatalf("runPhaseLoop failed: %v", err)
	}
	factory.mu.Lock()
	_, ranPlan := factory.calls[PhasePlan]
	_, ranImplement := factory.calls[PhaseImplement]
	_, ranReview := factory.calls[PhaseReview]
	factory.mu.Unlock()
	if ranPlan {
		t.Fatal("runPhaseLoop reran the done plan phase")
	}
	if !ranImplement || !ranReview {
		t.Fatalf("runPhaseLoop ran implement=%v review=%v, want both", ranImplement, ranReview)
	}
	for _, phase := range phaseOrder() {
		if got := manifest.PhaseStatuses[phase]; got != PhaseStatusDone {
			t.Fatalf("phase %s status = %q, want done", phase, got)
		}
	}

	var transition *output.PhaseTransitionEvent
	for _, event := range *events {
		payload, ok := event.Payload.(output.PhaseTransitionEvent)
		if ok && payload.To == string(PhaseImplement) && payload.Status == phaseTransitionStarting {
			transition = &payload
		}
	}
	if transition == nil {
		t.Fatalf("no starting transition for implement: %+v", *events)
	}
	if transition.From != string(PhasePlan) {
		t.Fatalf("implement transition from = %q, want %q", transition.From, PhasePlan)
	}
}

func TestRunPhaseLoopInterruptedBeforePhaseStartFailsResumedPhase(t *testing.T) {
	manifest := Manifest{
		RunID:           "run-1",
		PhaseStatuses:   map[Phase]PhaseStatus{PhasePlan: PhaseStatusDone},
		PhaseSessionIDs: map[Phase]string{},
	}
	factory := &recordingRunnerFactory{}
	o, store, lock, worktreePath, planningPath, events := newPhaseLoopFixture(t, factory)
	interruptCtx, cancel := context.WithCancel(context.Background())
	cancel()

	err := o.runPhaseLoop(phaseLoopParams{
		InterruptCtx: interruptCtx,
		Store:        store,
		Manifest:     &manifest,
		Lock:         lock,
		WorktreePath: worktreePath,
		PlanningPath: planningPath,
		StartFrom:    PhaseImplement,
		SkipDone:     true,
	})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("runPhaseLoop error = %v, want context.Canceled", err)
	}
	if got := manifest.PhaseStatuses[PhasePlan]; got != PhaseStatusDone {
		t.Fatalf("plan status = %q, want done", got)
	}
	if got := manifest.PhaseStatuses[PhaseImplement]; got != PhaseStatusFailed {
		t.Fatalf("implement status = %q, want failed", got)
	}
	persisted, readErr := store.Read()
	if readErr != nil {
		t.Fatalf("read manifest: %v", readErr)
	}
	if got := persisted.PhaseStatuses[PhaseImplement]; got != PhaseStatusFailed {
		t.Fatalf("persisted implement status = %q, want failed", got)
	}
	factory.mu.Lock()
	calls := len(factory.calls)
	factory.mu.Unlock()
	if calls != 0 {
		t.Fatalf("runner factory calls = %d, want none after interruption", calls)
	}
	var sawCancelled bool
	for _, event := range *events {
		payload, ok := event.Payload.(output.PhaseIndicatorEvent)
		if ok && payload.Phase == string(PhaseImplement) && payload.State == phaseIndicatorCancelled {
			sawCancelled = true
		}
	}
	if !sawCancelled {
		t.Fatalf("no cancelled indicator for implement: %+v", *events)
	}
}
