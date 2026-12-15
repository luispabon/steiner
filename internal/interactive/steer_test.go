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
	if !errors.Is(err, errNoActiveRun) {
		t.Fatalf("Steer inactive = %v, want errNoActiveRun", err)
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
	if !errors.Is(err, errNoActiveRun) {
		t.Fatalf("Steer after phase release = %v, want errNoActiveRun", err)
	}
	if got := steers.Len(); got != 2 {
		t.Fatalf("steer queue len = %d, want rejected steer not queued", got)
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
	if !errors.Is(err, errNoActiveRun) {
		t.Fatalf("Steer after settlement = %v, want errNoActiveRun", err)
	}
	if got := steers.Len(); got != 0 {
		t.Fatalf("steer queue len = %d, want none after settlement refusal", got)
	}
}
