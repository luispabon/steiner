package interactive

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"log/slog"
	"reflect"
	"slices"
	"strings"

	"github.com/luispabon/steiner/internal/agent"
	"github.com/luispabon/steiner/internal/config"
	"github.com/luispabon/steiner/internal/output"
	"github.com/luispabon/steiner/internal/prompt"
	"github.com/luispabon/steiner/internal/provider"
	"github.com/luispabon/steiner/internal/session"
)

// generateSessionID creates a random hex ID using crypto/rand.
func generateSessionID() (string, error) {
	b := make([]byte, 16)
	_, err := rand.Read(b)
	if err != nil {
		return "", fmt.Errorf("generate session id: %w", err)
	}
	return fmt.Sprintf("%032x", b), nil
}

// LoadSessionByID loads a saved session with the given ID, replacing the current
// conversation with the restored lineage. It is the interactive resume seam:
// both the CLI --resume path and the in-TUI session picker load through it, and
// forks do not. When a session store is configured, a successful load runs
// deps.OnResume, or arms the process-local cache baseline resume marker when it
// is nil; a session store that is not configured loads nothing and must not arm
// it.
func (s *Session) LoadSessionByID(ctx context.Context, sessionID string) error {
	if err := s.loadSession(ctx, sessionID); err != nil {
		return err
	}
	if s.deps.SessionStore != nil {
		if s.deps.OnResume != nil {
			s.deps.OnResume()
		} else {
			agent.NoteInteractiveResume()
		}
	}
	return nil
}

// storedSessionDate converts a live date to its persisted form, returning nil
// when no date was captured so the JSON field stays absent.
func storedSessionDate(d prompt.SessionDate) *session.StartDate {
	date, zone, offset := d.Parts()
	if date == "" {
		return nil
	}
	return &session.StartDate{Date: date, Zone: zone, Offset: offset}
}

// restoreSessionDate restores a persisted date. It reports false when the
// record has none or the stored parts are invalid.
func restoreSessionDate(stored *session.StartDate) (prompt.SessionDate, bool) {
	if stored == nil {
		return prompt.SessionDate{}, false
	}
	return prompt.NewSessionDateFromParts(stored.Date, stored.Zone, stored.Offset)
}

// persistResumedSessionDate stores the date captured for a loaded record that
// has none, so later resumes keep it instead of capturing another date.
func (s *Session) persistResumedSessionDate(sess session.Session, sessionDate prompt.SessionDate) {
	sess.SessionDate = storedSessionDate(sessionDate)
	if err := s.deps.SessionStore.Save(sess); err != nil {
		s.emitSaveWarning(err)
	}
}

// saveSession saves the current session state to disk with the current title and lineage.
func (s *Session) saveSession() error {
	s.mu.RLock()
	defer s.mu.RUnlock()

	if s.deps.SessionStore == nil {
		return nil
	}

	modelRef, modelProvider, modelID := s.modelIdentityLocked()
	var (
		sess session.Session
		err  error
	)
	if s.sessionGroup != "" {
		sess, err = session.NewSession(modelID, s.lineage, s.sessionGroup)
	} else {
		sess, err = session.NewSession(modelID, s.lineage)
	}
	if err != nil {
		return fmt.Errorf("create session: %w", err)
	}

	sess.ID = s.sessionID
	sess.PromptCacheKey = s.promptCacheKey
	sess.ThreadID = s.threadID
	sess.ProjectRoot = s.threadProjectRoot
	sess.SessionDate = storedSessionDate(s.sessionDate)
	sess.ModelRef = modelRef
	sess.ModelProvider = modelProvider
	sess.ReasoningOverrides = storedReasoningOverrides(s.reasoningOverrides)
	sess.LastMainRequest = storedLastMainRequest(s.lastMainRequest)
	sess.Mode = string(s.mode)
	sess.Skills = s.skills.Snapshot()
	sess.SubAgentLedger = slices.Clone(s.ledger)
	sess.SubAgentOutputs = session.PersistedSubAgentOutputs(s.subAgentOutputs)
	if s.delegationGroups != nil {
		groups := s.delegationGroups.Clone()
		sess.DelegationGroups = &groups
	}
	if s.sessionTitle != "" {
		sess = sess.WithTitle(s.sessionTitle)
	}

	return s.deps.SessionStore.Save(sess)
}

