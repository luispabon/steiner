package delegation

import (
	"context"
	"crypto/rand"
	"errors"
	"sync"
	"time"

	"github.com/luispabon/steiner/internal/agent"
	"github.com/luispabon/steiner/internal/evt"
	"github.com/luispabon/steiner/internal/tool"
)

// ErrSupervisorClosed indicates that the supervisor has been shut down.
var ErrSupervisorClosed = errors.New("supervisor is closed")

// SupervisorOptions configures a new Supervisor.
type SupervisorOptions struct {
	MaxParallel int // >=1, already validated
	Controller  *ActiveController
	JoinTimeout time.Duration // 10s when zero
}

// ChildJob is one child to run. Execute performs ALL child work and finalisation
// (session save, worktree handling, trace, Delegation* events) and returns the final
// tool result. The supervisor never finalises on a job's behalf.
//
// The completion record posted for an async job is derived from the final
// tool.ExecutionResult: a delegation Result supplies status and usage, and its
// provider projection supplies the body. A returned error becomes a failed (or,
// after a recorded cancel, cancelled) completion.
type ChildJob struct {
	AgentID      string
	Objective    string
	AgentType    AgentType
	ParentCallID string
	// BatchID is the tool batch that issued the call; with ParentCallID it
	// identifies the delegation occurrence. Enqueue sets it from the handler context.
	BatchID string
	// Group is the optional sub_agent label used for turn-scoped group release.
	Group string
	// GroupScope identifies the runtime conversation that owns group names.
	GroupScope string
	// Message is the exact follow_up message that starts this run; empty for an
	// initial delegation. It reaches the record only when the run starts.
	Message string
	// ContextFrom lists the agent IDs this call referenced through context_from.
	ContextFrom []string
	// StartRun allocates this run's sequence from the child session store when
	// the supervisor dequeues the job for execution. Nil, or ok=false, means no
	// stored session exists yet, so the run continues its record's own history.
	StartRun func() (seq uint64, ok bool)
	// Events is the sink for this job's Accepted and Queued events; it is the
	// same sink the handler uses for Started, Complete and Failed. A nil sink
	// suppresses both.
	Events evt.EventSink
	// ObjectivePreview is the short task preview carried on the completion.
	ObjectivePreview string
	Worktree         CodeWorktree
	// Borrowed names another agent's worktree this job uses instead of owning
	// one; the enqueue lease keys on its source agent ID.
	Borrowed *BorrowedWorktree
	// Prepare, when set, runs on the child goroutine at dequeue time, before the
	// job is registered as active. The worktree it returns replaces Worktree. A
	// failure yields the job's final result without calling Execute.
	Prepare                func(childCtx context.Context) (CodeWorktree, error)
	Execute                func(childCtx context.Context) (tool.ExecutionResult, error)
	OnCancelledBeforeStart func() tool.ExecutionResult
	// OnExecuteSkipped, when set, runs when Prepare succeeded but the
	// supervisor cannot start Execute (for example the worktree vanished or is
	// being removed). It releases resources Prepare opened, such as the
	// tool-call trace writer, before the job result is delivered.
	OnExecuteSkipped func()
}

type jobPhase uint8

// Phases advance monotonically, except that Queued may jump to Cancelling.
// Accepting precedes publication of the Accepted event, which happens outside
// the lock: a job in that window is in the queue but cannot start.
const (
	phaseAccepting jobPhase = iota
	phaseQueued
	phaseRunning
	// phaseCancelling is a job cancelled before start whose finalizer has not
	// completed yet.
	phaseCancelling
	phaseDone
)

// finishing reports whether the job will never run again.
func (p jobPhase) finishing() bool { return p >= phaseCancelling }

// holdsWorktreeLease reports whether a job at this phase still holds the
// worktree identity it owns or borrows. The lease is derived from the phase,
// never refcounted: a job holds until it reaches phaseDone, whether or not its
// result has been delivered.
func (p jobPhase) holdsWorktreeLease() bool { return p != phaseDone }

// completionRoute tracks where a job's completion is on its way to the sink.
type completionRoute uint8

