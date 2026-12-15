package agent

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/luispabon/steiner/internal/output"
)

// drainEvents collects every event the driver emitted once its loop has joined.
func (h *driverHarness) drainEvents() []output.Event {
	h.t.Helper()
	var events []output.Event
	for {
		select {
		case e := <-h.events:
			events = append(events, e)
		default:
			return events
		}
	}
}

// userInputEvents returns the user input payloads among events, in order.
func userInputEvents(events []output.Event) []output.UserInputEvent {
	var payloads []output.UserInputEvent
	for _, e := range events {
		if p, ok := e.Payload.(output.UserInputEvent); ok {
			payloads = append(payloads, p)
		}
	}
	return payloads
}

// steerReceivedEvents returns the steer received payloads among events, in
// order.
func steerReceivedEvents(events []output.Event) []output.SteerReceivedEvent {
	var payloads []output.SteerReceivedEvent
	for _, e := range events {
		if p, ok := e.Payload.(output.SteerReceivedEvent); ok {
			payloads = append(payloads, p)
		}
	}
	return payloads
}

func TestConversationDriverSubmitSkillBlocks(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name      string
		prepare   []string
		first     []string
		queued    [][]string
		wantFirst string
		wantDrain string
	}{
		{name: "meta blocks precede text", first: []string{"<a/>"}, wantFirst: "<a/>\n\nfirst"},
		{name: "meta blocks replace prepared blocks", prepare: []string{"<p/>"}, first: []string{"<a/>"}, wantFirst: "<a/>\n\nfirst"},
		{name: "prepared blocks apply without meta", prepare: []string{"<p/>"}, wantFirst: "<p/>\n\nfirst"},
		{
			name: "queued prompts keep their blocks once", first: []string{"<a/>"}, queued: [][]string{{"<b/>"}, {"<b/>", "<c/>"}},
			wantFirst: "<a/>\n\nfirst", wantDrain: "<b/>\n\n<c/>\n\nq0\n\nq1",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			prepare := func(context.Context, []Message) DeliveryParts { return DeliveryParts{SkillBlocks: tt.prepare} }
			h := newDriverHarness(t, nil, prepare)
			h.start()

			h.d.Submit("first", nil, SubmitMeta{SkillBlocks: tt.first})
			call := h.nextRun()
			if got := lastContent(call); got != tt.wantFirst {
				t.Fatalf("first message = %q, want %q", got, tt.wantFirst)
			}
			for i, blocks := range tt.queued {
				h.d.Submit(fmt.Sprintf("q%d", i), nil, SubmitMeta{SkillBlocks: blocks})
			}
			if len(tt.queued) > 0 {
				drain := call.in.DrainInbox()
				if drain.Message == nil || drain.Message.Content != tt.wantDrain {
					t.Fatalf("drained message = %+v, want content %q", drain.Message, tt.wantDrain)
				}
			}
			call.finish()
			h.waitQuiescent()
		})
	}
}

func TestConversationDriverLineageFollowsConversation(t *testing.T) {
	t.Parallel()
	h := newDriverHarness(t, []Message{{Role: MessageRoleUser, Content: "earlier"}}, nil)
	h.d.lineage = newConversationLineage(h.d.conv)
	h.start()

	h.d.Submit("hello", nil, SubmitMeta{})
	call := h.nextRun()
	if got := len(call.in.Lineage.FullMessages()); got != len(call.in.Conversation) {
		t.Fatalf("run lineage has %d messages, conversation %d; they must match", got, len(call.in.Conversation))
	}
	call.finish()
	h.waitQuiescent()

	h.mu.Lock()
	defer h.mu.Unlock()
	first := h.saves[0]
	if got := first.Lineage.FullMessages(); len(got) != 2 || got[1].Content != "hello" {
		t.Fatalf("pre-run save lineage = %+v, want earlier, hello", got)
	}
}

