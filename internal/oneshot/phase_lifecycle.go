package oneshot

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/luispabon/steiner/internal/agent"
	"github.com/luispabon/steiner/internal/config"
)

// runPhaseParams bundles the arguments to runPhase. worktreePath/planningPath
// and phase/previousPhase are adjacent same-typed values, so a struct with
// named fields avoids transposition mistakes at call sites.
type runPhaseParams struct {
	InterruptCtx  context.Context
	Store         *ManifestStore
	Manifest      *Manifest
	Lock          *RunLock
	WorktreePath  string
	PlanningPath  string
	Phase         Phase
	PreviousPhase Phase
	Runtime       PhaseRuntimeContext
}

type phaseFailureOptions struct {
	IndicatorState       string
	IndicatorMessage     string
	ModelAlias           string
	SessionID            string
	Transition           bool
	IndicatorBeforeWrite bool
	// SkipManifestWrite leaves run.json untouched, for when the run lock was
	// lost and the manifest belongs to another process.
	SkipManifestWrite bool
}

func (o *Orchestrator) finalizePhaseFailure(p runPhaseParams, cancel context.CancelFunc, failure error, opts phaseFailureOptions) error {
	if cancel != nil {
		cancel()
	}
	p.Manifest.PhaseStatuses[p.Phase] = PhaseStatusFailed
	if opts.IndicatorBeforeWrite {
		emitPhaseIndicator(o.deps.Events, p.Manifest.RunID, p.Phase, opts.IndicatorState, opts.IndicatorMessage)
	}
	// After a lost lock run.json belongs to whichever process reclaimed it,
	// so emit the events but leave the manifest alone.
	if !opts.SkipManifestWrite && !errors.Is(failure, errLockLost) {
		if err := p.Store.Write(*p.Manifest); err != nil {
			return err
		}
	}
	if !opts.IndicatorBeforeWrite {
		emitPhaseIndicator(o.deps.Events, p.Manifest.RunID, p.Phase, opts.IndicatorState, opts.IndicatorMessage)
	}
	if opts.Transition {
		emitPhaseTransition(o.deps.Events, p.Manifest.RunID, p.Phase, p.Phase, phaseTransitionFailed, opts.ModelAlias, opts.SessionID)
	}
	return failure
}

