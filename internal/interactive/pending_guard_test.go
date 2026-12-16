package interactive

import (
	"context"
	"errors"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/luispabon/steiner/internal/agent"
	"github.com/luispabon/steiner/internal/provider"
	"github.com/luispabon/steiner/internal/session"
)

type stubBackground struct {
	mu      sync.Mutex
	pending []agent.PendingSubAgent
}

func (b *stubBackground) Pending() []agent.PendingSubAgent {
	b.mu.Lock()
	defer b.mu.Unlock()
	return slices.Clone(b.pending)
}

func (b *stubBackground) HasPending() bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return len(b.pending) > 0
}

func (b *stubBackground) MarkDelivered(ids []string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.pending = slices.DeleteFunc(b.pending, func(p agent.PendingSubAgent) bool {
		return slices.Contains(ids, "call-"+p.AgentID)
	})
}

func (b *stubBackground) Ledger() []agent.SubAgentLedgerEntry { return nil }

func (b *stubBackground) setPending(ids ...string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.pending = nil
	for _, id := range ids {
		b.pending = append(b.pending, agent.PendingSubAgent{AgentID: id, AgentType: "code"})
	}
}

func waitForWaiting(t *testing.T, s *Session) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if got, _ := s.currentDriver().State(); got == agent.DriverWaiting {
			return
		}
		time.Sleep(time.Millisecond)
	}
	got, _ := s.currentDriver().State()
	t.Fatalf("driver state = %q, want %q", got, agent.DriverWaiting)
}

func newWaitingSession(t *testing.T, runner runExecutor, bg *stubBackground) *Session {
	t.Helper()
	store := newMockSessionStore()
	store.loadedSessions["other"] = session.Session{ID: "other", Lineage: lineageOf(userMsg("other"))}
	s := testNewSession(t, Dependencies{SessionStore: store, Config: guardTestConfig(), Runner: runner, Background: bg})
	bg.setPending("a")
	submitAndWait(t, s, "hi", nil)
	waitForWaiting(t, s)
	return s
}

func TestGuardedActionsRefusedWhilePending(t *testing.T) {
	t.Parallel()
	bg := &stubBackground{}
	runner := newRunExecutorFunc(func(_ context.Context, conv []agent.Message) (RunResult, error) {
		return RunResult{Conversation: append(slices.Clone(conv), agent.Message{Role: agent.MessageRoleAssistant, Content: "ok"})}, nil
	})
	s := newWaitingSession(t, runner, bg)
	origID := s.SessionID()

	actions := []Action{
		LoadSession{SessionID: "other"},
		ForkSession{},
		ForkSavedSession{SessionID: "other"},
		ClearConversation{},
		RotateSession{},
		RotateSessionWithGroup{Group: "g"},
	}
	for _, a := range actions {
		err := s.Handle(context.Background(), a)
		if err == nil || !strings.Contains(err.Error(), "1 sub-agents still running; wait for them or stop them first") {
			t.Errorf("Handle(%T) = %v, want pending refusal", a, err)
		}
	}
	if s.SessionID() != origID {
		t.Errorf("session ID changed to %q while pending", s.SessionID())
	}

	bg.setPending()
	for _, a := range actions {
		if err := s.Handle(context.Background(), a); err != nil {
			t.Errorf("Handle(%T) without pending = %v", a, err)
		}
	}
}

type blockingLoadStore struct {
	sessionStore
	entered chan struct{}
	release chan struct{}
}

func (s *blockingLoadStore) Load(id string) (session.Session, error) {
	close(s.entered)
	<-s.release
	return s.sessionStore.Load(id)
}

func TestLoadSessionByIDPendingTransitionBeforeReplacement(t *testing.T) {
	t.Parallel()
	base := newMockSessionStore()
	base.loadedSessions["other"] = session.Session{ID: "other", Lineage: lineageOf(userMsg("other"))}
	store := &blockingLoadStore{
		sessionStore: base,
		entered:      make(chan struct{}),
		release:      make(chan struct{}),
	}
	bg := &stubBackground{}
	s := testNewSession(t, Dependencies{SessionStore: store, Background: bg})
	origID := s.SessionID()
	origDriver := s.currentDriver()
	origConversation := s.Conversation()

	loaded := make(chan error, 1)
	go func() { loaded <- s.LoadSessionByID(context.Background(), "other") }()
	<-store.entered
	bg.setPending("late")
	close(store.release)

	err := <-loaded
	if err == nil || !strings.Contains(err.Error(), "1 sub-agents still running; wait for them or stop them first") {
		t.Fatalf("LoadSessionByID() = %v, want pending refusal", err)
	}
	if got := s.SessionID(); got != origID {
		t.Fatalf("session ID changed to %q while pending", got)
	}
	if got := s.currentDriver(); got != origDriver {
		t.Fatal("driver changed while pending")
	}
	if got := s.Conversation(); !reflect.DeepEqual(got, origConversation) {
		t.Fatalf("conversation changed while pending: got %#v, want %#v", got, origConversation)
	}
}

