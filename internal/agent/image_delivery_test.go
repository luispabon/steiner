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

func TestImageDeliveryAttemptIDsStayDistinctWithinOneTurn(t *testing.T) {
	images := []ImageBlock{{ID: "img-1", FilePath: "/tmp/a.png", MediaType: "image/png", Data: imagePayloadFixture}}
	first := pendingImageDeliveryFor(Message{}, []SteerMessage{{Text: "first", Images: images}}, DeliveryParts{})
	second := pendingImageDeliveryFor(Message{}, []SteerMessage{{Text: "second", Images: images}}, DeliveryParts{})
	if first.AttemptID == "" || second.AttemptID == "" {
		t.Fatalf("attempt ids missing: %q, %q", first.AttemptID, second.AttemptID)
	}
	if first.AttemptID == second.AttemptID {
		t.Fatalf("two deliveries share attempt id %q", first.AttemptID)
	}
	if firstID, secondID := ImageDeliveryAttemptID(first, 1), ImageDeliveryAttemptID(second, 1); firstID == secondID {
		t.Fatalf("attempt IDs collide in one turn: %q", firstID)
	}
	if ImageDeliveryAttemptID(nil, 1) == ImageDeliveryAttemptID(first, 1) {
		t.Fatalf("marker-less attempt reused delivery identity %q", ImageDeliveryAttemptID(first, 1))
	}
	cloned := clonePendingImageDelivery(first)
	if cloned.AttemptID != first.AttemptID || ImageDeliveryAttemptID(cloned, 1) != ImageDeliveryAttemptID(first, 1) {
		t.Fatalf("clone changed attempt identity: %q, want %q", cloned.AttemptID, first.AttemptID)
	}
}

func TestQuarantineRemovesEmptyMessageByRawIndexPreservingSummary(t *testing.T) {
	prefix := []Message{{Role: MessageRoleSummary, Content: "summary"}, withPendingImageDelivery(Message{Role: MessageRoleUser, Content: "summary copy"}, &PendingImageDelivery{Retained: RetainedImageContext{Content: "must not survive"}, Records: []ImageRecoveryRecord{{ID: "summary", Text: "text"}}})}
	raw := []Message{{Role: MessageRoleUser, Content: "before"}, withPendingImageDelivery(Message{Role: MessageRoleUser, Content: "pending"}, &PendingImageDelivery{Records: []ImageRecoveryRecord{{ID: "same", Text: "text", Images: []ImageReference{{ID: "ref"}}}}}), {Role: MessageRoleUser, Content: "after"}}
	lineage := newConversationLineage(nil).WithNewGeneration(prefix, raw)
	prefixBytes, err := json.Marshal(lineage.Generations[1].SummaryPrefix)
	if err != nil {
		t.Fatal(err)
	}
	conversation, got, ok := QuarantineImageDelivery(lineage, 1, ImageRecoveryFailed)
	if !ok || len(got.Generations[1].Messages) != 2 || got.Generations[1].Messages[1].Content != "after" || len(conversation) != 4 {
		t.Fatalf("quarantine result = %+v, conversation=%+v", got, conversation)
	}
	if !reflect.DeepEqual(got.Generations[1].SummaryPrefix, prefix) || got.Generations[1].SummaryPrefix[1].Content != "summary copy" {
		t.Fatalf("summary prefix changed: %+v", got.Generations[1].SummaryPrefix)
	}
	gotPrefixBytes, err := json.Marshal(got.Generations[1].SummaryPrefix)
	if err != nil {
		t.Fatal(err)
	}
	if string(gotPrefixBytes) != string(prefixBytes) {
		t.Fatalf("summary prefix bytes changed: %s, want %s", gotPrefixBytes, prefixBytes)
	}
}

