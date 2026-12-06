package agent

import (
	"crypto/rand"
	"encoding/hex"
	"strconv"
	"sync/atomic"
	"time"
)

// ImageReference contains image metadata without image payload bytes.
type ImageReference struct {
	ID        string `json:"id,omitempty"`
	FilePath  string `json:"file_path,omitempty"`
	MediaType string `json:"media_type,omitempty"`
	Width     int    `json:"width,omitempty"`
	Height    int    `json:"height,omitempty"`
	SizeBytes int    `json:"size_bytes,omitempty"`
}

// ImageRecoveryStatus is the disposition of a quarantined image delivery.
type ImageRecoveryStatus string

const (
	ImageRecoveryFailed              ImageRecoveryStatus = "failed"
	ImageRecoveryDeliveryUnconfirmed ImageRecoveryStatus = "delivery_unconfirmed"
)

// ImageRecoveryRecord preserves one original image-bearing item without bytes.
type ImageRecoveryRecord struct {
	ID     string              `json:"id"`
	Text   string              `json:"text"`
	Images []ImageReference    `json:"images"`
	Status ImageRecoveryStatus `json:"status"`
}

// RetainedImageContext contains only text fields retained after quarantine.
type RetainedImageContext struct {
	Role        MessageRole `json:"role,omitempty"`
	Content     string      `json:"content,omitempty"`
	Source      string      `json:"source,omitempty"`
	RequestText string      `json:"request_text,omitempty"`
}

// PendingImageDelivery marks an image-bearing delivery without adding bytes to snapshots.
type PendingImageDelivery struct {
	Retained  RetainedImageContext  `json:"retained"`
	Records   []ImageRecoveryRecord `json:"records"`
	Timestamp time.Time             `json:"timestamp,omitzero"`
}

// PendingImageDelivery returns the marker from local provider metadata.
func (m Message) PendingImageDelivery() *PendingImageDelivery {
	if m.ProviderMetadata == nil {
		return nil
	}
	return m.ProviderMetadata.PendingImageDelivery
}

func withPendingImageDelivery(m Message, pending *PendingImageDelivery) Message {
	if m.ProviderMetadata == nil {
		if pending == nil {
			return m
		}
		m.ProviderMetadata = &MessageProviderMetadata{}
	}
	metadata := *m.ProviderMetadata
	metadata.PendingImageDelivery = clonePendingImageDelivery(pending)
	m.ProviderMetadata = &metadata
	return m
}

var imageRecoverySequence atomic.Uint64
var imageRecoveryNonce = func() string {
	var data [8]byte
	_, _ = rand.Read(data[:])
	return hex.EncodeToString(data[:])
}()

func newImageRecoveryRecordID() string {
	return "image_" + imageRecoveryNonce + "_" + strconv.FormatUint(imageRecoverySequence.Add(1), 10)
}

func imageRecoveryRecords(items []SteerMessage) []ImageRecoveryRecord {
	var records []ImageRecoveryRecord
	for _, item := range items {
		if len(item.Images) == 0 {
			continue
		}
		record := ImageRecoveryRecord{ID: newImageRecoveryRecordID(), Text: item.Text, Images: make([]ImageReference, len(item.Images))}
		for i, image := range item.Images {
			record.Images[i] = ImageReference{ID: image.ID, FilePath: image.FilePath, MediaType: image.MediaType, Width: image.Width, Height: image.Height, SizeBytes: image.SizeBytes}
		}
		records = append(records, record)
	}
	return records
}

func clonePendingImageDelivery(pending *PendingImageDelivery) *PendingImageDelivery {
	if pending == nil {
		return nil
	}
	return &PendingImageDelivery{Retained: pending.Retained, Records: cloneImageRecoveryRecords(pending.Records), Timestamp: pending.Timestamp}
}

func cloneImageRecoveryRecords(records []ImageRecoveryRecord) []ImageRecoveryRecord {
	if len(records) == 0 {
		return nil
	}
	cloned := make([]ImageRecoveryRecord, len(records))
	for i, record := range records {
		cloned[i] = record
		cloned[i].Images = append([]ImageReference(nil), record.Images...)
	}
	return cloned
}

