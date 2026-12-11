package oneshot

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/luispabon/steiner/internal/config"
	"github.com/luispabon/steiner/internal/output"
	"github.com/luispabon/steiner/internal/tool"
)

type contextPhaseRunnerFactoryStub struct{}

func (contextPhaseRunnerFactoryStub) NewPhaseRunner(context.Context, Phase, string, tool.ApprovalResponder, config.AdvisorConfig) (PhaseRunner, error) {
	panic("not used")
}

func (contextPhaseRunnerFactoryStub) NewPhaseRunnerWithContext(context.Context, PhaseRuntimeContext, Phase, string, tool.ApprovalResponder, config.AdvisorConfig) (PhaseRunner, error) {
	panic("not used")
}

func TestPhaseRuntimeContextRejectsInvalidActiveScope(t *testing.T) {
	projectRoot := setupGitRepo(t)
	orch := &Orchestrator{deps: Dependencies{ProjectRoot: projectRoot, RunnerFactory: contextPhaseRunnerFactoryStub{}}}

	_, err := orch.phaseRuntimeContext(context.Background(), t.TempDir(), projectRoot, nil, "active", "")
	if err == nil {
		t.Fatal("phaseRuntimeContext() error = nil, want active scope validation failure")
	}
	if !strings.Contains(err.Error(), "resolve worktree git directories") {
		t.Fatalf("error = %v, want worktree scope validation error", err)
	}
}

func TestPhaseRuntimeContextComparesCommonDirByIdentity(t *testing.T) {
	projectRoot := setupLocalGitRepo(t)
	identity := RunIdentity{ID: "common-identity", Slug: "common-identity"}
	worktree, err := ProvisionWorktree(context.Background(), projectRoot, identity)
	if err != nil {
		t.Fatalf("ProvisionWorktree: %v", err)
	}
	actualCommon := filepath.Join(projectRoot, ".git")
	link := filepath.Join(t.TempDir(), "git-common")
	linkErr := os.Symlink(actualCommon, link)
	orch := &Orchestrator{deps: Dependencies{ProjectRoot: projectRoot, RunnerFactory: contextPhaseRunnerFactoryStub{}}}

	t.Run("accepts a symlinked spelling of the host common dir", func(t *testing.T) {
		if linkErr != nil {
			t.Skipf("create symlink: %v", linkErr)
		}
		runtime, err := orch.phaseRuntimeContext(context.Background(), worktree.Path, link, nil, "active", "")
		if err != nil {
			t.Fatalf("phaseRuntimeContext with symlinked host common dir: %v", err)
		}
		if runtime.SandboxWriteScope.CommonDir == link {
			t.Fatalf("sandbox common dir = %q, want the worktree's git spelling", runtime.SandboxWriteScope.CommonDir)
		}
		requireSamePath(t, "sandbox common dir", runtime.SandboxWriteScope.CommonDir, actualCommon)
	})

	for _, tt := range []struct {
		name   string
		common string
	}{
		{name: "rejects a different directory", common: t.TempDir()},
		{name: "rejects an unstatable directory", common: filepath.Join(t.TempDir(), "missing")},
	} {
		t.Run(tt.name, func(t *testing.T) {
			_, err := orch.phaseRuntimeContext(context.Background(), worktree.Path, tt.common, nil, "active", "")
			if err == nil || !strings.Contains(err.Error(), "does not match host repository") {
				t.Fatalf("phaseRuntimeContext() error = %v, want common dir mismatch", err)
			}
		})
	}
}

func TestEmitSandboxStatusMessage(t *testing.T) {
	tests := []struct {
		name   string
		status string
		detail string
		want   string
	}{
		{
			name:   "cli set names the flag and unsandboxed subprocesses",
			status: "bypassed",
			detail: config.SandboxDisabledByCLISet,
			want:   "sandbox bypassed by --set sandbox.enabled=false. Bash and subprocess tools run unsandboxed.",
		},
		{
			name:   "unsafe keeps its source label",
			status: "bypassed",
			detail: config.SandboxDisabledByCLIUnsafe,
			want:   "sandbox bypassed: cli_unsafe",
		},
		{
			name:   "unavailable keeps its detail",
			status: "unavailable",
			detail: "bubblewrap missing",
			want:   "sandbox unavailable: bubblewrap missing",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var events []output.Event
			orch := &Orchestrator{deps: Dependencies{Events: output.SinkFunc(func(event output.Event) {
				events = append(events, event)
			})}}

			orch.emitSandboxStatus(tt.status, tt.detail)

			if len(events) != 1 {
				t.Fatalf("sandbox status events = %d, want 1", len(events))
			}
			payload, ok := events[0].Payload.(output.SandboxStatusEvent)
			if !ok {
				t.Fatalf("payload = %#v, want output.SandboxStatusEvent", events[0].Payload)
			}
			if payload.Status != tt.status || payload.Message != tt.want {
				t.Fatalf("sandbox status = (%q, %q), want (%q, %q)", payload.Status, payload.Message, tt.status, tt.want)
			}
		})
	}
}

func TestEmitSandboxStatusSkipsActiveSandbox(t *testing.T) {
	orch := &Orchestrator{deps: Dependencies{Events: output.SinkFunc(func(output.Event) {
		t.Error("active sandbox without a notice emitted a status event")
	})}}

	orch.emitSandboxStatus("active", "")
}