// renameSession sets the session title and saves it explicitly. The title is
// normalized through session.TitleFromPrompt, the same truncation
// session.Session.WithTitle applies. The trailing trim keeps the in-memory
// title identical to the stored one, because a truncation can end on a space
// and the save normalizes it again. An empty title is refused: the save path
// only applies a non-empty title, so an empty rename would clear the in-memory
// title while the record kept the old one.
func (s *Session) renameSession(title string) error {
	normalized := strings.TrimSpace(session.TitleFromPrompt(title))
	if normalized == "" {
		err := errors.New("rename session: title is required")
		s.events.Emit(output.NewOverlayReportEvent("Context Report", err.Error()))
		return err
	}
	s.mu.Lock()
	s.sessionTitle = normalized
	s.mu.Unlock()
	if err := s.saveSession(); err != nil {
		s.emitSaveWarning(err)
		return err
	}
	return nil
}

// restoredThreadID returns the thread a loaded record belongs to: its stored
// thread ID, or its own ID for records written before the field existed.
func restoredThreadID(sess session.Session) string {
	if sess.ThreadID != "" {
		return sess.ThreadID
	}
	return sess.ID
}

// restoredProjectRoot returns the stored thread project root for a loaded
// record. A record that has none predates the field, so the runtime root is
// kept as the thread root and the next save stores it.
func restoredProjectRoot(sess session.Session, runtimeRoot string) string {
	if sess.ProjectRoot != "" {
		return sess.ProjectRoot
	}
	return runtimeRoot
}

// PersistRunLineage saves lineage into the stored snapshot of sessionID. It is
// the boundary checkpoint for a pending image delivery drained while a run is in
// flight: the driver has not published the run's lineage yet, so the stored
// session is the only durable copy and it must carry the delivery before the
// next provider attempt. The run lineage merges the way the driver merges a
// finished run, so older generations survive. A missing record is an error
// rather than a new session: a record built from the lineage alone would drop
// the session's model and identity metadata.
func PersistRunLineage(store sessionStore, sessionID string, lineage agent.ConversationLineage) error {
	if store == nil || sessionID == "" || lineage.Empty() {
		return nil
	}
	sess, err := store.Load(sessionID)
	if err != nil {
		return fmt.Errorf("load session %s: %w", sessionID, err)
	}
	return store.Save(sess.WithLineage(mergeRunLineage(sess.Lineage, lineage)))
}

// rotateSession assigns a fresh session identity and optionally updates the group.
func (s *Session) rotateSession(group string, updateGroup bool) error {
	s.mu.Lock()
	if err := s.replacementGuardLocked("rotate session"); err != nil {
		s.mu.Unlock()
		return s.reportReplacementGuardError("rotate session", err)
	}
	if s.deps.SessionStore == nil {
		s.mu.Unlock()
		return nil
	}

	id, err := generateSessionID()
	if err != nil {
		s.mu.Unlock()
		return fmt.Errorf("rotate session id: %w", err)
	}
	old := s.swapDriverLocked(func() { s.applyRotationLocked(id, group, updateGroup) })
	s.mu.Unlock()
	s.retireDriver(old)
	return nil
}

// applyRotationLocked updates identity metadata after replacement has passed
// its guard and the new driver swap is in progress.
func (s *Session) applyRotationLocked(id, group string, updateGroup bool) {
	s.sessionID = id
	s.promptCacheKey = id
	s.bindImageStore(id, 1)
	s.sessionDate = prompt.NewSessionDate(s.now())
	s.sessionTitle = ""
	s.lastMainRequest = agent.LastMainRequest{}
	if updateGroup {
		s.sessionGroup = strings.TrimSpace(group)
	}
}

// resolveFallbackContextWindow resolves the current model's context window
// through s.deps.ResolveModel when it isn't statically configured, returning
// 0 when ResolveModel is unset or resolution fails.
func (s *Session) resolveFallbackContextWindow() int {
	if s.deps.ResolveModel == nil {
		return 0
	}
	rm, err := s.deps.ResolveModel(s.CurrentModelAlias())
	if err != nil {
		return 0
	}
	return rm.EffectiveLimits.ContextWindow
}

