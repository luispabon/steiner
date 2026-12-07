package interactive

import (
	"context"
	"fmt"

	"github.com/luispabon/steiner/internal/agent"
	"github.com/luispabon/steiner/internal/output"
	"github.com/luispabon/steiner/internal/prompt"
	"github.com/luispabon/steiner/internal/session"
)

// submitPrompt handles a user-submitted prompt during an interactive session.
// It records history, computes the skill blocks and, for a session's first
// prompt, the title, then queues the prompt on the conversation driver, which
// owns the conversation and starts the run.
func (s *Session) submitPrompt(ctx context.Context, text string, images []agent.ImageBlock, retiredRecoveryIDs []string) {
	s.recordHistory(text)

	// Skill content is injected only into the newly appended user message;
	// existing conversation messages are never rewritten.
	blocks := s.skillDeltaBlocks(ctx, s.Conversation())

	s.mu.Lock()
	drv := s.driver.drv
	selectionHook := s.submitSelectionHook
	s.mu.Unlock()
	if selectionHook != nil {
		selectionHook()
	}

	s.mu.Lock()
	if s.driver.drv != drv {
		s.mu.Unlock()
		return
	}
	// The driver took the prompt, so a restored item it resends is retired here.
	// A refusal never reaches this point and leaves the record offered.
	s.retireImageRecoveriesLocked(retiredRecoveryIDs)
	if s.deps.SessionStore != nil && len(s.conversation) == 0 && s.sessionTitle == "" {
		s.sessionTitle = session.TitleFromPrompt(text)
	}
	s.driverAdmissions++
	admissionHook := s.submitAdmissionHook
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		s.driverAdmissions--
		s.mu.Unlock()
	}()
	drv.Submit(text, images, agent.SubmitMeta{SkillBlocks: blocks})
	if admissionHook != nil {
		admissionHook()
	}
}

// retireImageRecoveries records the image recovery records a queued steer
// resubmits and drops them from the session lineage.
func (s *Session) retireImageRecoveries(ids []string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.retireImageRecoveriesLocked(ids)
}

// retireImageRecoveriesLocked records ids as resubmitted and removes their
// records from the session lineage. The caller must hold s.mu.
func (s *Session) retireImageRecoveriesLocked(ids []string) {
	for _, id := range ids {
		if id == "" {
			continue
		}
		if s.retiredImageRecoveries == nil {
			s.retiredImageRecoveries = make(map[string]struct{}, len(ids))
		}
		s.retiredImageRecoveries[id] = struct{}{}
	}
	s.lineage = s.withoutRetiredImageRecoveriesLocked(s.lineage)
}

// withoutRetiredImageRecoveries is withoutRetiredImageRecoveriesLocked for
// callers that do not hold s.mu.
func (s *Session) withoutRetiredImageRecoveries(lineage agent.ConversationLineage) agent.ConversationLineage {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.withoutRetiredImageRecoveriesLocked(lineage)
}

// withoutRetiredImageRecoveriesLocked returns lineage without the image recovery
// records this session has already resubmitted. A run reseeds its records from
// the driver's lineage, so a snapshot or run seed can carry a retired record
// back; it must never re-enter the session or reach disk again. Only the
// recovery records change. The caller must hold s.mu.
func (s *Session) withoutRetiredImageRecoveriesLocked(lineage agent.ConversationLineage) agent.ConversationLineage {
	if len(s.retiredImageRecoveries) == 0 || len(lineage.ImageRecoveries) == 0 {
		return lineage
	}
	kept := make([]agent.ImageRecoveryRecord, 0, len(lineage.ImageRecoveries))
	for _, record := range lineage.ImageRecoveries {
		if _, retired := s.retiredImageRecoveries[record.ID]; retired {
			continue
		}
		kept = append(kept, record)
	}
	if len(kept) == len(lineage.ImageRecoveries) {
		return lineage
	}
	lineage.ImageRecoveries = kept
	return lineage
}

// runSessionMeta is the identity metadata of a session, captured when a driver
// is retired so its last run can still be saved after the session moved on.
type runSessionMeta struct {
	id       string
	cacheKey string
	group    string
	title    string
	mode     string
	skills   []string
	modelID  string
	// sessionDate is the identity's date, kept so a retired driver's first save
	// stores it alongside the lineage.
	sessionDate prompt.SessionDate
	// modelRef and modelProvider describe the model identity active when the
	// driver was retired, so its first save keeps the resume selection.
	modelRef           string
	modelProvider      string
	reasoningOverrides map[string]session.ReasoningOverride
}

// sessionMetaLocked captures the live session identity. The caller must hold s.mu.
func (s *Session) sessionMetaLocked() runSessionMeta {
	modelRef, modelProvider, modelID := s.modelIdentityLocked()
	return runSessionMeta{
		id:                 s.sessionID,
		cacheKey:           s.promptCacheKey,
		group:              s.sessionGroup,
		title:              s.sessionTitle,
		mode:               string(s.mode),
		skills:             s.skills.Snapshot(),
		modelID:            modelID,
		modelRef:           modelRef,
		modelProvider:      modelProvider,
		reasoningOverrides: storedReasoningOverrides(s.reasoningOverrides),
		sessionDate:        s.sessionDate,
	}
}

// recordHistory persists text to prompt history and publishes the refreshed
// list so the TUI can recall it immediately.
func (s *Session) recordHistory(text string) {
	if s.deps.HistoryWriter == nil {
		return
	}
	if err := s.deps.HistoryWriter.Record(text); err != nil {
		s.events.Emit(output.NewContextDiagnosticsEvent(output.ContextDiagnosticsEvent{
			Kind:     "session_health",
			Severity: "warning",
			Notes:    []string{fmt.Sprintf("history record: %v", err)},
		}))
	}
	prompts, err := s.deps.HistoryWriter.Load()
	if err != nil {
		s.events.Emit(output.NewContextDiagnosticsEvent(output.ContextDiagnosticsEvent{
			Kind:     "session_health",
			Severity: "warning",
			Notes:    []string{fmt.Sprintf("history load: %v", err)},
		}))
		prompts = nil
	}
	s.events.Emit(output.NewHistoryLoadedEvent(prompts))
}

// cloneMessages returns a deep copy of a message slice.
func cloneMessages(messages []agent.Message) []agent.Message {
	return agent.CloneMessages(messages)
}