func TestSubmitSelectedBeforeLoadCannotAdmitToRetiredDriver(t *testing.T) {
	t.Parallel()
	store := newMockSessionStore()
	store.loadedSessions["other"] = session.Session{ID: "other", Lineage: lineageOf(userMsg("other"))}
	runner := newRunExecutorFunc(func(_ context.Context, conv []agent.Message) (RunResult, error) {
		return RunResult{Conversation: conv}, nil
	})
	s := testNewSession(t, Dependencies{SessionStore: store, Runner: runner})
	selected := make(chan struct{})
	release := make(chan struct{})
	s.mu.Lock()
	s.submitSelectionHook = func() {
		close(selected)
		<-release
	}
	s.mu.Unlock()

	submitted := make(chan struct{})
	go func() {
		s.submitPrompt(context.Background(), SubmitPrompt{Text: "late prompt"})
		close(submitted)
	}()
	<-selected

	loaded := make(chan error, 1)
	go func() { loaded <- s.LoadSessionByID(context.Background(), "other") }()
	err := <-loaded
	if err != nil {
		t.Fatalf("LoadSessionByID() = %v, want load to replace before admission", err)
	}
	close(release)
	<-submitted
	if got := s.SessionID(); got != "other" {
		t.Fatalf("session ID = %q, want loaded session", got)
	}
	if got := s.Conversation(); len(got) != 1 || got[0].Content != "other" {
		t.Fatalf("conversation admitted late prompt: %#v", got)
	}
}

func TestSubmitAdmissionMakesConcurrentLoadRefuse(t *testing.T) {
	t.Parallel()
	store := newMockSessionStore()
	store.loadedSessions["other"] = session.Session{ID: "other", Lineage: lineageOf(userMsg("other"))}
	runner := newRunExecutorFunc(func(_ context.Context, conv []agent.Message) (RunResult, error) {
		return RunResult{Conversation: conv}, nil
	})
	s := testNewSession(t, Dependencies{SessionStore: store, Runner: runner})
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

	err := s.LoadSessionByID(context.Background(), "other")
	if err == nil || !strings.Contains(err.Error(), errRunInProgress.Error()) {
		t.Fatalf("LoadSessionByID() = %v, want admission refusal", err)
	}
	close(release)
	<-submitted
}

func TestLoadSessionByIDRefusedWhilePending(t *testing.T) {
	t.Parallel()
	bg := &stubBackground{}
	runner := newRunExecutorFunc(func(_ context.Context, conv []agent.Message) (RunResult, error) {
		return RunResult{Conversation: append(slices.Clone(conv), agent.Message{Role: agent.MessageRoleAssistant, Content: "ok"})}, nil
	})
	s := newWaitingSession(t, runner, bg)
	origID := s.SessionID()
	origDriver := s.currentDriver()
	origConversation := s.Conversation()

	err := s.LoadSessionByID(context.Background(), "other")
	if err == nil || !strings.Contains(err.Error(), "1 sub-agents still running; wait for them or stop them first") {
		t.Fatalf("LoadSessionByID() = %v, want pending refusal", err)
	}
	if got := s.SessionID(); got != origID {
		t.Fatalf("session ID changed to %q while pending", got)
	}
	if got := s.currentDriver(); got != origDriver {
		t.Fatal("driver changed while pending")
	}
	if got := s.Conversation(); !reflect.DeepEqual(got, origConversation) {
		t.Fatalf("conversation changed while pending: got %#v, want %#v", got, origConversation)
	}
}

