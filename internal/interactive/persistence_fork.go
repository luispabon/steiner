package interactive

import (
	"context"
	"errors"
	"fmt"

	"github.com/luispabon/steiner/internal/agent"
	"github.com/luispabon/steiner/internal/output"
	"github.com/luispabon/steiner/internal/session"
)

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
