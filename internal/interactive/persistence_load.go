package interactive

import (
	"context"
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

// loadedSessionRecord is the persisted session state prepared before the
// replacement guard runs.
type loadedSessionRecord struct {
	sess                 session.Session
	groupLedger          agent.DelegationGroupLedger
	mode                 config.ExecutionMode
	restored             restoredModel
	subAgentOutputs      *agent.SubAgentOutputLedger
	malformedOutputNotes []string
}

// appliedLoadedSession carries the values the post-unlock load sequence needs
// from the guarded swap.
type appliedLoadedSession struct {
	old           *driverHandle
	effective     config.EffectiveModelAssignments
	listener      func(config.ExecutionMode)
	msgs          []agent.Message
	drv           *agent.ConversationDriver
	sessionDate   prompt.SessionDate
	hasStoredDate bool
}

// loadSessionRecord loads and validates the persisted session and resolves its
// model and sub-agent outputs. It does not acquire s.mu.
func (s *Session) loadSessionRecord(sessionID string) (loadedSessionRecord, error) {
	sess, groupLedger, mode, err := s.loadSessionPreflight(sessionID)
	if err != nil {
		return loadedSessionRecord{}, err
	}
	restored := s.resolveRestoredModel(sess)
	subAgentOutputs, malformedOutputNotes := resolveSubAgentOutputs(sess.SubAgentOutputs, sess.Lineage, sess.SubAgentLedger)
	return loadedSessionRecord{
		sess:                 sess,
		groupLedger:          groupLedger,
		mode:                 mode,
		restored:             restored,
		subAgentOutputs:      subAgentOutputs,
		malformedOutputNotes: malformedOutputNotes,
	}, nil
}

// applyLoadedSession swaps the guarded session state for record and snapshots
// the values the caller needs after unlocking. A guard refusal is returned
// unreported so the caller can report it after the lock is released.
func (s *Session) applyLoadedSession(record loadedSessionRecord) (appliedLoadedSession, error) {
	sess, groupLedger, mode := record.sess, record.groupLedger, record.mode
	restored := record.restored

	s.mu.Lock()
	if err := s.loadSessionGuardLocked(); err != nil {
		s.mu.Unlock()
		return appliedLoadedSession{}, err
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
		s.subAgentOutputs = record.subAgentOutputs
		s.delegationGroups = &groupLedger
		s.snapshots.Clear()
		s.skills.Reset()
		for _, name := range sess.Skills {
			s.skills.Set(name, true)
		}
		s.resetAdvisorUsesForIdentityLocked(previousID, sess.ID)
	})
	applied := appliedLoadedSession{
		old:           old,
		effective:     s.deps.Config.Models.Effective,
		listener:      s.modeListener,
		msgs:          append([]agent.Message(nil), s.conversation...),
		drv:           s.driver.drv,
		sessionDate:   sessionDate,
		hasStoredDate: hasStoredDate,
	}
	s.mu.Unlock()
	return applied, nil
}

// loadSession replaces the current conversation and lineage with a previously
// saved session, following the ClearConversation pattern but seeding from stored lineage.
func (s *Session) loadSession(ctx context.Context, sessionID string) error {
	if s.deps.SessionStore == nil {
		s.events.Emit(output.NewOverlayReportEvent("Context Report", "session store not configured"))
		return nil
	}

	record, err := s.loadSessionRecord(sessionID)
	if err != nil {
		return err
	}
	applied, err := s.applyLoadedSession(record)
	if err != nil {
		return s.reportLoadGuardError(err)
	}
	sess, restored := record.sess, record.restored
	s.retireDriver(applied.old)
	if restored.applied && s.deps.OnEffectiveAssignmentsChanged != nil {
		s.deps.OnEffectiveAssignmentsChanged(applied.effective)
	}

	// Reset display state before anything else the load emits: the image-store
	// warning below and the replay must land on a clean transcript. Emitted only
	// here, after preflight and the guard passed, so a refused load leaves the
	// existing transcript untouched.
	s.events.Emit(output.NewConversationResetEvent(string(s.Mode()), s.Skills()))
	s.warnDroppedSubAgentOutputs(sess.SubAgentOutputs)
	s.warnMalformedSubAgentOutputs(record.malformedOutputNotes)

	s.bindImageStore(sess.ID, agent.NextImageIDFloor(sess.Lineage))

	if !applied.hasStoredDate {
		s.persistResumedSessionDate(sess, applied.sessionDate)
	}

	// Notify after releasing the lock: the listener is caller-supplied and may
	// re-enter the session.
	if applied.listener != nil {
		applied.listener(record.mode)
	}

	s.replayLoadedTranscript(applied.msgs, sess.SubAgentLedger)
	// Model restore warnings land after the replayed transcript: the saved
	// model choice, an ignored explicit startup choice, or the reason the
	// startup model was kept. Emitting them here also keeps a startup --resume
	// warning in the TUI's pre-start event queue instead of dropping it.
	for _, warning := range restored.warnings {
		s.events.Emit(output.NewConfigWarningEvent(warning))
	}
	// Lost sub-agents settle only after replay so their delivered event lands
	// after the replayed transcript, not before it.
	deliverLostSubAgents(applied.drv, sess.SubAgentLedger)

	// Emit a context-diagnostics event so the TUI can populate the sidebar
	// token bar and the status bar with the model's context budget.
	currentModel := SelectedModelConfig(s.deps.Config)
	contextWindow := currentModel.Advanced.Limits.ContextWindow
	if contextWindow <= 0 {
		contextWindow = s.resolveFallbackContextWindow()
	}
	promptTokens := estimateLoadedPromptTokens(ctx, currentModel.ID, applied.msgs)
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
