package agent

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
	"time"
)

const imagePayloadFixture = "REAL_IMAGE_PAYLOAD_MUST_NOT_PERSIST"

func TestImageDeliveryRecordsAndQuarantine(t *testing.T) {
	items := []SteerMessage{
		{Text: "first image", Images: []ImageBlock{{ID: "same", FilePath: "/one", MediaType: "image/png", Data: imagePayloadFixture, Width: 10, Height: 20, SizeBytes: 30}}},
		{Text: "unrelated"},
		{Text: "second image", Images: []ImageBlock{{ID: "same", FilePath: "/two", Data: imagePayloadFixture}}},
	}
	records := imageRecoveryRecords(items)
	if len(records) != 2 || records[0].ID == records[1].ID || records[0].Text != "first image" || records[1].Text != "second image" {
		t.Fatalf("records = %+v", records)
	}
	if records[0].Images[0].ID != "same" || records[1].Images[0].FilePath != "/two" {
		t.Fatalf("image refs mismapped: %+v", records)
	}
	encoded, err := json.Marshal(records)
	if err != nil || !strings.Contains(string(encoded), `"id":"same"`) || strings.Contains(string(encoded), imagePayloadFixture) {
		t.Fatalf("encoded records = %s, err = %v", encoded, err)
	}
	merged := Message{Role: MessageRoleUser, Content: "image delivery", Images: items[0].Images, Timestamp: time.Unix(123, 0), ProviderMetadata: &MessageProviderMetadata{PendingImageDelivery: &PendingImageDelivery{Retained: RetainedImageContext{Role: MessageRoleUser, Content: "unrelated"}, Records: records}}}
	lineage := newConversationLineage([]Message{{Role: MessageRoleAssistant, Content: "earlier"}, merged, {Role: MessageRoleUser, Content: "later text"}})
	quarantined, next, ok := QuarantineImageDelivery(lineage, 1, ImageRecoveryFailed)
	if !ok || len(quarantined) != 3 || quarantined[1].Content != "unrelated" || quarantined[1].Timestamp != merged.Timestamp || quarantined[2].Content != "later text" || quarantined[0].Content != "earlier" {
		t.Fatalf("quarantined = %+v, ok = %v", quarantined, ok)
	}
	if len(next.ImageRecoveries) != 2 || next.ImageRecoveries[0].Status != ImageRecoveryFailed || lineage.Generations[0].Messages[1].PendingImageDelivery() == nil || len(lineage.ImageRecoveries) != 0 {
		t.Fatalf("recovery or isolation mismatch: %+v", next)
	}
}

func TestQuarantineRemovesEmptyMessageByRawIndexPreservingSummary(t *testing.T) {
	prefix := []Message{{Role: MessageRoleSummary, Content: "summary"}, withPendingImageDelivery(Message{Role: MessageRoleUser, Content: "summary copy"}, &PendingImageDelivery{Retained: RetainedImageContext{Content: "must not survive"}, Records: []ImageRecoveryRecord{{ID: "summary", Text: "text"}}})}
	raw := []Message{{Role: MessageRoleUser, Content: "before"}, withPendingImageDelivery(Message{Role: MessageRoleUser, Content: "pending"}, &PendingImageDelivery{Records: []ImageRecoveryRecord{{ID: "same", Text: "text", Images: []ImageReference{{ID: "ref"}}}}}), {Role: MessageRoleUser, Content: "after"}}
	lineage := newConversationLineage(nil).WithNewGeneration(prefix, raw)
	conversation, got, ok := QuarantineImageDelivery(lineage, 1, ImageRecoveryFailed)
	if !ok || len(got.Generations[1].Messages) != 2 || got.Generations[1].Messages[1].Content != "after" || len(conversation) != 4 {
		t.Fatalf("quarantine result = %+v, conversation=%+v", got, conversation)
	}
	if !reflect.DeepEqual(got.Generations[1].SummaryPrefix, prefix) || got.Generations[1].SummaryPrefix[1].Content != "summary copy" {
		t.Fatalf("summary prefix changed: %+v", got.Generations[1].SummaryPrefix)
	}
}

