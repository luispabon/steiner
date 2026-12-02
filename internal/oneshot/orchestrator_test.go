package oneshot

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/luispabon/steiner/internal/agent"
	"github.com/luispabon/steiner/internal/config"
	"github.com/luispabon/steiner/internal/output"
	"github.com/luispabon/steiner/internal/session"
	"github.com/luispabon/steiner/internal/tool"
)

// testWaitTimeout bounds every cross-goroutine handoff in oneshot tests so a
// regression that never signals or never returns fails the test instead of
// hanging the whole suite.
const testWaitTimeout = 10 * time.Second

// awaitSignal waits up to testWaitTimeout for ch to deliver a value, failing the
// test with what it was waiting for when the handoff never happens.
func awaitSignal[T any](t *testing.T, ch <-chan T, what string) T {
	t.Helper()
	select {
	case v := <-ch:
		return v
	case <-time.After(testWaitTimeout):
		var zero T
		t.Fatalf("timed out after %s waiting for %s", testWaitTimeout, what)
		return zero
	}
}

// configWithEffectiveModels declares every alias it selects as a model
// definition, so the model preflight in NewOrchestrator accepts them.
func configWithEffectiveModels(defaultModel string, oneShot map[string]string) config.Config {
	definitions := map[string]config.ModelConfig{defaultModel: {Provider: "local", ID: defaultModel}}
	for _, alias := range oneShot {
		definitions[alias] = config.ModelConfig{Provider: "local", ID: alias}
	}
	return config.Config{Models: config.ModelsConfig{
		Definitions: definitions,
		Effective: config.EffectiveModelAssignments{
			ProfileName:  "selected-profile",
			DefaultModel: defaultModel,
			OneShot:      oneShot,
		},
	}}
}

type recordedPhaseInput struct {
	conversation []agent.Message
	skillNames   []string
	modelAlias   string
	advisorCfg   config.AdvisorConfig
	approver     tool.ApprovalResponder
}

type recordingSessionStore struct {
	mu       sync.Mutex
	sessions []session.Session
}

func (s *recordingSessionStore) Save(sess session.Session) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	// A phase saves to one session repeatedly; sessions holds each distinct
	// session once, at its latest state.
	for i := range s.sessions {
		if s.sessions[i].ID == sess.ID {
			s.sessions[i] = sess
			return nil
		}
	}
	s.sessions = append(s.sessions, sess)
	return nil
}

type phaseRunnerStub struct {
	factory       *recordingRunnerFactory
	phase         Phase
	planningPath  string
	writePlan     bool
	blockOnCancel bool
	started       chan struct{}
}

func (r phaseRunnerStub) RunPhase(ctx context.Context, in PhaseRunInput) (RunResult, error) {
	conversation, skillNames := in.Conversation, in.SkillNames
	if in.RegisterControl != nil {
		release := in.RegisterControl(noopPhaseControl{})
		defer release()
	}
	if r.factory != nil {
		r.factory.mu.Lock()
		if r.factory.calls == nil {
			r.factory.calls = make(map[Phase]recordedPhaseInput)
		}
		r.factory.calls[r.phase] = recordedPhaseInput{
			conversation: cloneAgentMessages(conversation),
			skillNames:   append([]string(nil), skillNames...),
			modelAlias:   r.factory.calls[r.phase].modelAlias,
			advisorCfg:   r.factory.calls[r.phase].advisorCfg,
			approver:     r.factory.calls[r.phase].approver,
		}
		r.factory.mu.Unlock()
	}
	if r.started != nil {
		select {
		case r.started <- struct{}{}:
		default:
		}
	}
	if r.writePlan {
		if err := os.MkdirAll(r.planningPath, 0o755); err != nil {
			return RunResult{}, err
		}
		switch r.phase {
		case PhasePlan:
			if err := os.WriteFile(filepath.Join(r.planningPath, "overview.md"), []byte("overview\n"), 0o644); err != nil {
				return RunResult{}, err
			}
			if err := os.WriteFile(filepath.Join(r.planningPath, "plan.yaml"), []byte("steps: []\n"), 0o644); err != nil {
				return RunResult{}, err
			}
		case PhaseImplement:
			if err := os.WriteFile(filepath.Join(r.planningPath, "execution.md"), []byte("execution\n"), 0o644); err != nil {
				return RunResult{}, err
			}
		case PhaseReview:
			if err := os.WriteFile(filepath.Join(r.planningPath, "review.md"), []byte("review\n"), 0o644); err != nil {
				return RunResult{}, err
			}
		}
	}

	lineage := agent.ConversationLineage{
		Generations: []agent.ConversationGeneration{
			{
				ID:       1,
				Messages: cloneAgentMessages(conversation),
			},
		},
		NextGenerationID: 2,
	}

	if r.blockOnCancel {
		<-ctx.Done()
		return RunResult{Conversation: conversation, Lineage: lineage}, ctx.Err()
	}

	_ = skillNames
	return RunResult{
		Conversation: conversation,
		Reply:        string(r.phase),
		Lineage:      lineage,
	}, nil
}

