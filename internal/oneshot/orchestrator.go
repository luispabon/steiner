package oneshot

import (
	"context"
	"errors"
	"fmt"
	"os"

	"github.com/luispabon/steiner/internal/config"
	"github.com/luispabon/steiner/internal/output"
	"github.com/luispabon/steiner/internal/sandbox"
)

var errOrchestratorRequired = errors.New("orchestrator is required")

// Run executes the autonomous plan -> implement -> review loop.
func (o *Orchestrator) Run(ctx context.Context) (manifest Manifest, err error) {
	if o == nil {
		return Manifest{}, errOrchestratorRequired
	}

	setup, err := o.prepareRun(ctx)
	if err != nil {
		return Manifest{}, err
	}
	ctx = setup.Ctx

	defer func() {
		o.reportFailureIfNeeded(ctx, &manifest, err)
	}()

	store := o.manifestStore()

	lock, err := o.deps.RunLockFactory(o.deps.ProjectRoot, o.deps.Identity)
	if err != nil {
		return Manifest{}, err
	}
	defer func() {
		if releaseErr := lock.Release(); releaseErr != nil {
			err = errors.Join(err, releaseErr)
		}
	}()

	interruptCtx, interruptStop := o.deps.InterruptFactory(ctx)
	defer interruptStop()

	if err := os.MkdirAll(setup.PlanningPath, 0o755); err != nil {
		return Manifest{}, fmt.Errorf("create planning directory: %w", err)
	}

	manifest = o.initialManifest(setup.Worktree)
	if err := store.Write(manifest); err != nil {
		return Manifest{}, err
	}

	o.emitSandboxStatus(o.deps.SandboxStatus, o.deps.SandboxDetail)
	if err := o.runPhaseLoop(phaseLoopParams{
		InterruptCtx: interruptCtx,
		Store:        store,
		Manifest:     &manifest,
		Lock:         lock,
		WorktreePath: setup.WorktreePath,
		PlanningPath: setup.PlanningPath,
		StartFrom:    PhasePlan,
		Runtime:      setup.Runtime,
	}); err != nil {
		return manifest, err
	}

	if err := o.finalizeRun(ctx, store, &manifest, setup.PlanningPath); err != nil {
		return manifest, err
	}

	return manifest, nil
}

// runSetup carries the host git context, worktree, and phase runtime resolved
// before a run writes any manifest state.
type runSetup struct {
	Ctx          context.Context
	Worktree     Worktree
	WorktreePath string
	PlanningPath string
	Runtime      PhaseRuntimeContext
}

// prepareRun resolves host git context, provisions the worktree, and builds the
// phase runtime for a new run.
func (o *Orchestrator) prepareRun(ctx context.Context) (runSetup, error) {
	hostCommonDir, err := ResolveCommonDir(ctx, o.deps.ProjectRoot)
	if err != nil {
		return runSetup{}, fmt.Errorf("resolve host git common directory: %w", err)
	}
	hostGitEnv := HostGitEnv(hostCommonDir, os.Environ())
	ctx = WithHostGitEnv(ctx, hostGitEnv)
	sandboxStatus, sandboxDetail := o.deps.SandboxStatus, o.deps.SandboxDetail

	worktree, err := ProvisionWorktree(ctx, o.deps.ProjectRoot, o.deps.Identity)
	if err != nil {
		return runSetup{}, fmt.Errorf("provision worktree: %w", err)
	}
	worktreePath := worktree.Path
	planningPath := o.deps.Identity.PlanningPath(worktreePath)
	phaseRuntime, err := o.phaseRuntimeContext(ctx, worktreePath, hostCommonDir, hostGitEnv, sandboxStatus, sandboxDetail)
	if err != nil {
		return runSetup{}, err
	}
	return runSetup{
		Ctx:          ctx,
		Worktree:     worktree,
		WorktreePath: worktreePath,
		PlanningPath: planningPath,
		Runtime:      phaseRuntime,
	}, nil
}

func (o *Orchestrator) initialManifest(worktree Worktree) Manifest {
	return Manifest{
		RunID:         o.deps.Identity.ID,
		Slug:          o.deps.Identity.Slug,
		Task:          o.deps.Task,
		Branch:        o.deps.Identity.BranchName(),
		WorktreePath:  worktree.Path,
		WorktreeBase:  worktree.StartPoint,
		ModelSnapshot: phaseModelSnapshot(o.deps.Config),
		PhaseStatuses: map[Phase]PhaseStatus{
			PhasePlan:      PhaseStatusPending,
			PhaseImplement: PhaseStatusPending,
			PhaseReview:    PhaseStatusPending,
		},
		PhaseSessionIDs: map[Phase]string{},
		// A new run starts with a report pending so an interrupted
		// finalization is detectable before any external effect.
		FinalizationVersion: finalizationVersion,
		ReportState:         reportStatePending,
	}
}

