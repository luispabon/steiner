package interactive

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/luispabon/steiner/internal/agent"
	"github.com/luispabon/steiner/internal/config"
	"github.com/luispabon/steiner/internal/output"
	"github.com/luispabon/steiner/internal/prompt"
	"github.com/luispabon/steiner/internal/session"
	"github.com/luispabon/steiner/internal/skill"
	"github.com/luispabon/steiner/internal/tool"
)

type handoffSaveBarrierStore struct {
	inner   *mockSessionStore
	entered chan session.Session
	release chan struct{}
	block   atomic.Bool
}

func newHandoffSaveBarrierStore() *handoffSaveBarrierStore {
	return &handoffSaveBarrierStore{
		inner:   newMockSessionStore(),
		entered: make(chan session.Session, 1),
		release: make(chan struct{}),
	}
}

func (s *handoffSaveBarrierStore) Save(saved session.Session) error {
	if s.block.Load() {
		s.entered <- saved
		<-s.release
	}
	return s.inner.Save(saved)
}

func (s *handoffSaveBarrierStore) Load(id string) (session.Session, error) {
	return s.inner.Load(id)
}

func (s *handoffSaveBarrierStore) List() ([]session.IndexEntry, error) {
	return s.inner.List()
}

func (s *handoffSaveBarrierStore) ReadHistory(id string) (string, error) {
	return s.inner.ReadHistory(id)
}

func TestAcceptedWorkflowHandoffWaitRunsIncludesSettlementSave(t *testing.T) {
	store := newHandoffSaveBarrierStore()
	requested := make(chan struct{}, 1)
	s := testNewSession(t, Dependencies{
		SessionStore: store,
		BaseEvents: output.SinkFunc(func(event output.Event) {
			if event.Type == output.EventTypeWorkflowHandoffRequested {
				requested <- struct{}{}
			}
		}),
		Config: guardTestConfig(),
	})
	oldID := s.SessionID()
	prompt := "prepare handoff"
	requestStarted := make(chan struct{})
	resumeRunner := make(chan struct{})
	returnTransition := tool.WorkflowHandoffTransition{Next: "implement", Target: ".steiner/plans/step-2"}
	s.SetRunner(newRunExecutorFunc(func(ctx context.Context, conv []agent.Message) (RunResult, error) {
		responder := s.WorkflowHandoffResponder(s.EventSink())
		response, err := responder.RequestWorkflowHandoff(ctx, tool.WorkflowHandoffRequest{
			Next: returnTransition.Next, Target: returnTransition.Target, Message: "approved",
		})
		if err != nil {
			return RunResult{}, err
		}
		if !response.Accepted {
			return RunResult{}, errors.New("workflow handoff was not accepted")
		}
		close(requestStarted)
		// Fixture only: model the tool path's early stop event. Production
		// StopReason ordering is not proven by this test.
		s.EventSink().Emit(output.NewStopReasonEvent(1, "workflow_handoff", nil))
		<-resumeRunner
		final := append(append([]agent.Message(nil), conv...), agent.Message{Role: agent.MessageRoleAssistant, Content: "final handoff turn"})
		return RunResult{Conversation: final, WorkflowHandoff: &returnTransition}, nil
	}))

	if err := s.Handle(context.Background(), SubmitPrompt{Text: prompt}); err != nil {
		t.Fatalf("SubmitPrompt: %v", err)
	}
	select {
	case <-requested:
	case <-time.After(10 * time.Second):
		t.Fatal("workflow handoff request was not emitted")
	}
	if err := s.Handle(context.Background(), SubmitWorkflowHandoff{Decision: "accept"}); err != nil {
		t.Fatalf("accept workflow handoff: %v", err)
	}
	select {
	case <-requestStarted:
	case <-time.After(10 * time.Second):
		t.Fatal("accepted workflow handoff did not reach runner barrier")
	}

	// The runner is waiting to return its accepted result, so this refusal
	// proves clear is blocked during generation, not during saving.
	if err := s.Handle(context.Background(), ClearConversation{}); !errors.Is(err, errRunInProgress) {
		t.Fatalf("ClearConversation during generation = %v, want errRunInProgress", err)
	}
	if s.SessionID() != oldID || s.PromptCacheKey() != oldID {
		t.Fatal("refused clear changed session identity or cache key")
	}
	store.block.Store(true)
	ctx, cancel := context.WithCancel(context.Background())
	waited := make(chan bool, 1)
	go func() { waited <- s.WaitRuns(ctx) }()
	close(resumeRunner)

	var finalSaved session.Session
	select {
	case finalSaved = <-store.entered:
	case <-time.After(10 * time.Second):
		cancel()
		t.Fatal("final session save did not reach barrier")
	}
	if finalSaved.ID != oldID {
		t.Fatalf("save ID = %q, want original ID %q", finalSaved.ID, oldID)
	}
	if got := finalSaved.Lineage.FullMessages(); len(got) == 0 || got[len(got)-1].Content != "final handoff turn" {
		t.Fatalf("save lineage = %+v, want final handoff turn", got)
	}
	cancel()
	select {
	case result := <-waited:
		if result {
			t.Fatal("WaitRuns returned settled while the final save was blocked")
		}
	case <-time.After(10 * time.Second):
		cancel()
		t.Fatal("WaitRuns did not return when its context was cancelled during save")
	}
	cancel()

	close(store.release)
	ctx, cancel = context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if !s.WaitRuns(ctx) {
		t.Fatal("WaitRuns returned false after final save completed")
	}

	if err := s.Handle(context.Background(), ClearConversation{}); err != nil {
		t.Fatalf("ClearConversation after settlement: %v", err)
	}
	newID := s.SessionID()
	if newID == oldID || s.PromptCacheKey() != newID {
		t.Fatalf("cleared session identity = %q, cache key = %q, want fresh matching identity", newID, s.PromptCacheKey())
	}
	if got := s.Conversation(); len(got) != 0 {
		t.Fatalf("cleared conversation = %+v, want empty", got)
	}
	if got := s.lineage.FullMessages(); len(got) != 0 {
		t.Fatalf("cleared lineage = %+v, want empty", got)
	}

	store.inner.mu.Lock()
	saved, ok := store.inner.savedSessions[oldID]
	_, newIdentitySaved := store.inner.savedSessions[newID]
	store.inner.mu.Unlock()
	if !ok || saved.ID != oldID {
		t.Fatalf("final source save under old ID = %v, ID %q", ok, saved.ID)
	}
	if newIdentitySaved {
		t.Fatal("final handoff history was saved under the cleared identity")
	}
	if got := saved.Lineage.FullMessages(); len(got) == 0 || got[len(got)-1].Content != "final handoff turn" {
		t.Fatalf("saved final lineage = %+v, want final handoff turn", got)
	}

}

