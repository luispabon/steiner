package oneshot

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/signal"
	"strings"
	"time"

	"github.com/luispabon/steiner/internal/config"
	"github.com/luispabon/steiner/internal/output"
	"github.com/luispabon/steiner/internal/sandbox"
	"github.com/luispabon/steiner/internal/session"
	"github.com/luispabon/steiner/internal/tool"
)

const (
	advisorPlanBudget      = 4
	advisorImplementBudget = 3
	advisorReviewBudget    = 4
)

// PhaseRunnerFactory builds a fresh phase runner for each oneshot phase.
type PhaseRunnerFactory interface {
	NewPhaseRunner(ctx context.Context, phase Phase, modelAlias string, approver tool.ApprovalResponder, advisorCfg config.AdvisorConfig) (PhaseRunner, error)
}

// PhaseRunnerFactoryFunc adapts a function to PhaseRunnerFactory.
type PhaseRunnerFactoryFunc func(ctx context.Context, phase Phase, modelAlias string, approver tool.ApprovalResponder, advisorCfg config.AdvisorConfig) (PhaseRunner, error)

// NewPhaseRunner adapts f to the PhaseRunnerFactory interface.
func (f PhaseRunnerFactoryFunc) NewPhaseRunner(ctx context.Context, phase Phase, modelAlias string, approver tool.ApprovalResponder, advisorCfg config.AdvisorConfig) (PhaseRunner, error) {
	return f(ctx, phase, modelAlias, approver, advisorCfg)
}

// PhaseRuntimeContext carries immutable host identities into phase runtime construction.
type PhaseRuntimeContext struct {
	SandboxWriteScope    sandbox.WriteScope
	SandboxStatus        string
	SandboxDetail        string
	HostGitEnv           []string
	RecordWorktreeBranch func(string)
	branchCollector      *delegatedBranchCollector
}

// ContextPhaseRunnerFactory optionally receives invocation-wide phase runtime data.
type ContextPhaseRunnerFactory interface {
	NewPhaseRunnerWithContext(ctx context.Context, runtime PhaseRuntimeContext, phase Phase, modelAlias string, approver tool.ApprovalResponder, advisorCfg config.AdvisorConfig) (PhaseRunner, error)
}

// SessionStore persists phase sessions for later resume and review.
type SessionStore interface {
	Save(session.Session) error
}

// InterruptFactory derives the run-wide interrupt context.
type InterruptFactory func(parent context.Context) (context.Context, context.CancelFunc)

// Dependencies captures the orchestrator inputs for an autonomous run.
type Dependencies struct {
	ProjectRoot   string
	SandboxStatus string
	SandboxDetail string
	// SandboxActiveNotice is the resolved active-sandbox disclosure emitted
	// once before the phases; SandboxDetail stays the reason for a non-active
	// status.
	SandboxActiveNotice string
	HostGitEnv          []string
	Identity            RunIdentity
	Task                string
	Config              config.Config
	ManifestStore       *ManifestStore
	SessionStore        SessionStore
	RunnerFactory       PhaseRunnerFactory
	Events              output.EventSink
	RegisterControl     func(PhaseControl) (release func())
	InterruptFactory    InterruptFactory
	RunLockFactory      func(projectRoot string, identity RunIdentity) (*RunLock, error)
}

// Orchestrator owns the outer oneshot phase loop.
type Orchestrator struct {
	deps Dependencies
	// heartbeatInterval overrides how often the run lock is refreshed while a
	// phase runs; zero means a third of defaultLockStaleAfter.
	heartbeatInterval time.Duration
}

// NewOrchestrator validates deps and constructs an orchestrator.
func NewOrchestrator(deps Dependencies) (*Orchestrator, error) {
	if strings.TrimSpace(deps.ProjectRoot) == "" {
		return nil, errors.New("orchestrator project root is required")
	}
	if strings.TrimSpace(deps.Identity.ID) == "" {
		return nil, errors.New("orchestrator run id is required")
	}
	if strings.TrimSpace(deps.Task) == "" {
		return nil, errors.New("orchestrator task is required")
	}
	// Model preflight runs before stores, lock and worktree defaults so an
	// unconfigured run is rejected without touching run state.
	if err := RequireModels(deps.Config); err != nil {
		return nil, err
	}
	if deps.ManifestStore == nil {
		deps.ManifestStore = NewManifestStore(deps.Identity.ManifestPath(deps.ProjectRoot))
	}
	if deps.SessionStore == nil {
		return nil, errors.New("orchestrator session store is required")
	}
	if deps.RunnerFactory == nil {
		return nil, errors.New("orchestrator runner factory is required")
	}
	if deps.InterruptFactory == nil {
		deps.InterruptFactory = defaultInterruptFactory
	}
	if deps.RunLockFactory == nil {
		deps.RunLockFactory = AcquireRunLock
	}
	return &Orchestrator{deps: deps}, nil
}

func phaseOrder() []Phase {
	return []Phase{PhasePlan, PhaseImplement, PhaseReview}
}

func phaseSpec(phase Phase) (PhaseSpec, bool) {
	switch phase {
	case PhasePlan:
		return PhaseSpec{Phase: phase, AdvisorBudget: advisorPlanBudget}, true
	case PhaseImplement:
		return PhaseSpec{Phase: phase, AdvisorBudget: advisorImplementBudget}, true
	case PhaseReview:
		return PhaseSpec{Phase: phase, AdvisorBudget: advisorReviewBudget}, true
	default:
		return PhaseSpec{}, false
	}
}

// PhaseSpec captures the bounded execution policy for a phase.
type PhaseSpec struct {
	Phase         Phase
	AdvisorBudget int
}

func phaseModelAlias(cfg config.Config, phase Phase) string {
	alias := strings.TrimSpace(cfg.Models.Effective.OneShot[string(phase)])
	if alias == "" {
		return strings.TrimSpace(cfg.Models.Effective.DefaultModel)
	}
	return alias
}

func phaseAdvisorConfig(cfg config.Config, phase Phase) config.AdvisorConfig {
	advisor := cfg.Advisor
	advisor.Enabled = true
	if spec, ok := phaseSpec(phase); ok {
		advisor.MaxUsesPerRun = spec.AdvisorBudget
	}
	return advisor
}

func phaseModelSnapshot(cfg config.Config) ModelSnapshot {
	snapshot := ModelSnapshot{
		DefaultModel: strings.TrimSpace(cfg.Models.Effective.DefaultModel),
		PhaseModels:  make(map[Phase]string, len(phaseOrder())),
	}
	for _, phase := range phaseOrder() {
		snapshot.PhaseModels[phase] = phaseModelAlias(cfg, phase)
	}
	return snapshot
}

func phaseSeedConversation(identity RunIdentity, task, phase, worktreePath, planningPath string) []string {
	parts := []string{
		fmt.Sprintf("Task: %s", strings.TrimSpace(task)),
		fmt.Sprintf("Phase: %s", phase),
		fmt.Sprintf("Run ID: %s", identity.ID),
		fmt.Sprintf("Branch: %s", identity.BranchName()),
		fmt.Sprintf("Worktree: %s", worktreePath),
		fmt.Sprintf("Planning artifacts: %s/overview.md, %s/plan.yaml", planningPath, planningPath),
	}
	return parts
}

func defaultInterruptFactory(parent context.Context) (context.Context, context.CancelFunc) {
	return signal.NotifyContext(parent, os.Interrupt)
}