const (
	routeNone completionRoute = iota
	// routeHeld means a group is holding the completion until it releases.
	routeHeld
	routePosted
)

// jobState is guarded by Supervisor.mu. result and err are written once, before
// done is closed, and read only after <-done.
type jobState struct {
	job      ChildJob
	childCtx context.Context
	cancel   context.CancelFunc
	phase    jobPhase
	cause    CancelCause
	// delivered means the waiter's result was published; acked means the parent
	// consumed the completion, which ends pending tracking.
	delivered   bool
	acked       bool
	blocking    bool
	registered  bool
	publication chan struct{}
	settled     chan struct{}
	wasQueued   bool
	startErr    error
	order       uint64
	worktree    CodeWorktree
	startedAt   time.Time
	group       *jobGroup
	completion  *agent.SubAgentCompletion
	finalOutput string
	// releaseWorktreeUse drops this job's shared worktree-use lock; nil until
	// the job holds one. Guarded by Supervisor.mu.
	releaseWorktreeUse func()
	// outputRun is the run generation of this job's output record; zero when
	// the job recorded none. runSeq is the child session's run sequence, set
	// when the job starts.
	outputRun uint64
	runSeq    uint64
	route     completionRoute
	done      chan struct{}
	exited    chan struct{}
	result    tool.ExecutionResult
	err       error
}

// Supervisor owns detached sub-agent lifecycles for one runtime.
type Supervisor struct {
	mu          sync.Mutex
	maxParallel int
	controller  *ActiveController
	joinTimeout time.Duration
	sink        agent.CompletionSink

	closing  bool
	closed   bool
	shutdown sync.Once
	report   ShutdownReport

	running   int
	queue     []*jobState
	jobs      map[string]*jobState
	protected map[string]struct{}

	seq      uint64
	enqSeq   uint64
	groupSeq uint64
	groups   map[groupKey]*jobGroup
	scopeSeq uint64
	scopes   map[string]*delegationGroupScope

	// outputRunSeq stamps accepted output records with run generations.
	outputRunSeq uint64
	// origin identifies this supervisor process in output records.
	origin string

	// agentSeq is the last child ID sequence this supervisor minted or seeded.
	// It is receiver-local, so a replacement runtime starts its own epoch
	// instead of continuing a process-wide counter.
	agentSeq uint64
	// traces owns this runtime epoch's tool-call trace writers, keyed by agent
	// ID; see toolCallTraceStore.
	traces *toolCallTraceStore
}

// NewSupervisor returns an initialized Supervisor.
func NewSupervisor(opts SupervisorOptions) *Supervisor {
	timeout := opts.JoinTimeout
	if timeout == 0 {
		timeout = 10 * time.Second
	}
	controller := opts.Controller
	if controller == nil {
		controller = NewActiveController()
	}
	s := &Supervisor{
		maxParallel: opts.MaxParallel,
		controller:  controller,
		joinTimeout: timeout,
		jobs:        make(map[string]*jobState),
		protected:   make(map[string]struct{}),
		groups:      make(map[groupKey]*jobGroup),
		scopes:      make(map[string]*delegationGroupScope),
		origin:      rand.Text(),
	}
	// This epoch's origin also names its trace directory, so a replacement
	// runtime writing the same child ID in the same session keeps its own file.
	s.traces = newToolCallTraceStore(s.origin)
	return s
}

// traceStore returns the receiver's trace store, or nil when there is no
// supervisor to own one.
func (s *Supervisor) traceStore() *toolCallTraceStore {
	if s == nil {
		return nil
	}
	return s.traces
}

// SpawnAndWait enqueues a job and waits for its result. If handlerCtx is
// cancelled it cancels the child with CancelCauseUser and keeps waiting for the
// final result, preserving blocking-cancel semantics. The caller consumes the
// result directly, so nothing is posted to the completion sink and the job is
// no longer pending on return.
func (s *Supervisor) SpawnAndWait(handlerCtx context.Context, job ChildJob) (tool.ExecutionResult, error) {
	state, err := s.enqueue(handlerCtx, job, true)
	if err != nil {
		return tool.ExecutionResult{}, tool.WithDelegationAdmission(err, admissionFor(handlerCtx, job, tool.DelegationAdmissionRejected))
	}

	cancelled := handlerCtx.Done()
	for {
		select {
		case <-state.done:
			s.mu.Lock()
			result, err := s.settleBlockingLocked(state)
			s.mu.Unlock()
			return result, err
		case <-cancelled:
			cancelled = nil
			s.CancelAgent(job.AgentID, false, CancelCauseUser)
		}
	}
}

