package agent

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/luispabon/steiner/internal/output"
	"github.com/luispabon/steiner/internal/prompt"
	"github.com/luispabon/steiner/internal/provider"
)

func pendingUserMessage(text string) Message {
	return withPendingImageDelivery(Message{
		Role:    MessageRoleUser,
		Content: text,
		Images:  []ImageBlock{{ID: "img-1", FilePath: "/tmp/a.png", MediaType: "image/png", Data: imagePayloadFixture}},
	}, &PendingImageDelivery{
		Retained: RetainedImageContext{Role: MessageRoleUser, Content: text},
		Records:  []ImageRecoveryRecord{{ID: "record-1", Text: text, Images: []ImageReference{{ID: "img-1"}}}},
		Fresh:    true,
	})
}

func TestToProviderMessagesCheckedFailsClosedOnUnpermittedDelivery(t *testing.T) {
	messages := []Message{{Role: MessageRoleUser, Content: "hello"}, pendingUserMessage("look")}
	if _, err := toProviderMessagesChecked(messages); !errors.Is(err, ErrImagesRequired) {
		t.Fatalf("unpermitted pending delivery error = %v, want ErrImagesRequired", err)
	}
	lineage, ok := SetImageDeliveryPermit(newConversationLineage(messages), 1, true)
	if !ok {
		t.Fatal("permit was not applied")
	}
	projected, err := toProviderMessagesChecked(lineage.Generations[0].Messages)
	if err != nil || len(projected) != 2 || len(projected[1].Images) != 1 {
		t.Fatalf("permitted projection = %+v, err = %v", projected, err)
	}
	if got := ToProviderMessages(messages); len(got) != 1 || got[0].Content != "hello" {
		t.Fatalf("non-provider projection = %+v, want the pending delivery omitted", got)
	}
}

func TestPermitAndResolveClearsOnlyOwnDelivery(t *testing.T) {
	first := pendingUserMessage("first")
	second := pendingUserMessage("second")
	state := RunState{Lineage: newConversationLineage([]Message{{Role: MessageRoleAssistant, Content: "earlier"}, first, second})}
	p := newTurnProgressor(RunRequest{}, prompt.AssemblyOptions{}, nil)
	state, index, err := p.permitImageDelivery(state)
	if err != nil || index != 2 || !p.request.imageDeliveryRequired {
		t.Fatalf("permit = %d, err = %v, required = %v", index, err, p.request.imageDeliveryRequired)
	}
	if state.Lineage.Generations[0].Messages[2].PendingImageDelivery().Permitted != true {
		t.Fatal("permit not recorded on the exact delivery")
	}
	state = p.resolveImageDelivery(state)
	messages := state.Lineage.Generations[0].Messages
	if messages[2].PendingImageDelivery() != nil {
		t.Fatal("resolved delivery kept its marker")
	}
	if messages[2].Content != "second" || messages[1].PendingImageDelivery() == nil {
		t.Fatalf("resolve touched the wrong delivery: %+v", messages)
	}
}

func TestRoutingFailureQuarantinesAndStopsBeforeParentCall(t *testing.T) {
	executor := &failingToolExecutor{err: errors.New("vision sub-agent failed")}
	vc := NewVisionCapabilities(true)
	vc.SetDerived("test-model", VisionIncapable)
	events := &capturingSink{}
	req := RunRequest{
		ResolvedModel:      provider.ResolvedModel{BackendModelID: "test-model", Alias: "test-model"},
		Executor:           executor,
		VisionCapabilities: vc,
		Events:             events,
	}
	state := RunState{Lineage: newConversationLineage([]Message{pendingUserMessage("describe this")})}
	p := newTurnProgressor(req, prompt.AssemblyOptions{}, nil)

	outcome := p.advance(context.Background(), state)

	if outcome.Error == nil || !errors.Is(outcome.Error, ErrImagesRequired) || !outcome.Stop {
		t.Fatalf("outcome = %+v, want a typed stop", outcome)
	}
	var delivery *ImageDeliveryError
	if !errors.As(outcome.Error, &delivery) || len(delivery.ImageIDs) != 1 || delivery.ImageIDs[0] != "img-1" {
		t.Fatalf("delivery error = %#v", outcome.Error)
	}
	messages := outcome.State.Lineage.Generations[0].Messages
	if len(messages) != 1 || messages[0].Content != "describe this" || messages[0].PendingImageDelivery() != nil || len(messages[0].Images) != 0 {
		t.Fatalf("quarantined conversation = %+v", messages)
	}
	if len(outcome.State.Lineage.ImageRecoveries) != 1 || outcome.State.Lineage.ImageRecoveries[0].Status != ImageRecoveryFailed {
		t.Fatalf("recoveries = %+v", outcome.State.Lineage.ImageRecoveries)
	}
	failed := 0
	for _, event := range events.events {
		if event.Type == output.EventTypeImageDeliveryFailed {
			failed++
		}
	}
	if failed != 1 {
		t.Fatalf("image delivery failure events = %d, want 1", failed)
	}
}