func conversationContains(conv []agent.Message, content string) bool {
	for _, msg := range conv {
		if msg.Content == content {
			return true
		}
	}
	return false
}

func handoffSettlementConfig() config.Config {
	return config.Config{
		Providers: map[string]config.ProviderConfig{"local": {}},
		Models: config.ModelsConfig{
			Effective: config.EffectiveModelAssignments{DefaultModel: "current", ActiveOrchestratorModel: "current"},
			Definitions: map[string]config.ModelConfig{
				"current":  {Provider: "local", ID: "current-model"},
				"selected": {Provider: "local", ID: "selected-model"},
			},
		},
	}
}

type handoffImageSessionStore struct {
	onBind func(sessionID string)
}

func (s *handoffImageSessionStore) BindSession(sessionID string, _ int) error {
	if s.onBind != nil {
		s.onBind(sessionID)
	}
	return nil
}

func (s *handoffImageSessionStore) CopySession(string, string) error { return nil }

func TestSettleWorkflowHandoffFullOrder(t *testing.T) {
	t.Parallel()
	var mu sync.Mutex
	var order []string
	var switchSessionID, switchThreadID, switchModel string
	var switchConversation, launchConversation []agent.Message
	var launchModel string
	var userInputIDs []string

	firstStarted := make(chan struct{})
	releaseFirst := make(chan struct{})
	var runnerCalls atomic.Int32
	var s *Session
	runner := newRunExecutorFunc(func(_ context.Context, conv []agent.Message) (RunResult, error) {
		if runnerCalls.Add(1) == 1 {
			close(firstStarted)
			<-releaseFirst
		} else {
			model := s.CurrentModelAlias()
			mu.Lock()
			launchConversation = cloneMessages(conv)
			launchModel = model
			order = append(order, "launch")
			mu.Unlock()
		}
		return RunResult{Conversation: append(cloneMessages(conv), agent.Message{Role: agent.MessageRoleAssistant, Content: "answer"})}, nil
	})
	sink := output.SinkFunc(func(event output.Event) {
		payload, ok := event.Payload.(output.UserInputEvent)
		if !ok {
			return
		}
		mu.Lock()
		userInputIDs = append(userInputIDs, payload.SubmissionID)
		order = append(order, "ack")
		mu.Unlock()
	})
	s = testNewSession(t, Dependencies{
		SessionStore: newMockSessionStore(),
		Config:       handoffSettlementConfig(),
		Runner:       runner,
		BaseEvents:   sink,
		OnEffectiveAssignmentsChanged: func(effective config.EffectiveModelAssignments) {
			sid := s.SessionID()
			tid := s.ThreadID()
			conv := s.Conversation()
			mu.Lock()
			switchSessionID = sid
			switchThreadID = tid
			switchConversation = conv
			switchModel = effective.ActiveOrchestratorModel
			order = append(order, "switch")
			mu.Unlock()
		},
	})
	seedConversation(s, []agent.Message{userMsg("old context")}, lineageOf(userMsg("old context")))
	oldID := s.SessionID()
	oldThread := s.ThreadID()

	if err := s.Handle(context.Background(), SubmitPrompt{Text: "prepare handoff"}); err != nil {
		t.Fatalf("SubmitPrompt: %v", err)
	}
	select {
	case <-firstStarted:
	case <-time.After(10 * time.Second):
		t.Fatal("accepted handoff run did not start")
	}

	result := make(chan error, 1)
	go func() {
		result <- s.SettleWorkflowHandoff(context.Background(), WorkflowHandoffLaunch{
			Next: "review", Target: "plans/step", Submission: "do next", ModelAlias: "selected", SubmissionID: "sub-next",
		})
	}()
	select {
	case err := <-result:
		t.Fatalf("settlement returned while the run was active: %v", err)
	case <-time.After(50 * time.Millisecond):
	}
	if got := s.SessionID(); got != oldID {
		t.Fatalf("session ID before settlement = %q, want %q", got, oldID)
	}
	if got := s.ThreadID(); got != oldThread {
		t.Fatalf("thread ID before settlement = %q, want %q", got, oldThread)
	}
	if got := s.CurrentModelAlias(); got != "current" {
		t.Fatalf("model while waiting = %q, want current", got)
	}
	if !conversationContains(s.Conversation(), "old context") {
		t.Fatalf("conversation while waiting = %+v, want the old context", s.Conversation())
	}

	close(releaseFirst)
	select {
	case err := <-result:
		if err != nil {
			t.Fatalf("SettleWorkflowHandoff: %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("settlement did not return after the run settled")
	}
	waitSettled(t, s)

	newID := s.SessionID()
	if newID == oldID {
		t.Fatal("settlement did not clear the session identity")
	}
	if got := s.ThreadID(); got != oldThread {
		t.Fatalf("thread ID after clear = %q, want preserved %q", got, oldThread)
	}
	if got := s.CurrentModelAlias(); got != "selected" {
		t.Fatalf("model after settlement = %q, want selected", got)
	}

	mu.Lock()
	gotOrder := slices.Clone(order)
	gotSwitchSessionID := switchSessionID
	gotSwitchThreadID := switchThreadID
	gotSwitchModel := switchModel
	gotSwitchConversation := cloneMessages(switchConversation)
	gotLaunchConversation := cloneMessages(launchConversation)
	gotLaunchModel := launchModel
	gotUserInputIDs := slices.Clone(userInputIDs)
	mu.Unlock()

	if want := []string{"switch", "ack", "launch"}; !slices.Equal(gotOrder, want) {
		t.Fatalf("settlement order = %v, want %v", gotOrder, want)
	}
	if gotSwitchSessionID != newID {
		t.Fatalf("session ID at switch = %q, want cleared ID %q", gotSwitchSessionID, newID)
	}
	if gotSwitchThreadID != oldThread {
		t.Fatalf("thread ID at switch = %q, want preserved %q", gotSwitchThreadID, oldThread)
	}
	if gotSwitchModel != "selected" {
		t.Fatalf("model at switch = %q, want selected", gotSwitchModel)
	}
	if len(gotSwitchConversation) != 0 {
		t.Fatalf("conversation at switch = %+v, want cleared", gotSwitchConversation)
	}
	if len(gotLaunchConversation) != 1 || gotLaunchConversation[0].Content != "do next" {
		t.Fatalf("launch conversation = %+v, want only the literal submission", gotLaunchConversation)
	}
	if gotLaunchModel != "selected" {
		t.Fatalf("model at launch = %q, want selected", gotLaunchModel)
	}
	if want := []string{"sub-next"}; !slices.Equal(gotUserInputIDs, want) {
		t.Fatalf("user input acknowledgements = %v, want %v", gotUserInputIDs, want)
	}
	for _, msg := range s.Conversation() {
		if strings.Contains(msg.Content, "old context") {
			t.Fatalf("old conversation survived settlement: %+v", s.Conversation())
		}
	}
}

func TestSettleWorkflowHandoffInvalidModelLeavesConversationAndIdentity(t *testing.T) {
	t.Parallel()
	var mu sync.Mutex
	var ran []string
	s := testNewSession(t, Dependencies{
		SessionStore: newMockSessionStore(),
		Config:       handoffSettlementConfig(),
		Runner: newRunExecutorFunc(func(_ context.Context, conv []agent.Message) (RunResult, error) {
			mu.Lock()
			ran = append(ran, conv[len(conv)-1].Content)
			mu.Unlock()
			return RunResult{Conversation: cloneMessages(conv)}, nil
		}),
	})
	seedConversation(s, []agent.Message{userMsg("keep me")}, lineageOf(userMsg("keep me")))
	oldID := s.SessionID()
	oldThread := s.ThreadID()

	err := s.SettleWorkflowHandoff(context.Background(), WorkflowHandoffLaunch{
		Next: "review", Target: "plans/step", Submission: "should not run", ModelAlias: "missing-model", SubmissionID: "sub-1",
	})
	var handoffErr *WorkflowHandoffError
	if !errors.As(err, &handoffErr) {
		t.Fatalf("error = %v, want *WorkflowHandoffError", err)
	}
	if handoffErr.Stage != WorkflowHandoffStageValidate || handoffErr.Cleared || handoffErr.ModelSwitched {
		t.Fatalf("handoff error = %+v, want validate with no completed stages", handoffErr)
	}
	if !strings.Contains(err.Error(), "invalid selected handoff model") {
		t.Fatalf("error = %q, want invalid model message", err)
	}
	if got := s.CurrentModelAlias(); got != "current" {
		t.Fatalf("model = %q, want current", got)
	}
	if s.SessionID() != oldID || s.ThreadID() != oldThread {
		t.Fatalf("identity changed: id %q thread %q, want %q/%q", s.SessionID(), s.ThreadID(), oldID, oldThread)
	}
	if got := s.Conversation(); len(got) != 1 || got[0].Content != "keep me" {
		t.Fatalf("conversation = %+v, want preserved", got)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(ran) != 0 {
		t.Fatalf("runner calls = %v, want none", ran)
	}
}

func TestSettleWorkflowHandoffLiteralVersusSkill(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name             string
		launch           WorkflowHandoffLaunch
		wantContent      func(t *testing.T) string
		wantMode         config.ExecutionMode
		wantSkills       []string
		wantSubmissionID string
	}{
		{
			name: "literal submission",
			launch: WorkflowHandoffLaunch{
				Next: "review", Target: "plans/step", Submission: "literal body", SubmissionID: "lit-1",
			},
			wantContent: func(t *testing.T) string {
				t.Helper()
				return prompt.ModeNotice(config.ExecutionModePlan) + "\n\nliteral body"
			},
			wantMode:         config.ExecutionModePlan,
			wantSubmissionID: "lit-1",
		},
		{
			name: "skill invocation",
			launch: WorkflowHandoffLaunch{
				Next: "review", Target: "plans/step", SubmissionID: "skill-1",
			},
			wantContent: func(t *testing.T) string {
				t.Helper()
				body := prompt.PrependSkillBlocks([]string{activationBlock(t, "review", "REVIEW BODY")}, "/review plans/step")
				return prompt.ModeNotice(config.ExecutionModeBuild) + "\n\n" + body
			},
			wantMode:         config.ExecutionModeBuild,
			wantSkills:       []string{"review"},
			wantSubmissionID: "skill-1",
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var mu sync.Mutex
			var userInputIDs []string
			cfg := handoffSettlementConfig()
			cfg.Modes.Default = config.ExecutionModePlan
			runner := &recordingRunner{}
			loader := &fakeSkillLoader{skills: map[string]skill.Skill{
				"review": {Name: "review", Content: "REVIEW BODY"},
			}}
			s := testNewSession(t, Dependencies{
				SessionStore: newMockSessionStore(),
				Config:       cfg,
				Runner:       runner,
				SkillNames:   []string{"review"},
				SkillLoader:  loader,
				BaseEvents: output.SinkFunc(func(event output.Event) {
					payload, ok := event.Payload.(output.UserInputEvent)
					if !ok {
						return
					}
					mu.Lock()
					userInputIDs = append(userInputIDs, payload.SubmissionID)
					mu.Unlock()
				}),
			})
			seedConversation(s, []agent.Message{userMsg("old context")}, lineageOf(userMsg("old context")))

			if err := s.SettleWorkflowHandoff(context.Background(), tc.launch); err != nil {
				t.Fatalf("SettleWorkflowHandoff: %v", err)
			}
			waitSettled(t, s)

			if got, want := runner.lastUserContent(t), tc.wantContent(t); got != want {
				t.Fatalf("submitted content =\n%q\nwant\n%q", got, want)
			}
			if got := s.Mode(); got != tc.wantMode {
				t.Fatalf("mode = %q, want %q", got, tc.wantMode)
			}
			if got := s.skills.Snapshot(); !slices.Equal(got, tc.wantSkills) {
				t.Fatalf("enabled skills = %v, want %v", got, tc.wantSkills)
			}
			mu.Lock()
			gotIDs := slices.Clone(userInputIDs)
			mu.Unlock()
			if !slices.Equal(gotIDs, []string{tc.wantSubmissionID}) {
				t.Fatalf("user input acknowledgements = %v, want [%s]", gotIDs, tc.wantSubmissionID)
			}
		})
	}
}

func TestSettleWorkflowHandoffCancellationBeforeClearLeavesConversationIntact(t *testing.T) {
	t.Parallel()
	var runs atomic.Int32
	s := testNewSession(t, Dependencies{
		SessionStore: newMockSessionStore(),
		Config:       handoffSettlementConfig(),
		Runner: newRunExecutorFunc(func(_ context.Context, conv []agent.Message) (RunResult, error) {
			runs.Add(1)
			return RunResult{Conversation: cloneMessages(conv)}, nil
		}),
	})
	seedConversation(s, []agent.Message{userMsg("keep me")}, lineageOf(userMsg("keep me")))
	oldID := s.SessionID()
	oldThread := s.ThreadID()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	err := s.SettleWorkflowHandoff(ctx, WorkflowHandoffLaunch{
		Next: "review", Target: "plans/step", Submission: "should not run", ModelAlias: "selected", SubmissionID: "sub-1",
	})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("error = %v, want context.Canceled", err)
	}
	var handoffErr *WorkflowHandoffError
	if !errors.As(err, &handoffErr) {
		t.Fatalf("error = %v, want *WorkflowHandoffError", err)
	}
	if handoffErr.Stage != WorkflowHandoffStageWait || handoffErr.Cleared || handoffErr.ModelSwitched {
		t.Fatalf("handoff error = %+v, want wait with no completed stages", handoffErr)
	}
	if got := s.CurrentModelAlias(); got != "current" {
		t.Fatalf("model = %q, want current", got)
	}
	if s.SessionID() != oldID || s.ThreadID() != oldThread {
		t.Fatalf("identity changed: id %q thread %q, want %q/%q", s.SessionID(), s.ThreadID(), oldID, oldThread)
	}
	if got := s.Conversation(); len(got) != 1 || got[0].Content != "keep me" {
		t.Fatalf("conversation = %+v, want preserved", got)
	}
	if got := runs.Load(); got != 0 {
		t.Fatalf("runner calls = %d, want none", got)
	}
}

