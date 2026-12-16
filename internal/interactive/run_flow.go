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
// It computes the skill blocks and queues the prompt on the conversation driver,
// which owns the conversation and starts the run. A session's first prompt
// records its title before the driver takes the prompt, because the driver's
// first save runs as soon as it starts, and a refused submission resets the
// title this call set. History is recorded only once the driver accepts the
// prompt, so a refused submission leaves it untouched. It reports whether the
// driver queued the prompt, so Handle can refuse a correlated submission its
// host tracks.
func (s *Session) submitPrompt(ctx context.Context, a SubmitPrompt) bool {
	if a.SubmissionID != "" && a.Text == "" && len(a.Images) == 0 {
		return false
	}

	// Skill content is injected only into the newly appended user message;
	// existing conversation messages are never rewritten.
	blocks := s.skillDeltaBlocks(ctx, s.Conversation())

	s.mu.Lock()
	drv := s.driver.drv
	if drv == nil {
		s.mu.Unlock()
		return false
	}
	selectionHook := s.submitSelectionHook
	s.mu.Unlock()
	if selectionHook != nil {
		selectionHook()
	}

	s.mu.Lock()
	if s.driver.drv != drv {
		s.mu.Unlock()
		return false
	}
	// The driver took the prompt, so a restored item it resends is retired here.
	// A refusal never reaches this point and leaves the record offered.
	s.retireImageRecoveriesLocked(a.RetiredImageRecoveryIDs)
	firstPromptTitle := s.reserveFirstPromptTitleLocked(a.Text)
	s.driverAdmissions++
	admissionHook := s.submitAdmissionHook
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		s.driverAdmissions--
		s.mu.Unlock()
	}()
	accepted := drv.Submit(a.Text, a.Images, agent.SubmitMeta{SkillBlocks: blocks, SubmissionID: a.SubmissionID})
	if !accepted {
		s.releaseFirstPromptTitle(firstPromptTitle)
	}
	if accepted {
		s.recordHistory(a.Text)
	}
	if admissionHook != nil {
		admissionHook()
	}
	return accepted
}

// reserveFirstPromptTitleLocked sets and returns the session title derived from
// the first prompt, or "" when none is needed. The driver's first save runs as
// soon as it takes the prompt, so the title has to be in place before Submit,
// not after it returns. The caller must hold s.mu.
func (s *Session) reserveFirstPromptTitleLocked(text string) string {
	if s.deps.SessionStore == nil || len(s.conversation) > 0 || s.sessionTitle != "" {
		return ""
	}
	title := session.TitleFromPrompt(text)
	if title == "" {
		return ""
	}
	s.sessionTitle = title
	return title
}

// releaseFirstPromptTitle resets a title reserved by
// reserveFirstPromptTitleLocked after a refused submission, unless the title has
// changed since.
func (s *Session) releaseFirstPromptTitle(title string) {
	if title == "" {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.sessionTitle == title {
		s.sessionTitle = ""
	}
}

// retireImageRecoveriesLocked records ids as resubmitted by the current session
// identity and removes their records from the session lineage. A submission
// that never reaches this point leaves the records offered. The caller must
// hold s.mu.
func (s *Session) retireImageRecoveriesLocked(ids []string) {
	if len(ids) == 0 {
		return
	}
	retired := s.retiredImageRecoveriesForLocked(s.sessionID)
	for _, id := range ids {
		if id == "" {
			continue
		}
		retired[id] = struct{}{}
	}
	s.lineage = s.withoutRetiredImageRecoveriesForLocked(s.sessionID, s.lineage)
}

// retiredImageRecoveriesForLocked returns the retired record-ID set of one
// session identity, creating it on first use. The caller must hold s.mu.
func (s *Session) retiredImageRecoveriesForLocked(sessionID string) map[string]struct{} {
	if s.retiredImageRecoveries == nil {
		s.retiredImageRecoveries = make(map[string]map[string]struct{})
	}
	retired := s.retiredImageRecoveries[sessionID]
	if retired == nil {
		retired = make(map[string]struct{})
		s.retiredImageRecoveries[sessionID] = retired
	}
	return retired
}

// withoutRetiredImageRecoveries is withoutRetiredImageRecoveriesForLocked for
// the live session identity and callers that do not hold s.mu.
func (s *Session) withoutRetiredImageRecoveries(lineage agent.ConversationLineage) agent.ConversationLineage {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.withoutRetiredImageRecoveriesForLocked(s.sessionID, lineage)
}

// withoutRetiredImageRecoveriesForLocked returns lineage without the image
// recovery records sessionID has already resubmitted. A run reseeds its records
// from the driver's lineage, so a snapshot or run seed can carry a retired record
// back; it must never re-enter that session or reach disk under it again. Only
// the recovery records change. The caller must hold s.mu.
func (s *Session) withoutRetiredImageRecoveriesForLocked(sessionID string, lineage agent.ConversationLineage) agent.ConversationLineage {
	retired := s.retiredImageRecoveries[sessionID]
	if len(retired) == 0 || len(lineage.ImageRecoveries) == 0 {
		return lineage
	}
	kept := make([]agent.ImageRecoveryRecord, 0, len(lineage.ImageRecoveries))
	for _, record := range lineage.ImageRecoveries {
		if _, ok := retired[record.ID]; ok {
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
	// threadID and projectRoot are the identity's conversation thread and
	// stored thread project root, kept so a retired driver's save stores them
	// instead of reading the live session's fields after it moved on.
	threadID    string
	projectRoot string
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
		threadID:           s.threadID,
		projectRoot:        s.threadProjectRoot,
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