func TestSeedRunLineageKeepsFreshAndQuarantinesStale(t *testing.T) {
	conversation := []Message{pendingUserMessage("look")}
	fresh := seedRunLineage(ConversationLineage{}, conversation)
	if len(fresh.Generations[0].Messages) != 1 || fresh.Generations[0].Messages[0].PendingImageDelivery() == nil {
		t.Fatalf("fresh delivery was normalized away: %+v", fresh.Generations[0].Messages)
	}
	staleConversation := []Message{{Role: MessageRoleUser, Content: "look"}}
	staleMessage := pendingUserMessage("old")
	staleMessage.PendingImageDelivery().Fresh = false
	staleMessages := append(append([]Message{}, staleConversation...), staleMessage)
	stale := seedRunLineage(ConversationLineage{}, staleMessages)
	if len(stale.Generations[0].Messages) != 2 || stale.Generations[0].Messages[1].PendingImageDelivery() != nil || len(stale.ImageRecoveries) != 1 || stale.ImageRecoveries[0].Status != ImageRecoveryDeliveryUnconfirmed {
		t.Fatalf("stale delivery not quarantined: %+v", stale)
	}
}

func TestCompactionSourceExcludesPendingDeliveryText(t *testing.T) {
	pending := pendingUserMessage("full delivery with image")
	pending.PendingImageDelivery().Retained.Content = "unrelated text"
	messages := []Message{{Role: MessageRoleUser, Content: "older"}, pending, {Role: MessageRoleAssistant, Content: "later"}}
	normalized := withoutPendingImageDeliveries(messages)
	if len(normalized) != 3 {
		t.Fatalf("normalized source = %+v", normalized)
	}
	for _, message := range normalized {
		if strings.Contains(message.Content, "full delivery with image") || message.PendingImageDelivery() != nil {
			t.Fatalf("compaction source kept pending text: %+v", normalized)
		}
	}
	if normalized[1].Content != "unrelated text" {
		t.Fatalf("retained text = %q, want the unrelated context", normalized[1].Content)
	}
	if request, _ := latestRequestBlock([]Message{pending}, 0); request != "" {
		t.Fatalf("latest request block quoted pending text: %q", request)
	}
}

// imageDeliveryFailureEvents returns every image delivery failure payload in events.
func imageDeliveryFailureEvents(events []output.Event) []output.ImageDeliveryFailedEvent {
	var failed []output.ImageDeliveryFailedEvent
	for _, event := range events {
		if payload, ok := event.Payload.(output.ImageDeliveryFailedEvent); ok {
			failed = append(failed, payload)
		}
	}
	return failed
}

