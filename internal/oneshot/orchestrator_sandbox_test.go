package oneshot

import (
	"context"
	"strings"
	"testing"

	"github.com/luispabon/steiner/internal/config"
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
