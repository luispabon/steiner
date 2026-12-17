package interactive

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/luispabon/steiner/internal/agent"
	"github.com/luispabon/steiner/internal/config"
	"github.com/luispabon/steiner/internal/evt"
	"github.com/luispabon/steiner/internal/output"
	"github.com/luispabon/steiner/internal/prompt"
	"github.com/luispabon/steiner/internal/provider"
)

// Session is an interactive-mode session that owns conversation state,
// run lifecycle, approvals, model switches, execution mode, compaction, enabled skills,
// and the core event bus composition.
type Session struct {
	mu sync.RWMutex
	// driverAdmissions counts actions that selected the live driver and are
	// still in the driver call. Session replacement refuses while one is active,
	// so a selected driver cannot receive an action after replacement.
	driverAdmissions int
	// submitSelectionHook is a test seam for the gap between driver selection and
	// admission. It is nil in production.
	submitSelectionHook func()
	// submitAdmissionHook is a test seam for the interval after Submit admits a
	// prompt and before its admission is released. It is nil in production.
	submitAdmissionHook func()
	// manualAdmissionHook is a test seam between manual compaction admission
	// and enqueue. It is nil in production.
	manualAdmissionHook func()
	deps                Dependencies
	events              evt.EventSink
	displaySink         *evt.ForwardSink
	runController       *ActiveRunController
	delegateCanceller   DelegateCanceller
	skills              *Skills
	snapshots           *SnapshotStore
	approvalCoordinator *ApprovalCoordinator
	handoffCoordinator  *WorkflowHandoffCoordinator
	// conversation and lineage mirror the driver's state as of its last save.
	// The driver is the only writer of the conversation during a session.
	conversation []agent.Message
	lineage      agent.ConversationLineage
	// retiredImageRecoveries maps a session identity to the image recovery
	// record IDs that identity has already resubmitted as a prompt. A run
	// reseeds its records from the driver's lineage, so the IDs are stripped
	// from every lineage the session adopts or saves. Scoping by identity keeps
	// a loaded fork that carries the same record IDs from being stripped by the
	// retirement of the session it came from. A steer never adds an ID here: it
	// may be taken back.
	retiredImageRecoveries map[string]map[string]struct{}
	// ledger mirrors the supervisor's outstanding sub-agents as of the driver's
	// last save; it is persisted with the session so a restart can report them lost.
	ledger []agent.SubAgentLedgerEntry
	// subAgentOutputs mirrors the supervisor's recorded sub-agent outputs as of
	// the driver's last save or a swap snapshot; the next driver seeds from it
	// and it is persisted with the session.
	subAgentOutputs  *agent.SubAgentOutputLedger
	delegationGroups *agent.DelegationGroupLedger
	// delegation is the live delegation epoch. Each driver handle captures the
	// epoch it was built with, and an accepted clear installs a fresh one for
	// the replacement driver; every other replacement keeps the current epoch.
	delegation *DelegationRuntime
	driver     *driverHandle
	// driverEpoch is the last epoch handed to a driver handle and liveEpoch is
	// the epoch of the handle in driver. State events carry the epoch of the
	// driver that produced them, so a consumer can drop one from a driver the
	// session has replaced.
	driverEpoch    uint64
	liveEpoch      atomic.Uint64
	sessionID      string
	promptCacheKey string
	// threadID is the conversation thread the session belongs to. Clear and
	// rotation change the session ID but keep this, so every record of one
	// thread shares it.
	threadID string
	// projectRoot is the session's canonical runtime project directory: the
	// absolute, symlink-resolved work directory it was created with. It anchors
	// runtime callers such as oneshot and is never retargeted by a session load.
	projectRoot string
	// threadProjectRoot is the project root stored for the session's thread
	// metadata. It starts equal to projectRoot and a load restores the stored
	// value, so saves, rotations and clears keep the thread in its original
	// project listing without moving the runtime directory.
	threadProjectRoot string
	sessionTitle      string
	sessionGroup      string
	// startupModel and startupModelSource record the model selection made
	// before any resume restore, so a saved model that cannot be used falls
	// back to the actual startup choice rather than a later model switch.
	startupModel       string
	startupModelSource string
	// lastMainRequest mirrors the driver's last main request as of its last
	// save. It is persisted with the session so a resumed session keeps its
	// prompt-cache age.
	lastMainRequest agent.LastMainRequest
	// historyCompacted records that a manual compaction applied since the last
	// normal run. The next driver run consumes it and seeds its RunRequest.
	historyCompacted   bool
	reasoningOverrides map[string]provider.ReasoningOverride
	mode               config.ExecutionMode
	modeListener       func(config.ExecutionMode)
	orchestrationLevel config.OrchestrationLevel
	now                func() time.Time
	sessionDate        prompt.SessionDate
	done               chan struct{}
	runs               runGroup
	// phase is the oneshot phase control in effect; see SetActivePhaseControl.
	phase *phaseHandle
	// background is cancelled by CancelBackground, at quit.
	background       context.Context
	cancelBackground context.CancelFunc
	exitOnce         sync.Once
}