// TestRunnerDeliversPendingImageDeliveryAndResolves proves a permitted
// delivery reaches the provider with its bytes, resolves on success, and leaves
// the frozen placeholder text in the transcript.
func TestRunnerDeliversPendingImageDeliveryAndResolves(t *testing.T) {
	image := ImageBlock{ID: "img-1", FilePath: "/tmp/a.png", MediaType: "image/png", Data: imagePayloadFixture, Width: 4, Height: 5, SizeBytes: 2048}
	delivery := withPendingImageDelivery(Message{Role: MessageRoleUser, Content: "look", Images: []ImageBlock{image}}, &PendingImageDelivery{
		Retained:  RetainedImageContext{Role: MessageRoleUser, Content: "unrelated context"},
		Records:   []ImageRecoveryRecord{{ID: "record-1", Text: "look", Images: []ImageReference{{ID: "img-1", FilePath: "/tmp/a.png"}}}},
		AttemptID: "attempt-1",
		Fresh:     true,
	})
	vision := true
	prov := &fakeProvider{responses: []provider.ChatResponse{{
		Message: provider.Message{Role: provider.MessageRoleAssistant, Content: "described"},
	}}}
	events := &capturingSink{}

	state, err := NewRunner().Run(context.Background(), RunRequest{
		Provider:           prov,
		Executor:           &fakeExecutor{},
		SourceConversation: []Message{delivery},
		ResolvedModel:      provider.ResolvedModel{Alias: "parent", BackendModelID: "parent", Vision: &vision},
		Limits:             Limits{MaxTurns: 2},
		Events:             events,
	})
	if err != nil {
		t.Fatalf("Run() error = %v", err)
	}
	if len(prov.requests) != 1 {
		t.Fatalf("provider requests = %d, want 1", len(prov.requests))
	}
	sent := imageMessageInRequest(t, prov.requests[0].Messages)
	wantContent := "look\n" + imageBlockPlaceholder(image, false)
	if sent.Content != wantContent {
		t.Fatalf("sent Content = %q, want the frozen placeholder %q", sent.Content, wantContent)
	}
	if len(sent.Images) != 1 || sent.Images[0].Data != imagePayloadFixture {
		t.Fatalf("sent Images = %#v, want the delivered bytes", sent.Images)
	}
	if state.StopReason != StopReasonComplete {
		t.Fatalf("StopReason = %q, want complete", state.StopReason)
	}
	if len(state.Lineage.ImageRecoveries) != 0 {
		t.Fatalf("recoveries = %+v, want none after a successful delivery", state.Lineage.ImageRecoveries)
	}
	for _, message := range state.Lineage.FullMessages() {
		if message.PendingImageDelivery() != nil {
			t.Fatalf("resolved delivery kept its marker: %+v", message)
		}
	}
	if stateHasImageData(state) {
		t.Fatalf("state retained image data: %#v", state)
	}
	if state.Conversation[0].Content != wantContent {
		t.Fatalf("transcript Content = %q, want the frozen placeholder kept", state.Conversation[0].Content)
	}
	if len(events.events) == 0 || len(imageDeliveryFailureEvents(events.events)) != 0 {
		t.Fatalf("failure events = %+v, want none", imageDeliveryFailureEvents(events.events))
	}
}