type recordingRunnerFactory struct {
	mu           sync.Mutex
	planningPath string
	runners      map[Phase]*phaseRunnerStub
	calls        map[Phase]recordedPhaseInput
}

func (f *recordingRunnerFactory) NewPhaseRunner(_ context.Context, phase Phase, modelAlias string, approver tool.ApprovalResponder, advisorCfg config.AdvisorConfig) (PhaseRunner, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.calls == nil {
		f.calls = make(map[Phase]recordedPhaseInput)
	}
	input := recordedPhaseInput{
		modelAlias: modelAlias,
		advisorCfg: advisorCfg,
		approver:   approver,
	}
	f.calls[phase] = input
	runner, ok := f.runners[phase]
	if !ok {
		return nil, errors.New("missing phase runner")
	}
	runner.phase = phase
	runner.planningPath = f.planningPath
	runner.factory = f
	return *runner, nil
}

func TestOrchestratorRunsAllPhasesAndPersistsSessions(t *testing.T) {
	projectRoot := setupGitRepo(t)
	identity := RunIdentity{ID: "abc123", Slug: "build-parser"}
	t.Cleanup(func() {
		_ = CleanupWorktree(context.Background(), projectRoot, identity)
	})

	planningPath := identity.PlanningPath(identity.WorktreePath(projectRoot))
	sessionStore := &recordingSessionStore{}
	events := make([]output.Event, 0, 12)
	runnerFactory := &recordingRunnerFactory{
		planningPath: planningPath,
		runners: map[Phase]*phaseRunnerStub{
			PhasePlan:      {writePlan: true},
			PhaseImplement: {writePlan: true},
			PhaseReview:    {writePlan: true},
		},
	}

	cfg := configWithEffectiveModels("fallback-model", map[string]string{
		string(PhasePlan):      "plan-model",
		string(PhaseImplement): "implement-model",
	})
	cfg.Advisor = config.AdvisorConfig{
		MaxUsesPerRun: 11,
		Enabled:       false,
	}

	var controlLog []string
	orch, err := NewOrchestrator(Dependencies{
		ProjectRoot:   projectRoot,
		SandboxStatus: "bypassed",
		SandboxDetail: "saved bypass source",
		Identity:      identity,
		Task:          "Build the parser",
		Config:        cfg,
		SessionStore:  sessionStore,
		RunnerFactory: runnerFactory,
		ManifestStore: NewManifestStore(identity.ManifestPath(projectRoot)),
		Events:        output.SinkFunc(func(event output.Event) { events = append(events, event) }),
		RegisterControl: func(PhaseControl) func() {
			controlLog = append(controlLog, "register")
			return func() { controlLog = append(controlLog, "release") }
		},
	})
	if err != nil {
		t.Fatalf("NewOrchestrator failed: %v", err)
	}
	manifest, err := orch.Run(context.Background())
	if err != nil {
		t.Fatalf("Run failed: %v", err)
	}

	worktreePath := identity.WorktreePath(projectRoot)
	if stat, err := os.Stat(worktreePath); err != nil {
		t.Fatalf("worktree not provisioned by Run: %v", err)
	} else if !stat.IsDir() {
		t.Fatalf("worktree path is not a directory: %s", worktreePath)
	}
	gotBranch := strings.TrimSpace(mustGitOutput(t, worktreePath, "branch", "--show-current"))
	if wantBranch := identity.BranchName(); gotBranch != wantBranch {
		t.Fatalf("worktree branch = %q, want %q", gotBranch, wantBranch)
	}

	if got, want := manifest.PhaseStatuses[PhasePlan], PhaseStatusDone; got != want {
		t.Fatalf("phase plan status = %q, want %q", got, want)
	}
	if got, want := manifest.PhaseStatuses[PhaseImplement], PhaseStatusDone; got != want {
		t.Fatalf("phase implement status = %q, want %q", got, want)
	}
	if got, want := manifest.PhaseStatuses[PhaseReview], PhaseStatusDone; got != want {
		t.Fatalf("phase review status = %q, want %q", got, want)
	}
	if got, want := manifest.PhaseSessionIDs[PhasePlan], sessionStore.sessions[0].ID; got != want {
		t.Fatalf("manifest phase plan session = %q, want %q", got, want)
	}
	if got, want := manifest.ModelSnapshot.PhaseModels[PhasePlan], "plan-model"; got != want {
		t.Fatalf("model snapshot plan = %q, want %q", got, want)
	}
	if got, want := manifest.ModelSnapshot.PhaseModels[PhaseImplement], "implement-model"; got != want {
		t.Fatalf("model snapshot implement = %q, want %q", got, want)
	}
	if got, want := manifest.ModelSnapshot.PhaseModels[PhaseReview], "fallback-model"; got != want {
		t.Fatalf("model snapshot review = %q, want %q", got, want)
	}
	if got, want := len(sessionStore.sessions), 3; got != want {
		t.Fatalf("saved sessions = %d, want %d", got, want)
	}
	for _, sess := range sessionStore.sessions {
		if got, want := sess.Group, identity.ID; got != want {
			t.Fatalf("session group = %q, want %q", got, want)
		}
	}
	if got, want := sessionStore.sessions[1].Model, "implement-model"; got != want {
		t.Fatalf("implement session model = %q, want %q", got, want)
	}
	if got, want := sessionStore.sessions[0].Model, "plan-model"; got != want {
		t.Fatalf("plan session model = %q, want %q", got, want)
	}
	if got, want := sessionStore.sessions[2].Model, "fallback-model"; got != want {
		t.Fatalf("review session model = %q, want %q", got, want)
	}

	runnerFactory.mu.Lock()
	planCall := runnerFactory.calls[PhasePlan]
	implementCall := runnerFactory.calls[PhaseImplement]
	reviewCall := runnerFactory.calls[PhaseReview]
	runnerFactory.mu.Unlock()

	if !planCall.advisorCfg.Enabled || planCall.advisorCfg.MaxUsesPerRun != advisorPlanBudget {
		t.Fatalf("plan advisor cfg = %#v, want enabled with budget %d", planCall.advisorCfg, advisorPlanBudget)
	}
	if !implementCall.advisorCfg.Enabled || implementCall.advisorCfg.MaxUsesPerRun != advisorImplementBudget {
		t.Fatalf("implement advisor cfg = %#v, want enabled with budget %d", implementCall.advisorCfg, advisorImplementBudget)
	}
	if !reviewCall.advisorCfg.Enabled || reviewCall.advisorCfg.MaxUsesPerRun != advisorReviewBudget {
		t.Fatalf("review advisor cfg = %#v, want enabled with budget %d", reviewCall.advisorCfg, advisorReviewBudget)
	}

	if planCall.approver != nil || implementCall.approver != nil || reviewCall.approver != nil {
		t.Fatal("phase runner received an approval responder, want none so every prompt is denied")
	}
	if got := len(events); got == 0 {
		t.Fatal("expected phase events to be emitted")
	}
	if got, want := events[0].Type, output.EventTypeSandboxStatus; got != want {
		t.Fatalf("first event type = %q, want pre-phase sandbox status %q", got, want)
	}
	if got, want := events[1].Type, output.EventTypePhaseTransition; got != want {
		t.Fatalf("second event type = %q, want %q", got, want)
	}
	statusCount := 0
	for _, event := range events {
		if event.Type == output.EventTypeSandboxStatus {
			statusCount++
			payload, ok := event.Payload.(output.SandboxStatusEvent)
			if !ok || payload.Status != "bypassed" || payload.Message != "sandbox bypassed: saved bypass source" {
				t.Errorf("sandbox event payload = %#v, want saved bypass detail", event.Payload)
			}
		}
	}
	if statusCount != 1 {
		t.Errorf("sandbox status events = %d, want exactly one", statusCount)
	}
	if got, want := len(planCall.conversation), 1; got != want {
		t.Fatalf("plan conversation len = %d, want %d", got, want)
	}
	if got := planCall.conversation[0].Content; !strings.Contains(got, "Planning artifacts:") || !strings.Contains(got, "Build the parser") {
		t.Fatalf("plan seed conversation = %q, want task and artifact pointers", got)
	}
	wantLog := []string{"register", "release", "register", "release", "register", "release"}
	if !slices.Equal(controlLog, wantLog) {
		t.Fatalf("control registrations = %v, want %v: each phase registers after the previous released", controlLog, wantLog)
	}
}

