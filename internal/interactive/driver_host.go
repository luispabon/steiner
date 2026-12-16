package interactive

import (
	"context"
	"fmt"
	"reflect"
	"slices"
	"sync/atomic"

	"github.com/luispabon/steiner/internal/agent"
	"github.com/luispabon/steiner/internal/output"
	"github.com/luispabon/steiner/internal/session"
)

// driverHandle ties one ConversationDriver to the session identity it serves.
type driverHandle struct {
	drv          *agent.ConversationDriver
	groupScope   string
	releaseScope func()
	// delegation is the delegation epoch this handle was built with. Its run
	// closure, group scope, output snapshot and completion sink all belong to
	// it, so a retired driver never touches the epoch that replaced it.
	delegation *DelegationRuntime
	// epoch is the session epoch this handle was created with. Every state
	// event the handle's sink forwards carries it.
	epoch uint64
	// retired is set under Session.mu when the session moves to another
	// conversation. From then on the driver saves under that identity and
	// leaves the live session state alone.
	retired *runSessionMeta
	// stale marks a handle a session swap has replaced. State events from a
	// stale driver are dropped so a settling retired driver cannot overwrite
	// the live driver's UI state.
	stale atomic.Bool
	// lastSaved is the last snapshot the driver saved, initially its seed. Only
	// the driver's loop goroutine touches it after construction.
	lastSaved *agent.DriverSnapshot
}

// driverEvents forwards a driver's events to the session, dropping conversation
// state events from a handle that has already been replaced.
func (s *Session) driverEvents(h *driverHandle) output.EventSink {
	return driverEventSink{sink: s.events, h: h}
}

type driverEventSink struct {
	sink output.EventSink
	h    *driverHandle
}

// Emit implements output.EventSink. State events are stamped with the handle's
// session epoch so a consumer can drop one that reaches it after a later driver
// replaced this one. The stale check is intentionally lock-free: holding a lock
// across the sink call would invert against a sink that re-enters the session
// and swaps a driver. An event can therefore pass the check before the handle
// is marked stale and still reach the sink afterwards; its epoch is what marks
// it stale there. Non-state events from retired drivers still pass, preserving
// their save warnings.
func (s driverEventSink) Emit(event output.Event) {
	if s.h != nil {
		if payload, ok := event.Payload.(output.ConversationStateEvent); ok {
			if s.h.stale.Load() {
				return
			}
			payload.Epoch = s.h.epoch
			event.Payload = payload
		}
	}
	s.sink.Emit(event)
}

// delegationEpochHooks are the supervisor operations one driver binds. They
// resolve to the driver's epoch supervisor when the composition supplies one;
// otherwise they keep the individual dependency hooks.
type delegationEpochHooks struct {
	background          agent.BackgroundAgents
	openGroupScope      func(agent.DelegationGroupLedger) (string, func())
	snapshotGroupLedger func(string) agent.DelegationGroupLedger
	seedSubAgentOutputs func(string, agent.SubAgentOutputLedger)
	snapshotOutputs     func(string) (agent.SubAgentOutputLedger, bool)
	setCompletionSink   func(agent.CompletionSink)
}

// epochHooks resolves the supervisor operations for one delegation epoch.
func (s *Session) epochHooks(epoch *DelegationRuntime) delegationEpochHooks {
	if sup := epoch.supervisor(); sup != nil {
		return delegationEpochHooks{
			background:          sup,
			openGroupScope:      sup.OpenGroupScope,
			snapshotGroupLedger: sup.SnapshotGroupLedger,
			seedSubAgentOutputs: sup.SeedSubAgentOutputs,
			snapshotOutputs:     sup.SnapshotSubAgentOutputs,
			setCompletionSink:   sup.SetCompletionSink,
		}
	}
	return delegationEpochHooks{
		background:          s.deps.Background,
		openGroupScope:      s.deps.OpenGroupScope,
		snapshotGroupLedger: s.deps.SnapshotGroupLedger,
		seedSubAgentOutputs: s.deps.SeedSubAgentOutputs,
		snapshotOutputs:     s.deps.SnapshotSubAgentOutputs,
		setCompletionSink:   s.deps.SetCompletionSink,
	}
}

// clearFinishedHook is the clear hook bound to one delegation epoch: the
// epoch's supervisor, or the dependency hook when no epoch is bound.
func clearFinishedHook(epoch *DelegationRuntime, legacy func(string) int) func(string) int {
	if sup := epoch.supervisor(); sup != nil {
		return sup.ClearFinishedSubAgents
	}
	return legacy
}