func TestSettleWorkflowHandoffCancellationAfterClearSkipsLaunch(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(context.Background())
	imageStore := &handoffImageSessionStore{}
	var runs atomic.Int32
	s := testNewSession(t, Dependencies{
		SessionStore: newMockSessionStore(),
		Config:       handoffSettlementConfig(),
		ImageStore:   imageStore,
		Runner: newRunExecutorFunc(func(_ context.Context, conv []agent.Message) (RunResult, error) {
			runs.Add(1)
			return RunResult{Conversation: cloneMessages(conv)}, nil
		}),
	})
	seedConversation(s, []agent.Message{userMsg("old")}, lineageOf(userMsg("old")))
	oldID := s.SessionID()
	imageStore.onBind = func(string) { cancel() }

	err := s.SettleWorkflowHandoff(ctx, WorkflowHandoffLaunch{
		Next: "review", Target: "plans/step", Submission: "should not run", ModelAlias: "selected", SubmissionID: "sub-1",
	})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("error = %v, want context.Canceled", err)
	}
	var handoffErr *WorkflowHandoffError
	if !errors.As(err, &handoffErr) {
		t.Fatalf("error = %v, want *WorkflowHandoffError", err)
	}
	if handoffErr.Stage != WorkflowHandoffStageLaunch || !handoffErr.Cleared || !handoffErr.ModelSwitched {
		t.Fatalf("handoff error = %+v, want launch after clear and model switch", handoffErr)
	}
	if s.SessionID() == oldID {
		t.Fatal("cancel after clear did not keep cleared identity")
	}
	if got := s.Conversation(); len(got) != 0 {
		t.Fatalf("conversation = %+v, want cleared", got)
	}
	if got := s.CurrentModelAlias(); got != "selected" {
		t.Fatalf("model = %q, want selected", got)
	}
	if got := runs.Load(); got != 0 {
		t.Fatalf("runner calls = %d, want none", got)
	}
}

