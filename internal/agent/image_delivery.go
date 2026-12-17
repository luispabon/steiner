package agent

import (
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/luispabon/steiner/internal/output"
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

// ImageRecoveryFailed and ImageRecoveryDeliveryUnconfirmed are the recorded
// dispositions of a quarantined image delivery.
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
	// AttemptID identifies this delivery for every attempt that carries it. It
	// is generated when the marker is created, so two deliveries attempted in
	// the same turn never share an attempt identity.
	AttemptID string `json:"attempt_id,omitempty"`
	// Fresh marks a delivery drained into the live session and not yet
	// attempted. A run seed keeps a fresh marker so the turn can deliver it;
	// normalization for any persisted lineage quarantines it instead.
	Fresh bool `json:"-"`
	// Permitted marks the exact delivery the current turn has routed and may
	// project. The turn sets it immediately before assembly and clears it after
	// the call; it is never serialized.
	Permitted bool `json:"-"`
}

// ImageDeliveryError reports a user image delivery that could not reach the
// model. It wraps ErrImagesRequired so callers that classify required-image
// failures keep working, and it names the images and the next step.
type ImageDeliveryError struct {
	AttemptID string
	ImageIDs  []string
	Cause     string
}

// Error implements error.
func (e *ImageDeliveryError) Error() string {
	ids := strings.Join(e.ImageIDs, ", ")
	if ids == "" {
		ids = "unknown"
	}
	return fmt.Sprintf("image delivery %s failed: %s; images: %s: %v", e.AttemptID, e.Cause, ids, ErrImagesRequired)
}

// Unwrap reports the required-image sentinel.
func (e *ImageDeliveryError) Unwrap() error { return ErrImagesRequired }

// ImageDeliveryAttemptID identifies one attempt to deliver a pending marker.
// The marker's own AttemptID carries the identity, so the wall clock and the
// turn number never have to be unique.
func ImageDeliveryAttemptID(pending *PendingImageDelivery, turn int) string {
	if pending == nil || pending.AttemptID == "" {
		return fmt.Sprintf("image-delivery-turn-%d", turn)
	}
	return fmt.Sprintf("image-delivery-%s-turn-%d", pending.AttemptID, turn)
}

// ImageDeliveryImageIDs returns the image IDs recorded for a pending delivery.
func ImageDeliveryImageIDs(pending *PendingImageDelivery) []string {
	if pending == nil {
		return nil
	}
	var ids []string
	for _, record := range pending.Records {
		for _, image := range record.Images {
			if image.ID != "" {
				ids = append(ids, image.ID)
			}
		}
	}
	return ids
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
	// Since Go 1.24 crypto/rand.Read never returns an error; it crashes the
	// program if the system entropy source fails, so ignoring it is safe.
	_, _ = rand.Read(data[:])
	return hex.EncodeToString(data[:])
}()

func newImageRecoveryRecordID() string {
	return "image_" + imageRecoveryNonce + "_" + strconv.FormatUint(imageRecoverySequence.Add(1), 10)
}

// newImageDeliveryAttemptID returns an identity unique to one pending delivery
// within this process and distinguishable from another process's.
func newImageDeliveryAttemptID() string {
	return "image_delivery_" + imageRecoveryNonce + "_" + strconv.FormatUint(imageRecoverySequence.Add(1), 10)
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
	return &PendingImageDelivery{Retained: pending.Retained, Records: cloneImageRecoveryRecords(pending.Records), Timestamp: pending.Timestamp, AttemptID: pending.AttemptID, Fresh: pending.Fresh, Permitted: pending.Permitted}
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
// Records already present in lineage.ImageRecoveries are not appended again,
// and the first recorded status wins, so a repeated quarantine is a no-op.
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
	nextLineage.ImageRecoveries = appendNewImageRecoveries(nextLineage.ImageRecoveries, records)
	return nextLineage.FullMessages(), nextLineage, true
}