func TestSetConversationRefusedWhilePending(t *testing.T) {
	bg := &stubBackground{}
	runner := newRunExecutorFunc(func(_ context.Context, conv []agent.Message) (RunResult, error) {
		return RunResult{Conversation: conv}, nil
	})
	s := newWaitingSession(t, runner, bg)
	original := s.Conversation()
	driver := s.currentDriver()
	state, _ := driver.State()
	bg.setPending("pending")

	s.SetConversation([]agent.Message{userMsg("replacement")})

	if got := s.currentDriver(); got != driver {
		t.Fatal("driver changed while sub-agents were pending")
	}
	if got := s.Conversation(); !reflect.DeepEqual(got, original) {
		t.Fatalf("conversation changed while pending: got %#v, want %#v", got, original)
	}
	if got, _ := driver.State(); got != state {
		t.Fatalf("driver state changed while pending: got %q, want %q", got, state)
	}
}

func TestRotateSessionDirectCallRefusedWhilePending(t *testing.T) {
	bg := &stubBackground{}
	runner := newRunExecutorFunc(func(_ context.Context, conv []agent.Message) (RunResult, error) {
		return RunResult{Conversation: conv}, nil
	})
	s := newWaitingSession(t, runner, bg)
	original := s.Conversation()
	driver := s.currentDriver()
	id := s.SessionID()
	bg.setPending("pending")

	err := s.rotateSession("group", true)
	if err == nil || !strings.Contains(err.Error(), "1 sub-agents still running; wait for them or stop them first") {
		t.Fatalf("rotateSession() = %v, want pending refusal", err)
	}
	s.mu.RLock()
	group := s.sessionGroup
	s.mu.RUnlock()
	if s.currentDriver() != driver || s.SessionID() != id || group != "" {
		t.Fatal("rotation mutated session while sub-agents were pending")
	}
	if got := s.Conversation(); !reflect.DeepEqual(got, original) {
		t.Fatalf("conversation changed while pending: got %#v, want %#v", got, original)
	}
}

func TestSelectedPromptCannotReachReplacedDriver(t *testing.T) {
	for _, tc := range []struct {
		name   string
		action Action
	}{
		{name: "clear", action: ClearConversation{}},
		{name: "rotate", action: RotateSession{}},
		{name: "set conversation", action: nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := testNewSession(t, Dependencies{SessionStore: newMockSessionStore(), Config: guardTestConfig()})
			selected := make(chan struct{})
			release := make(chan struct{})
			s.mu.Lock()
			s.submitSelectionHook = func() { close(selected); <-release }
			s.mu.Unlock()
			submitted := make(chan struct{})
			go func() { s.submitPrompt(context.Background(), SubmitPrompt{Text: "late prompt"}); close(submitted) }()
			<-selected
			if tc.name == "set conversation" {
				s.SetConversation([]agent.Message{userMsg("replacement")})
			} else if err := s.Handle(context.Background(), tc.action); err != nil {
				t.Fatalf("replacement: %v", err)
			}
			close(release)
			<-submitted
			for _, msg := range s.Conversation() {
				if msg.Content == "late prompt" {
					t.Fatal("selected stale driver received prompt")
				}
			}
		})
	}
}

func TestAdmittedPromptBlocksDriverReplacement(t *testing.T) {
	for _, tc := range []struct {
		name   string
		action Action
	}{
		{name: "clear", action: ClearConversation{}},
		{name: "rotate", action: RotateSession{}},
		{name: "set conversation", action: nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			runner := newRunExecutorFunc(func(_ context.Context, conv []agent.Message) (RunResult, error) {
				return RunResult{Conversation: conv}, nil
			})
			s := testNewSession(t, Dependencies{SessionStore: newMockSessionStore(), Config: guardTestConfig(), Runner: runner})
			s.SetConversation([]agent.Message{userMsg("original")})
			oldDriver := s.currentDriver()
			oldID := s.SessionID()
			admitted := make(chan struct{})
			release := make(chan struct{})
			s.mu.Lock()
			s.submitAdmissionHook = func() { close(admitted); <-release }
			s.mu.Unlock()
			submitted := make(chan struct{})
			go func() { s.submitPrompt(context.Background(), SubmitPrompt{Text: "prompt"}); close(submitted) }()
			<-admitted
			if tc.name == "set conversation" {
				s.SetConversation([]agent.Message{userMsg("replacement")})
			} else if err := s.Handle(context.Background(), tc.action); !errors.Is(err, errRunInProgress) {
				t.Fatalf("replacement error = %v, want errRunInProgress", err)
			}
			if s.currentDriver() != oldDriver || s.SessionID() != oldID {
				t.Fatal("driver replacement mutated session during admission")
			}
			close(release)
			<-submitted
			waitSettled(t, s)
		})
	}
}