// refuseRunInProgress surfaces errRunInProgress as an overlay notice and error.
func (s *Session) refuseRunInProgress(action string) error {
	s.events.Emit(output.NewOverlayReportEvent("Context Report", fmt.Sprintf("%s: %s", action, errRunInProgress)))
	return fmt.Errorf("%s: %w", action, errRunInProgress)
}

// loadSessionGuardLocked checks run, compaction, queued-prompt, admission, and
// pending sub-agent guards before a saved session replaces the current one.
func (s *Session) loadSessionGuardLocked() error {
	return s.replacementGuardLocked("load session")
}

func (s *Session) reportReplacementGuardError(action string, err error) error {
	if errors.Is(err, errRunInProgress) {
		return s.refuseRunInProgress(action)
	}
	s.events.Emit(output.NewOverlayReportEvent("Context Report", err.Error()))
	return err
}

func (s *Session) pendingRefusalLocked(action string) error {
	return pendingRefusal(s.pendingBackgroundLocked(), action)
}

// pendingBackground returns the sub-agent supervisor pending checks consult: the
// live delegation epoch of an interactive session, so the check follows an
// accepted clear instead of the process's startup supervisor.
func (s *Session) pendingBackground() agent.BackgroundAgents {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.pendingBackgroundLocked()
}

// pendingBackgroundLocked is pendingBackground for callers that hold s.mu.
func (s *Session) pendingBackgroundLocked() agent.BackgroundAgents {
	if sup := s.delegation.supervisor(); sup != nil {
		return sup
	}
	return s.deps.Background
}

func pendingRefusal(bg agent.BackgroundAgents, action string) error {
	if bg == nil {
		return nil
	}
	pending := bg.Pending()
	if len(pending) == 0 {
		return nil
	}
	msg := fmt.Sprintf("%d sub-agents still running; wait for them or stop them first", len(pending))
	return fmt.Errorf("%s: %s", action, msg)
}

func (s *Session) refuseWhilePending(action string) error {
	err := pendingRefusal(s.pendingBackground(), action)
	if err != nil {
		s.events.Emit(output.NewOverlayReportEvent("Context Report", err.Error()))
	}
	return err
}

func (s *Session) reportLoadGuardError(err error) error {
	if errors.Is(err, errRunInProgress) {
		return s.refuseRunInProgress("load session")
	}
	s.events.Emit(output.NewOverlayReportEvent("Context Report", err.Error()))
	return err
}

// loadSessionPreflight loads and validates persisted state before it can replace
// the current session.
func (s *Session) loadSessionPreflight(sessionID string) (session.Session, agent.DelegationGroupLedger, config.ExecutionMode, error) {
	sess, err := s.deps.SessionStore.Load(sessionID)
	if err != nil {
		s.events.Emit(output.NewOverlayReportEvent("Context Report", fmt.Sprintf("load session failed: %v", err)))
		return session.Session{}, agent.DelegationGroupLedger{}, "", err
	}

	// A persisted pending image delivery was never confirmed: quarantine it
	// before the lineage can seed a run, and persist that so no later run
	// projects the missing images.
	if normalized := agent.NormalizePendingImageDeliveries(sess.Lineage); !reflect.DeepEqual(normalized, sess.Lineage) {
		sess.Lineage = normalized
		if err := s.deps.SessionStore.Save(sess); err != nil {
			s.emitSaveWarning(err)
		}
	}

	groupLedger, err := resolveDelegationGroups(sess.DelegationGroups, sess.Lineage)
	if err != nil {
		s.events.Emit(output.NewOverlayReportEvent("Context Report", fmt.Sprintf("load session failed: %v", err)))
		return session.Session{}, agent.DelegationGroupLedger{}, "", err
	}

	// Validate the persisted mode before touching session state: empty falls
	// back to the configured default, plan/build are accepted, and any other
	// value must not restore a writable session.
	mode := config.ExecutionMode(strings.TrimSpace(sess.Mode))
	if mode != "" && mode != config.ExecutionModePlan && mode != config.ExecutionModeBuild {
		err := fmt.Errorf("load session: unknown mode %q", mode)
		s.events.Emit(output.NewOverlayReportEvent("Context Report", fmt.Sprintf("load session failed: %v", err)))
		return session.Session{}, agent.DelegationGroupLedger{}, "", err
	}
	if mode == "" {
		mode = s.deps.Config.Modes.Default
	}
	return sess, groupLedger, mode, nil
}