func TestConversationDriverSteerStartedSequenceAnnouncesSteer(t *testing.T) {
	t.Parallel()
	h := newDriverHarness(t, nil, nil)
	h.start()

	h.steers.Add(SteerMessage{Text: "steer me", Images: []ImageBlock{{MediaType: "image/png", Data: "steer-image-data"}}})
	h.d.NotifySteer()
	call := h.nextRun()
	call.finish()
	h.waitQuiescent()

	timeout := time.After(driverTestTimeout)
	for {
		select {
		case e := <-h.events:
			if p, ok := e.Payload.(output.SteerReceivedEvent); ok {
				if p.Text != "steer me" {
					t.Fatalf("SteerReceived text = %q, want steer me", p.Text)
				}
				if len(p.Images) != 1 || p.Images[0].Data != "steer-image-data" {
					t.Fatalf("SteerReceived images = %+v, want one steer-image-data block", p.Images)
				}
				return
			}
		case <-timeout:
			t.Fatal("no SteerReceived event for a steer-started sequence")
		}
	}
}

func TestConversationDriverPromptStartedSequenceDoesNotAnnouncePrompt(t *testing.T) {
	t.Parallel()
	h := newDriverHarness(t, nil, nil)
	h.start()

	h.d.Submit("typed", nil, SubmitMeta{})
	h.nextRun().finish()
	h.waitQuiescent()
	h.closeDriver()

	for {
		select {
		case e := <-h.events:
			if _, ok := e.Payload.(output.SteerReceivedEvent); ok {
				t.Fatal("a submitted prompt was announced as a steer")
			}
		default:
			return
		}
	}
}

func TestConversationDriverPromptStartAcknowledgesSubmissionIDs(t *testing.T) {
	t.Parallel()
	h := newDriverHarness(t, nil, nil)
	h.d.Submit("first", nil, SubmitMeta{SubmissionID: "sub-1"})
	h.d.Submit("second", nil, SubmitMeta{SubmissionID: "sub-2"})
	h.start()

	h.nextRun().finish()
	h.waitQuiescent()
	h.closeDriver()
	events := h.drainEvents()

	inputs := userInputEvents(events)
	if len(inputs) != 2 {
		t.Fatalf("user input events = %+v, want one per consumed submission", inputs)
	}
	for i, want := range []output.UserInputEvent{{Content: "first", SubmissionID: "sub-1"}, {Content: "second", SubmissionID: "sub-2"}} {
		if inputs[i].SubmissionID != want.SubmissionID || inputs[i].Content != want.Content {
			t.Errorf("user input event %d = %+v, want id %q content %q", i, inputs[i], want.SubmissionID, want.Content)
		}
	}
	if steers := steerReceivedEvents(events); len(steers) != 0 {
		t.Fatalf("steer events = %+v, want none for a prompt-only start", steers)
	}
}

func TestConversationDriverPromptWithoutSubmissionIDEmitsNoUserInput(t *testing.T) {
	t.Parallel()
	h := newDriverHarness(t, nil, nil)
	h.start()

	h.d.Submit("typed", nil, SubmitMeta{})
	h.nextRun().finish()
	h.waitQuiescent()
	h.closeDriver()

	if inputs := userInputEvents(h.drainEvents()); len(inputs) != 0 {
		t.Fatalf("user input events = %+v, want none: the UI renders untracked prompts", inputs)
	}
}

func TestConversationDriverSharedStartAcknowledgesEachItemOnce(t *testing.T) {
	t.Parallel()
	h := newDriverHarness(t, nil, nil)
	h.d.Submit("typed prompt", nil, SubmitMeta{SubmissionID: "prompt-1"})
	h.steers.Add(SteerMessage{Text: "steer text", ID: "steer-1"})
	h.start()

	call := h.nextRun()
	last := call.in.Conversation[len(call.in.Conversation)-1]
	if !strings.Contains(last.Content, "typed prompt") || !strings.Contains(last.Content, "steer text") {
		t.Fatalf("delivered content = %q, want prompt and steer", last.Content)
	}
	call.finish()
	h.waitQuiescent()
	h.closeDriver()
	events := h.drainEvents()

	inputs := userInputEvents(events)
	if len(inputs) != 1 || inputs[0].SubmissionID != "prompt-1" {
		t.Fatalf("user input events = %+v, want the prompt acknowledged once", inputs)
	}
	steers := steerReceivedEvents(events)
	if len(steers) != 1 {
		t.Fatalf("steer events = %+v, want one for the steer that started the run", steers)
	}
	if !slices.Equal(steers[0].SubmissionIDs, []string{"steer-1"}) {
		t.Fatalf("steer submission ids = %v, want the steer alone so nothing is acknowledged twice", steers[0].SubmissionIDs)
	}
}