func TestSettleWorkflowHandoffSwitchFailureAfterClearReportsPartialClear(t *testing.T) {
	t.Parallel()
	imageStore := &handoffImageSessionStore{}
	var runs atomic.Int32
	s := testNewSession(t, Dependencies{
		SessionStore: newMockSessionStore(),
		Config:       handoffSettlementConfig(),
		ImageStore:   imageStore,
		Runner: newRunExecutorFunc(func(_ context.Context, conv []agent.Message) (RunResult, error) {
			runs.Add(1)
			return RunResult{Conversation: cloneMessages(conv)}, nil
		}),
	})
	seedConversation(s, []agent.Message{userMsg("old")}, lineageOf(userMsg("old")))
	oldID := s.SessionID()
	oldThread := s.ThreadID()
	// BindSession runs during clear, after pre-clear validation, so removing
	// the validated alias forces the switch to fail after the clear landed.
	imageStore.onBind = func(string) {
		delete(s.deps.Config.Models.Definitions, "selected")
	}

	err := s.SettleWorkflowHandoff(context.Background(), WorkflowHandoffLaunch{
		Next: "review", Target: "plans/step", Submission: "should not run", ModelAlias: "selected", SubmissionID: "sub-1",
	})
	var handoffErr *WorkflowHandoffError
	if !errors.As(err, &handoffErr) {
		t.Fatalf("error = %v, want *WorkflowHandoffError", err)
	}
	if handoffErr.Stage != WorkflowHandoffStageSwitchModel || !handoffErr.Cleared || handoffErr.ModelSwitched {
		t.Fatalf("handoff error = %+v, want switch failure with cleared conversation", handoffErr)
	}
	if !strings.Contains(err.Error(), "conversation was cleared") {
		t.Fatalf("error = %q, want partial-clear context", err)
	}
	if s.SessionID() == oldID {
		t.Fatal("switch failure did not leave the cleared identity")
	}
	if got := s.ThreadID(); got != oldThread {
		t.Fatalf("thread ID = %q, want preserved %q", got, oldThread)
	}
	if got := s.Conversation(); len(got) != 0 {
		t.Fatalf("conversation = %+v, want cleared", got)
	}
	if got := s.CurrentModelAlias(); got != "current" {
		t.Fatalf("model = %q, want current after refused switch", got)
	}
	if got := runs.Load(); got != 0 {
		t.Fatalf("runner calls = %d, want none", got)
	}
}

