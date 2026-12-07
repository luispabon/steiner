package tui

import (
	"encoding/base64"
	"errors"
	"fmt"
	"net/http"
	"os"
	"strconv"
	"strings"

	tea "charm.land/bubbletea/v2"

	"github.com/luispabon/steiner/internal/agent"
	"github.com/luispabon/steiner/internal/output"
)

// imageRecoveryBatch keeps one quarantined delivery's attempt identity with the
// records the user can restore. A restored record stays in the batch so its
// image IDs keep their history-owned store files, but /image-retry no longer
// offers it.
type imageRecoveryBatch struct {
	attemptID string
	records   []output.ImageDeliveryRecord
	restored  map[string]struct{}
}

func (b imageRecoveryBatch) isRestored(recordID string) bool {
	_, ok := b.restored[recordID]
	return ok
}

// applyImageDeliveryFailedEvent stores the recoverable records and shows one
// notice. A repeated attempt is ignored so the notice never duplicates.
func (m *Model) applyImageDeliveryFailedEvent(payload output.ImageDeliveryFailedEvent) {
	records := recoverableImageRecoveryRecords(payload.Records)
	if len(records) == 0 {
		return
	}
	if payload.AttemptID != "" && m.hasImageRecoveryAttempt(payload.AttemptID) {
		return
	}
	m.imageRecoveries = append(m.imageRecoveries, imageRecoveryBatch{
		attemptID: payload.AttemptID,
		records:   records,
	})
	m.imageDeliveryWarningAttempt = payload.AttemptID

	target := "the failed image delivery"
	if ids := imageRecoveryImageIDs(records); len(ids) > 0 {
		target = strings.Join(ids, ", ")
	}
	m.content.AppendNotice(noticeWarn, fmt.Sprintf("image delivery did not complete for %s; run /image-retry to restore and resend", target), "")
}

func (m *Model) hasImageRecoveryAttempt(attemptID string) bool {
	for _, batch := range m.imageRecoveries {
		if batch.attemptID == attemptID {
			return true
		}
	}
	return false
}

func recoverableImageRecoveryRecords(records []output.ImageDeliveryRecord) []output.ImageDeliveryRecord {
	out := make([]output.ImageDeliveryRecord, 0, len(records))
	for _, record := range records {
		switch record.Status {
		case string(agent.ImageRecoveryFailed), string(agent.ImageRecoveryDeliveryUnconfirmed):
			out = append(out, record)
		}
	}
	return out
}

func imageRecoveryImageIDs(records []output.ImageDeliveryRecord) []string {
	seen := make(map[string]struct{})
	var ids []string
	for _, record := range records {
		for _, image := range record.Images {
			if image.ID == "" {
				continue
			}
			if _, ok := seen[image.ID]; ok {
				continue
			}
			seen[image.ID] = struct{}{}
			ids = append(ids, image.ID)
		}
	}
	return ids
}

// imageRecoveryRecords returns the records /image-retry can still offer.
func (m *Model) imageRecoveryRecords() []output.ImageDeliveryRecord {
	var records []output.ImageDeliveryRecord
	for _, batch := range m.imageRecoveries {
		for _, record := range batch.records {
			if batch.isRestored(record.ID) {
				continue
			}
			records = append(records, record)
		}
	}
	return records
}

// allImageRecoveryRecords returns every stored record, restored or not, for
// image IDs whose store files history still references.
func (m *Model) allImageRecoveryRecords() []output.ImageDeliveryRecord {
	var records []output.ImageDeliveryRecord
	for _, batch := range m.imageRecoveries {
		records = append(records, batch.records...)
	}
	return records
}

// markImageRecoveryRestored retires a record from /image-retry. The record is
// kept so ownership of its store files survives a steer take-back.
func (m *Model) markImageRecoveryRestored(recordID string) {
	if recordID == "" {
		return
	}
	for i := range m.imageRecoveries {
		batch := &m.imageRecoveries[i]
		found := false
		for _, record := range batch.records {
			if record.ID == recordID {
				found = true
				break
			}
		}
		if !found {
			continue
		}
		if batch.restored == nil {
			batch.restored = make(map[string]struct{})
		}
		batch.restored[recordID] = struct{}{}
	}
}