// loadSession replaces the current conversation and lineage with a previously
// saved session, following the ClearConversation pattern but seeding from stored lineage.
func (s *Session) loadSession(ctx context.Context, sessionID string) error {
	if s.deps.SessionStore == nil {
		s.events.Emit(output.NewOverlayReportEvent("Context Report", "session store not configured"))
		return nil
	}

	sess, groupLedger, mode, err := s.loadSessionPreflight(sessionID)
	if err != nil {
		return err
	}
	restored := s.resolveRestoredModel(sess)
	subAgentOutputs, malformedOutputNotes := resolveSubAgentOutputs(sess.SubAgentOutputs, sess.Lineage, sess.SubAgentLedger)

	s.mu.Lock()
	if err := s.loadSessionGuardLocked(); err != nil {
		s.mu.Unlock()
		return s.reportLoadGuardError(err)
	}
	sessionDate, hasStoredDate := restoreSessionDate(sess.SessionDate)
	if !hasStoredDate {
		sessionDate = prompt.NewSessionDate(s.now())
	}
	previousID := s.sessionID
	old := s.swapDriverLocked(func() {
		s.lineage = sess.Lineage
		s.conversation = sess.Lineage.FullMessages()
		s.sessionID = sess.ID
		s.promptCacheKey = sess.CacheKey()
		s.threadID = restoredThreadID(sess)
		s.threadProjectRoot = restoredProjectRoot(sess, s.projectRoot)
		s.sessionDate = sessionDate
		s.sessionTitle = sess.Title
		s.sessionGroup = strings.TrimSpace(sess.Group)
		s.mode = mode
		if restored.applied {
			s.deps.Config.Models.Effective.ActiveOrchestratorModel = restored.ref
		}
		s.reasoningOverrides = providerReasoningOverrides(restored.overrides)
		if s.reasoningOverrides == nil {
			s.reasoningOverrides = make(map[string]provider.ReasoningOverride)
		}
		s.lastMainRequest = restoreLastMainRequest(sess.LastMainRequest, s.promptCacheKey, s.now())
		s.ledger = slices.Clone(sess.SubAgentLedger)
		s.subAgentOutputs = subAgentOutputs
		s.delegationGroups = &groupLedger
		s.snapshots.Clear()
		s.skills.Reset()
		for _, name := range sess.Skills {
			s.skills.Set(name, true)
		}
		s.resetAdvisorUsesForIdentityLocked(previousID, sess.ID)
	})
	effective := s.deps.Config.Models.Effective
	listener := s.modeListener
	msgs := append([]agent.Message(nil), s.conversation...)
	drv := s.driver.drv
	s.mu.Unlock()
	s.retireDriver(old)
	if restored.applied && s.deps.OnEffectiveAssignmentsChanged != nil {
		s.deps.OnEffectiveAssignmentsChanged(effective)
	}

	// Reset display state before anything else the load emits: the image-store
	// warning below and the replay must land on a clean transcript. Emitted only
	// here, after preflight and the guard passed, so a refused load leaves the
	// existing transcript untouched.
	s.events.Emit(output.NewConversationResetEvent(string(s.Mode()), s.Skills()))
	s.warnDroppedSubAgentOutputs(sess.SubAgentOutputs)
	s.warnMalformedSubAgentOutputs(malformedOutputNotes)

	s.bindImageStore(sess.ID, agent.NextImageIDFloor(sess.Lineage))

	if !hasStoredDate {
		s.persistResumedSessionDate(sess, sessionDate)
	}

	// Notify after releasing the lock: the listener is caller-supplied and may
	// re-enter the session.
	if listener != nil {
		listener(mode)
	}

	s.replayLoadedTranscript(msgs, sess.SubAgentLedger)
	// Model restore warnings land after the replayed transcript: the saved
	// model choice, an ignored explicit startup choice, or the reason the
	// startup model was kept. Emitting them here also keeps a startup --resume
	// warning in the TUI's pre-start event queue instead of dropping it.
	for _, warning := range restored.warnings {
		s.events.Emit(output.NewConfigWarningEvent(warning))
	}
	// Lost sub-agents settle only after replay so their delivered event lands
	// after the replayed transcript, not before it.
	deliverLostSubAgents(drv, sess.SubAgentLedger)

	// Emit a context-diagnostics event so the TUI can populate the sidebar
	// token bar and the status bar with the model's context budget.
	currentModel := SelectedModelConfig(s.deps.Config)
	contextWindow := currentModel.Advanced.Limits.ContextWindow
	if contextWindow <= 0 {
		contextWindow = s.resolveFallbackContextWindow()
	}
	promptTokens := estimateLoadedPromptTokens(ctx, currentModel.ID, msgs)
	turnCount := promptTokens / 2
	if turnCount < 1 {
		turnCount = 1
	}
	s.events.Emit(output.NewContextDiagnosticsEvent(output.ContextDiagnosticsEvent{
		Kind:                "session_loaded",
		ContextWindow:       contextWindow,
		ContextTokens:       contextWindow,
		PromptTokens:        promptTokens,
		ContextUsagePercent: usagePercent(promptTokens, contextWindow),
		Status:              sessionLoadedStatus(contextWindow),
		TotalTokens:         promptTokens,
		Turn:                turnCount,
	}))

	return nil
}