func TestOrchestratorRunReturnsLockReleaseError(t *testing.T) {
	releaseErr := errors.New("release failed")
	for _, tt := range []struct {
		name      string
		writePlan bool
		wantErr   error
	}{
		{name: "success", writePlan: true, wantErr: releaseErr},
		{name: "primary error", writePlan: false, wantErr: errors.New("boundary")},
	} {
		t.Run(tt.name, func(t *testing.T) {
			projectRoot := setupGitRepo(t)
			identity := RunIdentity{ID: "release-run", Slug: "release-test"}
			t.Cleanup(func() { _ = CleanupWorktree(context.Background(), projectRoot, identity) })
			runners := map[Phase]*phaseRunnerStub{PhasePlan: {writePlan: tt.writePlan}}
			if tt.writePlan {
				runners[PhaseImplement] = &phaseRunnerStub{writePlan: true}
				runners[PhaseReview] = &phaseRunnerStub{writePlan: true}
			}
			runnerFactory := &recordingRunnerFactory{
				planningPath: identity.PlanningPath(identity.WorktreePath(projectRoot)),
				runners:      runners,
			}
			orch, err := NewOrchestrator(Dependencies{
				ProjectRoot: projectRoot, Identity: identity, Task: "release test",
				Config: configWithEffectiveModels("model", nil), SessionStore: &recordingSessionStore{},
				RunnerFactory: runnerFactory, ManifestStore: NewManifestStore(identity.ManifestPath(projectRoot)),
				RunLockFactory: func(projectRoot string, runIdentity RunIdentity) (*RunLock, error) {
					lockPath := runIdentity.LockPath(projectRoot)
					if err := os.MkdirAll(filepath.Dir(lockPath), 0o755); err != nil {
						return nil, err
					}
					if err := os.WriteFile(lockPath, []byte("test"), 0o644); err != nil {
						return nil, err
					}
					return &RunLock{path: lockPath, releaseFunc: func() error { return releaseErr }}, nil
				},
			})
			if err != nil {
				t.Fatalf("NewOrchestrator failed: %v", err)
			}
			_, err = orch.Run(context.Background())
			if !errors.Is(err, releaseErr) {
				t.Fatalf("Run error = %v, want release error", err)
			}
			if !tt.writePlan {
				var boundaryErr *BoundaryError
				if !errors.As(err, &boundaryErr) {
					t.Fatalf("Run error = %v, want primary boundary error", err)
				}
			}
		})
	}
}