// settleBlockingLocked publishes a finished blocking job's output record,
// acknowledges it and prunes it. It must run with Supervisor.mu held and is the
// single tail shared by SpawnAndWait and the blocking record tests.
func (s *Supervisor) settleBlockingLocked(state *jobState) (tool.ExecutionResult, error) {
	s.publishDeliveredLocked(state)
	state.acked = true
	s.pruneLocked(state)
	result := state.result
	result.DelegationAdmission = admissionForState(state)
	return result, tool.WithDelegationAdmission(state.err, result.DelegationAdmission)
}

func admissionFor(ctx context.Context, job ChildJob, status string) *tool.DelegationAdmission {
	return &tool.DelegationAdmission{Status: status, BatchID: agent.ToolBatchIDFrom(ctx), Group: agent.NormalizeDelegationGroup(job.Group), AgentID: job.AgentID}
}

func admissionForState(state *jobState) *tool.DelegationAdmission {
	return &tool.DelegationAdmission{Status: tool.DelegationAdmissionAccepted, BatchID: state.job.BatchID, Group: state.job.Group, AgentID: state.job.AgentID}
}

// run is the single goroutine for a started job.
func (s *Supervisor) run(state *jobState) {
	defer close(state.exited)

	result, err := s.execute(state)

	s.mu.Lock()
	s.controller.MarkComplete(state.job.AgentID)
	s.controller.Unregister(state.job.AgentID)
	state.cancel()
	state.phase = phaseDone
	s.running--
	var posts postList
	if s.closed {
		// Shutdown settled this job while it was still running.
		result, err = tool.ExecutionResult{}, ErrSupervisorClosed
		s.completeLocked(state, result, nil)
		posts = s.routeShutdownCompletionLocked(state)
	} else {
		s.completeLocked(state, result, err)
		posts = s.routeLocked(state)
	}
	result.DelegationAdmission = admissionForState(state)
	deliverLocked(state, result, err)
	s.pruneLocked(state)
	s.startQueuedLocked()
	s.mu.Unlock()

	posts.deliver()
	close(state.settled)
}

// execute provisions the job's worktree at dequeue time when it has a Prepare
// hook, registers it as active, then runs it.
func (s *Supervisor) execute(state *jobState) (tool.ExecutionResult, error) {
	if state.startErr != nil {
		return tool.ExecutionResult{}, state.startErr
	}
	if state.job.Prepare != nil {
		worktree, err := state.job.Prepare(state.childCtx)
		if err != nil {
			return tool.ExecutionResult{}, err
		}
		s.mu.Lock()
		state.worktree = worktree
		err = s.controller.RegisterWithCancel(state.job.AgentID, state.cancel, state.job.AgentType, worktree)
		state.registered = err == nil
		s.mu.Unlock()
		if err != nil {
			s.notifyExecuteSkipped(state)
			return tool.ExecutionResult{}, err
		}
	}
	if err := s.holdWorktreeUse(state); err != nil {
		if s.jobCancelled(state) && state.job.OnCancelledBeforeStart != nil {
			// A job cancelled while waiting for its use lock never reached its
			// own cancel path; run it so discard cleanup and the cancelled
			// result match a cancel during Execute.
			return state.job.OnCancelledBeforeStart(), nil
		}
		s.notifyExecuteSkipped(state)
		return tool.ExecutionResult{}, err
	}
	defer s.releaseJobWorktreeUse(state)
	return state.job.Execute(state.childCtx)
}

// notifyExecuteSkipped runs the job's cleanup for a run that never reached
// Execute, synchronously before the result is delivered, so resources Prepare
// opened (such as the tool-call trace writer) are not left open.
func (s *Supervisor) notifyExecuteSkipped(state *jobState) {
	if state.job.OnExecuteSkipped != nil {
		state.job.OnExecuteSkipped()
	}
}

