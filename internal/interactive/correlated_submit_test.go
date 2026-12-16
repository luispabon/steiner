package interactive

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/luispabon/steiner/internal/agent"
	"github.com/luispabon/steiner/internal/session"
)

func TestSubmitPromptCorrelatedEmptyPromptIsRejected(t *testing.T) {
	t.Parallel()
	s := testNewSession(t, Dependencies{})

	err := s.Handle(context.Background(), SubmitPrompt{SubmissionID: "sub-empty"})
	if !errors.Is(err, errSubmitPromptRejected) {
		t.Fatalf("SubmitPrompt(empty, tracked) = %v, want errSubmitPromptRejected", err)
	}
	if conv := s.Conversation(); len(conv) != 0 {
		t.Fatalf("conversation = %+v, want empty after a rejected prompt", conv)
	}

	if err := s.Handle(context.Background(), SubmitPrompt{}); err != nil {
		t.Fatalf("SubmitPrompt(empty, untracked) = %v, want nil", err)
	}
}

func TestSubmitPromptCorrelatedDriverReplacedIsRejected(t *testing.T) {
	t.Parallel()
	s := testNewSession(t, Dependencies{SessionStore: newMockSessionStore()})
	s.mu.Lock()
	s.submitSelectionHook = func() {
		// Replace the driver in the window between selection and admission, so
		// the prompt is never accepted by the driver that was selected.
		seedConversation(s, nil, agent.ConversationLineage{})
	}
	s.mu.Unlock()

	err := s.Handle(context.Background(), SubmitPrompt{Text: "tracked prompt", SubmissionID: "sub-stale"})
	if !errors.Is(err, errSubmitPromptRejected) {
		t.Fatalf("SubmitPrompt(tracked) = %v, want errSubmitPromptRejected", err)
	}
	for _, msg := range s.Conversation() {
		if msg.Content == "tracked prompt" {
			t.Fatal("the replaced driver received the prompt")
		}
	}
}

func TestSubmitPromptRefusedKeepsHistoryAndTitleEmpty(t *testing.T) {
	t.Parallel()
	var recorded []string
	s := testNewSession(t, Dependencies{
		SessionStore: newMockSessionStore(),
		HistoryWriter: &recordingHistoryWriter{recordFn: func(prompt string) error {
			recorded = append(recorded, prompt)
			return nil
		}},
	})
	s.mu.Lock()
	s.submitSelectionHook = func() {
		// Replace the driver in the window between selection and admission, so
		// the prompt is refused after selection and never reaches Submit.
		seedConversation(s, nil, agent.ConversationLineage{})
	}
	s.mu.Unlock()

	err := s.Handle(context.Background(), SubmitPrompt{Text: "refused prompt", SubmissionID: "sub-refused"})
	if !errors.Is(err, errSubmitPromptRejected) {
		t.Fatalf("SubmitPrompt(tracked) = %v, want errSubmitPromptRejected", err)
	}
	if len(recorded) != 0 {
		t.Fatalf("history recorded %v for a refused prompt, want none", recorded)
	}
	if got := s.SessionTitle(); got != "" {
		t.Fatalf("session title = %q for a refused prompt, want empty", got)
	}
}

func TestSubmitPromptRefusedByClosedDriverKeepsHistoryAndTitleEmpty(t *testing.T) {
	t.Parallel()
	var recorded []string
	s := testNewSession(t, Dependencies{
		SessionStore: newMockSessionStore(),
		HistoryWriter: &recordingHistoryWriter{recordFn: func(prompt string) error {
			recorded = append(recorded, prompt)
			return nil
		}},
	})
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	s.currentDriver().Close(ctx)

	err := s.Handle(context.Background(), SubmitPrompt{Text: "refused prompt", SubmissionID: "sub-closed"})
	if !errors.Is(err, errSubmitPromptRejected) {
		t.Fatalf("SubmitPrompt(closed) = %v, want errSubmitPromptRejected", err)
	}
	if len(recorded) != 0 {
		t.Fatalf("history recorded %v for a refused prompt, want none", recorded)
	}
	if got := s.SessionTitle(); got != "" {
		t.Fatalf("session title = %q for a refused prompt, want empty", got)
	}
}

func TestSubmitPromptCorrelatedMissingDriverIsRejected(t *testing.T) {
	t.Parallel()
	s := testNewSession(t, Dependencies{})
	s.mu.Lock()
	drv := s.driver.drv
	s.driver.drv = nil
	s.mu.Unlock()
	t.Cleanup(func() {
		s.mu.Lock()
		s.driver.drv = drv
		s.mu.Unlock()
	})

	err := s.Handle(context.Background(), SubmitPrompt{Text: "tracked prompt", SubmissionID: "sub-missing"})
	if !errors.Is(err, errSubmitPromptRejected) {
		t.Fatalf("SubmitPrompt(tracked) = %v, want errSubmitPromptRejected", err)
	}
	if err := s.Handle(context.Background(), SubmitPrompt{Text: "untracked prompt"}); err != nil {
		t.Fatalf("SubmitPrompt(untracked) = %v, want nil", err)
	}
}

func TestSubmitPromptCorrelatedClosedDriverIsRejected(t *testing.T) {
	t.Parallel()
	s := testNewSession(t, Dependencies{})
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	s.currentDriver().Close(ctx)

	err := s.Handle(context.Background(), SubmitPrompt{Text: "tracked prompt", SubmissionID: "sub-closed"})
	if !errors.Is(err, errSubmitPromptRejected) {
		t.Fatalf("SubmitPrompt(tracked) = %v, want errSubmitPromptRejected", err)
	}
	if err := s.Handle(context.Background(), SubmitPrompt{Text: "untracked prompt"}); err != nil {
		t.Fatalf("SubmitPrompt(untracked) = %v, want nil", err)
	}
}

// firstSaveStore records the title of the first Save of each session, so a
// test can tell what a run's initial save persisted.
type firstSaveStore struct {
	*mockSessionStore
	mu     sync.Mutex
	titles map[string]string
}

func newFirstSaveStore() *firstSaveStore {
	return &firstSaveStore{mockSessionStore: newMockSessionStore(), titles: make(map[string]string)}
}

func (s *firstSaveStore) Save(sess session.Session) error {
	s.mu.Lock()
	if _, seen := s.titles[sess.ID]; !seen {
		s.titles[sess.ID] = sess.Title
	}
	s.mu.Unlock()
	return s.mockSessionStore.Save(sess)
}

func (s *firstSaveStore) firstTitle(id string) (string, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	title, ok := s.titles[id]
	return title, ok
}

func TestSubmitPromptAcceptedTitleVisibleToFirstSave(t *testing.T) {
	t.Parallel()
	store := newFirstSaveStore()
	var recorded []string
	s := testNewSession(t, Dependencies{
		SessionStore: store,
		HistoryWriter: &recordingHistoryWriter{recordFn: func(prompt string) error {
			recorded = append(recorded, prompt)
			return nil
		}},
	})
	s.SetRunner(&inputRunner{run: func(_ context.Context, in RunInput) (RunResult, error) {
		return withAnswer(in, "done"), nil
	}})

	submitAndWait(t, s, "first prompt", nil)

	title, saved := store.firstTitle(s.SessionID())
	if !saved {
		t.Fatal("first prompt was not saved")
	}
	if want := session.TitleFromPrompt("first prompt"); title != want {
		t.Fatalf("first save title = %q, want %q", title, want)
	}
	if len(recorded) != 1 || recorded[0] != "first prompt" {
		t.Fatalf("history recorded %v, want the accepted prompt only", recorded)
	}
}
