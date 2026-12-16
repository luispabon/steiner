package interactive

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/luispabon/steiner/internal/agent"
	"github.com/luispabon/steiner/internal/output"
	"github.com/luispabon/steiner/internal/prompt"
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