// estimateLoadedPromptTokens sums the per-message token estimate for a loaded
// transcript. A failed estimate falls back to a flat per-message value so the
// context-window gauge stays approximate rather than failing the load; a
// systematic failure (e.g. an unsupported model ID) would otherwise warn once
// per message, so it is reported once with a count instead.
func estimateLoadedPromptTokens(ctx context.Context, modelID string, msgs []agent.Message) int {
	var promptTokens int
	var estimateFailures int
	var lastEstimateErr error
	for _, msg := range msgs {
		t, err := provider.EstimateMessageTokens(ctx, modelID, provider.Message{
			Role:    provider.MessageRole(msg.Role),
			Content: msg.Content,
		})
		if err != nil {
			estimateFailures++
			lastEstimateErr = err
			promptTokens += 4
			continue
		}
		promptTokens += t
	}
	if estimateFailures > 0 {
		slog.Warn("estimate message tokens", "failures", estimateFailures, "total", len(msgs), "last_error", lastEstimateErr)
	}
	return promptTokens
}

// deliverLostSubAgents records each ledger entry of a loaded session as lost:
// the previous process's sub-agents are gone. The driver settles them without
// a run and saves with the supervisor's (empty) ledger, clearing the stored one.
func deliverLostSubAgents(drv *agent.ConversationDriver, ledger []agent.SubAgentLedgerEntry) {
	if len(ledger) == 0 {
		return
	}
	lost := make([]agent.SubAgentCompletion, len(ledger))
	for i, entry := range ledger {
		lost[i] = agent.LostSubAgentCompletion(entry)
	}
	drv.DeliverCompletions(lost)
}

// bindImageStore scopes the image store to sessionID, emitting a non-fatal
// warning through the session event sink when binding fails.
func (s *Session) bindImageStore(sessionID string, minNext int) {
	if s.deps.ImageStore == nil {
		return
	}
	if err := s.deps.ImageStore.BindSession(sessionID, minNext); err != nil {
		s.events.Emit(output.NewContextDiagnosticsEvent(output.ContextDiagnosticsEvent{
			Kind:     "session_health",
			Severity: "warning",
			Notes:    []string{fmt.Sprintf("bind image store: %v", err)},
		}))
	}
}