func TestEmitSandboxStatusEmitsActiveNotice(t *testing.T) {
	const notice = "sandbox active (Microsoft MXC). MXC documents required diagnostic events that exclude commands, paths and output; see docs/user/sandboxing.md#windows Docker access is not restricted on Windows."
	var events []output.Event
	orch := &Orchestrator{deps: Dependencies{
		SandboxActiveNotice: notice,
		Events: output.SinkFunc(func(event output.Event) {
			events = append(events, event)
		}),
	}}

	orch.emitSandboxStatus("active", "")

	if len(events) != 1 {
		t.Fatalf("sandbox status events = %d, want 1", len(events))
	}
	payload, ok := events[0].Payload.(output.SandboxStatusEvent)
	if !ok {
		t.Fatalf("payload = %#v, want output.SandboxStatusEvent", events[0].Payload)
	}
	if payload.Status != "active" || payload.Message != notice {
		t.Fatalf("sandbox status = (%q, %q), want (active, %q)", payload.Status, payload.Message, notice)
	}
}

func TestOrchestratorRunEmitsActiveNoticeOnce(t *testing.T) {
	const notice = "sandbox active (Microsoft MXC). MXC documents required diagnostic events that exclude commands, paths and output; see docs/user/sandboxing.md#windows Docker access is not restricted on Windows."
	projectRoot := setupGitRepo(t)
	identity := RunIdentity{ID: "active-notice-run", Slug: "active-notice-run"}

	planningPath := identity.PlanningPath(identity.WorktreePath(projectRoot))
	runnerFactory := &recordingRunnerFactory{
		planningPath: planningPath,
		runners: map[Phase]*phaseRunnerStub{
			PhasePlan:      {writePlan: true},
			PhaseImplement: {writePlan: true},
			PhaseReview:    {writePlan: true},
		},
	}
	var events []output.Event
	orch, err := NewOrchestrator(Dependencies{
		ProjectRoot:         projectRoot,
		SandboxStatus:       "active",
		SandboxActiveNotice: notice,
		Identity:            identity,
		Task:                "Build the parser",
		Config:              configWithEffectiveModels("fallback-model", nil),
		SessionStore:        &recordingSessionStore{},
		RunnerFactory:       runnerFactory,
		ManifestStore:       NewManifestStore(identity.ManifestPath(projectRoot)),
		Events:              output.SinkFunc(func(event output.Event) { events = append(events, event) }),
	})
	if err != nil {
		t.Fatalf("NewOrchestrator failed: %v", err)
	}

	if _, err := orch.Run(context.Background()); err != nil {
		t.Fatalf("Run failed: %v", err)
	}
	requireSandboxStatusMessages(t, events, []string{notice})
}

func TestOrchestratorRunEmitsCLISetSandboxBypassMessage(t *testing.T) {
	projectRoot := setupGitRepo(t)
	identity := RunIdentity{ID: "cli-set-run", Slug: "cli-set-run"}

	planningPath := identity.PlanningPath(identity.WorktreePath(projectRoot))
	runnerFactory := &recordingRunnerFactory{
		planningPath: planningPath,
		runners: map[Phase]*phaseRunnerStub{
			PhasePlan:      {writePlan: true},
			PhaseImplement: {writePlan: true},
			PhaseReview:    {writePlan: true},
		},
	}
	var events []output.Event
	orch, err := NewOrchestrator(Dependencies{
		ProjectRoot:   projectRoot,
		SandboxStatus: "bypassed",
		SandboxDetail: config.SandboxDisabledByCLISet,
		Identity:      identity,
		Task:          "Build the parser",
		Config:        configWithEffectiveModels("fallback-model", nil),
		SessionStore:  &recordingSessionStore{},
		RunnerFactory: runnerFactory,
		ManifestStore: NewManifestStore(identity.ManifestPath(projectRoot)),
		Events:        output.SinkFunc(func(event output.Event) { events = append(events, event) }),
	})
	if err != nil {
		t.Fatalf("NewOrchestrator failed: %v", err)
	}

	if _, err := orch.Run(context.Background()); err != nil {
		t.Fatalf("Run failed: %v", err)
	}
	requireCLISetSandboxBypassEvent(t, events)
}

func TestOrchestratorResumeEmitsCLISetSandboxBypassMessage(t *testing.T) {
	projectRoot := setupGitRepo(t)
	identity := RunIdentity{ID: "cli-set-resume", Slug: "cli-set-resume"}
	_, _, _, orch := setupResumeTestFixture(t, projectRoot, identity)
	var events []output.Event
	orch.deps.SandboxStatus = "bypassed"
	orch.deps.SandboxDetail = config.SandboxDisabledByCLISet
	orch.deps.Events = output.SinkFunc(func(event output.Event) { events = append(events, event) })

	if _, err := orch.Resume(context.Background()); err != nil {
		t.Fatalf("Resume failed: %v", err)
	}
	requireCLISetSandboxBypassEvent(t, events)
}

// requireCLISetSandboxBypassEvent asserts the orchestrator emitted exactly one
// sandbox status event naming the --set assignment that disabled the sandbox.
func requireCLISetSandboxBypassEvent(t *testing.T, events []output.Event) {
	t.Helper()
	requireSandboxStatusMessages(t, events, []string{"sandbox bypassed by --set sandbox.enabled=false. Bash and subprocess tools run unsandboxed."})
}

// requireSandboxStatusMessages asserts the sandbox status events carry exactly
// want, in order, so a route shows its notice once and phases add none.
func requireSandboxStatusMessages(t *testing.T, events []output.Event, want []string) {
	t.Helper()
	var messages []string
	for _, event := range events {
		if event.Type != output.EventTypeSandboxStatus {
			continue
		}
		payload, ok := event.Payload.(output.SandboxStatusEvent)
		if !ok {
			t.Fatalf("sandbox event payload = %#v, want output.SandboxStatusEvent", event.Payload)
		}
		messages = append(messages, payload.Message)
	}
	if !slices.Equal(messages, want) {
		t.Fatalf("sandbox status messages = %q, want %q", messages, want)
	}
}