func TestCompactionWhileWaitingRunsAndCompletionFollows(t *testing.T) {
	t.Parallel()
	bg := &stubBackground{}
	var mu sync.Mutex
	var runs [][]agent.Message
	runner := &inputRunner{run: func(_ context.Context, in RunInput) (RunResult, error) {
		mu.Lock()
		runs = append(runs, slices.Clone(in.Conversation))
		mu.Unlock()
		return withAnswer(in, "ok"), nil
	}}
	compacted := make(chan struct{})
	release := make(chan struct{})
	execer := &compactingRunner{inputRunner: runner, compact: func() []agent.Message {
		close(compacted)
		<-release
		return []agent.Message{{Role: agent.MessageRoleSummary, Content: "summary"}}
	}}
	s := testNewSession(t, Dependencies{SessionStore: newMockSessionStore(), Config: guardTestConfig(), Runner: execer, Background: bg})
	s.SetConversation(twoTurnConversation())
	bg.setPending("a")
	submitAndWait(t, s, "hi", nil)
	waitForWaiting(t, s)

	if err := s.Handle(context.Background(), TriggerManualCompaction{}); err != nil {
		t.Fatalf("compaction while waiting: %v", err)
	}
	<-compacted
	s.currentDriver().DeliverCompletions([]agent.SubAgentCompletion{{
		Seq: 1, ParentCallID: "call-a", AgentID: "a", AgentType: "code", Status: "complete", Body: `{"output":"done"}`,
	}})
	mu.Lock()
	n := len(runs)
	mu.Unlock()
	if n != 1 {
		t.Fatalf("runs during compaction = %d, want 1", n)
	}
	close(release)
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		mu.Lock()
		n = len(runs)
		mu.Unlock()
		if n == 2 {
			break
		}
		time.Sleep(time.Millisecond)
	}
	waitSettled(t, s)

	conv := s.Conversation()
	if conv[0].Content != "summary" {
		t.Fatalf("conversation[0] = %q, want summary", conv[0].Content)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(runs) != 2 || runs[1][0].Content != "summary" {
		t.Fatalf("completion run did not follow the compaction: %d runs", len(runs))
	}
}

type compactingRunner struct {
	*inputRunner
	compact func() []agent.Message
}

func (c *compactingRunner) CompactWithLineage(context.Context, []agent.Message, agent.ConversationLineage, agent.LastMainRequest, []provider.ToolSpec, string) ([]agent.Message, bool, bool, error) {
	return c.compact(), false, true, nil
}

func TestReplacementRefusedWithQueuedPrompt(t *testing.T) {
	t.Parallel()
	s := testNewSession(t, Dependencies{SessionStore: newMockSessionStore(), Config: guardTestConfig()})
	release := startBlockedRun(t, s)
	defer close(release)
	if err := s.Handle(context.Background(), SubmitPrompt{Text: "queued"}); err != nil {
		t.Fatalf("SubmitPrompt queued: %v", err)
	}
	if !s.currentDriver().Busy() {
		t.Fatal("driver is not busy with queued prompt")
	}
	originalID, originalDriver := s.SessionID(), s.currentDriver()
	if err := s.Handle(context.Background(), RotateSession{}); !errors.Is(err, errRunInProgress) {
		t.Fatalf("RotateSession with queued prompt = %v, want errRunInProgress", err)
	}
	if s.SessionID() != originalID || s.currentDriver() != originalDriver {
		t.Fatal("refused rotation changed session")
	}
}

