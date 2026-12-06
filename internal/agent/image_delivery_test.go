package agent

import (
	"encoding/json"
	"reflect"
	"testing"
)

func TestImageDeliveryRecordsAndQuarantine(t *testing.T) {
	items := []SteerMessage{
		{Text: "first image", Images: []ImageBlock{{ID: "same", FilePath: "/one", MediaType: "image/png", Data: "secret", Width: 10, Height: 20, SizeBytes: 30}}},
		{Text: "unrelated"},
		{Text: "second image", Images: []ImageBlock{{ID: "same", FilePath: "/two", Data: "secret2"}}},
	}
	records := imageRecoveryRecords(items)
	if len(records) != 2 || records[0].ID == records[1].ID || records[0].Text != "first image" || records[1].Text != "second image" {
		t.Fatalf("records = %+v", records)
	}
	if records[0].Images[0].ID != "same" || records[1].Images[0].FilePath != "/two" {
		t.Fatalf("image refs mismapped: %+v", records)
	}
	encoded, err := json.Marshal(records)
	if err != nil || string(encoded) == "" || containsBytes(string(encoded)) {
		t.Fatalf("encoded records = %s, err = %v", encoded, err)
	}

	merged := Message{Role: MessageRoleUser, Content: "image delivery", Images: items[0].Images, PendingImageDelivery: &PendingImageDelivery{
		Retained: Message{Role: MessageRoleUser, Content: "unrelated"}, Records: records,
	}}
	messages := []Message{{Role: MessageRoleAssistant, Content: "delivered earlier"}, merged, {Role: MessageRoleUser, Content: "later text"}}
	lineage := newConversationLineage(messages)
	quarantined, next, ok := QuarantineImageDelivery(lineage, messages, 1, ImageRecoveryFailed)
	if !ok || len(quarantined) != 3 || quarantined[1].Content != "unrelated" || quarantined[2].Content != "later text" {
		t.Fatalf("quarantined = %+v, ok = %v", quarantined, ok)
	}
	if len(next.ImageRecoveries) != 2 || next.ImageRecoveries[0].Status != ImageRecoveryFailed {
		t.Fatalf("recoveries = %+v", next.ImageRecoveries)
	}
	if messages[1].PendingImageDelivery == nil || len(lineage.ImageRecoveries) != 0 {
		t.Fatal("quarantine mutated input")
	}
}

func TestImageDeliveryCloneResolveNormalizeAndPersistence(t *testing.T) {
	pending := &PendingImageDelivery{Retained: Message{Role: MessageRoleUser, Content: "keep"}, Records: []ImageRecoveryRecord{{ID: "record", Text: "original", Images: []ImageReference{{ID: "img"}}, Status: ImageRecoveryFailed}}}
	messages := []Message{{Role: MessageRoleUser, Content: "merged", PendingImageDelivery: pending}}
	lineage := newConversationLineage(messages)
	lineage.ImageRecoveries = []ImageRecoveryRecord{{ID: "old", Images: []ImageReference{{ID: "ref"}}, Status: ImageRecoveryFailed}}
	cloned := lineage.Clone()
	cloned.Generations[0].Messages[0].PendingImageDelivery.Records[0].Images[0].ID = "changed"
	cloned.ImageRecoveries[0].Images[0].ID = "changed"
	if lineage.Generations[0].Messages[0].PendingImageDelivery.Records[0].Images[0].ID != "img" || lineage.ImageRecoveries[0].Images[0].ID != "ref" {
		t.Fatal("clone aliases image recovery data")
	}
	resolved, ok := ResolveImageDelivery(messages, 0)
	if !ok || resolved[0].PendingImageDelivery != nil || messages[0].PendingImageDelivery == nil {
		t.Fatal("resolve did not isolate and clear exact marker")
	}
	normalized := NormalizePendingImageDeliveries(lineage)
	if normalized.Generations[0].Messages[0].PendingImageDelivery.Records[0].Status != ImageRecoveryDeliveryUnconfirmed {
		t.Fatalf("normalized status = %+v", normalized.Generations[0].Messages[0].PendingImageDelivery.Records)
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
	if !reflect.DeepEqual(restored.ImageRecoveries, lineage.ImageRecoveries) || !reflect.DeepEqual(restored.Generations[0].Messages[0].PendingImageDelivery.Retained, pending.Retained) {
		t.Fatalf("persisted lineage lost metadata: %+v", restored)
	}
	if len(restored.Generations[0].Messages[0].PendingImageDelivery.Records) != 1 || restored.Generations[0].Messages[0].PendingImageDelivery.Records[0].Images[0].ID != "img" {
		t.Fatalf("persisted pending refs lost: %+v", restored.Generations[0].Messages[0].PendingImageDelivery)
	}
	if containsBytes(string(data)) {
		t.Fatalf("persisted image data: %s", data)
	}
}

func containsBytes(value string) bool {
	return value == "secret" || value == "secret2" || value == "base64"
}