// QuarantineImageDelivery replaces or removes the tagged message at rawIndex in
// the latest generation's RawMessages, preserving the original timestamp.
// rawIndex indexes ConversationGeneration.Messages, never SummaryPrefix.
// Conversation is returned from the updated lineage's full latest view.
func QuarantineImageDelivery(lineage ConversationLineage, rawIndex int, status ImageRecoveryStatus) ([]Message, ConversationLineage, bool) {
	if len(lineage.Generations) == 0 {
		return nil, lineage.Clone(), false
	}
	latest := lineage.Generations[len(lineage.Generations)-1]
	if rawIndex < 0 || rawIndex >= len(latest.Messages) || latest.Messages[rawIndex].PendingImageDelivery() == nil {
		return lineage.FullMessages(), lineage.Clone(), false
	}
	nextLineage := lineage.Clone()
	generation := &nextLineage.Generations[len(nextLineage.Generations)-1]
	message := generation.Messages[rawIndex]
	pending := message.PendingImageDelivery()
	if pending.Retained.Role != "" || pending.Retained.Content != "" {
		generation.Messages[rawIndex] = Message{Role: pending.Retained.Role, Content: pending.Retained.Content, Source: pending.Retained.Source, RequestText: pending.Retained.RequestText, Timestamp: message.Timestamp}
	} else {
		generation.Messages = append(generation.Messages[:rawIndex], generation.Messages[rawIndex+1:]...)
	}
	records := cloneImageRecoveryRecords(pending.Records)
	for i := range records {
		records[i].Status = status
	}
	nextLineage.ImageRecoveries = append(nextLineage.ImageRecoveries, records...)
	return nextLineage.FullMessages(), nextLineage, true
}

// ResolveImageDelivery clears the marker for the exact tagged message only.
func ResolveImageDelivery(messages []Message, index int) ([]Message, bool) {
	if index < 0 || index >= len(messages) || messages[index].PendingImageDelivery() == nil {
		return cloneMessages(messages), false
	}
	next := cloneMessages(messages)
	next[index] = withPendingImageDelivery(next[index], nil)
	return next, true
}

// NormalizePendingImageDeliveries quarantines pending markers in every saved
// generation. Raw messages are replaced by their retained context or removed;
// summary copies only lose the marker, and a summary copy can be the sole
// surviving holder of a record after compaction, so its records move too.
// Records dedupe by ID across generations and existing recoveries. No content
// is submitted.
func NormalizePendingImageDeliveries(lineage ConversationLineage) ConversationLineage {
	next := lineage.Clone()
	seen := make(map[string]struct{}, len(next.ImageRecoveries))
	for _, record := range next.ImageRecoveries {
		seen[record.ID] = struct{}{}
	}
	moveRecords := func(records []ImageRecoveryRecord) {
		for _, record := range records {
			if _, exists := seen[record.ID]; exists {
				continue
			}
			record.Status = ImageRecoveryDeliveryUnconfirmed
			next.ImageRecoveries = append(next.ImageRecoveries, cloneImageRecoveryRecords([]ImageRecoveryRecord{record})[0])
			seen[record.ID] = struct{}{}
		}
	}
	for i := range next.Generations {
		generation := &next.Generations[i]
		for j := range generation.SummaryPrefix {
			pending := generation.SummaryPrefix[j].PendingImageDelivery()
			if pending == nil {
				continue
			}
			moveRecords(pending.Records)
			generation.SummaryPrefix[j] = withPendingImageDelivery(generation.SummaryPrefix[j], nil)
		}
		for j := 0; j < len(generation.Messages); j++ {
			message := generation.Messages[j]
			pending := message.PendingImageDelivery()
			if pending == nil {
				continue
			}
			moveRecords(pending.Records)
			if pending.Retained.Role != "" || pending.Retained.Content != "" {
				generation.Messages[j] = withPendingImageDelivery(Message{Role: pending.Retained.Role, Content: pending.Retained.Content, Source: pending.Retained.Source, RequestText: pending.Retained.RequestText, Timestamp: message.Timestamp}, nil)
			} else {
				generation.Messages = append(generation.Messages[:j], generation.Messages[j+1:]...)
				j--
			}
		}
	}
	return next
}