func TestReplacementRefusedDuringManualCompaction(t *testing.T) {
	t.Parallel()
	entered := make(chan struct{})
	release := make(chan struct{})
	execer := &compactingRunner{inputRunner: &inputRunner{run: func(_ context.Context, in RunInput) (RunResult, error) {
		return withAnswer(in, "ok"), nil
	}}, compact: func() []agent.Message {
		close(entered)
		<-release
		return []agent.Message{{Role: agent.MessageRoleSummary, Content: "summary"}}
	}}
	s := testNewSession(t, Dependencies{SessionStore: newMockSessionStore(), Config: guardTestConfig(), Runner: execer})
	s.SetConversation(twoTurnConversation())
	if err := s.Handle(context.Background(), TriggerManualCompaction{}); err != nil {
		t.Fatalf("TriggerManualCompaction: %v", err)
	}
	select {
	case <-entered:
	case <-time.After(10 * time.Second):
		t.Fatal("manual compaction did not start")
	}
	originalID, originalDriver := s.SessionID(), s.currentDriver()
	if err := s.Handle(context.Background(), ClearConversation{}); !errors.Is(err, errRunInProgress) {
		t.Fatalf("ClearConversation during compaction = %v, want errRunInProgress", err)
	}
	if s.SessionID() != originalID || s.currentDriver() != originalDriver {
		t.Fatal("refused clear changed session")
	}
	close(release)
	waitSettled(t, s)
	if err := s.Handle(context.Background(), ClearConversation{}); err != nil {
		t.Fatalf("ClearConversation after compaction: %v", err)
	}
}

func TestManualCompactionAdmissionClosingDriverCompletes(t *testing.T) {
	t.Parallel()
	s := testNewSession(t, Dependencies{SessionStore: newMockSessionStore(), Config: guardTestConfig()})
	admitted := make(chan struct{})
	release := make(chan struct{})
	s.mu.Lock()
	drv := s.driver.drv
	s.manualAdmissionHook = func() {
		close(admitted)
		<-release
	}
	s.mu.Unlock()
	completed := make(chan struct{}, 1)
	handled := make(chan error, 1)
	go func() {
		handled <- s.Handle(context.Background(), TriggerManualCompaction{Done: func() {
			_, _ = drv.State()
			completed <- struct{}{}
		}})
	}()
	<-admitted
	drv.Close(context.Background())
	close(release)
	if err := <-handled; err != nil {
		t.Fatalf("TriggerManualCompaction: %v", err)
	}
	select {
	case <-completed:
	case <-time.After(10 * time.Second):
		t.Fatal("completion did not run after closing-driver refusal")
	}
}

func TestManualCompactionGeneratingRefusalDoesNotComplete(t *testing.T) {
	t.Parallel()
	s := testNewSession(t, Dependencies{Config: guardTestConfig()})
	release := startBlockedRun(t, s)
	defer close(release)
	completed := make(chan struct{}, 1)
	err := s.Handle(context.Background(), TriggerManualCompaction{Done: func() { completed <- struct{}{} }})
	if !errors.Is(err, errRunInProgress) {
		t.Fatalf("compaction while generating = %v, want errRunInProgress", err)
	}
	select {
	case <-completed:
		t.Fatal("completion ran for a request refused before driver admission")
	default:
	}
}

func TestManualCompactionAdmissionBlocksReplacement(t *testing.T) {
	t.Parallel()
	store := newMockSessionStore()
	s := testNewSession(t, Dependencies{SessionStore: store, Config: guardTestConfig()})
	admitted := make(chan struct{})
	release := make(chan struct{})
	s.mu.Lock()
	s.manualAdmissionHook = func() {
		close(admitted)
		<-release
	}
	s.mu.Unlock()
	originalID, originalDriver := s.SessionID(), s.currentDriver()
	compactionResult := make(chan error, 1)
	go func() {
		compactionResult <- s.Handle(context.Background(), TriggerManualCompaction{})
	}()
	<-admitted
	if err := s.Handle(context.Background(), RotateSession{}); !errors.Is(err, errRunInProgress) {
		t.Fatalf("RotateSession during manual compaction admission = %v, want errRunInProgress", err)
	}
	if s.SessionID() != originalID || s.currentDriver() != originalDriver {
		t.Fatal("refused rotation changed session")
	}
	close(release)
	if err := <-compactionResult; err != nil {
		t.Fatalf("TriggerManualCompaction: %v", err)
	}
	waitSettled(t, s)
	if err := s.Handle(context.Background(), RotateSession{}); err != nil {
		t.Fatalf("RotateSession after enqueue: %v", err)
	}
}

func TestCompactionWhileGeneratingRefused(t *testing.T) {
	t.Parallel()
	s := testNewSession(t, Dependencies{Config: guardTestConfig()})
	release := startBlockedRun(t, s)
	defer close(release)
	err := s.Handle(context.Background(), TriggerManualCompaction{})
	if !errors.Is(err, errRunInProgress) {
		t.Fatalf("compaction while generating = %v, want errRunInProgress", err)
	}
}