func TestOrchestratorStopsOnBoundaryFailure(t *testing.T) {
	projectRoot := setupGitRepo(t)
	identity := RunIdentity{ID: "abc123", Slug: "build-parser"}
	t.Cleanup(func() {
		_ = CleanupWorktree(context.Background(), projectRoot, identity)
	})

	sessionStore := &recordingSessionStore{}
	runnerFactory := &recordingRunnerFactory{
		planningPath: identity.PlanningPath(identity.WorktreePath(projectRoot)),
		runners: map[Phase]*phaseRunnerStub{
			PhasePlan: {writePlan: false},
		},
	}

	orch, err := NewOrchestrator(Dependencies{
		ProjectRoot:   projectRoot,
		Identity:      identity,
		Task:          "Build the parser",
		Config:        configWithEffectiveModels("fallback-model", nil),
		SessionStore:  sessionStore,
		RunnerFactory: runnerFactory,
		ManifestStore: NewManifestStore(identity.ManifestPath(projectRoot)),
	})
	if err != nil {
		t.Fatalf("NewOrchestrator failed: %v", err)
	}

	manifest, err := orch.Run(context.Background())
	if err == nil {
		t.Fatal("Run succeeded, want boundary failure")
	}
	var boundaryErr *BoundaryError
	if !errors.As(err, &boundaryErr) {
		t.Fatalf("Run error = %v, want BoundaryError", err)
	}
	if got, want := manifest.PhaseStatuses[PhasePlan], PhaseStatusFailed; got != want {
		t.Fatalf("phase plan status = %q, want %q", got, want)
	}
	if got, want := len(sessionStore.sessions), 1; got != want {
		t.Fatalf("saved sessions = %d, want %d", got, want)
	}
	if _, err := os.Stat(identity.LockPath(projectRoot)); !os.IsNotExist(err) {
		t.Fatalf("lock file still exists after failure: %v", err)
	}
}