// appendNewImageRecoveries appends records whose ID is not already recorded,
// leaving the existing disposition of a repeated delivery in place.
func appendNewImageRecoveries(existing, records []ImageRecoveryRecord) []ImageRecoveryRecord {
	if len(records) == 0 {
		return existing
	}
	seen := make(map[string]struct{}, len(existing)+len(records))
	for _, record := range existing {
		seen[record.ID] = struct{}{}
	}
	for _, record := range records {
		if _, ok := seen[record.ID]; ok {
			continue
		}
		seen[record.ID] = struct{}{}
		existing = append(existing, record)
	}
	return existing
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
	return normalizePendingImageDeliveries(lineage, false)
}

// normalizePendingImageDeliveries quarantines pending markers as
// delivery_unconfirmed. keepFresh leaves a marker the live session drained and
// has not yet attempted, so the run it seeds can still deliver it.
func normalizePendingImageDeliveries(lineage ConversationLineage, keepFresh bool) ConversationLineage {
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
			if pending == nil || (keepFresh && pending.Fresh) {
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

// PendingImageDeliveryIndex returns the raw index of the latest generation's
// pending image delivery, or -1 when none exists.
func PendingImageDeliveryIndex(lineage ConversationLineage) int {
	if len(lineage.Generations) == 0 {
		return -1
	}
	messages := lineage.Generations[len(lineage.Generations)-1].Messages
	for i := len(messages) - 1; i >= 0; i-- {
		if messages[i].PendingImageDelivery() != nil {
			return i
		}
	}
	return -1
}

// SetImageDeliveryPermit marks or clears the projection permit on the pending
// delivery at rawIndex in the latest generation. Only the live attempt that
// routed the delivery sets it; a reloaded lineage never carries one.
func SetImageDeliveryPermit(lineage ConversationLineage, rawIndex int, permit bool) (ConversationLineage, bool) {
	if rawIndex < 0 || len(lineage.Generations) == 0 {
		return lineage.Clone(), false
	}
	latest := lineage.Generations[len(lineage.Generations)-1]
	if rawIndex >= len(latest.Messages) || latest.Messages[rawIndex].PendingImageDelivery() == nil {
		return lineage.Clone(), false
	}
	next := lineage.Clone()
	message := &next.Generations[len(next.Generations)-1].Messages[rawIndex]
	pending := clonePendingImageDelivery(message.PendingImageDelivery())
	pending.Permitted = permit
	if permit {
		pending.Fresh = false
	}
	*message = withPendingImageDelivery(*message, pending)
	return next, true
}

// clearImageDeliveryPermits removes any projection permit left in lineage.
func clearImageDeliveryPermits(lineage ConversationLineage) ConversationLineage {
	next := lineage.Clone()
	for i := range next.Generations {
		generation := &next.Generations[i]
		clear := func(messages []Message) {
			for j := range messages {
				pending := messages[j].PendingImageDelivery()
				if pending == nil || !pending.Permitted {
					continue
				}
				cleared := clonePendingImageDelivery(pending)
				cleared.Permitted = false
				messages[j] = withPendingImageDelivery(messages[j], cleared)
			}
		}
		clear(generation.SummaryPrefix)
		clear(generation.Messages)
	}
	return next
}

// imageDeliveryFailedEvent builds the bounded failure event for records.
func imageDeliveryFailedEvent(attemptID, cause string, records []ImageRecoveryRecord) output.Event {
	out := make([]output.ImageDeliveryRecord, 0, len(records))
	for _, record := range records {
		recordOut := output.ImageDeliveryRecord{ID: record.ID, Text: record.Text, Status: string(record.Status)}
		for _, image := range record.Images {
			recordOut.Images = append(recordOut.Images, output.ImageDeliveryRef{ID: image.ID, FilePath: image.FilePath, MediaType: image.MediaType, Width: image.Width, Height: image.Height, SizeBytes: image.SizeBytes})
		}
		out = append(out, recordOut)
	}
	return output.NewImageDeliveryFailedEvent(attemptID, cause, out)
}
