package agent

import (
	"crypto/rand"
	"encoding/hex"
	"strconv"
	"sync/atomic"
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

// PendingImageDelivery identifies a coalesced message containing image items.
type PendingImageDelivery struct {
	Retained Message               `json:"retained"`
	Records  []ImageRecoveryRecord `json:"records"`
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
	return &PendingImageDelivery{Retained: cloneMessage(pending.Retained), Records: cloneImageRecoveryRecords(pending.Records)}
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

// QuarantineImageDelivery replaces the tagged message at index with its retained
// context, or removes it when no unrelated content remains. Records are appended
// outside generations so compaction and cleanup cannot erase their provenance.
func QuarantineImageDelivery(lineage ConversationLineage, messages []Message, index int, status ImageRecoveryStatus) ([]Message, ConversationLineage, bool) {
	if index < 0 || index >= len(messages) || messages[index].PendingImageDelivery == nil {
		return cloneMessages(messages), lineage.Clone(), false
	}
	nextMessages := cloneMessages(messages)
	pending := clonePendingImageDelivery(messages[index].PendingImageDelivery)
	if pending.Retained.Role != "" || pending.Retained.Content != "" || len(pending.Retained.Images) > 0 {
		nextMessages[index] = pending.Retained
	} else {
		nextMessages = append(nextMessages[:index], nextMessages[index+1:]...)
	}
	nextLineage := lineage.Clone()
	records := cloneImageRecoveryRecords(pending.Records)
	for i := range records {
		records[i].Status = status
	}
	nextLineage.ImageRecoveries = append(nextLineage.ImageRecoveries, records...)
	if len(nextLineage.Generations) == 0 {
		nextLineage = newConversationLineage(nextMessages)
		nextLineage.ImageRecoveries = append(cloneImageRecoveryRecords(lineage.ImageRecoveries), records...)
	} else {
		generation := &nextLineage.Generations[len(nextLineage.Generations)-1]
		if index < len(generation.SummaryPrefix) {
			generation.SummaryPrefix[index] = cloneMessage(nextMessages[index])
		} else {
			rawIndex := index - len(generation.SummaryPrefix)
			if rawIndex >= 0 && rawIndex < len(generation.Messages) {
				if index < len(nextMessages) {
					generation.Messages[rawIndex] = cloneMessage(nextMessages[index])
				} else {
					generation.Messages = append(generation.Messages[:rawIndex], generation.Messages[rawIndex+1:]...)
				}
			}
		}
	}
	return nextMessages, nextLineage, true
}

// ResolveImageDelivery clears the marker for the exact tagged message only.
func ResolveImageDelivery(messages []Message, index int) ([]Message, bool) {
	if index < 0 || index >= len(messages) || messages[index].PendingImageDelivery == nil {
		return cloneMessages(messages), false
	}
	next := cloneMessages(messages)
	next[index].PendingImageDelivery = nil
	return next, true
}

// NormalizePendingImageDeliveries marks persisted pending deliveries unconfirmed.
func NormalizePendingImageDeliveries(lineage ConversationLineage) ConversationLineage {
	next := lineage.Clone()
	for i := range next.Generations {
		for _, messages := range [][]Message{next.Generations[i].SummaryPrefix, next.Generations[i].Messages} {
			for j := range messages {
				if messages[j].PendingImageDelivery == nil {
					continue
				}
				for k := range messages[j].PendingImageDelivery.Records {
					messages[j].PendingImageDelivery.Records[k].Status = ImageRecoveryDeliveryUnconfirmed
				}
			}
		}
	}
	return next
}