func TestOrchestratorRunPersistsVersionedPendingReportBeforeFirstPhase(t *testing.T) {
	projectRoot := setupGitRepo(t)
	identity := RunIdentity{ID: "abc123", Slug: "build-parser"}
	t.Cleanup(func() {
		_ = CleanupWorktree(context.Background(), projectRoot, identity)
	})

	store := NewManifestStore(identity.ManifestPath(projectRoot))
	runnerFactory := &recordingRunnerFactory{
		planningPath: identity.PlanningPath(identity.WorktreePath(projectRoot)),
		runners: map[Phase]*phaseRunnerStub{
			// Without plan artifacts the first phase fails its boundary, so the run
			// stops right after the manifest Run creates.
			PhasePlan: {writePlan: false},
		},
	}
	var creation Manifest
	var captureErr error
	captured := false
	orch, err := NewOrchestrator(Dependencies{
		ProjectRoot:   projectRoot,
		Identity:      identity,
		Task:          "Build the parser",
		Config:        configWithEffectiveModels("fallback-model", nil),
		SessionStore:  &recordingSessionStore{},
		RunnerFactory: runnerFactory,
		ManifestStore: store,
		// Run writes the manifest before it emits any event, so the first event
		// observes exactly the creation-time state.
		Events: output.SinkFunc(func(output.Event) {
			if captured {
				return
			}
			captured = true
			creation, captureErr = store.Read()
		}),
	})
	if err != nil {
		t.Fatalf("NewOrchestrator failed: %v", err)
	}

	if _, err := orch.Run(context.Background()); err == nil {
		t.Fatal("Run succeeded, want the plan phase boundary failure")
	}
	if captureErr != nil {
		t.Fatalf("read manifest at the first event failed: %v", captureErr)
	}
	if !captured {
		t.Fatal("Run emitted no event, want the plan phase to start after the creation write")
	}
	if creation.ReportState != reportStatePending {
		t.Errorf("creation ReportState = %q, want %q", creation.ReportState, reportStatePending)
	}
	if creation.FinalizationVersion != finalizationVersion {
		t.Errorf("creation FinalizationVersion = %d, want %d", creation.FinalizationVersion, finalizationVersion)
	}
}