// imageRecoveryRecordIDsByImage maps each stored image ID to the recovery
// record that owns it, so a taken-back steer or its draft keeps the record a
// later submission must retire. A record still offered by /image-retry wins
// over a restored one: resending a restored image can fail into a new record.
func (m *Model) imageRecoveryRecordIDsByImage() map[string]string {
	ids := make(map[string]string)
	for _, batch := range m.imageRecoveries {
		for _, record := range batch.records {
			restored := batch.isRestored(record.ID)
			for _, image := range record.Images {
				if image.ID == "" {
					continue
				}
				if _, ok := ids[image.ID]; ok && restored {
					continue
				}
				ids[image.ID] = record.ID
			}
		}
	}
	return ids
}

// historyOwnedImageIDs collects every image ID whose store file history still
// references: all recovery records plus markers already marked owned. A steer
// take-back reapplies this so restored images are not treated as new pastes.
func (m *Model) historyOwnedImageIDs() map[string]struct{} {
	ids := make(map[string]struct{})
	for _, id := range imageRecoveryImageIDs(m.allImageRecoveryRecords()) {
		ids[id] = struct{}{}
	}
	for _, marker := range m.imageMarkers {
		if marker.historyOwned && marker.image.ID != "" {
			ids[marker.image.ID] = struct{}{}
		}
	}
	return ids
}

// selectImageRecovery picks the 1-based record named by arg, defaulting to the
// most recent record when arg is empty.
func (m *Model) selectImageRecovery(arg string) (output.ImageDeliveryRecord, error) {
	records := m.imageRecoveryRecords()
	if len(records) == 0 {
		return output.ImageDeliveryRecord{}, errors.New("no failed image deliveries to retry")
	}
	index := len(records) - 1
	if arg != "" {
		n, err := strconv.Atoi(arg)
		if err != nil || n < 1 || n > len(records) {
			return output.ImageDeliveryRecord{}, fmt.Errorf("index %q is out of range 1-%d", arg, len(records))
		}
		index = n - 1
	}
	return records[index], nil
}

// consumeImageDeliveryRunWarning reports whether message is the generic run
// warning for the image delivery failure just recorded, so its notice does not
// duplicate the typed one.
func (m *Model) consumeImageDeliveryRunWarning(message string) bool {
	attempt := m.imageDeliveryWarningAttempt
	if attempt == "" || !strings.Contains(message, attempt) {
		return false
	}
	m.imageDeliveryWarningAttempt = ""
	return true
}

func (m *Model) executeImageRetryAction(arg string) (tea.Model, tea.Cmd) {
	record, err := m.selectImageRecovery(arg)
	if err != nil {
		m.reportImageRetryError(err)
		return m, nil
	}
	images, err := m.resolveImageRecoveryImages(record)
	if err != nil {
		m.reportImageRetryError(err)
		return m, nil
	}

	m.restoreImageRecoveryMarkers(record.ID, images)
	m.markImageRecoveryRestored(record.ID)
	m.input.SetValue(imageRecoveryComposerText(imageRetryDraft(m.input.Value()), record.Text, images))
	m.input.CursorEnd()
	m.relayoutInput()
	m.syncInputChrome()
	m.syncViewport()
	return m, nil
}

// imageRetryDraft returns the composer text that should survive restoration.
// The command's own text is not a draft.
func imageRetryDraft(value string) string {
	trimmed := strings.TrimSpace(value)
	if trimmed == "/image-retry" || strings.HasPrefix(trimmed, "/image-retry ") {
		return ""
	}
	return value
}

func (m *Model) reportImageRetryError(err error) {
	m.content.AppendNotice(noticeError, "image retry failed; draft and recovery record kept: "+err.Error(), "")
	m.syncViewport()
}

// resolveImageRecoveryImages loads every referenced file from the session-bound
// image store. It returns no partial result, so a missing file leaves the
// composer untouched.
func (m *Model) resolveImageRecoveryImages(record output.ImageDeliveryRecord) ([]agent.ImageBlock, error) {
	if m.imageStore == nil {
		return nil, errors.New("no image store is configured")
	}
	if len(record.Images) == 0 {
		return nil, errors.New("recovery record has no images")
	}
	blocks := make([]agent.ImageBlock, 0, len(record.Images))
	for _, image := range record.Images {
		block, err := m.resolveImageRecoveryImage(image)
		if err != nil {
			return nil, err
		}
		blocks = append(blocks, block)
	}
	return blocks, nil
}