func TestConversationDriverImageOnlySteerStartAcknowledgesSubmissionID(t *testing.T) {
	t.Parallel()
	h := newDriverHarness(t, nil, nil)
	h.start()

	h.steers.Add(SteerMessage{ID: "steer-1", Images: []ImageBlock{{MediaType: "image/png", Data: "steer-image-data"}}})
	h.d.NotifySteer()
	h.nextRun().finish()
	h.waitQuiescent()
	h.closeDriver()

	steers := steerReceivedEvents(h.drainEvents())
	if len(steers) != 1 {
		t.Fatalf("steer events = %+v, want one for an image-only steer that started the run", steers)
	}
	if steers[0].Text != "" {
		t.Errorf("Text = %q, want empty", steers[0].Text)
	}
	if !slices.Equal(steers[0].SubmissionIDs, []string{"steer-1"}) {
		t.Errorf("SubmissionIDs = %v, want [steer-1]", steers[0].SubmissionIDs)
	}
	if len(steers[0].Images) != 1 {
		t.Errorf("Images = %+v, want the steer image", steers[0].Images)
	}
}

func TestConversationDriverBoundaryDrainCarriesSubmissionIDsInMergedOrder(t *testing.T) {
	t.Parallel()
	h := newDriverHarness(t, nil, nil)
	h.start()

	h.d.Submit("go", nil, SubmitMeta{})
	call := h.nextRun()
	h.d.Submit("later prompt", nil, SubmitMeta{SubmissionID: "prompt-2"})
	h.d.Submit("untracked prompt", nil, SubmitMeta{})
	h.steers.Add(SteerMessage{Text: "later steer", ID: "steer-2"})
	h.steers.Add(SteerMessage{Text: "untracked steer"})

	drain := call.in.DrainInbox()
	if drain.Message == nil {
		t.Fatal("drain delivered no message")
	}
	if want := []string{"prompt-2", "steer-2"}; !slices.Equal(drain.SubmissionIDs, want) {
		t.Fatalf("drain submission ids = %v, want %v with untracked items left out", drain.SubmissionIDs, want)
	}
	if !strings.Contains(drain.Message.Content, "later prompt") || !strings.Contains(drain.Message.Content, "later steer") {
		t.Fatalf("drained content = %q, want prompt and steer", drain.Message.Content)
	}
	call.finish()
	h.waitQuiescent()
	h.closeDriver()

	// A boundary delivery is acknowledged by the runner's steer received event,
	// never early by the driver.
	if inputs := userInputEvents(h.drainEvents()); len(inputs) != 0 {
		t.Fatalf("user input events = %+v, want none before the delivery is consumed", inputs)
	}
}

func TestConversationDriverCompletionOnlyDrainCarriesNoSubmissionIDs(t *testing.T) {
	t.Parallel()
	h := newDriverHarness(t, nil, nil)
	h.bg.setPending("a")
	h.start()

	h.d.Submit("go", nil, SubmitMeta{})
	call := h.nextRun()
	h.d.DeliverCompletions([]SubAgentCompletion{completionFor(1, "a")})

	drain := call.in.DrainInbox()
	if drain.Message == nil {
		t.Fatal("drain delivered no message")
	}
	if len(drain.SubmissionIDs) != 0 {
		t.Fatalf("drain submission ids = %v, want none for a completion-only delivery", drain.SubmissionIDs)
	}
	call.finish()
	h.waitQuiescent()
}