// runPhase executes a single phase: starting events, runner construction, execution, session
// persistence, boundary checking, and success bookkeeping. It mutates manifest and writes it via
// store at each state transition, and heartbeats lock at phase start and on successful completion.
func (o *Orchestrator) runPhase(p runPhaseParams) error {
	modelAlias := phaseModelAlias(o.deps.Config, p.Phase)
	advisorCfg := phaseAdvisorConfig(o.deps.Config, p.Phase)
	emitPhaseTransition(o.deps.Events, p.Manifest.RunID, p.PreviousPhase, p.Phase, phaseTransitionStarting, modelAlias, "")
	emitPhaseIndicator(o.deps.Events, p.Manifest.RunID, p.Phase, phaseIndicatorStarting, "phase starting")

	if err := p.Lock.Heartbeat(); err != nil {
		return o.finalizePhaseFailure(p, nil, err, phaseFailureOptions{
			IndicatorState:   phaseIndicatorCancelled,
			IndicatorMessage: err.Error(),
			ModelAlias:       modelAlias,
			Transition:       true,
		})
	}
	p.Manifest.CurrentPhase = p.Phase
	p.Manifest.PhaseStatuses[p.Phase] = PhaseStatusRunning
	if err := p.Store.Write(*p.Manifest); err != nil {
		p.Manifest.PhaseStatuses[p.Phase] = PhaseStatusFailed
		return err
	}

	phaseCtx, cancel := context.WithCancel(p.InterruptCtx)
	runner, err := o.newPhaseRunner(phaseCtx, p, modelAlias, advisorCfg)
	if err != nil {
		return o.finalizePhaseFailure(p, cancel, err, phaseFailureOptions{
			IndicatorState:       phaseIndicatorBoundary,
			IndicatorMessage:     err.Error(),
			IndicatorBeforeWrite: true,
		})
	}

	// The session exists and is linked in the manifest before the phase runs,
	// so a crash or failed phase leaves its partial conversation inspectable.
	phaseSession, err := o.startPhaseSession(p, modelAlias, cancel)
	if err != nil {
		// The phase never ran, so release the runtime the runner owns.
		if closeErr := runner.Close(); closeErr != nil {
			return errors.Join(err, closeErr)
		}
		return err
	}
	sessionID := phaseSession.id()

	conversation := phaseConversation(o.deps.Identity, o.deps.Task, p.Phase, p.WorktreePath, p.PlanningPath)
	stopHeartbeat := o.startPhaseHeartbeat(p.Lock, cancel)
	result, runErr := runner.RunPhase(phaseCtx, PhaseRunInput{
		Conversation:    conversation,
		Session:         PhaseSession{ID: sessionID, Save: phaseSession.save},
		RegisterControl: o.deps.RegisterControl,
	})
	hbErr := stopHeartbeat()
	if hbErr != nil {
		// The heartbeat cancelled phaseCtx, so runErr is usually a context
		// error; report the root cause instead.
		runErr = hbErr
	}

	if saveErr := phaseSession.saveResult(result); saveErr != nil {
		return o.finalizePhaseFailure(p, cancel, saveErr, phaseFailureOptions{
			IndicatorState:    phaseIndicatorBoundary,
			IndicatorMessage:  saveErr.Error(),
			SkipManifestWrite: errors.Is(hbErr, errLockLost),
		})
	}

	if runErr != nil {
		return o.finalizePhaseFailure(p, cancel, runErr, phaseFailureOptions{
			IndicatorState:   phaseIndicatorCancelled,
			IndicatorMessage: runErr.Error(),
			ModelAlias:       modelAlias,
			SessionID:        sessionID,
			Transition:       true,
		})
	}

	requiredArtifacts := requiredArtifactsForPhase(p.Phase, p.PlanningPath)
	if err := CheckBoundary(phaseCtx, p.Phase, p.WorktreePath, requiredArtifacts); err != nil {
		return o.finalizePhaseFailure(p, cancel, err, phaseFailureOptions{
			IndicatorState:   phaseIndicatorBoundary,
			IndicatorMessage: err.Error(),
			ModelAlias:       modelAlias,
			SessionID:        sessionID,
			Transition:       true,
		})
	}

	return o.completePhase(p, cancel, modelAlias, sessionID)
}

// newPhaseRunner builds the runner for one phase. A phase has no user to
// answer an approval prompt, so it runs without an approval responder. The
// executor treats a nil responder as a denial: a path outside the project root
// fails with a policy error instead of being approved, and a sandbox denial is
// returned without an unsandboxed retry. In-root mutate calls need no
// approval, so they still succeed.
func (o *Orchestrator) newPhaseRunner(ctx context.Context, p runPhaseParams, modelAlias string, advisorCfg config.AdvisorConfig) (PhaseRunner, error) {
	if factory, ok := o.deps.RunnerFactory.(ContextPhaseRunnerFactory); ok {
		return factory.NewPhaseRunnerWithContext(ctx, p.Runtime, p.Phase, modelAlias, nil, advisorCfg)
	}
	return o.deps.RunnerFactory.NewPhaseRunner(ctx, p.Phase, modelAlias, nil, advisorCfg)
}

// startPhaseSession creates the phase session and links its ID in the manifest
// before the phase runs, so a crash or failed phase leaves its partial
// conversation inspectable.
func (o *Orchestrator) startPhaseSession(p runPhaseParams, modelAlias string, cancel context.CancelFunc) (*phaseSession, error) {
	phaseSession, err := o.newPhaseSession(p.Phase, modelAlias)
	if err != nil {
		return nil, o.finalizePhaseFailure(p, cancel, err, phaseFailureOptions{
			IndicatorState:   phaseIndicatorBoundary,
			IndicatorMessage: err.Error(),
		})
	}
	p.Manifest.PhaseSessionIDs[p.Phase] = phaseSession.id()
	if err := p.Store.Write(*p.Manifest); err != nil {
		return nil, o.finalizePhaseFailure(p, cancel, err, phaseFailureOptions{
			IndicatorState:    phaseIndicatorBoundary,
			IndicatorMessage:  err.Error(),
			SkipManifestWrite: true,
		})
	}
	return phaseSession, nil
}