func TestOrchestratorCancelsAndReleasesLock(t *testing.T) {
	projectRoot := setupGitRepo(t)
	identity := RunIdentity{ID: "abc123", Slug: "build-parser"}
	t.Cleanup(func() {
		_ = CleanupWorktree(context.Background(), projectRoot, identity)
	})

	started := make(chan struct{}, 1)
	var signalCancel context.CancelFunc
	sessionStore := &recordingSessionStore{}
	runnerFactory := &recordingRunnerFactory{
		planningPath: identity.PlanningPath(identity.WorktreePath(projectRoot)),
		runners: map[Phase]*phaseRunnerStub{
			PhasePlan: {blockOnCancel: true, started: started},
		},
	}
	orch, err := NewOrchestrator(Dependencies{
		ProjectRoot:   projectRoot,
		Identity:      identity,
		Task:          "Build the parser",
		Config:        configWithEffectiveModels("fallback-model", nil),
		SessionStore:  sessionStore,
		RunnerFactory: runnerFactory,
		ManifestStore: NewManifestStore(identity.ManifestPath(projectRoot)),
		InterruptFactory: func(parent context.Context) (context.Context, context.CancelFunc) {
			ctx, cancel := context.WithCancel(parent)
			signalCancel = cancel
			return ctx, cancel
		},
	})
	if err != nil {
		t.Fatalf("NewOrchestrator failed: %v", err)
	}

	runDone := make(chan struct {
		manifest Manifest
		err      error
	}, 1)
	go func() {
		manifest, runErr := orch.Run(context.Background())
		runDone <- struct {
			manifest Manifest
			err      error
		}{manifest: manifest, err: runErr}
	}()

	awaitSignal(t, started, "plan phase to start")
	signalCancel()

	result := awaitSignal(t, runDone, "run to return after cancellation")
	if result.err == nil {
		t.Fatal("Run succeeded, want cancellation error")
	}
	if !errors.Is(result.err, context.Canceled) {
		t.Fatalf("Run error = %v, want context.Canceled", result.err)
	}
	if got, want := len(sessionStore.sessions), 1; got != want {
		t.Fatalf("saved sessions = %d, want %d", got, want)
	}
	if _, err := os.Stat(identity.LockPath(projectRoot)); !os.IsNotExist(err) {
		t.Fatalf("lock file still exists after cancellation: %v", err)
	}
}

