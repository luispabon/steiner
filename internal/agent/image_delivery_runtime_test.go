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