// completePhase records a finished phase: heartbeat, done status, delegated
// branch cleanup, and completion events.
func (o *Orchestrator) completePhase(p runPhaseParams, cancel context.CancelFunc, modelAlias, sessionID string) error {
	cancel()
	// Heartbeat again here (in addition to phase start) so the lock stays fresh
	// across the gap between finishing this phase and starting the next one.
	if err := p.Lock.Heartbeat(); err != nil {
		return o.finalizePhaseFailure(p, nil, err, phaseFailureOptions{
			IndicatorState:   phaseIndicatorCancelled,
			IndicatorMessage: err.Error(),
			ModelAlias:       modelAlias,
			SessionID:        sessionID,
			Transition:       true,
		})
	}
	p.Manifest.PhaseStatuses[p.Phase] = PhaseStatusDone
	p.Manifest.CurrentPhase = p.Phase
	if err := p.Store.Write(*p.Manifest); err != nil {
		// Not routed through finalizePhaseFailure, which would retry the write
		// that just failed. The persisted status stays Running, so resume works.
		p.Manifest.PhaseStatuses[p.Phase] = PhaseStatusFailed
		emitPhaseIndicator(o.deps.Events, p.Manifest.RunID, p.Phase, phaseIndicatorCancelled, err.Error())
		emitPhaseTransition(o.deps.Events, p.Manifest.RunID, p.Phase, p.Phase, phaseTransitionFailed, modelAlias, sessionID)
		return err
	}
	if p.Runtime.SandboxStatus == "active" && p.Runtime.RecordWorktreeBranch != nil && p.Runtime.branchCollector != nil {
		o.cleanupMergedDelegatedBranches(WithHostGitEnv(context.WithoutCancel(p.InterruptCtx), p.Runtime.HostGitEnv), p.Runtime.branchCollector, o.deps.ProjectRoot, p.Manifest.Branch)
	}
	emitPhaseIndicator(o.deps.Events, p.Manifest.RunID, p.Phase, phaseIndicatorCompleted, "phase complete")
	emitPhaseTransition(o.deps.Events, p.Manifest.RunID, p.Phase, p.Phase, phaseTransitionCompleted, modelAlias, sessionID)
	return nil
}

// startPhaseHeartbeat refreshes lock every heartbeat interval until the
// returned stop function is called. stop halts the goroutine, waits for it to
// exit and returns the first heartbeat error. On a heartbeat failure (including
// errLockLost) the goroutine calls cancel so the running phase aborts.
func (o *Orchestrator) startPhaseHeartbeat(lock *RunLock, cancel context.CancelFunc) func() error {
	interval := o.heartbeatInterval
	if interval <= 0 {
		interval = defaultLockStaleAfter / 3
	}
	done := make(chan struct{})
	exited := make(chan struct{})
	var hbErr error
	go func() {
		defer close(exited)
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-done:
				return
			case <-ticker.C:
				if err := lock.Heartbeat(); err != nil {
					hbErr = err
					cancel()
					return
				}
			}
		}
	}()
	return func() error {
		close(done)
		<-exited
		return hbErr
	}
}

func phaseConversation(identity RunIdentity, task string, phase Phase, worktreePath, planningPath string) []agent.Message {
	lines := phaseSeedConversation(identity, task, string(phase), worktreePath, planningPath)
	message := strings.Join(lines, "\n")
	return []agent.Message{
		{
			Role:    agent.MessageRoleUser,
			Content: message,
		},
	}
}

func cloneAgentMessages(messages []agent.Message) []agent.Message {
	if len(messages) == 0 {
		return nil
	}
	out := make([]agent.Message, len(messages))
	copy(out, messages)
	return out
}