func TestOrchestratorConcurrentRunsGetDistinctWorktrees(t *testing.T) {
	projectRoot := setupGitRepo(t)
	id1, err := NewRunIdentity("concurrent task alpha")
	if err != nil {
		t.Fatalf("NewRunIdentity: %v", err)
	}
	id2, err := NewRunIdentity("concurrent task beta")
	if err != nil {
		t.Fatalf("NewRunIdentity: %v", err)
	}
	t.Cleanup(func() {
		_ = CleanupWorktree(context.Background(), projectRoot, id1)
		_ = CleanupWorktree(context.Background(), projectRoot, id2)
	})

	type result struct {
		manifest Manifest
		err      error
	}

	makeOrch := func(identity RunIdentity) *Orchestrator {
		planningPath := identity.PlanningPath(identity.WorktreePath(projectRoot))
		orch, err := NewOrchestrator(Dependencies{
			ProjectRoot:  projectRoot,
			Identity:     identity,
			Task:         "concurrent task",
			Config:       configWithEffectiveModels("m", nil),
			SessionStore: &recordingSessionStore{},
			RunnerFactory: &recordingRunnerFactory{
				planningPath: planningPath,
				runners: map[Phase]*phaseRunnerStub{
					PhasePlan:      {writePlan: true},
					PhaseImplement: {writePlan: true},
					PhaseReview:    {writePlan: true},
				},
			},
			ManifestStore:    NewManifestStore(identity.ManifestPath(projectRoot)),
			InterruptFactory: context.WithCancel,
		})
		if err != nil {
			t.Fatalf("NewOrchestrator: %v", err)
		}
		return orch
	}

	// Construct both orchestrators on the test goroutine: makeOrch calls
	// t.Fatalf, which must not run inside a worker goroutine.
	orch1 := makeOrch(id1)
	orch2 := makeOrch(id2)

	ch1 := make(chan result, 1)
	ch2 := make(chan result, 1)
	go func() {
		m, e := orch1.Run(context.Background())
		ch1 <- result{m, e}
	}()
	go func() {
		m, e := orch2.Run(context.Background())
		ch2 <- result{m, e}
	}()

	r1 := awaitSignal(t, ch1, "run 1 result")
	r2 := awaitSignal(t, ch2, "run 2 result")

	if r1.err != nil {
		t.Fatalf("run 1 failed: %v", r1.err)
	}
	if r2.err != nil {
		t.Fatalf("run 2 failed: %v", r2.err)
	}
	if r1.manifest.Branch == r2.manifest.Branch {
		t.Fatalf("concurrent runs share branch %q", r1.manifest.Branch)
	}
	if r1.manifest.WorktreePath == r2.manifest.WorktreePath {
		t.Fatalf("concurrent runs share worktree %q", r1.manifest.WorktreePath)
	}
}

// noopPhaseControl is a PhaseControl that does nothing.
type noopPhaseControl struct{}

func (noopPhaseControl) Submit(string, []agent.ImageBlock) {}
func (noopPhaseControl) NotifySteer()                      {}
func (noopPhaseControl) StopTurn()                         {}
func (noopPhaseControl) CancelAgent(string, bool) error    { return nil }
func (noopPhaseControl) CancelAll() error                  { return nil }

func TestPhaseModelSelectionUsesEffectiveAssignments(t *testing.T) {
	cfg := configWithEffectiveModels("profile-default", map[string]string{
		string(PhasePlan): "profile-plan",
	})

	if got, want := phaseModelAlias(cfg, PhasePlan), "profile-plan"; got != want {
		t.Fatalf("plan model alias = %q, want %q", got, want)
	}
	if got, want := phaseModelAlias(cfg, PhaseImplement), "profile-default"; got != want {
		t.Fatalf("implement model alias = %q, want %q", got, want)
	}

	snapshot := phaseModelSnapshot(cfg)
	if got, want := snapshot.DefaultModel, "profile-default"; got != want {
		t.Fatalf("snapshot default model = %q, want %q", got, want)
	}
	if got, want := snapshot.PhaseModels[PhasePlan], "profile-plan"; got != want {
		t.Fatalf("snapshot plan model = %q, want %q", got, want)
	}
	if got, want := snapshot.PhaseModels[PhaseReview], "profile-default"; got != want {
		t.Fatalf("snapshot review model = %q, want %q", got, want)
	}

	data, err := json.Marshal(snapshot)
	if err != nil {
		t.Fatalf("marshal model snapshot: %v", err)
	}
	if strings.Contains(string(data), "selected-profile") || strings.Contains(string(data), "profile_name") {
		t.Fatalf("model snapshot contains profile name: %s", data)
	}
}