// copySessionImages copies the source session's image folder to the fork,
// emitting a non-fatal warning through the session event sink when the copy
// fails.
func (s *Session) copySessionImages(fromID, toID string) {
	if s.deps.ImageStore == nil {
		return
	}
	if err := s.deps.ImageStore.CopySession(fromID, toID); err != nil {
		s.events.Emit(output.NewContextDiagnosticsEvent(output.ContextDiagnosticsEvent{
			Kind:     "session_health",
			Severity: "warning",
			Notes:    []string{fmt.Sprintf("copy session images: %v", err)},
		}))
	}
}

// forkSidecarStore copies a parent session's history archive and recall files
// into a fork, discards them when the fork cannot be saved, and saves the fork
// without evicting its parent. cmd/steiner wires *session.Store, which
// implements it; a store without it forks without sidecars and saves the fork
// with Save.
type forkSidecarStore interface {
	// ForkSidecars copies the parent's sidecar files and returns the fork with
	// its inherited references rewritten to the copies.
	ForkSidecars(parentID string, forked session.Session) (session.Session, error)
	// DiscardForkSidecars removes the session file and session directory of an
	// unindexed fork whose Save failed, and reports an indexed fork as
	// session.ErrForkIndexed.
	DiscardForkSidecars(forkID string) error
	// SaveFork saves the fork without evicting the parent or the fork itself.
	SaveFork(forked session.Session, parentID string) error
}

// saveFork saves a forked session, keeping the parent out of eviction when the
// store supports it.
func (s *Session) saveFork(forked session.Session, parentID string) error {
	store, ok := s.deps.SessionStore.(forkSidecarStore)
	if !ok {
		return s.deps.SessionStore.Save(forked)
	}
	return store.SaveFork(forked, parentID)
}

// copyForkSidecars copies the parent's history archive and recall files into the
// fork and returns it with inherited references rewritten. A copy failure leaves
// the fork as it was and reports a non-fatal warning, so the fork keeps pointing
// at the parent while it exists.
func (s *Session) copyForkSidecars(parentID string, forked session.Session) session.Session {
	store, ok := s.deps.SessionStore.(forkSidecarStore)
	if !ok {
		return forked
	}
	rewritten, err := store.ForkSidecars(parentID, forked)
	if err != nil {
		s.events.Emit(output.NewContextDiagnosticsEvent(output.ContextDiagnosticsEvent{
			Kind:     "session_health",
			Severity: "warning",
			Notes:    []string{fmt.Sprintf("copy fork sidecars: %v", err)},
		}))
		return forked
	}
	return rewritten
}

// discardFailedForkSidecars removes the sidecar copies and session file of a
// fork whose Save failed, so the fork leaves nothing behind that nothing
// indexes.
func (s *Session) discardFailedForkSidecars(forkID string) error {
	store, ok := s.deps.SessionStore.(forkSidecarStore)
	if !ok {
		return nil
	}
	return store.DiscardForkSidecars(forkID)
}

// reportForkSaveFailure discards the fork's sidecar copies and reports the save
// failure, appending a discard failure to message. It returns whether the fork
// survives anyway: a fork the index already holds is loadable, so the report
// becomes a session-health warning and the caller keeps the fork.
func (s *Session) reportForkSaveFailure(forked session.Session, saveErr error, message string) bool {
	discardErr := s.discardFailedForkSidecars(forked.ID)
	if discardErr == nil {
		s.events.Emit(output.NewOverlayReportEvent("Context Report", message))
		return false
	}
	if errors.Is(discardErr, session.ErrForkIndexed) {
		s.events.Emit(output.NewContextDiagnosticsEvent(output.ContextDiagnosticsEvent{
			Kind:     "session_health",
			Severity: "warning",
			Notes:    []string{fmt.Sprintf("fork saved but the store update after saving failed: %v", saveErr)},
		}))
		return true
	}
	s.events.Emit(output.NewOverlayReportEvent("Context Report", fmt.Sprintf("%s; discard fork sidecars: %v", message, discardErr)))
	return false
}

