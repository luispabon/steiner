package interactive

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/luispabon/steiner/internal/agent"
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
