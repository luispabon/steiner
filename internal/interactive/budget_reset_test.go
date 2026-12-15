package interactive

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/luispabon/steiner/internal/agent"
)

// advisorResetRecorder records ResetAdvisorUses calls and whether the callback
// observed Session.mu held by the transition.
type advisorResetRecorder struct {
	session  *Session
	calls    atomic.Int64
	lockFree atomic.Bool
}

func (r *advisorResetRecorder) reset() {
	r.calls.Add(1)
	if r.session.mu.TryLock() {
		r.lockFree.Store(true)
		r.session.mu.Unlock()
	}
}

func (r *advisorResetRecorder) count() int { return int(r.calls.Load()) }

// newAdvisorResetSession builds a session whose advisor reset callback is
// recorded. The session is assigned to the recorder after construction, before
// any transition can invoke the callback.
func newAdvisorResetSession(t *testing.T, deps Dependencies) (*Session, *advisorResetRecorder) {
	t.Helper()
	rec := &advisorResetRecorder{}
	deps.ResetAdvisorUses = rec.reset
	s := testNewSession(t, deps)
	rec.session = s
	return s, rec
}

func okRunExecutor() *runExecutorFunc {
	return newRunExecutorFunc(func(_ context.Context, conv []agent.Message) (RunResult, error) {
		return RunResult{Conversation: append(slices.Clone(conv), agent.Message{Role: agent.MessageRoleAssistant, Content: "ok"})}, nil
	})
}

func TestClearConversationResetsAdvisorUses(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name         string
		sessionStore bool
	}{
		{name: "with session store", sessionStore: true},
		{name: "without session store"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			deps := Dependencies{}
			if tt.sessionStore {
				deps.SessionStore = newMockSessionStore()
			}
			s, rec := newAdvisorResetSession(t, deps)
			oldID := s.SessionID()

			if err := s.Handle(context.Background(), ClearConversation{}); err != nil {
				t.Fatalf("ClearConversation: %v", err)
			}
			if got := rec.count(); got != 1 {
				t.Fatalf("ResetAdvisorUses calls = %d, want 1", got)
			}
			if rec.lockFree.Load() {
				t.Error("ResetAdvisorUses ran without the session mutex held")
			}
			if tt.sessionStore && s.SessionID() == oldID {
				t.Fatal("clear with a store kept the session ID")
			}
			if !tt.sessionStore && s.SessionID() != oldID {
				t.Fatalf("clear without a store changed the session ID to %q", s.SessionID())
			}
		})
	}
}

func TestClearConversationRefusalsDoNotResetAdvisorUses(t *testing.T) {
	t.Parallel()
	t.Run("run in progress", func(t *testing.T) {
		t.Parallel()
		s, rec := newAdvisorResetSession(t, Dependencies{SessionStore: newMockSessionStore(), Config: guardTestConfig()})
		release := startBlockedRun(t, s)

		err := s.Handle(context.Background(), ClearConversation{})
		if !errors.Is(err, errRunInProgress) {
			t.Fatalf("ClearConversation during run = %v, want errRunInProgress", err)
		}
		if got := rec.count(); got != 0 {
			t.Fatalf("ResetAdvisorUses calls = %d, want 0", got)
		}
		close(release)
		waitSettled(t, s)
	})
	t.Run("pending sub-agents", func(t *testing.T) {
		t.Parallel()
		bg := &stubBackground{}
		s, rec := newAdvisorResetSession(t, Dependencies{SessionStore: newMockSessionStore(), Background: bg, Runner: okRunExecutor()})
		bg.setPendingStates(agent.SubAgentRunning)
		submitAndWait(t, s, "hi", nil)

		err := s.Handle(context.Background(), ClearConversation{})
		if err == nil || !strings.Contains(err.Error(), "still running") {
			t.Fatalf("ClearConversation with pending sub-agents = %v, want the shared pending refusal", err)
		}
		if got := rec.count(); got != 0 {
			t.Fatalf("ResetAdvisorUses calls = %d, want 0", got)
		}
	})
	t.Run("refused held clear", func(t *testing.T) {
		t.Parallel()
		bg := &stubBackground{}
		rec := &advisorResetRecorder{}
		s := testNewSession(t, Dependencies{
			SessionStore: newMockSessionStore(),
			Config:       guardTestConfig(),
			Runner:       okRunExecutor(),
			Background:   bg,
			ClearFinishedSubAgents: func(string) int {
				return 1
			},
			ResetAdvisorUses: rec.reset,
		})
		rec.session = s
		bg.setPendingStates(agent.SubAgentFinished)
		holdClearSession(t, s)

		err := s.Handle(context.Background(), ClearConversation{})
		if err == nil || !strings.Contains(err.Error(), "another scope") {
			t.Fatalf("ClearConversation with a refusing hook = %v, want a scope refusal", err)
		}
		if got := rec.count(); got != 0 {
			t.Fatalf("ResetAdvisorUses calls = %d, want 0", got)
		}
	})
}