func TestImageDeliveryCloneResolveNormalizeAndPersistence(t *testing.T) {
	pending := &PendingImageDelivery{Retained: RetainedImageContext{Role: MessageRoleUser, Content: "keep"}, Records: []ImageRecoveryRecord{{ID: "record", Text: "original", Images: []ImageReference{{ID: "img"}}, Status: ImageRecoveryFailed}}}
	lineage := newConversationLineage([]Message{{Role: MessageRoleUser, Content: "merged", ProviderMetadata: &MessageProviderMetadata{PendingImageDelivery: pending}}})
	lineage.ImageRecoveries = []ImageRecoveryRecord{{ID: "old", Images: []ImageReference{{ID: "ref"}}, Status: ImageRecoveryFailed}}
	cloned := lineage.Clone()
	cloned.Generations[0].Messages[0].PendingImageDelivery().Records[0].Images[0].ID = "changed"
	cloned.ImageRecoveries[0].Images[0].ID = "changed"
	if lineage.Generations[0].Messages[0].PendingImageDelivery().Records[0].Images[0].ID != "img" || lineage.ImageRecoveries[0].Images[0].ID != "ref" {
		t.Fatal("clone aliases image recovery data")
	}
	resolved, ok := ResolveImageDelivery(lineage.Generations[0].Messages, 0)
	if !ok || resolved[0].PendingImageDelivery() != nil || lineage.Generations[0].Messages[0].PendingImageDelivery() == nil {
		t.Fatal("resolve did not isolate and clear exact marker")
	}
	normalized := NormalizePendingImageDeliveries(lineage)
	if normalized.Generations[0].Messages[0].PendingImageDelivery() != nil || normalized.Generations[0].Messages[0].Content != "keep" || len(normalized.ImageRecoveries) != 2 || normalized.ImageRecoveries[1].Status != ImageRecoveryDeliveryUnconfirmed {
		t.Fatalf("normalized lineage = %+v", normalized)
	}
	if again := NormalizePendingImageDeliveries(normalized); !reflect.DeepEqual(again, normalized) {
		t.Fatalf("normalization is not idempotent: %+v", again)
	}
	persisted := LineageWithoutImageData(lineage)
	data, err := json.Marshal(persisted)
	if err != nil {
		t.Fatal(err)
	}
	var restored ConversationLineage
	if err := json.Unmarshal(data, &restored); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(restored.ImageRecoveries, lineage.ImageRecoveries) || restored.Generations[0].Messages[0].PendingImageDelivery().Retained != pending.Retained {
		t.Fatalf("persisted lineage lost metadata: %+v", restored)
	}
	if strings.Contains(string(data), imagePayloadFixture) {
		t.Fatalf("persisted image data: %s", data)
	}
}

func TestSeedLineageKeepsRecoveryRecords(t *testing.T) {
	conversation := []Message{{Role: MessageRoleUser, Content: "text"}}
	seed := newConversationLineage(conversation)
	seed.ImageRecoveries = []ImageRecoveryRecord{{ID: "survivor", Text: "original", Images: []ImageReference{{ID: "image"}}, Status: ImageRecoveryFailed}}
	state := initializeRunState(RunRequest{SourceConversation: conversation, SeedLineage: seed})
	if !reflect.DeepEqual(state.Lineage.ImageRecoveries, seed.ImageRecoveries) {
		t.Fatalf("seed recoveries = %+v", state.Lineage.ImageRecoveries)
	}
	state, err := (&ContextStateManager{}).PostIngestion(t.Context(), state)
	if err != nil || !reflect.DeepEqual(state.Lineage.ImageRecoveries, seed.ImageRecoveries) {
		t.Fatalf("PostIngestion lineage = %+v, err = %v", state.Lineage, err)
	}
}