// newDriverLocked builds and starts a driver over conv and lineage. It assigns
// the handle its session epoch under s.mu and publishes it as the live epoch
// before the driver starts, so a state event can never overtake the epoch a
// consumer reads for it. The caller stores the handle in s.driver.
func (s *Session) newDriverLocked(conv []agent.Message, lineage agent.ConversationLineage) *driverHandle {
	s.driverEpoch++
	epoch := s.driverEpoch
	epochDelegation := s.delegation
	hooks := s.epochHooks(epochDelegation)
	groupLedger := agent.DelegationGroupLedger{Version: agent.DelegationGroupLedgerVersion}
	if s.delegationGroups != nil {
		groupLedger = s.delegationGroups.Clone()
	}
	scope, release := "", func() {}
	if hooks.openGroupScope != nil {
		scope, release = hooks.openGroupScope(groupLedger.Clone())
	}
	if hooks.seedSubAgentOutputs != nil && scope != "" && s.subAgentOutputs != nil {
		hooks.seedSubAgentOutputs(scope, s.subAgentOutputs.Clone())
	}
	seedOutputs := agent.SubAgentOutputLedger{}
	if s.subAgentOutputs != nil {
		seedOutputs = s.subAgentOutputs.Clone()
	}
	h := &driverHandle{epoch: epoch, delegation: epochDelegation, groupScope: scope, releaseScope: release, lastSaved: &agent.DriverSnapshot{Conversation: conv, Lineage: lineage, Ledger: slices.Clone(s.ledger), GroupLedger: groupLedger.Clone(), OutputLedger: seedOutputs.Clone(), LastMainRequest: s.lastMainRequest}}
	options := agent.DriverOptions{
		GroupLedger: groupLedger,
		Run: func(ctx context.Context, in agent.DriverRunInput) (agent.DriverRunOutput, error) {
			return s.driverRun(ctx, in, scope, epochDelegation)
		},
		Background:          hooks.background,
		OutputLedger:        agent.CloneSubAgentOutputLedger(s.subAgentOutputs),
		Steers:              s.steersForNewDriverLocked(),
		Save:                s.driverSave(h),
		Events:              s.driverEvents(h),
		PrepareTurn:         s.prepareTurn,
		Clock:               s.deps.Clock,
		MaxTokensPerEpisode: s.deps.MaxTokensPerEpisode,
		LastMainRequest:     s.lastMainRequest,
	}
	if hooks.snapshotGroupLedger != nil && scope != "" {
		options.SnapshotDelegationGroups = func() agent.DelegationGroupLedger {
			return hooks.snapshotGroupLedger(scope)
		}
	}
	// The closure only reads the supervisor: the driver calls it under outputMu,
	// so taking the session lock here would invert the lock order.
	if hooks.snapshotOutputs != nil && scope != "" {
		options.SnapshotSubAgentOutputs = func() (agent.SubAgentOutputLedger, bool) {
			return hooks.snapshotOutputs(scope)
		}
	}
	h.drv = agent.NewConversationDriver(options, conv, lineage)
	if hooks.setCompletionSink != nil {
		hooks.setCompletionSink(h.drv)
	}
	s.liveEpoch.Store(epoch)
	h.drv.Start(context.Background())
	return h
}

// swapDriverLocked replaces the driver after apply has moved the session to a
// new conversation or identity, and returns the old handle for retireDriver.
// The old driver's identity is captured before apply runs, so a run still in
// flight saves under the session it started in. The caller must hold s.mu and
// pass replacementGuardLocked before swapping. The caller must call retireDriver after releasing it.
func (s *Session) swapDriverLocked(apply func()) *driverHandle {
	old := s.driver
	old.stale.Store(true)
	// The steer queue belongs to the live session: without this the old driver
	// would drain steers meant for its successor, or for a oneshot run.
	old.drv.DetachSteers()
	return s.swapDetachedDriverLocked(old, apply)
}

// swapDetachedDriverLocked is swapDriverLocked for a caller that already
// detached the old driver's steers, possibly while holding its lock. It must
// not call methods on the old driver. The caller must hold s.mu.
func (s *Session) swapDetachedDriverLocked(old *driverHandle, apply func()) *driverHandle {
	old.stale.Store(true)
	meta := s.sessionMetaLocked()
	// Snapshot through the old driver's epoch: it is the binding that produced
	// this scope, and an accepted clear installs a different one.
	hooks := s.epochHooks(old.delegation)
	if hooks.snapshotGroupLedger != nil && old.groupScope != "" {
		ledger := hooks.snapshotGroupLedger(old.groupScope)
		s.delegationGroups = &ledger
	}
	// Capture the old scope's records before apply moves the session. A scope
	// that is already released reports ok=false: the session keeps its last
	// known ledger and the driver falls back to its last successful snapshot.
	if hooks.snapshotOutputs != nil && old.groupScope != "" {
		if outputs, ok := hooks.snapshotOutputs(old.groupScope); ok {
			s.subAgentOutputs = outputLedgerSnapshot(outputs)
		}
	}
	old.retired = &meta
	s.ledger = nil
	apply()
	s.driver = s.newDriverLocked(s.conversation, s.lineage)
	return old
}