func TestSettleWorkflowHandoffRefusesActiveOneshotPhase(t *testing.T) {
	t.Parallel()
	var runs atomic.Int32
	s := testNewSession(t, Dependencies{
		SessionStore: newMockSessionStore(),
		Config:       handoffSettlementConfig(),
		Runner: newRunExecutorFunc(func(_ context.Context, conv []agent.Message) (RunResult, error) {
			runs.Add(1)
			return RunResult{Conversation: cloneMessages(conv)}, nil
		}),
	})
	seedConversation(s, []agent.Message{userMsg("keep me")}, lineageOf(userMsg("keep me")))
	release := s.SetActivePhaseControl(&recordingPhaseControl{})
	defer release()
	oldID := s.SessionID()

	err := s.SettleWorkflowHandoff(context.Background(), WorkflowHandoffLaunch{
		Next: "review", Target: "plans/step", ModelAlias: "selected", SubmissionID: "sub-1",
	})
	var handoffErr *WorkflowHandoffError
	if !errors.As(err, &handoffErr) {
		t.Fatalf("error = %v, want *WorkflowHandoffError", err)
	}
	if handoffErr.Stage != WorkflowHandoffStageValidate || handoffErr.Cleared || handoffErr.ModelSwitched {
		t.Fatalf("handoff error = %+v, want validate with no completed stages", handoffErr)
	}
	if !strings.Contains(err.Error(), "oneshot is active") {
		t.Fatalf("error = %q, want oneshot refusal", err)
	}
	if s.SessionID() != oldID {
		t.Fatalf("session ID changed to %q", s.SessionID())
	}
	if got := s.Conversation(); len(got) != 1 || got[0].Content != "keep me" {
		t.Fatalf("conversation = %+v, want preserved", got)
	}
	if got := s.CurrentModelAlias(); got != "current" {
		t.Fatalf("model = %q, want current", got)
	}
	if got := runs.Load(); got != 0 {
		t.Fatalf("runner calls = %d, want none", got)
	}
}

