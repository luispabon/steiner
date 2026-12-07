package agent

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/luispabon/steiner/internal/provider"
)

// TestRunResumedDeliveryNeverReachesProvider proves a pending marker restored
// from a saved session is quarantined before provider projection, so neither
// the merged delivery text nor its images reach the request and the recovery
// records survive PostIngestion.
func TestRunResumedDeliveryNeverReachesProvider(t *testing.T) {
	delivery := pendingUserMessage("look at this")
	delivery.PendingImageDelivery().Fresh = false
	delivery.PendingImageDelivery().Retained.Content = "look"
	conversation := []Message{{Role: MessageRoleUser, Content: "hi"}, delivery}
	prov := &fakeProvider{responses: []provider.ChatResponse{{
		Message:      provider.Message{Role: provider.MessageRoleAssistant, Content: "ok"},
		FinishReason: "stop",
	}}}

	state, err := NewRunner().Run(context.Background(), RunRequest{
		Provider:           prov,
		Executor:           &fakeExecutor{},
		SourceConversation: conversation,
		SeedLineage:        newConversationLineage(conversation),
	})
	if err != nil {
		t.Fatalf("Run() error = %v", err)
	}
	if len(prov.requests) != 1 {
		t.Fatalf("requests = %d, want 1", len(prov.requests))
	}
	request := prov.requests[0].Messages
	var userMessages []provider.Message
	for _, message := range request {
		if message.Role == provider.MessageRoleUser {
			userMessages = append(userMessages, message)
		}
	}
	if len(userMessages) != 2 || userMessages[1].Content != "look" || len(userMessages[1].Images) != 0 {
		t.Fatalf("request user messages = %+v, want the retained text only", userMessages)
	}
	for _, message := range request {
		if strings.Contains(message.Content, "look at this") {
			t.Fatalf("merged delivery text reached the provider: %q", message.Content)
		}
	}
	if len(state.Lineage.ImageRecoveries) != 1 {
		t.Fatalf("recoveries = %+v, want the delivery record", state.Lineage.ImageRecoveries)
	}
	recovery := state.Lineage.ImageRecoveries[0]
	if recovery.ID != "record-1" || recovery.Status != ImageRecoveryDeliveryUnconfirmed {
		t.Fatalf("recovery = %+v, want record-1 unconfirmed", recovery)
	}
	for _, message := range state.Lineage.FullMessages() {
		if message.PendingImageDelivery() != nil || len(message.Images) != 0 {
			t.Fatalf("run lineage kept the delivery: %+v", message)
		}
	}
}

// TestRunBoundaryImageDeliveryCheckpointPersistsBeforeNextAttempt proves a
// delivery drained between turns is handed to the checkpoint before the next
// provider request, carrying its marker so a crash cannot lose it.
func TestRunBoundaryImageDeliveryCheckpointPersistsBeforeNextAttempt(t *testing.T) {
	prov := &fakeProvider{responses: []provider.ChatResponse{
		{Message: provider.Message{Role: provider.MessageRoleAssistant, Content: "first"}, FinishReason: "stop"},
		{Message: provider.Message{Role: provider.MessageRoleAssistant, Content: "second"}, FinishReason: "stop"},
	}}
	var persisted []ConversationLineage
	requestsAtPersist := -1
	drains := 0
	state, err := NewRunner().Run(context.Background(), RunRequest{
		Provider: prov,
		Executor: &fakeExecutor{},
		DrainInbox: func() InboxDrain {
			drains++
			if drains > 1 {
				return InboxDrain{}
			}
			message := pendingUserMessage("see this")
			return InboxDrain{Message: &message, Wake: true}
		},
		PersistPendingImageDelivery: func(lineage ConversationLineage) error {
			requestsAtPersist = len(prov.requests)
			persisted = append(persisted, lineage.Clone())
			return nil
		},
	})
	if err != nil {
		t.Fatalf("Run() error = %v", err)
	}
	if len(persisted) != 1 {
		t.Fatalf("checkpoint calls = %d, want 1", len(persisted))
	}
	if requestsAtPersist != 1 {
		t.Fatalf("checkpoint ran after %d requests, want the first turn only", requestsAtPersist)
	}
	messages := persisted[0].FullMessages()
	if len(messages) != 2 || messages[1].PendingImageDelivery() == nil {
		t.Fatalf("persisted lineage = %+v, want the pending delivery", messages)
	}
	if messages[1].PendingImageDelivery().Records[0].ID != "record-1" {
		t.Fatalf("persisted records = %+v", messages[1].PendingImageDelivery().Records)
	}
	if len(prov.requests) != 2 {
		t.Fatalf("requests = %d, want the run to continue after the checkpoint", len(prov.requests))
	}
	if state.StopReason != StopReasonComplete {
		t.Fatalf("stop reason = %s, want complete", state.StopReason)
	}
}