// phaseLoopParams bundles the arguments to runPhaseLoop. worktreePath and
// planningPath are adjacent same-typed values, so a struct with named fields
// avoids transposition mistakes at call sites.
type phaseLoopParams struct {
	InterruptCtx context.Context
	Store        *ManifestStore
	Manifest     *Manifest
	Lock         *RunLock
	WorktreePath string
	PlanningPath string
	StartFrom    Phase
	// SkipDone resumes a run: phases already done or skipped are not rerun.
	SkipDone bool
	Runtime  PhaseRuntimeContext
}

// runPhaseLoop runs the phases from StartFrom in order. A Run passes SkipDone
// false; a resume passes the first incomplete phase and skips finished ones.
func (o *Orchestrator) runPhaseLoop(p phaseLoopParams) error {
	previousPhase := previousPhaseBefore(p.StartFrom)
	started := false
	for _, phase := range phaseOrder() {
		if !started {
			if phase != p.StartFrom {
				continue
			}
			started = true
		}

		if err := p.InterruptCtx.Err(); err != nil {
			p.Manifest.PhaseStatuses[phase] = PhaseStatusFailed
			if err := p.Store.Write(*p.Manifest); err != nil {
				return err
			}
			emitPhaseIndicator(o.deps.Events, p.Manifest.RunID, phase, phaseIndicatorCancelled, "run interrupted before phase start")
			return err
		}

		if p.SkipDone {
			if current := p.Manifest.PhaseStatuses[phase]; current == PhaseStatusDone || current == PhaseStatusSkipped {
				previousPhase = phase
				continue
			}
		}

		if err := o.runPhase(runPhaseParams{
			InterruptCtx:  p.InterruptCtx,
			Store:         p.Store,
			Manifest:      p.Manifest,
			Lock:          p.Lock,
			WorktreePath:  p.WorktreePath,
			PlanningPath:  p.PlanningPath,
			Phase:         phase,
			PreviousPhase: previousPhase,
			Runtime:       p.Runtime,
		}); err != nil {
			return err
		}
		previousPhase = phase
	}
	return nil
}

func previousPhaseBefore(phase Phase) Phase {
	prev := Phase("")
	for _, candidate := range phaseOrder() {
		if candidate == phase {
			return prev
		}
		prev = candidate
	}
	return ""
}

// phaseRuntimeContext builds the phase runtime when the runner factory accepts
// invocation context, validating that the worktree shares the host repository.
func (o *Orchestrator) phaseRuntimeContext(ctx context.Context, worktreePath, hostCommonDir string, hostGitEnv []string, status, detail string) (PhaseRuntimeContext, error) {
	if _, ok := o.deps.RunnerFactory.(ContextPhaseRunnerFactory); !ok {
		return PhaseRuntimeContext{}, nil
	}
	gitDir, commonDir, err := ResolveWorktreeGitDirs(ctx, worktreePath)
	if err != nil {
		return PhaseRuntimeContext{}, fmt.Errorf("resolve worktree git directories: %w", err)
	}
	if status == "active" && !sameGitDir(commonDir, hostCommonDir) {
		return PhaseRuntimeContext{}, fmt.Errorf("worktree git common directory %q does not match host repository %q", commonDir, hostCommonDir)
	}
	var branchCollector *delegatedBranchCollector
	if status == "active" {
		branchCollector = newDelegatedBranchCollector()
	}
	runtime := PhaseRuntimeContext{
		SandboxWriteScope: sandbox.WriteScope{WorkTree: worktreePath, GitDir: gitDir, CommonDir: commonDir},
		SandboxStatus:     status,
		SandboxDetail:     detail,
		HostGitEnv:        append([]string(nil), hostGitEnv...),
		branchCollector:   branchCollector,
	}
	if branchCollector != nil {
		runtime.RecordWorktreeBranch = branchCollector.record
	}
	return runtime, nil
}

func (o *Orchestrator) emitSandboxStatus(status, detail string) {
	if status == "active" {
		if notice := o.deps.SandboxActiveNotice; notice != "" && o.deps.Events != nil {
			o.deps.Events.Emit(output.NewSandboxStatusEvent(status, notice))
		}
		return
	}
	if status != "bypassed" && status != "unavailable" {
		return
	}
	var message string
	if status == "bypassed" && detail == config.SandboxDisabledByCLISet {
		message = "sandbox bypassed by --set sandbox.enabled=false. Bash and subprocess tools run unsandboxed."
	} else {
		message = "sandbox " + status
		if detail != "" {
			message += ": " + detail
		}
	}
	if o.deps.Events != nil {
		o.deps.Events.Emit(output.NewSandboxStatusEvent(status, message))
	}
}

// reportFailureIfNeeded generates a failure report if Run is returning with
// a non-nil error on a manifest that has already been assigned a RunID.
func (o *Orchestrator) reportFailureIfNeeded(ctx context.Context, manifest *Manifest, err error) {
	if err != nil && manifest.RunID != "" {
		// Best-effort: tryFailureReport surfaces its own errors as indicators
		// and must not replace the run error.
		o.tryFailureReport(ctx, o.manifestStore(), manifest)
	}
}

func (o *Orchestrator) manifestStore() *ManifestStore {
	if o.deps.ManifestStore != nil {
		return o.deps.ManifestStore
	}
	return NewManifestStore(o.deps.Identity.ManifestPath(o.deps.ProjectRoot))
}
