package interactive

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/luispabon/steiner/internal/agent"
	"github.com/luispabon/steiner/internal/output"
)

func TestSteerWithoutRunOrPhaseRejectsBeforeEnqueue(t *testing.T) {
	t.Parallel()
	var history []string
	s := testNewSession(t, Dependencies{HistoryWriter: &recordingHistoryWriter{recordFn: func(prompt string) error {
		history = append(history, prompt)
		return nil
	}}})
	steers := s.ActiveRunController().SteerQueue()

	err := s.Steer(context.Background(), SteerInput{ID: "steer-1", Text: "orphan"})
	if !errors.Is(err, ErrNoActiveRun) {
		t.Fatalf("Steer inactive = %v, want ErrNoActiveRun", err)
	}
	if got := steers.Len(); got != 0 {
		t.Fatalf("steer queue len = %d, want none for a rejected steer", got)
	}
	if len(history) != 0 {
		t.Fatalf("history = %v, want none for a rejected steer", history)
	}
}

type steerOrderLog struct {
	mu     sync.Mutex
	events []string
}

func (l *steerOrderLog) add(event string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.events = append(l.events, event)
}

func (l *steerOrderLog) snapshot() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return slices.Clone(l.events)
}

type steerOrderPhase struct {
	onNotify func()
}

func (p *steerOrderPhase) Submit(string, []agent.ImageBlock) {}
func (p *steerOrderPhase) NotifySteer() {
	if p.onNotify != nil {
		p.onNotify()
	}
}
func (p *steerOrderPhase) StopTurn()                      {}
func (p *steerOrderPhase) CancelAgent(string, bool) error { return nil }
func (p *steerOrderPhase) CancelAll() error               { return nil }

func TestSteerEnqueuesNotifiesThenRecordsHistoryWithIDs(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name       string
		in         SteerInput
		wantImages int
	}{
		{
			name: "text",
			in:   SteerInput{ID: "steer-text", Text: "steer this"},
		},
		{
			name: "image only",
			in: SteerInput{ID: "steer-image", Images: []agent.ImageBlock{
				{MediaType: "image/png", Data: "image-data"},
			}},
			wantImages: 1,
		},
		{
			name: "text and images",
			in: SteerInput{ID: "steer-both", Text: "look", Images: []agent.ImageBlock{
				{MediaType: "image/png", Data: "image-data"},
			}},
			wantImages: 1,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			log := &steerOrderLog{}
			s := testNewSession(t, Dependencies{HistoryWriter: &recordingHistoryWriter{recordFn: func(prompt string) error {
				log.add("history:" + prompt)
				return nil
			}}})
			steers := s.ActiveRunController().SteerQueue()
			phase := &steerOrderPhase{onNotify: func() {
				snap := steers.Snapshot()
				if len(snap) != 1 {
					log.add(fmt.Sprintf("notify:%d", len(snap)))
					return
				}
				log.add("notify:" + snap[0].ID)
			}}
			release := s.SetActivePhaseControl(phase)
			defer release()

			if err := s.Steer(context.Background(), tc.in); err != nil {
				t.Fatalf("Steer: %v", err)
			}
			want := []agent.SteerMessage{{ID: tc.in.ID, Text: tc.in.Text, Images: tc.in.Images}}
			if got := steers.Snapshot(); !reflect.DeepEqual(got, want) {
				t.Fatalf("queued steers = %+v, want %+v", got, want)
			}
			waitSettled(t, s)
			if got, wantEvents := log.snapshot(), []string{"notify:" + tc.in.ID, "history:" + tc.in.Text}; !slices.Equal(got, wantEvents) {
				t.Fatalf("call order = %v, want %v", got, wantEvents)
			}
		})
	}
}