// TestRunBoundaryImageDeliveryCheckpointFailureStopsRun proves the checkpoint
// is required: a failed save ends the run before the next provider attempt.
func TestRunBoundaryImageDeliveryCheckpointFailureStopsRun(t *testing.T) {
	prov := &fakeProvider{responses: []provider.ChatResponse{
		{Message: provider.Message{Role: provider.MessageRoleAssistant, Content: "first"}, FinishReason: "stop"},
	}}
	state, err := NewRunner().Run(context.Background(), RunRequest{
		Provider: prov,
		Executor: &fakeExecutor{},
		DrainInbox: func() InboxDrain {
			message := pendingUserMessage("see this")
			return InboxDrain{Message: &message, Wake: true}
		},
		PersistPendingImageDelivery: func(ConversationLineage) error {
			return errors.New("disk full")
		},
	})
	var reported *ReportedError
	if !errors.As(err, &reported) {
		t.Fatalf("Run() error = %v, want a reported error", err)
	}
	if state.StopReason != StopReasonError {
		t.Fatalf("stop reason = %s, want error", state.StopReason)
	}
	if len(prov.requests) != 1 {
		t.Fatalf("requests = %d, want no attempt after the failed checkpoint", len(prov.requests))
	}
}

// TestQuarantineImageDeliveryDedupesRecoveries proves a delivery that reaches
// quarantine twice does not duplicate its recovery records.
func TestQuarantineImageDeliveryDedupesRecoveries(t *testing.T) {
	delivery := withPendingImageDelivery(Message{Role: MessageRoleUser, Content: "drop"}, &PendingImageDelivery{
		Records: []ImageRecoveryRecord{
			{ID: "record-1", Text: "drop", Images: []ImageReference{{ID: "img-1"}}},
			{ID: "record-2", Text: "drop", Images: []ImageReference{{ID: "img-2"}}},
		},
	})
	lineage := newConversationLineage([]Message{{Role: MessageRoleUser, Content: "before"}, delivery})
	lineage.ImageRecoveries = []ImageRecoveryRecord{{ID: "record-1", Text: "kept", Status: ImageRecoveryFailed}}

	_, quarantined, ok := QuarantineImageDelivery(lineage, 1, ImageRecoveryDeliveryUnconfirmed)
	if !ok {
		t.Fatal("quarantine was not applied")
	}
	if len(quarantined.ImageRecoveries) != 2 {
		t.Fatalf("recoveries = %+v, want one per record", quarantined.ImageRecoveries)
	}
	if got := quarantined.ImageRecoveries[0]; got.ID != "record-1" || got.Text != "kept" || got.Status != ImageRecoveryFailed {
		t.Fatalf("existing recovery = %+v, want the first disposition kept", got)
	}
	if got := quarantined.ImageRecoveries[1]; got.ID != "record-2" || got.Status != ImageRecoveryDeliveryUnconfirmed {
		t.Fatalf("new recovery = %+v, want it appended with the new status", got)
	}
}