// retireDriver stops a replaced driver. A run in flight is not cancelled: it
// finishes, its result is saved under the old session, and then the driver
// closes. The caller must not hold s.mu, because Close saves.
func (s *Session) retireDriver(old *driverHandle) {
	if old == nil {
		return
	}
	if !old.drv.Busy() {
		old.drv.Close(context.Background())
		s.releaseDriverGroupScope(old)
		return
	}
	s.runs.Add(1)
	go func() {
		defer s.runs.Done()
		// Only its own run matters: the session-wide sub-agents belong to the
		// live driver.
		// Background never ends, so WaitIdle cannot return ctx.Err here.
		_ = old.drv.WaitIdle(context.Background())
		old.drv.Close(context.Background())
		s.releaseDriverGroupScope(old)
	}()
}

func (s *Session) releaseDriverGroupScope(h *driverHandle) {
	if h.releaseScope != nil {
		h.releaseScope()
	}
}

// retireDriverAsync stops a replaced driver on a tracked goroutine instead of
// waiting for it here. Clear uses it so its caller, which may be the TUI's
// event loop, never waits while the retired driver's final events sit in a full
// event bridge. The handle is already stale, so the stale check drops its state
// events and the live driver's epoch marks the state a consumer keeps. The
// goroutine releases the driver's group scope after Close.
func (s *Session) retireDriverAsync(old *driverHandle) {
	if old == nil {
		return
	}
	s.runs.Add(1)
	go func() {
		defer s.runs.Done()
		old.drv.Close(context.Background())
		s.releaseDriverGroupScope(old)
	}()
}

// ConversationEpoch returns the epoch of the live conversation driver. A
// conversation state event stamped with another epoch came from a driver the
// session has already replaced.
func (s *Session) ConversationEpoch() uint64 {
	return s.liveEpoch.Load()
}

// CurrentDelegation returns the session's live delegation epoch. Callers that
// resolve the supervisor for pending checks, cancellation or shutdown consult
// it so they follow an accepted clear instead of the epoch the process started
// with. An epoch is immutable once built, so the value stays valid after the
// session moves to another one.
func (s *Session) CurrentDelegation() *DelegationRuntime {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.delegation
}

// currentDriver returns the live driver. Callers invoke its methods without
// holding s.mu: driver calls can emit events, and a sink may re-enter the session.
func (s *Session) currentDriver() *agent.ConversationDriver {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.driver.drv
}

// replacementGuardLocked checks whether a driver replacement may proceed. Busy
// also covers the driver's final transition snapshot/save. The caller must hold
// s.mu and keep it held through the swap.
func (s *Session) replacementGuardLocked(action string) error {
	if s.driverAdmissions > 0 || s.driver.drv.Busy() {
		return fmt.Errorf("%s: %w", action, errRunInProgress)
	}
	return s.pendingRefusalLocked(action)
}

// driverBusyLocked reports whether the live driver has a run, compaction or
// queued prompt. The caller must hold s.mu.
func (s *Session) driverBusyLocked() bool {
	return s.driverAdmissions > 0 || s.driver.drv.Busy()
}

// driverSave persists a driver snapshot. A live driver refreshes the session's
// in-memory view and saves the current session; a retired one saves under the
// identity it was retired with and leaves memory untouched.
func (s *Session) driverSave(h *driverHandle) func(context.Context, agent.DriverSnapshot) error {
	return func(_ context.Context, snap agent.DriverSnapshot) error {
		s.mu.Lock()
		live := s.driver == h
		retired := h.retired
		// The identity the snapshot saves under owns the retirement set, so a
		// retired record must not re-enter memory or disk through the driver's
		// copy of the lineage, even when a replaced driver saves late.
		savedID := s.sessionID
		if !live && retired != nil {
			savedID = retired.id
		}
		snap.Lineage = s.withoutRetiredImageRecoveriesForLocked(savedID, snap.Lineage)
		if live {
			s.conversation = snap.Conversation
			s.lineage = snap.Lineage
			s.ledger = slices.Clone(snap.Ledger)
			s.subAgentOutputs = outputLedgerSnapshot(snap.OutputLedger)
			s.lastMainRequest = snap.LastMainRequest
			groupLedger := snap.GroupLedger.Clone()
			s.delegationGroups = &groupLedger
		}
		s.mu.Unlock()

		previous := h.lastSaved
		h.lastSaved = &snap
		if snapshotUnchanged(previous, snap) {
			return nil
		}
		switch {
		case live:
			return s.saveLive()
		case retired != nil:
			return s.saveSnapshotAs(*retired, snap)
		}
		return nil
	}
}