func TestNormalizePendingImageDeliveriesRemovesDedupesAndPreservesPrefix(t *testing.T) {
	plainPrefix := []Message{{Role: MessageRoleSummary, Content: "older summary"}, {Role: MessageRoleSummary, Content: "newer summary"}}
	prefixBytes, err := json.Marshal(plainPrefix)
	if err != nil {
		t.Fatal(err)
	}
	summaryCopy := withPendingImageDelivery(Message{Role: MessageRoleUser, Content: "summary copy"}, &PendingImageDelivery{
		Retained: RetainedImageContext{Content: "unrelated summary text"},
		Records:  []ImageRecoveryRecord{{ID: "summary-record", Text: "summary text"}},
	})
	firstPrefix := append(append([]Message{}, plainPrefix...), summaryCopy)
	firstMessages := []Message{
		{Role: MessageRoleUser, Content: "first"},
		withPendingImageDelivery(Message{Role: MessageRoleUser, Content: "empty retained"}, &PendingImageDelivery{Records: []ImageRecoveryRecord{{ID: "shared"}}}),
		{Role: MessageRoleUser, Content: "last"},
	}
	secondMessages := []Message{
		withPendingImageDelivery(Message{Role: MessageRoleUser, Content: "empty retained again"}, &PendingImageDelivery{Records: []ImageRecoveryRecord{{ID: "shared"}, {ID: "fresh"}}}),
		{Role: MessageRoleUser, Content: "after"},
	}
	lineage := ConversationLineage{
		Generations:      []ConversationGeneration{newConversationGeneration(1, firstPrefix, firstMessages)},
		NextGenerationID: 2,
		ImageRecoveries:  []ImageRecoveryRecord{{ID: "shared", Text: "seeded", Images: []ImageReference{{ID: "ref"}}, Status: ImageRecoveryFailed}},
	}
	lineage = lineage.WithNewGeneration(nil, secondMessages)

	normalized := NormalizePendingImageDeliveries(lineage)

	if got := normalized.Generations[0].Messages; len(got) != 2 || got[0].Content != "first" || got[1].Content != "last" {
		t.Fatalf("first generation messages = %+v", got)
	}
	if got := normalized.Generations[1].Messages; len(got) != 1 || got[0].Content != "after" {
		t.Fatalf("second generation messages = %+v", got)
	}
	if pending := normalized.Generations[0].SummaryPrefix[2].PendingImageDelivery(); pending != nil || normalized.Generations[0].SummaryPrefix[2].Content != "summary copy" {
		t.Fatalf("summary marker not cleared: %+v", normalized.Generations[0].SummaryPrefix[2])
	}
	gotPrefixBytes, err := json.Marshal(normalized.Generations[0].SummaryPrefix[:2])
	if err != nil {
		t.Fatal(err)
	}
	if string(gotPrefixBytes) != string(prefixBytes) {
		t.Fatalf("existing summary content changed: %s, want %s", gotPrefixBytes, prefixBytes)
	}
	statuses := make(map[string]ImageRecoveryStatus, len(normalized.ImageRecoveries))
	for _, record := range normalized.ImageRecoveries {
		if _, duplicate := statuses[record.ID]; duplicate {
			t.Fatalf("duplicate recovery record %q in %+v", record.ID, normalized.ImageRecoveries)
		}
		statuses[record.ID] = record.Status
	}
	if len(normalized.ImageRecoveries) != 3 || statuses["shared"] != ImageRecoveryFailed || statuses["summary-record"] != ImageRecoveryDeliveryUnconfirmed || statuses["fresh"] != ImageRecoveryDeliveryUnconfirmed {
		t.Fatalf("recoveries = %+v", normalized.ImageRecoveries)
	}
	if again := NormalizePendingImageDeliveries(normalized); !reflect.DeepEqual(again, normalized) {
		t.Fatalf("normalization is not idempotent: %+v", again)
	}
	if lineage.Generations[1].Messages[0].PendingImageDelivery() == nil {
		t.Fatal("normalization mutated its input")
	}
}

func TestQuarantineRetainsSkillAndCompletionText(t *testing.T) {
	t.Parallel()
	h := newDriverHarness(t, nil, nil)
	h.bg.setPending("a")
	skillBlock := "<skill name=\"implement\">\nfollow the skill block\n</skill>"
	h.d.Submit("see attached", []ImageBlock{{ID: "img-1", FilePath: "/tmp/a.png", Data: imagePayloadFixture}}, SubmitMeta{SkillBlocks: []string{skillBlock}})
	h.d.DeliverCompletions([]SubAgentCompletion{completionFor(1, "a")})
	h.start()
	call := h.nextRun()
	conversation := call.in.Conversation
	pending := conversation[len(conversation)-1].PendingImageDelivery()
	if pending == nil {
		t.Fatalf("delivery has no pending marker: %+v", conversation[len(conversation)-1])
	}
	quarantined, next, ok := QuarantineImageDelivery(newConversationLineage(conversation), len(conversation)-1, ImageRecoveryDeliveryUnconfirmed)
	if !ok || len(quarantined) != len(conversation) {
		t.Fatalf("quarantine = %d messages, ok = %v, want %d", len(quarantined), ok, len(conversation))
	}
	retained := quarantined[len(quarantined)-1]
	if retained.Content != pending.Retained.Content {
		t.Fatalf("retained content = %q, want %q", retained.Content, pending.Retained.Content)
	}
	if !strings.Contains(retained.Content, "follow the skill block") || !strings.Contains(retained.Content, `agent_id="a"`) || strings.Contains(retained.Content, "see attached") {
		t.Fatalf("retained delivery lost or gained text: %q", retained.Content)
	}
	if len(next.ImageRecoveries) != 1 || next.ImageRecoveries[0].Text != "see attached" || next.ImageRecoveries[0].Status != ImageRecoveryDeliveryUnconfirmed {
		t.Fatalf("recovery = %+v", next.ImageRecoveries)
	}
	call.finish()
}