// resolveImageRecoveryImage loads one referenced file from the session-bound
// image store.
func (m *Model) resolveImageRecoveryImage(image output.ImageDeliveryRef) (agent.ImageBlock, error) {
	if image.ID == "" {
		return agent.ImageBlock{}, errors.New("recovery image has no ID")
	}
	stored, ok := m.imageStore.Get(image.ID)
	if !ok {
		return agent.ImageBlock{}, fmt.Errorf("image %s is no longer in the session image store", image.ID)
	}
	path := stored.FilePath
	if path == "" {
		path = image.FilePath
	}
	if path == "" {
		return agent.ImageBlock{}, fmt.Errorf("image %s has no stored file", image.ID)
	}
	data, err := readRecoveryImageFile(image.ID, path)
	if err != nil {
		return agent.ImageBlock{}, err
	}
	mediaType := stored.MediaType
	if mediaType == "" {
		mediaType = image.MediaType
	}
	if mediaType == "" {
		mediaType = http.DetectContentType(data)
	}
	width, height := stored.Width, stored.Height
	if width == 0 {
		width = image.Width
	}
	if height == 0 {
		height = image.Height
	}
	return agent.ImageBlock{
		ID:        stored.ID,
		FilePath:  path,
		MediaType: mediaType,
		Data:      base64.StdEncoding.EncodeToString(data),
		Width:     width,
		Height:    height,
		SizeBytes: len(data),
	}, nil
}

// readRecoveryImageFile reads one recovery image, rejecting directories, empty
// files and files over the clipboard limit.
func readRecoveryImageFile(imageID, path string) ([]byte, error) {
	info, err := os.Stat(path)
	if err != nil {
		return nil, fmt.Errorf("read image %s: %w", imageID, err)
	}
	if info.IsDir() {
		return nil, fmt.Errorf("read image %s: %s is a directory", imageID, path)
	}
	if info.Size() > clipboardMaxImageBytes {
		return nil, fmt.Errorf("image %s exceeds the %d byte limit", imageID, clipboardMaxImageBytes)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read image %s: %w", imageID, err)
	}
	if len(data) == 0 {
		return nil, fmt.Errorf("image %s is empty", imageID)
	}
	return data, nil
}

// imageRecoveryComposerText merges the recovered item into the draft without
// replacing it. Markers already present in either text are not duplicated.
func imageRecoveryComposerText(draft, text string, images []agent.ImageBlock) string {
	combined := draft
	if restored := strings.TrimRight(text, "\n"); restored != "" {
		if combined != "" && !strings.HasSuffix(combined, "\n") {
			combined += "\n"
		}
		combined += restored
	}

	var missing []string
	for _, image := range images {
		label := "[" + image.ID + "]"
		if !hasImageMarkerToken(combined, label) {
			missing = append(missing, label)
		}
	}
	if len(missing) == 0 {
		return combined
	}
	if combined == "" {
		return strings.Join(missing, " ")
	}
	if !strings.HasSuffix(combined, "\n") {
		combined += "\n"
	}
	return combined + strings.Join(missing, " ")
}

func hasImageMarkerToken(text, label string) bool {
	for _, token := range imageMarkerPattern.FindAllString(text, -1) {
		if token == label {
			return true
		}
	}
	return false
}

// restoreImageRecoveryMarkers registers the resolved images as history-owned and
// stamps the record they came from, so submitting them retires that record.
// Removing one later must not delete a store file history still references.
func (m *Model) restoreImageRecoveryMarkers(recordID string, images []agent.ImageBlock) {
	for _, image := range images {
		label := "[" + image.ID + "]"
		found := false
		for i := range m.imageMarkers {
			if m.imageMarkers[i].label == label {
				m.imageMarkers[i].historyOwned = true
				m.imageMarkers[i].recoveryID = recordID
				found = true
				break
			}
		}
		if found {
			continue
		}
		m.imageMarkers = append(m.imageMarkers, imageMarker{label: label, image: image, historyOwned: true, recoveryID: recordID})
	}
}