func TestSettleWorkflowHandoffDriverBusyRefusalPreservesConversation(t *testing.T) {
	t.Parallel()
	var runs atomic.Int32
	s := testNewSession(t, Dependencies{
		SessionStore: newMockSessionStore(),
		Config:       handoffSettlementConfig(),
		Runner: newRunExecutorFunc(func(_ context.Context, conv []agent.Message) (RunResult, error) {
			runs.Add(1)
			return RunResult{Conversation: cloneMessages(conv)}, nil
		}),
	})
	seedConversation(s, []agent.Message{userMsg("keep me")}, lineageOf(userMsg("keep me")))
	// A queued prompt that never enters the runner keeps the driver busy after
	// WaitRuns sees no tracked run goroutine.
	s.mu.Lock()
	s.driverAdmissions++
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		s.driverAdmissions--
		s.mu.Unlock()
	}()
	oldID := s.SessionID()

	err := s.SettleWorkflowHandoff(context.Background(), WorkflowHandoffLaunch{
		Next: "review", Target: "plans/step", ModelAlias: "selected", SubmissionID: "sub-1",
	})
	if !errors.Is(err, errRunInProgress) {
		t.Fatalf("error = %v, want errRunInProgress", err)
	}
	var handoffErr *WorkflowHandoffError
	if !errors.As(err, &handoffErr) {
		t.Fatalf("error = %v, want *WorkflowHandoffError", err)
	}
	if handoffErr.Stage != WorkflowHandoffStageValidate || handoffErr.Cleared || handoffErr.ModelSwitched {
		t.Fatalf("handoff error = %+v, want validate with no completed stages", handoffErr)
	}
	if s.SessionID() != oldID {
		t.Fatalf("session ID changed to %q", s.SessionID())
	}
	if got := s.Conversation(); len(got) != 1 || got[0].Content != "keep me" {
		t.Fatalf("conversation = %+v, want preserved", got)
	}
	if got := s.CurrentModelAlias(); got != "current" {
		t.Fatalf("model = %q, want current", got)
	}
	if got := runs.Load(); got != 0 {
		t.Fatalf("runner calls = %d, want none", got)
	}
}