func TestClearResetsAdvisorUsesAlongsideChildCleanup(t *testing.T) {
	t.Parallel()
	bg := &stubBackground{}
	hookCalls := 0
	rec := &advisorResetRecorder{}
	s := testNewSession(t, Dependencies{
		SessionStore: newMockSessionStore(),
		Config:       guardTestConfig(),
		Runner:       okRunExecutor(),
		Background:   bg,
		ClearFinishedSubAgents: func(string) int {
			hookCalls++
			bg.setPending()
			return 0
		},
		ResetAdvisorUses: rec.reset,
	})
	rec.session = s
	bg.setPendingStates(agent.SubAgentFinished)
	holdClearSession(t, s)

	if err := s.Handle(context.Background(), ClearConversation{}); err != nil {
		t.Fatalf("ClearConversation: %v", err)
	}
	if hookCalls != 1 {
		t.Fatalf("child cleanup hook calls = %d, want 1", hookCalls)
	}
	if got := rec.count(); got != 1 {
		t.Fatalf("ResetAdvisorUses calls = %d, want 1", got)
	}
	if got := len(bg.Pending()); got != 0 {
		t.Fatalf("pending sub-agents = %d, want 0 after clear", got)
	}
}

func TestLoadSessionResetsAdvisorUsesForDifferentSessionID(t *testing.T) {
	t.Parallel()
	store := newMockSessionStore()
	store.loadedSessions["other"] = savedUserSession("other", "other message")
	s, rec := newAdvisorResetSession(t, Dependencies{SessionStore: store})

	if err := s.Handle(context.Background(), LoadSession{SessionID: "other"}); err != nil {
		t.Fatalf("LoadSession: %v", err)
	}
	if got := s.SessionID(); got != "other" {
		t.Fatalf("session ID = %q, want other", got)
	}
	if got := rec.count(); got != 1 {
		t.Fatalf("ResetAdvisorUses calls = %d, want 1", got)
	}
	if rec.lockFree.Load() {
		t.Error("ResetAdvisorUses ran without the session mutex held")
	}
}

func TestLoadSessionSameSessionIDDoesNotResetAdvisorUses(t *testing.T) {
	t.Parallel()
	store := newMockSessionStore()
	s, rec := newAdvisorResetSession(t, Dependencies{SessionStore: store})
	id := s.SessionID()
	store.loadedSessions[id] = savedUserSession(id, "same message")

	if err := s.Handle(context.Background(), LoadSession{SessionID: id}); err != nil {
		t.Fatalf("LoadSession: %v", err)
	}
	if got := s.SessionID(); got != id {
		t.Fatalf("session ID = %q, want unchanged %q", got, id)
	}
	if got := rec.count(); got != 0 {
		t.Fatalf("ResetAdvisorUses calls = %d, want 0 for a same-ID load", got)
	}
}

