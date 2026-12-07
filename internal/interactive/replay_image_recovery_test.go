package interactive

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/luispabon/steiner/internal/agent"
	"github.com/luispabon/steiner/internal/config"
	"github.com/luispabon/steiner/internal/output"
	"github.com/luispabon/steiner/internal/session"
)

func imageRecoveryFixture() []agent.ImageRecoveryRecord {
	return []agent.ImageRecoveryRecord{
		{ID: "record-1", Text: "failed text", Status: agent.ImageRecoveryFailed, Images: []agent.ImageReference{{ID: "img-1", FilePath: "/tmp/a.png", MediaType: "image/png"}}},
		{ID: "record-2", Text: "pending text", Status: agent.ImageRecoveryDeliveryUnconfirmed, Images: []agent.ImageReference{{ID: "img-2", FilePath: "/tmp/b.png", MediaType: "image/png"}}},
	}
}

func findImageDeliveryEvent(t *testing.T, events []output.Event) output.ImageDeliveryFailedEvent {
	t.Helper()
	var found []output.ImageDeliveryFailedEvent
	for _, event := range events {
		if payload, ok := event.Payload.(output.ImageDeliveryFailedEvent); ok {
			found = append(found, payload)
		}
	}
	if len(found) != 1 {
		t.Fatalf("image delivery failed events = %d, want 1", len(found))
	}
	return found[0]
}

func TestReplayEmitsImageRecoveryFailureEvent(t *testing.T) {
	t.Parallel()
	var events []output.Event
	s := testNewSession(t, Dependencies{
		BaseEvents: output.SinkFunc(func(event output.Event) { events = append(events, event) }),
	})
	s.lineage = agent.ConversationLineage{ImageRecoveries: imageRecoveryFixture()}

	s.replayLoadedTranscript(nil, nil)

	payload := findImageDeliveryEvent(t, events)
	if payload.AttemptID == "" {
		t.Error("attempt ID is empty")
	}
	if len(payload.Records) != 2 {
		t.Fatalf("records = %+v, want both recovery records", payload.Records)
	}
	if payload.Records[0].Status != string(agent.ImageRecoveryFailed) || payload.Records[1].Status != string(agent.ImageRecoveryDeliveryUnconfirmed) {
		t.Errorf("statuses = %q, %q", payload.Records[0].Status, payload.Records[1].Status)
	}
	if len(payload.Records[0].Images) != 1 || payload.Records[0].Images[0].ID != "img-1" {
		t.Errorf("record images = %+v", payload.Records[0].Images)
	}
	for _, event := range events {
		if event.Type == output.EventTypeUserInput {
			t.Fatalf("replay presented the failed text as a normal prompt: %+v", event.Payload)
		}
	}
}

func TestReplayQuarantinedImageDeliveryShowsRetainedTextOnly(t *testing.T) {
	t.Parallel()
	var events []output.Event
	s := testNewSession(t, Dependencies{
		BaseEvents: output.SinkFunc(func(event output.Event) { events = append(events, event) }),
	})
	const original = "original merged pending text [img-1]"
	lineage := agent.ConversationLineage{
		Generations: []agent.ConversationGeneration{{
			ID: 1,
			Messages: []agent.Message{
				{Role: agent.MessageRoleUser, Content: "earlier retained context"},
				{
					Role:    agent.MessageRoleUser,
					Content: original,
					ProviderMetadata: &agent.MessageProviderMetadata{PendingImageDelivery: &agent.PendingImageDelivery{
						Retained: agent.RetainedImageContext{Role: agent.MessageRoleUser, Content: "retained unrelated text"},
						Records: []agent.ImageRecoveryRecord{{
							ID:     "record-1",
							Text:   original,
							Status: agent.ImageRecoveryDeliveryUnconfirmed,
							Images: []agent.ImageReference{{ID: "img-1", FilePath: "/tmp/a.png", MediaType: "image/png"}},
						}},
					}},
				},
			},
		}},
		NextGenerationID: 2,
	}
	lineage = agent.NormalizePendingImageDeliveries(lineage)
	s.lineage = lineage

	s.replayLoadedTranscript(lineage.FullMessages(), nil)

	var inputs []string
	for _, event := range events {
		if event.Type != output.EventTypeUserInput {
			continue
		}
		payload, ok := event.Payload.(output.UserInputEvent)
		if !ok {
			t.Fatalf("user input payload = %T", event.Payload)
		}
		if payload.Content == original || strings.Contains(payload.Content, original) {
			t.Fatalf("replay presented the merged pending text as a prompt: %q", payload.Content)
		}
		inputs = append(inputs, payload.Content)
	}
	want := []string{"earlier retained context", "retained unrelated text"}
	if !slices.Equal(inputs, want) {
		t.Fatalf("replayed user inputs = %q, want %q", inputs, want)
	}

	recovery := findImageDeliveryEvent(t, events)
	if len(recovery.Records) != 1 || recovery.Records[0].Text != original {
		t.Fatalf("recovery records = %+v, want the original pending text kept for /image-retry", recovery.Records)
	}
}

func TestLoadSessionReplaysImageRecoveries(t *testing.T) {
	t.Parallel()
	var events []output.Event
	store := newMockSessionStore()
	store.loadedSessions["resume"] = session.Session{
		ID:      "resume",
		Lineage: agent.ConversationLineage{ImageRecoveries: imageRecoveryFixture()},
	}
	s := testNewSession(t, Dependencies{
		SessionStore: store,
		BaseEvents:   output.SinkFunc(func(event output.Event) { events = append(events, event) }),
		Config:       config.Config{},
	})

	if err := s.loadSession(context.Background(), "resume"); err != nil {
		t.Fatalf("loadSession: %v", err)
	}

	payload := findImageDeliveryEvent(t, events)
	if len(payload.Records) != 2 {
		t.Fatalf("records = %+v, want both recovery records after load", payload.Records)
	}
}