func TestSteerBetweenOneshotPhasesWaitsForNextPhase(t *testing.T) {
	t.Parallel()
	s := testNewSession(t, Dependencies{})
	steers := s.ActiveRunController().SteerQueue()
	router := &PhaseRouter{}
	release := s.SetActivePhaseControl(router)

	if err := s.Steer(context.Background(), SteerInput{ID: "between-1", Text: "between"}); err != nil {
		t.Fatalf("Steer between phases: %v", err)
	}
	if got := steers.Len(); got != 1 {
		t.Fatalf("steer queue len = %d, want the between-phase steer queued", got)
	}

	phase := &recordingPhaseControl{}
	releasePhase := router.Register(phase)
	defer releasePhase()
	if err := s.Steer(context.Background(), SteerInput{ID: "during-1", Text: "during"}); err != nil {
		t.Fatalf("Steer during phase: %v", err)
	}
	if got, want := phase.got(), []string{"steer"}; !slices.Equal(got, want) {
		t.Fatalf("phase calls = %v, want %v", got, want)
	}
	snap := steers.Snapshot()
	if len(snap) != 2 || snap[0].ID != "between-1" || snap[1].ID != "during-1" {
		t.Fatalf("queued steers = %+v, want between-1 then during-1", snap)
	}
	waitSettled(t, s)

	release()
	err := s.Steer(context.Background(), SteerInput{Text: "after release"})
	if !errors.Is(err, ErrNoActiveRun) {
		t.Fatalf("Steer after phase release = %v, want ErrNoActiveRun", err)
	}
	if got := steers.Len(); got != 2 {
		t.Fatalf("steer queue len = %d, want rejected steer not queued", got)
	}
}

func TestWithdrawSubmissionRemovesBufferedPromptAndRejectsConsumedID(t *testing.T) {
	t.Parallel()
	s := testNewSession(t, Dependencies{})
	inputs := make(chan RunInput, 4)
	firstStarted := make(chan struct{})
	releaseFirst := make(chan struct{})
	var calls atomic.Int32
	s.SetRunner(&inputRunner{run: func(_ context.Context, in RunInput) (RunResult, error) {
		inputs <- in
		if calls.Add(1) == 1 {
			close(firstStarted)
			<-releaseFirst
		}
		return withAnswer(in, "answer"), nil
	}})

	if err := s.Handle(context.Background(), SubmitPrompt{Text: "first", SubmissionID: "p-1"}); err != nil {
		t.Fatalf("SubmitPrompt first: %v", err)
	}
	first := recv(t, inputs, "first run")
	if got := lastMessage(first.Conversation); !strings.HasSuffix(got, "first") {
		t.Fatalf("first run last message = %q, want the prompt", got)
	}
	<-firstStarted

	if err := s.Handle(context.Background(), SubmitPrompt{Text: "queued", SubmissionID: "p-2"}); err != nil {
		t.Fatalf("SubmitPrompt queued: %v", err)
	}
	if !s.WithdrawSubmission("p-2") {
		t.Fatal("WithdrawSubmission(p-2) = false, want true")
	}
	if s.WithdrawSubmission("p-2") {
		t.Fatal("second WithdrawSubmission(p-2) = true, want false")
	}
	if s.WithdrawSubmission("p-1") {
		t.Fatal("WithdrawSubmission(consumed prompt) = true, want false")
	}
	if s.WithdrawSubmission("") {
		t.Fatal("WithdrawSubmission(empty) = true, want false")
	}

	close(releaseFirst)
	waitSettled(t, s)
	if got := calls.Load(); got != 1 {
		t.Fatalf("runs = %d, want only the first run", got)
	}
	select {
	case in := <-inputs:
		t.Fatalf("unexpected second run for the withdrawn prompt: %+v", in)
	default:
	}
	for _, msg := range s.Conversation() {
		if strings.Contains(msg.Content, "queued") {
			t.Fatalf("conversation contains withdrawn prompt: %+v", msg)
		}
	}
}

func TestWithdrawSubmissionRemovesCorrelatedSteerAndPreservesOrder(t *testing.T) {
	t.Parallel()
	s := testNewSession(t, Dependencies{})
	inputs := make(chan RunInput, 4)
	firstStarted := make(chan struct{})
	releaseFirst := make(chan struct{})
	var calls atomic.Int32
	s.SetRunner(&inputRunner{run: func(_ context.Context, in RunInput) (RunResult, error) {
		inputs <- in
		if calls.Add(1) == 1 {
			close(firstStarted)
			<-releaseFirst
		}
		return withAnswer(in, "answer"), nil
	}})

	if err := s.Handle(context.Background(), SubmitPrompt{Text: "first"}); err != nil {
		t.Fatalf("SubmitPrompt: %v", err)
	}
	first := recv(t, inputs, "first run")
	if got := lastMessage(first.Conversation); !strings.HasSuffix(got, "first") {
		t.Fatalf("first run last message = %q, want the prompt", got)
	}
	<-firstStarted

	steers := s.ActiveRunController().SteerQueue()
	for _, in := range []SteerInput{
		{ID: "s-1", Text: "one"},
		{ID: "s-2", Text: "two"},
		{ID: "s-3", Text: "three"},
	} {
		if err := s.Steer(context.Background(), in); err != nil {
			t.Fatalf("Steer %s: %v", in.ID, err)
		}
	}
	if !s.WithdrawSubmission("s-2") {
		t.Fatal("WithdrawSubmission(s-2) = false, want true")
	}
	if s.WithdrawSubmission("s-2") {
		t.Fatal("second WithdrawSubmission(s-2) = true, want false")
	}
	if s.WithdrawSubmission("") {
		t.Fatal("WithdrawSubmission(empty) = true, want false")
	}
	snap := steers.Snapshot()
	if len(snap) != 2 || snap[0].ID != "s-1" || snap[1].ID != "s-3" {
		t.Fatalf("remaining steers = %+v, want s-1 then s-3", snap)
	}

	close(releaseFirst)
	second := recv(t, inputs, "second run for surviving steers")
	if got := lastMessage(second.Conversation); got != "one\n\nthree" {
		t.Fatalf("second run last message = %q, want surviving steers in order", got)
	}
	waitSettled(t, s)
	if got := calls.Load(); got != 2 {
		t.Fatalf("runs = %d, want the prompt run and one steer run", got)
	}
	if got := steers.Len(); got != 0 {
		t.Fatalf("steer queue len = %d, want 0 after delivery", got)
	}
}