// TestRunnerRequiredImageDeliveryRejectionQuarantinesOnce proves a recognized
// image rejection of a required delivery retries with the images, then fails
// closed: one failure event, one failed recovery, and the provider cause kept.
func TestRunnerRequiredImageDeliveryRejectionQuarantinesOnce(t *testing.T) {
	rejection := &provider.HTTPError{StatusCode: 400, Status: "400 Bad Request", Body: "image input is not supported for this model"}
	vision := true
	var attempts []bool
	prov := &fakeProvider{}
	prov.chatFn = func(_ context.Context, req provider.ChatRequest) (provider.ChatResponse, error) {
		attempts = append(attempts, requestHasImages(req.Messages))
		return provider.ChatResponse{}, rejection
	}
	prov.streamFn = func(_ context.Context, req provider.ChatRequest) (<-chan provider.ChatChunk, error) {
		attempts = append(attempts, requestHasImages(req.Messages))
		return nil, rejection
	}
	delivery := pendingUserMessage("describe this")
	delivery.PendingImageDelivery().AttemptID = "attempt-1"
	delivery.PendingImageDelivery().Retained.Content = "unrelated context"
	events := &capturingSink{}

	state, err := NewRunner().Run(context.Background(), RunRequest{
		Provider:           prov,
		Executor:           &fakeExecutor{},
		SourceConversation: []Message{delivery},
		ResolvedModel:      provider.ResolvedModel{Alias: "parent", BackendModelID: "parent", Vision: &vision},
		Limits:             Limits{MaxTurns: 2},
		Events:             events,
	})

	var deliveryErr *ImageDeliveryError
	if !errors.As(err, &deliveryErr) || !errors.Is(err, ErrImagesRequired) {
		t.Fatalf("Run() error = %v, want a typed image delivery error", err)
	}
	if !strings.Contains(deliveryErr.Cause, "image input is not supported") {
		t.Fatalf("recorded cause = %q, want the provider rejection kept", deliveryErr.Cause)
	}
	if len(attempts) < 2 {
		t.Fatalf("provider attempts = %d, want the rejection retried with images", len(attempts))
	}
	for i, carried := range attempts {
		if !carried {
			t.Fatalf("provider attempt %d carried no images: %v", i+1, attempts)
		}
	}
	if want := "image-delivery-attempt-1-turn-1"; deliveryErr.AttemptID != want {
		t.Fatalf("attempt ID = %q, want %q", deliveryErr.AttemptID, want)
	}
	failed := imageDeliveryFailureEvents(events.events)
	if len(failed) != 1 {
		t.Fatalf("failure events = %+v, want exactly one", failed)
	}
	if failed[0].AttemptID != deliveryErr.AttemptID || len(failed[0].Records) != 1 || failed[0].Records[0].Status != string(ImageRecoveryFailed) {
		t.Fatalf("failure event = %+v, want the failed delivery record", failed[0])
	}
	if len(state.Lineage.ImageRecoveries) != 1 || state.Lineage.ImageRecoveries[0].ID != "record-1" || state.Lineage.ImageRecoveries[0].Status != ImageRecoveryFailed {
		t.Fatalf("recoveries = %+v, want one failed record", state.Lineage.ImageRecoveries)
	}
	for _, message := range state.Lineage.FullMessages() {
		if message.PendingImageDelivery() != nil || len(message.Images) != 0 {
			t.Fatalf("quarantined delivery survived: %+v", message)
		}
	}
	if !strings.Contains(state.Conversation[0].Content, "unrelated context") {
		t.Fatalf("retained context missing: %+v", state.Conversation)
	}
}

// TestCompactionFailureQuarantinesPermittedDelivery proves a compaction error
// with a live permitted delivery clears the permit, quarantines the delivery as
// failed, emits one failure event, and still returns the compaction error.
func TestCompactionFailureQuarantinesPermittedDelivery(t *testing.T) {
	compactErr := errors.New("compaction model unavailable")
	events := &capturingSink{}
	p := newTurnProgressor(RunRequest{Events: events}, prompt.AssemblyOptions{}, func(context.Context, RunRequest, *RunState, int, *prompt.RequestTokenBudget, map[string]bool, *int) (bool, bool, string, error) {
		return true, false, "", compactErr
	})
	state := RunState{Lineage: newConversationLineage([]Message{pendingUserMessage("see attached")})}
	state, _, err := p.permitImageDelivery(state)
	if err != nil || !p.request.imageDeliveryRequired {
		t.Fatalf("permit err = %v, required = %v", err, p.request.imageDeliveryRequired)
	}

	_, stop := p.compactIfDue(context.Background(), state, prompt.RequestTokenBudget{ShouldCompact: true, Fits: true, ContextSize: 1000})

	if stop == nil || !stop.Stop || !errors.Is(stop.Error, compactErr) {
		t.Fatalf("outcome = %+v, want a stop with the compaction error", stop)
	}
	if p.request.imageDeliveryRequired || p.imageDeliveryIndex != -1 {
		t.Fatalf("permit state survived: required = %v, index = %d", p.request.imageDeliveryRequired, p.imageDeliveryIndex)
	}
	if stop.State.StopReason != StopReasonError {
		t.Fatalf("StopReason = %q, want error", stop.State.StopReason)
	}
	if len(stop.State.Lineage.ImageRecoveries) != 1 || stop.State.Lineage.ImageRecoveries[0].Status != ImageRecoveryFailed {
		t.Fatalf("recoveries = %+v, want one failed record", stop.State.Lineage.ImageRecoveries)
	}
	for _, message := range stop.State.Lineage.FullMessages() {
		if message.PendingImageDelivery() != nil {
			t.Fatalf("failed delivery kept its marker: %+v", message)
		}
	}
	if len(stop.State.Conversation) != 1 || stop.State.Conversation[0].Content != "see attached" {
		t.Fatalf("retained conversation = %+v, want the delivery context", stop.State.Conversation)
	}
	failed := imageDeliveryFailureEvents(events.events)
	if len(failed) != 1 || !strings.Contains(failed[0].Cause, compactErr.Error()) {
		t.Fatalf("failure events = %+v, want one carrying the compaction cause", failed)
	}
}