func TestConversationDriverBusyDuringSettlingSave(t *testing.T) {
	t.Parallel()
	saveStarted := make(chan struct{}, 8)
	releaseSave := make(chan struct{})
	h := newDriverHarnessOpts(t, nil, nil, func(o *DriverOptions) {
		o.Save = func(_ context.Context, snap DriverSnapshot) error {
			// Only the settling save (after the reply was adopted) blocks.
			if len(snap.Conversation) == 2 {
				saveStarted <- struct{}{}
				<-releaseSave
			}
			return nil
		}
	})
	h.start()

	h.d.Submit("hi", nil, SubmitMeta{})
	h.nextRun().finish()
	<-saveStarted
	if !h.d.Busy() {
		t.Fatal("Busy() = false while the settling save was still running")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	if err := h.d.WaitQuiescent(ctx); err == nil {
		t.Fatal("WaitQuiescent returned while the settling save was still running")
	}
	close(releaseSave)
	h.waitQuiescent()
}

func TestConversationDriverBusy(t *testing.T) {
	t.Parallel()
	h := newDriverHarness(t, nil, nil)
	h.start()
	if h.d.Busy() {
		t.Fatal("Busy() = true on an idle driver")
	}

	h.d.Submit("hi", nil, SubmitMeta{})
	call := h.nextRun()
	if !h.d.Busy() {
		t.Fatal("Busy() = false while generating")
	}
	call.finish()
	h.waitQuiescent()
	if h.d.Busy() {
		t.Fatal("Busy() = true after the run settled")
	}
}

func TestConversationDriverStopParksQueuedSteers(t *testing.T) {
	t.Parallel()
	h := newDriverHarness(t, nil, nil)
	h.start()

	h.d.Submit("first", nil, SubmitMeta{})
	h.nextRun()
	h.steers.Add(SteerMessage{Text: "queued before stop"})
	h.d.StopTurn()
	// The harness run returns on cancellation. A driver that kept generating
	// for the queued steer would never settle here.
	h.waitSettled(DriverIdle, false)
	h.noRun()
	if got := h.steers.Len(); got != 1 {
		t.Fatalf("steer queue len = %d, want the steer kept, not delivered or dropped", got)
	}
	if err := h.d.WaitIdle(context.Background()); err != nil {
		t.Fatalf("WaitIdle: %v", err)
	}

	h.d.NotifySteer()
	next := h.nextRun()
	if got := lastContent(next); got != "queued before stop" {
		t.Fatalf("run after NotifySteer last message = %q, want the parked steer", got)
	}
	next.finish()
	h.waitQuiescent()
}

func TestConversationDriverDetachSteers(t *testing.T) {
	t.Parallel()
	h := newDriverHarness(t, nil, nil)
	h.start()

	h.d.Submit("first", nil, SubmitMeta{})
	call := h.nextRun()
	h.d.DetachSteers()
	h.steers.Add(SteerMessage{Text: "for the successor"})
	if drain := call.in.DrainInbox(); drain.Message != nil {
		t.Fatalf("boundary drain = %+v, want nothing from a detached queue", drain.Message)
	}
	h.d.NotifySteer()
	call.finish()
	if err := h.d.WaitIdle(context.Background()); err != nil {
		t.Fatalf("WaitIdle: %v", err)
	}
	h.noRun()
	if got := h.steers.Len(); got != 1 {
		t.Fatalf("steer queue len = %d, want the steer left for its owner", got)
	}
}

func TestConversationDriverWaitIdleIgnoresPendingAndParkedSteers(t *testing.T) {
	t.Parallel()
	h := newDriverHarness(t, nil, nil)
	h.bg.setPending("child")
	h.start()

	h.d.Submit("go", nil, SubmitMeta{})
	h.nextRun()
	h.steers.Add(SteerMessage{Text: "parked"})
	h.d.StopTurn()
	h.waitSettled(DriverWaiting, true)

	ctx, cancel := context.WithTimeout(context.Background(), driverTestTimeout)
	defer cancel()
	if err := h.d.WaitIdle(ctx); err != nil {
		t.Fatalf("WaitIdle = %v, want nil while a child is pending and a steer is queued", err)
	}
	short, shortCancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer shortCancel()
	if err := h.d.WaitQuiescent(short); err == nil {
		t.Fatal("WaitQuiescent returned with a child pending and a steer queued")
	}
}
