package oneshot

import (
	"context"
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
		t.Error("active sandbox emitted a status event")
	})}}

	orch.emitSandboxStatus("active", "")
}