func TestSettleWorkflowHandoffAcceptedSkillWarningIsNotLaunchFailure(t *testing.T) {
	t.Parallel()
	loadErr := errors.New("skill body unreadable")
	var mu sync.Mutex
	var userInputs []output.UserInputEvent
	runner := &recordingRunner{}
	s := testNewSession(t, Dependencies{
		SessionStore: newMockSessionStore(),
		Config:       handoffSettlementConfig(),
		Runner:       runner,
		SkillNames:   []string{"review"},
		SkillLoader:  &fakeSkillLoader{errs: map[string]error{"review": loadErr}},
		BaseEvents: output.SinkFunc(func(event output.Event) {
			payload, ok := event.Payload.(output.UserInputEvent)
			if !ok {
				return
			}
			mu.Lock()
			userInputs = append(userInputs, payload)
			mu.Unlock()
		}),
	})
	seedConversation(s, []agent.Message{userMsg("old context")}, lineageOf(userMsg("old context")))
	oldID := s.SessionID()

	err := s.SettleWorkflowHandoff(context.Background(), WorkflowHandoffLaunch{
		Next: "review", Target: "plans/step", ModelAlias: "selected", SubmissionID: "skill-1",
	})
	if err == nil {
		t.Fatal("SettleWorkflowHandoff = nil, want the queued skill warning")
	}
	var handoffErr *WorkflowHandoffError
	if errors.As(err, &handoffErr) {
		t.Fatalf("error = %v, want the accepted-launch warning instead of a stage failure", err)
	}
	var warning *WorkflowHandoffLaunchWarning
	if !errors.As(err, &warning) {
		t.Fatalf("error = %v (%T), want *WorkflowHandoffLaunchWarning", err, err)
	}
	if !warning.Cleared || !warning.ModelSwitched {
		t.Fatalf("warning = %+v, want the cleared and switched launch metadata", warning)
	}
	var queued *SkillInvocationQueuedError
	if !errors.As(err, &queued) {
		t.Fatalf("error = %v, want to keep the queued warning matchable", err)
	}
	if !errors.Is(err, loadErr) {
		t.Fatalf("error = %v, want to wrap the skill load cause", err)
	}
	if got, want := err.Error(), "workflow handoff launch accepted with warnings: skill invocation queued with warnings: load skill review: skill body unreadable"; got != want {
		t.Fatalf("error text = %q, want %q", got, want)
	}

	waitSettled(t, s)
	if s.SessionID() == oldID {
		t.Fatal("accepted warning launch did not keep the cleared identity")
	}
	if got := s.CurrentModelAlias(); got != "selected" {
		t.Fatalf("model = %q, want selected", got)
	}
	if got := s.Mode(); got != config.ExecutionModeBuild {
		t.Fatalf("mode = %q, want build after the skill invocation", got)
	}
	if len(runner.convos) != 1 {
		t.Fatalf("runner calls = %d, want the prompt queued once", len(runner.convos))
	}
	if got := runner.lastUserContent(t); !strings.Contains(got, "/review plans/step") {
		t.Fatalf("submitted content = %q, want the literal slash text", got)
	}
	if conversationContains(s.Conversation(), "old context") {
		t.Fatalf("old conversation survived the accepted warning launch: %+v", s.Conversation())
	}
	mu.Lock()
	gotInputs := slices.Clone(userInputs)
	mu.Unlock()
	if len(gotInputs) != 1 || gotInputs[0].SubmissionID != "skill-1" {
		t.Fatalf("user input acknowledgements = %+v, want one with the invocation ID", gotInputs)
	}
}