// saveLive saves the current session and reports a failure as a session-health
// warning; a lost save must not stop the conversation.
func (s *Session) saveLive() error {
	if s.deps.SessionStore == nil {
		return nil
	}
	if err := s.saveSession(); err != nil {
		s.emitSaveWarning(err)
	}
	return nil
}

func (s *Session) emitSaveWarning(err error) {
	s.events.Emit(output.NewContextDiagnosticsEvent(output.ContextDiagnosticsEvent{
		Kind:     "session_health",
		Scope:    output.SessionHealthScopeSave,
		Severity: "warning",
		Notes:    []string{fmt.Sprintf("save session: %v", err)},
	}))
}

// snapshotUnchanged reports whether snap equals the last saved snapshot. The
// driver saves on every transition, including a Close over an untouched
// session, and those must not rewrite the stored session (or create an empty
// one).
func snapshotUnchanged(previous *agent.DriverSnapshot, snap agent.DriverSnapshot) bool {
	if previous == nil {
		return false
	}
	if !reflect.DeepEqual(previous.GroupLedger, snap.GroupLedger) {
		return false
	}
	// The snapshot carries the process-wide sequence counter, which other
	// scopes advance without touching this session, so only records count.
	// Records are compared deeply because they carry run history slices.
	if !slices.EqualFunc(previous.OutputLedger.Records, snap.OutputLedger.Records, func(a, b agent.SubAgentOutput) bool { return reflect.DeepEqual(a, b) }) {
		return false
	}
	if previous.LastMainRequest != snap.LastMainRequest {
		return false
	}
	if len(previous.Conversation) == 0 && len(snap.Conversation) == 0 && previous.Lineage.Empty() && snap.Lineage.Empty() {
		return true
	}
	return reflect.DeepEqual(previous.Conversation, snap.Conversation) &&
		reflect.DeepEqual(previous.Lineage, snap.Lineage) &&
		slices.Equal(previous.Ledger, snap.Ledger)
}

// saveSnapshotAs persists lineage under a session identity that is no longer
// live, warning on failure.
func (s *Session) saveSnapshotAs(meta runSessionMeta, snap agent.DriverSnapshot) error {
	if s.deps.SessionStore == nil {
		return nil
	}
	if err := s.writeLineageAs(meta, snap); err != nil {
		s.emitSaveWarning(err)
	}
	return nil
}

// writeLineageAs saves a snapshot under the identity meta was captured with. It
// never reads the live session's thread or stored thread project root: a record
// it creates stores the captured identity, and a record written before those
// fields existed gains them, while values already stored are kept.
func (s *Session) writeLineageAs(meta runSessionMeta, snap agent.DriverSnapshot) error {
	var sess session.Session
	if existing, err := s.deps.SessionStore.Load(meta.id); err == nil {
		sess = existing.WithLineage(snap.Lineage)
		if sess.ThreadID == "" {
			sess.ThreadID = meta.threadID
		}
		if sess.ProjectRoot == "" {
			sess.ProjectRoot = meta.projectRoot
		}
	} else {
		var newErr error
		if meta.group != "" {
			sess, newErr = session.NewSession(meta.modelID, snap.Lineage, meta.group)
		} else {
			sess, newErr = session.NewSession(meta.modelID, snap.Lineage)
		}
		if newErr != nil {
			return fmt.Errorf("create session: %w", newErr)
		}
		sess.ID = meta.id
		sess.PromptCacheKey = meta.cacheKey
		sess.ThreadID = meta.threadID
		sess.ProjectRoot = meta.projectRoot
		sess.SessionDate = storedSessionDate(meta.sessionDate)
		if meta.title != "" {
			sess = sess.WithTitle(meta.title)
		}
	}
	sess.Mode = meta.mode
	sess.Skills = meta.skills
	if meta.modelRef != "" {
		sess.ModelRef = meta.modelRef
		sess.ModelProvider = meta.modelProvider
	}
	sess.ReasoningOverrides = meta.reasoningOverrides
	sess.SubAgentLedger = slices.Clone(snap.Ledger)
	sess.SubAgentOutputs = session.PersistedSubAgentOutputs(&snap.OutputLedger)
	sess.LastMainRequest = storedLastMainRequest(snap.LastMainRequest)
	groups := snap.GroupLedger.Clone()
	sess.DelegationGroups = &groups
	return s.deps.SessionStore.Save(sess)
}

// Close stops the session's conversation driver: the current run is cancelled,
// buffered items are settled into the conversation and the result is saved. It
// returns when done or when ctx ends.
func (s *Session) Close(ctx context.Context) {
	s.currentDriver().Close(ctx)
}