func newEmptyDelegationGroupLedger() *agent.DelegationGroupLedger {
	ledger := new(agent.DelegationGroupLedger)
	ledger.Version = agent.DelegationGroupLedgerVersion
	return ledger
}

// NewSession creates a new interactive Session with the given dependencies.
// It composes the session-level event bus: TUI event forwarding, API
// request snapshot capture, and any caller-provided base events. It generates
// a unique session ID via crypto/rand.
func NewSession(deps Dependencies) (*Session, error) {
	sessionID, err := generateSessionID()
	if err != nil {
		return nil, fmt.Errorf("new session: %w", err)
	}
	threadID := strings.TrimSpace(deps.ThreadID)
	if threadID == "" {
		threadID = sessionID
	}

	displaySink := evt.NewForwardSink()
	snaps := &SnapshotStore{}

	events := output.NewMultiSink(
		deps.BaseEvents,
		displaySink,
		&snapshotSink{store: snaps},
	)

	mode := deps.Config.Modes.Default
	orchestrationLevel := deps.Config.SubAgent.OrchestrationLevel
	if !orchestrationLevel.Valid() {
		orchestrationLevel = config.OrchestrationLevelStandard
	}
	now := time.Now
	background, cancelBackground := context.WithCancel(context.Background())
	projectRoot := canonicalProjectRoot(deps.WorkDir)
	startupModel := strings.TrimSpace(deps.StartupModel)
	if startupModel == "" {
		startupModel = effectiveModelRef(deps.Config)
	}
	startupModelSource := strings.TrimSpace(deps.StartupModelSource)
	if startupModelSource == "" {
		startupModelSource = ModelSourceProfile
	}
	sess := &Session{
		background:          background,
		cancelBackground:    cancelBackground,
		deps:                deps,
		events:              events,
		displaySink:         displaySink,
		runController:       NewActiveRunController(),
		delegateCanceller:   deps.DelegateCanceller,
		skills:              NewSkills(deps.SkillNames),
		snapshots:           snaps,
		approvalCoordinator: &ApprovalCoordinator{},
		handoffCoordinator:  &WorkflowHandoffCoordinator{},
		sessionID:           sessionID,
		promptCacheKey:      sessionID,
		threadID:            threadID,
		projectRoot:         projectRoot,
		threadProjectRoot:   projectRoot,
		lineage:             agent.ConversationLineage{},
		delegationGroups:    newEmptyDelegationGroupLedger(),
		delegation:          deps.Delegation,
		startupModel:        startupModel,
		startupModelSource:  startupModelSource,
		reasoningOverrides:  make(map[string]provider.ReasoningOverride),
		mode:                mode,
		orchestrationLevel:  orchestrationLevel,
		now:                 now,
		sessionDate:         prompt.NewSessionDate(now()),
		done:                make(chan struct{}),
	}
	sess.driver = sess.newDriverLocked(nil, agent.ConversationLineage{})
	sess.bindImageStore(sessionID, 1)
	return sess, nil
}

// canonicalProjectRoot resolves workDir to an absolute, symlink-resolved path
// so every record of one project stores the same root. An empty workDir stays
// empty, a failed Abs keeps workDir, and a failed EvalSymlinks keeps the
// absolute form.
func canonicalProjectRoot(workDir string) string {
	if strings.TrimSpace(workDir) == "" {
		return ""
	}
	absolute, err := filepath.Abs(workDir)
	if err != nil {
		return workDir
	}
	resolved, err := filepath.EvalSymlinks(absolute)
	if err != nil {
		return absolute
	}
	return resolved
}

// SetConversation replaces the current conversation with a defensive copy. The
// lineage is left as it is. It does nothing while a prompt is admitted or
// sub-agents are pending.
func (s *Session) SetConversation(conversation []agent.Message) {
	s.mu.Lock()
	if s.replacementGuardLocked("set conversation") != nil {
		s.mu.Unlock()
		return
	}
	old := s.swapDriverLocked(func() { s.conversation = cloneMessages(conversation) })
	s.mu.Unlock()
	s.retireDriver(old)
}

// resetConversationLocked clears the conversation, its lineage, the recorded
// sub-agent outputs, the carried last main request, and the retained request
// context snapshots together so they cannot drift. The caller must hold s.mu.
func (s *Session) resetConversationLocked() {
	s.conversation = nil
	s.lineage = agent.ConversationLineage{}
	s.delegationGroups = newEmptyDelegationGroupLedger()
	s.subAgentOutputs = nil
	s.lastMainRequest = agent.LastMainRequest{}
	s.snapshots.Clear()
}

// errRunInProgress is returned when a state-mutating action is dispatched
// while a prompt or compaction run is active.
var errRunInProgress = errors.New("cannot change the session while a run is in progress")

// runActive reports whether a prompt run or manual compaction is in flight.
func (s *Session) runActive() bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.runActiveLocked()
}