func TestWorkflowHandoffLaunchErrorClassification(t *testing.T) {
	t.Parallel()
	loadErr := errors.New("load skill review: missing")
	submitErr := errors.New("submit prompt refused")
	queued := classifySkillInvocationErrors([]error{loadErr}, nil)
	tests := []struct {
		name         string
		err          error
		wantWarning  bool
		wantSwitched bool
		wantErr      error
		wantStage    WorkflowHandoffStage
	}{
		{
			name:        "queued skill warning without model switch",
			err:         queued,
			wantWarning: true,
			wantErr:     loadErr,
		},
		{
			name:         "queued skill warning after model switch",
			err:          queued,
			wantWarning:  true,
			wantSwitched: true,
			wantErr:      loadErr,
		},
		{
			name:      "submit refusal stays a launch failure",
			err:       submitErr,
			wantErr:   submitErr,
			wantStage: WorkflowHandoffStageLaunch,
		},
		{
			name:      "skill warning joined with a submit refusal stays a launch failure",
			err:       classifySkillInvocationErrors([]error{loadErr}, submitErr),
			wantErr:   submitErr,
			wantStage: WorkflowHandoffStageLaunch,
		},
		{
			name:      "cancellation stays a launch failure",
			err:       context.Canceled,
			wantErr:   context.Canceled,
			wantStage: WorkflowHandoffStageLaunch,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			err := workflowHandoffLaunchError(tc.err, tc.wantSwitched)
			var warning *WorkflowHandoffLaunchWarning
			gotWarning := errors.As(err, &warning)
			if gotWarning != tc.wantWarning {
				t.Fatalf("errors.As(*WorkflowHandoffLaunchWarning) = %v, want %v (error %v)", gotWarning, tc.wantWarning, err)
			}
			var handoffErr *WorkflowHandoffError
			gotStage := errors.As(err, &handoffErr)
			if gotStage != !tc.wantWarning {
				t.Fatalf("errors.As(*WorkflowHandoffError) = %v, want %v (error %v)", gotStage, !tc.wantWarning, err)
			}
			if !errors.Is(err, tc.wantErr) {
				t.Fatalf("error = %v, want to match %v", err, tc.wantErr)
			}
			if tc.wantWarning {
				if !warning.Cleared || warning.ModelSwitched != tc.wantSwitched {
					t.Fatalf("warning = %+v, want cleared with model switched %v", warning, tc.wantSwitched)
				}
				return
			}
			if handoffErr.Stage != tc.wantStage || !handoffErr.Cleared || handoffErr.ModelSwitched != tc.wantSwitched {
				t.Fatalf("handoff error = %+v, want stage %q after clear with model switched %v", handoffErr, tc.wantStage, tc.wantSwitched)
			}
		})
	}
}

func TestWorkflowHandoffLaunchWarningWithoutCause(t *testing.T) {
	t.Parallel()
	err := &WorkflowHandoffLaunchWarning{}
	if got, want := err.Error(), "workflow handoff launch accepted with warnings"; got != want {
		t.Fatalf("Error() = %q, want %q", got, want)
	}
	if err.Unwrap() != nil {
		t.Fatalf("Unwrap() = %v, want nil", err.Unwrap())
	}
}

func TestWorkflowHandoffErrorMessageIncludesStage(t *testing.T) {
	t.Parallel()
	cause := errors.New("boom")
	err := &WorkflowHandoffError{Stage: WorkflowHandoffStageClear, Err: fmt.Errorf("clear: %w", cause)}
	if !errors.Is(err, cause) {
		t.Fatalf("errors.Is(err, cause) = false, want true")
	}
	if !strings.Contains(err.Error(), "workflow handoff clear") {
		t.Fatalf("error = %q, want stage in message", err)
	}
}