// handleForkSession forks the current live session after saving it, then switches to the fork.
func (s *Session) handleForkSession(ctx context.Context) error {
	if s.runActive() {
		return s.refuseRunInProgress("fork session")
	}
	if err := s.refuseWhilePending("fork session"); err != nil {
		return err
	}
	if s.deps.SessionStore == nil {
		s.events.Emit(output.NewOverlayReportEvent("Context Report", "session store not configured"))
		return nil
	}

	if err := s.saveSession(); err != nil {
		s.events.Emit(output.NewOverlayReportEvent("Context Report", fmt.Sprintf("fork session: save failed: %v", err)))
		return err
	}

	s.mu.RLock()
	modelID := SelectedModelConfig(s.deps.Config).ID
	currentSession := session.Session{
		ID:                 s.sessionID,
		Title:              s.sessionTitle,
		Model:              modelID,
		ModelRef:           effectiveModelRef(s.deps.Config),
		ModelProvider:      SelectedModelConfig(s.deps.Config).Provider,
		ReasoningOverrides: storedReasoningOverrides(s.reasoningOverrides),
		Mode:               string(s.mode),
		Group:              s.sessionGroup,
		Lineage:            s.lineage,
		PromptCacheKey:     s.promptCacheKey,
		SessionDate:        storedSessionDate(s.sessionDate),
		LastMainRequest:    storedLastMainRequest(s.lastMainRequest),
		Skills:             s.skills.Snapshot(),
		DelegationGroups:   agent.CloneDelegationGroupLedger(s.delegationGroups),
		SubAgentOutputs:    session.PersistedSubAgentOutputs(s.subAgentOutputs),
	}
	originalTitle := s.sessionTitle
	s.mu.RUnlock()

	forked, err := session.Fork(currentSession)
	if err != nil {
		s.events.Emit(output.NewOverlayReportEvent("Context Report", fmt.Sprintf("fork session: %v", err)))
		return err
	}

	// Copy sidecars before saving so the fork record names the copies.
	forked = s.copyForkSidecars(currentSession.ID, forked)
	if err := s.saveFork(forked, currentSession.ID); err != nil {
		if !s.reportForkSaveFailure(forked, err, fmt.Sprintf("fork session: save fork failed: %v", err)) {
			return err
		}
	}

	s.copySessionImages(currentSession.ID, forked.ID)

	s.events.Emit(output.NewOverlayReportEvent("Context Report", fmt.Sprintf("Forked from: %s", originalTitle)))
	return s.loadSession(ctx, forked.ID)
}

// handleForkSavedSession forks a saved session by ID, saves the fork, then switches to it.
func (s *Session) handleForkSavedSession(ctx context.Context, sessionID string) error {
	if s.runActive() {
		return s.refuseRunInProgress("fork saved session")
	}
	if err := s.refuseWhilePending("fork saved session"); err != nil {
		return err
	}
	if s.deps.SessionStore == nil {
		s.events.Emit(output.NewOverlayReportEvent("Context Report", "session store not configured"))
		return nil
	}

	loadedSession, err := s.deps.SessionStore.Load(sessionID)
	if err != nil {
		s.events.Emit(output.NewOverlayReportEvent("Context Report", fmt.Sprintf("fork saved session failed: %v", err)))
		return err
	}

	groupLedger, err := resolveDelegationGroups(loadedSession.DelegationGroups, loadedSession.Lineage)
	if err != nil {
		s.events.Emit(output.NewOverlayReportEvent("Context Report", fmt.Sprintf("fork saved session failed: %v", err)))
		return err
	}
	loadedSession.DelegationGroups = &groupLedger

	forked, err := session.Fork(loadedSession)
	if err != nil {
		s.events.Emit(output.NewOverlayReportEvent("Context Report", fmt.Sprintf("fork saved session: %v", err)))
		return err
	}

	// Copy sidecars before saving so the fork record names the copies.
	forked = s.copyForkSidecars(loadedSession.ID, forked)
	if err := s.saveFork(forked, loadedSession.ID); err != nil {
		if !s.reportForkSaveFailure(forked, err, fmt.Sprintf("fork saved session: save failed: %v", err)) {
			return err
		}
	}

	s.copySessionImages(loadedSession.ID, forked.ID)

	s.events.Emit(output.NewOverlayReportEvent("Context Report", fmt.Sprintf("Forked from: %s", loadedSession.Title)))
	return s.loadSession(ctx, forked.ID)
}