// runActiveLocked is runActive for callers that hold s.mu. It also covers a
// prompt the driver has queued but not yet started.
func (s *Session) runActiveLocked() bool {
	return s.driverBusyLocked()
}

// SetRunner replaces the session's run executor. This allows the CLI adapter
// to create the session without a runner, build the interactive registry using
// the session's display sink, and then wire the runner in with the correct
// registry and approver. It takes the session lock so the swap cannot race an
// in-flight run that is reading the executor.
func (s *Session) SetRunner(runner runExecutor) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.deps.Runner = runner
}

// currentRunner returns the session's configured run executor under the session
// lock, so callers can invoke it after releasing the lock without racing
// SetRunner.
func (s *Session) currentRunner() runExecutor {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.deps.Runner
}

// takeHistoryCompacted reports and clears the accepted-compaction signal a
// manual compaction left for the next run.
func (s *Session) takeHistoryCompacted() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	compacted := s.historyCompacted
	s.historyCompacted = false
	return compacted
}

// SetMode updates the execution mode. If m is the same as the current mode,
// this is a no-op. Otherwise, it stores m, emits a mode-changed event, and
// notifies the mode listener if one is set. The event and the listener run
// after the session lock is released, so either may re-enter the session.
func (s *Session) SetMode(m config.ExecutionMode) {
	s.mu.Lock()
	if m == s.mode {
		s.mu.Unlock()
		return
	}
	s.mode = m
	listener := s.modeListener
	s.mu.Unlock()

	s.events.Emit(evt.NewModeChangedEvent(string(m)))
	if listener != nil {
		listener(m)
	}
}

// SetModeListener registers a callback invoked after a mode change, outside of
// the no-op path. It replaces any previously registered listener. Safe to call
// with a nil listener.
func (s *Session) SetModeListener(listener func(config.ExecutionMode)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.modeListener = listener
}

// SetOrchestrationLevel updates the orchestration level. It returns an error
// if l is not a valid level. If l is the same as the current level, this is a
// no-op. Otherwise, it stores l and emits an orchestration-level-changed
// event.
func (s *Session) SetOrchestrationLevel(l config.OrchestrationLevel) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !l.Valid() {
		return fmt.Errorf("set orchestration level: invalid level %q", l)
	}
	if l == s.orchestrationLevel {
		return nil
	}
	s.orchestrationLevel = l
	s.events.Emit(evt.NewOrchestrationLevelChangedEvent(string(l)))
	return nil
}

// runGroup tracks in-flight session goroutines (history writes, retiring drivers). It wraps sync.WaitGroup
// with an atomic active count so callers can tell synchronously whether any
// run is in flight, which WaitGroup.Wait cannot answer without blocking.
type runGroup struct {
	wg     sync.WaitGroup
	active atomic.Int64
}

func (g *runGroup) Add(n int) {
	g.active.Add(int64(n))
	g.wg.Add(n)
}

func (g *runGroup) Done() {
	// Decrement the active count before releasing the WaitGroup waiter, so
	// idle() can never observe a completed wait with a stale active count.
	g.active.Add(-1)
	g.wg.Done()
}

func (g *runGroup) Wait() { g.wg.Wait() }

// idle reports whether no run goroutine is in flight.
func (g *runGroup) idle() bool { return g.active.Load() == 0 }

// WaitRuns waits for the session's tracked goroutines and for its conversation
// driver to stop working (running, compacting, saving), or for the context to
// be done. Sub-agents still running and steers left queued by an interrupt do
// not hold it. Work that has already
// finished wins over an already-cancelled context: it reports completion
// synchronously rather than racing a waiter goroutine against ctx.Done().
func (s *Session) WaitRuns(ctx context.Context) bool {
	if !s.runs.idle() {
		done := make(chan struct{})
		go func() {
			s.runs.Wait()
			close(done)
		}()
		select {
		case <-done:
		case <-ctx.Done():
			return false
		}
	}
	return s.currentDriver().WaitIdle(ctx) == nil
}

// modeNotice returns the mode notice string for injection into user messages.
// The notice is sticky: it is returned on every call in both plan and build
// mode, so the driver prepends it to every sequence it starts. Returns empty
// string for any mode ModeNotice does not cover.
func (s *Session) modeNotice() string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if notice := prompt.ModeNotice(s.mode); notice != "" {
		return notice + "\n\n"
	}
	return ""
}

func cloneStringMap(src map[string]string) map[string]string {
	if src == nil {
		return nil
	}
	clone := make(map[string]string, len(src))
	for key, value := range src {
		clone[key] = value
	}
	return clone
}

func usagePercent(promptTokens, contextWindow int) float64 {
	if promptTokens <= 0 || contextWindow <= 0 {
		return 0
	}
	return float64(promptTokens) / float64(contextWindow) * 100
}

func sessionLoadedStatus(contextWindow int) string {
	if contextWindow <= 0 {
		return "unknown_context"
	}
	return "ok"
}