func TestPersistedPendingImageDeliveryOmitsImagePayload(t *testing.T) {
	t.Parallel()
	payload := strings.Repeat("iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJ", 4)
	timestamp := time.Unix(1750000000, 0).UTC()
	msg := withPendingImageDelivery(Message{
		Role:      MessageRoleUser,
		Content:   "look",
		Images:    []ImageBlock{{ID: "img-1", FilePath: "/tmp/a.png", MediaType: "image/png", Data: payload, Width: 640, Height: 480, SizeBytes: 4096}},
		Timestamp: timestamp,
	}, &PendingImageDelivery{
		Retained:  RetainedImageContext{Role: MessageRoleUser, Content: "look"},
		Records:   []ImageRecoveryRecord{{ID: "record-1", Text: "look", Images: []ImageReference{{ID: "img-1", FilePath: "/tmp/a.png", MediaType: "image/png", Width: 640, Height: 480, SizeBytes: 4096}}, Status: ImageRecoveryDeliveryUnconfirmed}},
		Timestamp: timestamp,
	})
	lineage := newConversationLineage([]Message{msg})
	data, err := json.Marshal(LineageWithoutImageData(lineage))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), payload) || strings.Contains(string(data), `"data":`) {
		t.Fatalf("persisted lineage carries image bytes: %s", data)
	}
	if !strings.Contains(string(data), `"pending_image_delivery"`) {
		t.Fatalf("pending marker missing from provider metadata: %s", data)
	}
	// The marker lives under provider_metadata, never as a top-level Message field.
	var envelope struct {
		Generations []struct {
			Messages []struct {
				PendingImageDelivery json.RawMessage            `json:"pending_image_delivery"`
				ProviderMetadata     map[string]json.RawMessage `json:"provider_metadata"`
			} `json:"messages"`
		} `json:"generations"`
	}
	if err := json.Unmarshal(data, &envelope); err != nil {
		t.Fatal(err)
	}
	persistedJSON := envelope.Generations[0].Messages[0]
	if len(persistedJSON.PendingImageDelivery) != 0 {
		t.Fatalf("pending marker serialized as a top-level message field: %s", data)
	}
	if len(persistedJSON.ProviderMetadata["pending_image_delivery"]) == 0 {
		t.Fatalf("pending marker missing from provider metadata: %s", data)
	}
	var restored ConversationLineage
	if err := json.Unmarshal(data, &restored); err != nil {
		t.Fatal(err)
	}
	persisted := restored.Generations[0].Messages[0]
	if len(persisted.Images) != 0 {
		t.Fatalf("persisted images = %+v, want none", persisted.Images)
	}
	if !reflect.DeepEqual(persisted.PendingImageDelivery(), msg.PendingImageDelivery()) {
		t.Fatalf("restored marker = %+v, want %+v", persisted.PendingImageDelivery(), msg.PendingImageDelivery())
	}
	if !persisted.Timestamp.Equal(timestamp) {
		t.Fatalf("restored timestamp = %v, want %v", persisted.Timestamp, timestamp)
	}
	if msg.Images[0].Data != payload {
		t.Fatal("persistence sanitizer mutated its input")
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

func TestInitializeRunStateNormalizesPendingDeliveryAndKeepsSeedRecovery(t *testing.T) {
	conversation := []Message{
		{Role: MessageRoleUser, Content: "before"},
		withPendingImageDelivery(Message{Role: MessageRoleUser, Content: "image only"}, &PendingImageDelivery{Records: []ImageRecoveryRecord{{ID: "seeded", Text: "image only", Images: []ImageReference{{ID: "img"}}}}}),
	}
	seed := newConversationLineage(conversation)
	seed.ImageRecoveries = []ImageRecoveryRecord{{ID: "seeded", Text: "persisted", Images: []ImageReference{{ID: "img"}}, Status: ImageRecoveryFailed}}

	state := initializeRunState(RunRequest{SourceConversation: conversation, SeedLineage: seed})

	if got := state.Lineage.FullMessages(); len(got) != 1 || got[0].Content != "before" {
		t.Fatalf("run lineage = %+v", got)
	}
	if !reflect.DeepEqual(state.Lineage.ImageRecoveries, seed.ImageRecoveries) {
		t.Fatalf("run recoveries = %+v, want %+v", state.Lineage.ImageRecoveries, seed.ImageRecoveries)
	}
}