func TestFailedAndRefusedLoadsDoNotResetAdvisorUses(t *testing.T) {
	t.Parallel()
	t.Run("missing session", func(t *testing.T) {
		t.Parallel()
		s, rec := newAdvisorResetSession(t, Dependencies{SessionStore: newMockSessionStore()})
		if err := s.Handle(context.Background(), LoadSession{SessionID: "does-not-exist"}); err == nil {
			t.Fatal("LoadSession of a missing session = nil, want error")
		}
		if got := rec.count(); got != 0 {
			t.Fatalf("ResetAdvisorUses calls = %d, want 0", got)
		}
	})
	t.Run("no session store", func(t *testing.T) {
		t.Parallel()
		s, rec := newAdvisorResetSession(t, Dependencies{})
		if err := s.Handle(context.Background(), LoadSession{SessionID: "other"}); err != nil {
			t.Fatalf("LoadSession without a store = %v, want nil", err)
		}
		if got := rec.count(); got != 0 {
			t.Fatalf("ResetAdvisorUses calls = %d, want 0", got)
		}
	})
	t.Run("pending sub-agents", func(t *testing.T) {
		t.Parallel()
		store := newMockSessionStore()
		store.loadedSessions["other"] = savedUserSession("other", "other message")
		bg := &stubBackground{}
		s, rec := newAdvisorResetSession(t, Dependencies{SessionStore: store, Background: bg, Runner: okRunExecutor()})
		bg.setPendingStates(agent.SubAgentRunning)
		submitAndWait(t, s, "hi", nil)

		err := s.Handle(context.Background(), LoadSession{SessionID: "other"})
		if err == nil || !strings.Contains(err.Error(), "still running") {
			t.Fatalf("LoadSession with pending sub-agents = %v, want the shared pending refusal", err)
		}
		if got := rec.count(); got != 0 {
			t.Fatalf("ResetAdvisorUses calls = %d, want 0", got)
		}
	})
	t.Run("admitted submission", func(t *testing.T) {
		t.Parallel()
		store := newMockSessionStore()
		store.loadedSessions["other"] = savedUserSession("other", "other message")
		s, rec := newAdvisorResetSession(t, Dependencies{SessionStore: store, Runner: okRunExecutor()})
		admitted := make(chan struct{})
		release := make(chan struct{})
		s.mu.Lock()
		s.submitAdmissionHook = func() {
			close(admitted)
			<-release
		}
		s.mu.Unlock()

		submitted := make(chan struct{})
		go func() {
			s.submitPrompt(context.Background(), SubmitPrompt{Text: "prompt"})
			close(submitted)
		}()
		<-admitted

		err := s.Handle(context.Background(), LoadSession{SessionID: "other"})
		if !errors.Is(err, errRunInProgress) {
			t.Fatalf("LoadSession during an admitted submit = %v, want errRunInProgress", err)
		}
		if got := rec.count(); got != 0 {
			t.Fatalf("ResetAdvisorUses calls = %d, want 0", got)
		}
		close(release)
		<-submitted
		waitSettled(t, s)
	})
}

func TestForkTransitionsResetAdvisorUses(t *testing.T) {
	t.Parallel()
	t.Run("fork current session", func(t *testing.T) {
		t.Parallel()
		s, rec := newAdvisorResetSession(t, Dependencies{SessionStore: newMockSessionStore(), Config: guardTestConfig()})
		parentID := s.SessionID()

		if err := s.Handle(context.Background(), ForkSession{}); err != nil {
			t.Fatalf("ForkSession: %v", err)
		}
		if s.SessionID() == parentID {
			t.Fatal("fork kept the parent session ID")
		}
		if got := rec.count(); got != 1 {
			t.Fatalf("ResetAdvisorUses calls = %d, want 1", got)
		}
	})
	t.Run("fork saved session", func(t *testing.T) {
		t.Parallel()
		store := newMockSessionStore()
		store.loadedSessions["parent"] = savedUserSession("parent", "parent message")
		s, rec := newAdvisorResetSession(t, Dependencies{SessionStore: store, Config: guardTestConfig()})

		if err := s.Handle(context.Background(), ForkSavedSession{SessionID: "parent"}); err != nil {
			t.Fatalf("ForkSavedSession: %v", err)
		}
		if got := s.SessionID(); got == "parent" {
			t.Fatal("fork saved session kept the parent session ID")
		}
		if got := rec.count(); got != 1 {
			t.Fatalf("ResetAdvisorUses calls = %d, want 1", got)
		}
	})
}

func TestRotationDoesNotResetAdvisorUses(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name   string
		action Action
	}{
		{name: "rotate", action: RotateSession{}},
		{name: "rotate with group", action: RotateSessionWithGroup{Group: "g"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			s, rec := newAdvisorResetSession(t, Dependencies{SessionStore: newMockSessionStore()})
			oldID := s.SessionID()

			if err := s.Handle(context.Background(), tt.action); err != nil {
				t.Fatalf("Handle(%T) = %v", tt.action, err)
			}
			if s.SessionID() == oldID {
				t.Fatal("rotation kept the session ID")
			}
			if got := rec.count(); got != 0 {
				t.Fatalf("ResetAdvisorUses calls = %d, want 0 for rotation", got)
			}
		})
	}
}

func TestOrdinaryTurnDoesNotResetAdvisorUses(t *testing.T) {
	t.Parallel()
	s, rec := newAdvisorResetSession(t, Dependencies{SessionStore: newMockSessionStore(), Runner: okRunExecutor()})

	submitAndWait(t, s, "hi", nil)
	if got := rec.count(); got != 0 {
		t.Fatalf("ResetAdvisorUses calls = %d, want 0 for an ordinary turn", got)
	}
}