type failingToolExecutor struct{ err error }

func (f *failingToolExecutor) Execute(context.Context, string, string, map[string]any) (any, error) {
	return nil, f.err
}

type capturingSink struct{ events []output.Event }

func (s *capturingSink) Emit(event output.Event) { s.events = append(s.events, event) }

func TestDriverAbortsBeforeRunWhenImageCheckpointFails(t *testing.T) {
	h := newDriverHarnessOpts(t, nil, nil, func(opts *DriverOptions) {
		opts.Save = func(context.Context, DriverSnapshot) error { return errors.New("disk full") }
	})
	h.d.Submit("see attached", []ImageBlock{{ID: "img-1", FilePath: "/tmp/a.png", MediaType: "image/png", Data: imagePayloadFixture}}, SubmitMeta{})
	h.start()

	deadline := time.After(2 * time.Second)
	sawFailed := false
	for !sawFailed {
		select {
		case event := <-h.events:
			if event.Type == output.EventTypeImageDeliveryFailed {
				sawFailed = true
			}
		case <-deadline:
			t.Fatal("no image delivery failure event after the checkpoint failure")
		}
	}
	h.closeDriver()
	for _, message := range h.d.Snapshot().Conversation {
		if message.PendingImageDelivery() != nil || len(message.Images) != 0 {
			t.Fatalf("aborted delivery kept its marker or images: %+v", message)
		}
	}
}

// nextImageDeliveryFailure waits for the driver's next image delivery failure
// event.
func (h *driverHarness) nextImageDeliveryFailure(t *testing.T) output.ImageDeliveryFailedEvent {
	t.Helper()
	deadline := time.After(2 * time.Second)
	for {
		select {
		case event := <-h.events:
			if failed, ok := event.Payload.(output.ImageDeliveryFailedEvent); ok {
				return failed
			}
		case <-deadline:
			t.Fatal("timed out waiting for an image delivery failure event")
		}
	}
}

// TestDriverDistinctFailedDeliveriesKeepDistinctAttemptIDs proves two aborted
// deliveries reported from the same never-started turn carry distinct attempt
// identities, so a UI that dedupes by attempt ID keeps both.
func TestDriverDistinctFailedDeliveriesKeepDistinctAttemptIDs(t *testing.T) {
	h := newDriverHarnessOpts(t, nil, nil, func(opts *DriverOptions) {
		opts.Save = func(context.Context, DriverSnapshot) error { return errors.New("disk full") }
	})
	var attemptIDs []string
	h.start()
	for range 2 {
		h.d.Submit("see attached", []ImageBlock{{ID: "img-1", FilePath: "/tmp/a.png", MediaType: "image/png", Data: imagePayloadFixture}}, SubmitMeta{})
		attemptIDs = append(attemptIDs, h.nextImageDeliveryFailure(t).AttemptID)
	}
	h.closeDriver()
	if len(attemptIDs) != 2 || attemptIDs[0] == "" || attemptIDs[0] == attemptIDs[1] {
		t.Fatalf("attempt IDs = %v, want two distinct non-empty identities", attemptIDs)
	}
}