func TestWithdrawSubmissionEmptyIDAndNoDriverSafe(t *testing.T) {
	t.Parallel()
	s := testNewSession(t, Dependencies{})
	if s.WithdrawSubmission("") {
		t.Fatal("WithdrawSubmission(empty) = true, want false")
	}
	if s.WithdrawSubmission("missing") {
		t.Fatal("WithdrawSubmission(missing) = true, want false")
	}
	var noDriver Session
	if noDriver.WithdrawSubmission("id") {
		t.Fatal("WithdrawSubmission on a session without a driver = true, want false")
	}
	if noDriver.WithdrawSubmission("") {
		t.Fatal("WithdrawSubmission(empty) on a session without a driver = true, want false")
	}
}

func TestWithdrawSubmissionRemovesPhaseOwnedSteer(t *testing.T) {
	t.Parallel()
	s := testNewSession(t, Dependencies{})
	steers := s.ActiveRunController().SteerQueue()
	release := s.SetActivePhaseControl(&recordingPhaseControl{})
	defer release()

	for _, in := range []SteerInput{
		{ID: "s-1", Text: "one"},
		{ID: "s-2", Text: "two"},
		{ID: "s-3", Text: "three"},
	} {
		if err := s.Steer(context.Background(), in); err != nil {
			t.Fatalf("Steer %s: %v", in.ID, err)
		}
	}
	if !s.WithdrawSubmission("s-2") {
		t.Fatal("WithdrawSubmission(s-2) during a phase = false, want true")
	}
	if s.WithdrawSubmission("s-2") {
		t.Fatal("second WithdrawSubmission(s-2) = true, want false")
	}
	if s.WithdrawSubmission("missing") {
		t.Fatal("WithdrawSubmission(missing) = true, want false")
	}
	snap := steers.Snapshot()
	if len(snap) != 2 || snap[0].ID != "s-1" || snap[1].ID != "s-3" {
		t.Fatalf("remaining steers = %+v, want s-1 then s-3", snap)
	}

	if got := steers.Drain(); len(got) != 2 {
		t.Fatalf("Drain() = %+v, want the two surviving steers", got)
	}
	if s.WithdrawSubmission("s-1") {
		t.Fatal("WithdrawSubmission(consumed steer) = true, want false")
	}
}

func TestSteerBlankRejectedBeforeEnqueue(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name    string
		in      SteerInput
		wantErr error
		queued  bool
	}{
		{
			name:    "tracked blank text",
			in:      SteerInput{ID: "blank-1", Text: "   "},
			wantErr: ErrBlankSteer,
		},
		{
			name:    "untracked blank text",
			in:      SteerInput{Text: ""},
			wantErr: ErrBlankSteer,
		},
		{
			name:    "untracked whitespace text",
			in:      SteerInput{Text: " \t\n "},
			wantErr: ErrBlankSteer,
		},
		{
			name: "tracked blank text with image",
			in: SteerInput{ID: "image-1", Images: []agent.ImageBlock{
				{MediaType: "image/png", Data: "image-data"},
			}},
			queued: true,
		},
		{
			name: "untracked blank text with image",
			in: SteerInput{Images: []agent.ImageBlock{
				{MediaType: "image/png", Data: "image-data"},
			}},
			queued: true,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s := testNewSession(t, Dependencies{})
			steers := s.ActiveRunController().SteerQueue()
			release := s.SetActivePhaseControl(&recordingPhaseControl{})
			defer release()

			err := s.Steer(context.Background(), tc.in)
			if !errors.Is(err, tc.wantErr) {
				t.Fatalf("Steer %+v = %v, want %v", tc.in, err, tc.wantErr)
			}
			if tc.wantErr != nil && errors.Is(err, ErrNoActiveRun) {
				t.Fatalf("Steer %+v = %v, want pre-enqueue rejection not classified as ErrNoActiveRun", tc.in, err)
			}
			if got := steers.Len(); tc.queued != (got > 0) {
				t.Fatalf("steer queue len = %d, want queued=%v", got, tc.queued)
			}
			if !tc.queued {
				waitSettled(t, s)
			}
		})
	}
}