// jobCancelled reports whether cancellation was requested for state.
func (s *Supervisor) jobCancelled(state *jobState) bool {
	if state.childCtx.Err() != nil {
		return true
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return state.cause != CancelCauseNone
}

// finishCancelled completes a job that was cancelled while queued. The caller
// must already have removed it from the queue and moved it to phaseCancelling.
func (s *Supervisor) finishCancelled(state *jobState) {
	var result tool.ExecutionResult
	if state.job.OnCancelledBeforeStart != nil {
		result = state.job.OnCancelledBeforeStart()
	}

	s.mu.Lock()
	s.controller.MarkComplete(state.job.AgentID)
	s.controller.Unregister(state.job.AgentID)
	var posts postList
	s.recordCancelledBeforeStartLocked(state)
	s.completeLocked(state, result, nil)
	if s.closed {
		posts = s.routeShutdownCompletionLocked(state)
	} else {
		posts = s.routeLocked(state)
	}
	state.phase = phaseDone
	deliverLocked(state, result, nil)
	s.pruneLocked(state)
	s.mu.Unlock()

	posts.deliver()
	close(state.settled)
}

func deliverLocked(state *jobState, result tool.ExecutionResult, err error) {
	if state.delivered {
		return
	}
	state.delivered = true
	state.result = result
	state.err = err
	close(state.done)
}

// pruneLocked drops a job from the table once it is both acknowledged and
// finished. The identity check keeps a stale state from removing a newer job
// that reused the agent ID.
func (s *Supervisor) pruneLocked(state *jobState) {
	if state.acked && state.phase == phaseDone && s.jobs[state.job.AgentID] == state {
		delete(s.jobs, state.job.AgentID)
		s.maybeDeleteScopeLocked(state.job.GroupScope)
	}
}

// CancelAgent cancels a child by ID, recording the cause before cancelling.
func (s *Supervisor) CancelAgent(agentID string, discard bool, cause CancelCause) CancelOutcome {
	s.mu.Lock()
	state, ok := s.jobs[agentID]
	if !ok {
		s.mu.Unlock()
		return CancelNotActive
	}
	if state.phase.finishing() {
		s.mu.Unlock()
		return CancelAlreadyFinished
	}
	if state.cause == CancelCauseNone {
		state.cause = cause
	}

	if state.phase == phaseAccepting {
		// enqueue finishes the cancellation once Accepted is published.
		state.cancel()
		s.mu.Unlock()
		return CancelAccepted
	}
	if state.phase == phaseQueued {
		s.removeQueuedLocked(state)
		state.phase = phaseCancelling
		state.cancel()
		s.mu.Unlock()
		go s.finishCancelled(state)
		return CancelAccepted
	}

	if !state.registered {
		state.cancel()
		s.mu.Unlock()
		return CancelAccepted
	}

	outcome := s.controller.CancelAgentWithDiscard(agentID, discard)
	s.mu.Unlock()
	return outcome
}

// CancelAll cancels every running and queued child, recording cause first.
func (s *Supervisor) CancelAll(cause CancelCause) {
	s.mu.Lock()
	var cancelled []*jobState
	for _, state := range s.jobs {
		if state.phase.finishing() {
			continue
		}
		if state.cause == CancelCauseNone {
			state.cause = cause
		}
		if state.phase == phaseQueued {
			state.phase = phaseCancelling
			cancelled = append(cancelled, state)
		}
		state.cancel()
	}
	kept := s.queue[:0]
	for _, state := range s.queue {
		if state.phase == phaseAccepting {
			kept = append(kept, state)
		}
	}
	s.queue = kept
	s.mu.Unlock()

	for _, state := range cancelled {
		go s.finishCancelled(state)
	}
}

// Closed reports whether Shutdown has completed.
func (s *Supervisor) Closed() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.closed
}

// ProtectedWorktrees returns worktree paths of unjoined children and of
// borrowed worktrees live children still use, which must not be pruned.
func (s *Supervisor) ProtectedWorktrees() []string {
	return s.protectedWorktrees()
}