func TestSteerPostEnqueueFailureIsAcceptedWarning(t *testing.T) {
	t.Parallel()
	first := errors.New("notify failed")
	second := errors.New("history failed")
	err := steerQueuedError([]error{first, second})
	var queued *SteerQueuedError
	if !errors.As(err, &queued) {
		t.Fatalf("steerQueuedError = %v, want *SteerQueuedError", err)
	}
	if !errors.Is(err, first) || !errors.Is(err, second) {
		t.Fatalf("steerQueuedError = %v, want both joined failures reachable", err)
	}
	if errors.Is(err, ErrNoActiveRun) || errors.Is(err, ErrBlankSteer) {
		t.Fatalf("steerQueuedError = %v, want an accepted-warning classification", err)
	}
	if got := (&SteerQueuedError{}).Error(); got != "steer queued" {
		t.Fatalf("empty SteerQueuedError.Error() = %q, want %q", got, "steer queued")
	}
	if steerQueuedError(nil) != nil {
		t.Fatal("steerQueuedError(nil) != nil, want nil")
	}
}

func TestSteerDuringActiveRunAfterFinalBoundaryStartsNextSequence(t *testing.T) {
	t.Parallel()
	var mu sync.Mutex
	var steerEvents []output.SteerReceivedEvent
	s := testNewSession(t, Dependencies{BaseEvents: output.SinkFunc(func(event output.Event) {
		payload, ok := event.Payload.(output.SteerReceivedEvent)
		if !ok {
			return
		}
		mu.Lock()
		steerEvents = append(steerEvents, payload)
		mu.Unlock()
	})})
	steers := s.ActiveRunController().SteerQueue()
	inputs := make(chan RunInput, 4)
	var calls atomic.Int32
	s.SetRunner(&inputRunner{run: func(_ context.Context, in RunInput) (RunResult, error) {
		inputs <- in
		if calls.Add(1) == 1 {
			// The runner is past its last boundary drain, while the
			// foreground sequence is still generating.
			if err := s.Steer(context.Background(), SteerInput{ID: "late-1", Text: "late steer"}); err != nil {
				t.Errorf("Steer during active run: %v", err)
			}
		}
		return withAnswer(in, "answer"), nil
	}})

	if err := s.Handle(context.Background(), SubmitPrompt{Text: "first"}); err != nil {
		t.Fatalf("SubmitPrompt: %v", err)
	}
	first := recv(t, inputs, "first run")
	if got := lastMessage(first.Conversation); !strings.HasSuffix(got, "first") {
		t.Fatalf("first run last message = %q, want the prompt", got)
	}
	second := recv(t, inputs, "second run for the late steer")
	if got := lastMessage(second.Conversation); !strings.HasSuffix(got, "late steer") {
		t.Fatalf("second run last message = %q, want the late steer", got)
	}
	waitSettled(t, s)

	if got := steers.Len(); got != 0 {
		t.Fatalf("steer queue len = %d, want 0 after delivery", got)
	}
	mu.Lock()
	events := slices.Clone(steerEvents)
	mu.Unlock()
	if len(events) != 1 || events[0].Text != "late steer" || !slices.Equal(events[0].SubmissionIDs, []string{"late-1"}) {
		t.Fatalf("steer received events = %+v, want late steer with ID late-1", events)
	}

	err := s.Steer(context.Background(), SteerInput{Text: "inactive"})
	if !errors.Is(err, ErrNoActiveRun) {
		t.Fatalf("Steer after settlement = %v, want ErrNoActiveRun", err)
	}
	if got := steers.Len(); got != 0 {
		t.Fatalf("steer queue len = %d, want none after settlement refusal", got)
	}
}
