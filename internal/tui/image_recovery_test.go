package tui

import (
	"errors"
	"os"
	"strings"
	"testing"

	"github.com/luispabon/steiner/internal/agent"
	"github.com/luispabon/steiner/internal/output"
)

func recoveryRef(ref agent.ImageRef) output.ImageDeliveryRef {
	return output.ImageDeliveryRef{
		ID:        ref.ID,
		FilePath:  ref.FilePath,
		MediaType: ref.MediaType,
		Width:     ref.Width,
		Height:    ref.Height,
		SizeBytes: ref.SizeBytes,
	}
}

func recoveryEvent(records ...output.ImageDeliveryRecord) output.Event {
	return output.NewImageDeliveryFailedEvent("attempt-1", "route failed", records)
}

func noticeTexts(m *Model) []string {
	var texts []string
	for _, segment := range m.content.segments {
		if segment.kind == segmentNotice {
			texts = append(texts, segment.text)
		}
	}
	return texts
}

func TestImageDeliveryFailedEventStoresOneNoticeAndSuppressesRunWarning(t *testing.T) {
	t.Parallel()
	m := newModel(Config{}, nil)
	event := recoveryEvent(
		output.ImageDeliveryRecord{ID: "record-1", Text: "first", Status: string(agent.ImageRecoveryFailed), Images: []output.ImageDeliveryRef{{ID: "img-1"}}},
		output.ImageDeliveryRecord{ID: "record-2", Text: "second", Status: string(agent.ImageRecoveryDeliveryUnconfirmed), Images: []output.ImageDeliveryRef{{ID: "img-2"}}},
	)

	m.applyEvent(event)
	m.applyEvent(event)

	if len(m.imageRecoveries) != 1 {
		t.Fatalf("recovery batches = %d, want 1", len(m.imageRecoveries))
	}
	if got := len(m.imageRecoveryRecords()); got != 2 {
		t.Fatalf("recovery records = %d, want 2", got)
	}
	notices := noticeTexts(m)
	if len(notices) != 1 {
		t.Fatalf("notices = %v, want exactly one", notices)
	}
	if !strings.Contains(notices[0], "img-1") || !strings.Contains(notices[0], "img-2") || !strings.Contains(notices[0], "/image-retry") {
		t.Fatalf("notice = %q, want affected IDs and /image-retry", notices[0])
	}

	m.applyEvent(output.NewConversationWarningEvent(output.ConversationWarningKindRun, "run failed: image delivery attempt-1 failed: route failed"))
	if got := len(noticeTexts(m)); got != 1 {
		t.Fatalf("notices after matching run warning = %d, want 1", got)
	}
	m.applyEvent(output.NewConversationWarningEvent(output.ConversationWarningKindRun, "run failed: unrelated failure"))
	if got := len(noticeTexts(m)); got != 2 {
		t.Fatalf("notices after unrelated run warning = %d, want 2", got)
	}
}

func TestImageRetryRestoresIntoEmptyComposer(t *testing.T) {
	t.Parallel()
	store, write := newMarkerStore(t)
	path, ref := write("a.png")
	m := newModel(Config{ImageStore: store}, nil)
	m.applyEvent(recoveryEvent(output.ImageDeliveryRecord{
		ID:     "record-1",
		Text:   "look at this",
		Status: string(agent.ImageRecoveryFailed),
		Images: []output.ImageDeliveryRef{recoveryRef(ref)},
	}))

	m.input.SetValue("/image-retry")
	next, _ := m.handleEnter()
	m = next.(*Model)

	value := m.input.Value()
	if !strings.Contains(value, "look at this") {
		t.Fatalf("composer = %q, want restored text", value)
	}
	label := "[" + ref.ID + "]"
	if !strings.Contains(value, label) {
		t.Fatalf("composer = %q, want marker %s", value, label)
	}
	if len(m.imageMarkers) != 1 {
		t.Fatalf("markers = %+v, want one restored marker", m.imageMarkers)
	}
	marker := m.imageMarkers[0]
	if marker.label != label || marker.image.ID != ref.ID || !marker.historyOwned || marker.image.Data == "" {
		t.Fatalf("marker = %+v, want resolved history-owned image %s", marker, ref.ID)
	}
	if marker.recoveryID != "record-1" {
		t.Errorf("marker recovery ID = %q, want record-1", marker.recoveryID)
	}
	if marker.image.FilePath != path {
		t.Errorf("marker file = %q, want %q", marker.image.FilePath, path)
	}
	if len(m.imageRecoveries) != 1 {
		t.Errorf("recovery batch dropped after restore: %+v", m.imageRecoveries)
	}
	if got := len(m.imageRecoveryRecords()); got != 0 {
		t.Errorf("offered recovery records = %d, want the restored record retired", got)
	}
	blocks := imageBlocksForText(value, m.imageMarkers)
	if len(blocks) != 1 || blocks[0].ID != ref.ID || !strings.Contains(value, label) {
		t.Fatalf("submission blocks = %+v for %q, want the restored image and marker", blocks, value)
	}
}

func TestTakeBackKeepsHistoryOwnedImageFile(t *testing.T) {
	t.Parallel()
	store, write := newMarkerStore(t)
	path, ref := write("a.png")
	queue := agent.NewSteerQueue()
	m := newModel(Config{ImageStore: store, SteerQueue: queue}, nil)
	m.applyEvent(recoveryEvent(output.ImageDeliveryRecord{
		ID:     "record-1",
		Text:   "restore me",
		Status: string(agent.ImageRecoveryFailed),
		Images: []output.ImageDeliveryRef{recoveryRef(ref)},
	}))

	m.executeImageRetryAction("")
	if len(m.imageMarkers) != 1 || !m.imageMarkers[0].historyOwned {
		t.Fatalf("restored markers = %+v, want one history-owned marker", m.imageMarkers)
	}
	m.executeSteerAction()
	if queue.Len() != 1 {
		t.Fatalf("queued steers = %d, want the restored image steer", queue.Len())
	}
	if len(m.imageMarkers) != 0 {
		t.Fatalf("markers after steer = %+v, want the composer cleared", m.imageMarkers)
	}

	m = m.executeTakeBackSteersAction().(*Model)
	if len(m.imageMarkers) != 1 || !m.imageMarkers[0].historyOwned {
		t.Fatalf("taken-back markers = %+v, want the image still history-owned", m.imageMarkers)
	}
	m.removeMarkerImage(0)
	if _, err := os.Stat(path); err != nil {
		t.Errorf("history-owned file removed after steer take-back: %v", err)
	}
	if _, ok := store.Get(ref.ID); !ok {
		t.Errorf("store lost history-owned image %s after steer take-back", ref.ID)
	}
}

func TestUnclassifiedWarningVisibleAfterStopError(t *testing.T) {
	t.Parallel()
	// A phase steer failure arrives after the stop error it is not reporting,
	// so its warning must not use the suppressed run kind.
	m := newModel(Config{}, nil)
	m.applyEvent(output.NewStopReasonEvent(1, "error", errors.New("provider failed")))
	m.applyEvent(output.NewConversationWarningEvent("", "oneshot steer was not delivered: the phase had already finished"))

	notices := noticeTexts(m)
	if len(notices) != 2 {
		t.Fatalf("notices = %v, want the stop error and the steer warning", notices)
	}
	if !strings.Contains(notices[len(notices)-1], "oneshot steer was not delivered") {
		t.Fatalf("last notice = %q, want the steer warning visible after a stop error", notices[len(notices)-1])
	}
}

func TestImageRetryDoesNotOfferRestoredRecordAgain(t *testing.T) {
	t.Parallel()
	store, write := newMarkerStore(t)
	path, ref := write("a.png")
	m := newModel(Config{ImageStore: store}, nil)
	m.applyEvent(recoveryEvent(output.ImageDeliveryRecord{
		ID:     "record-1",
		Text:   "restore me",
		Status: string(agent.ImageRecoveryFailed),
		Images: []output.ImageDeliveryRef{recoveryRef(ref)},
	}))

	m.executeImageRetryAction("")
	value := m.input.Value()
	if !strings.Contains(value, "restore me") || len(m.imageMarkers) != 1 {
		t.Fatalf("restored composer = %q, markers = %+v", value, m.imageMarkers)
	}

	m.executeImageRetryAction("")

	if got := m.input.Value(); got != value {
		t.Fatalf("composer = %q, want the restored draft unchanged", got)
	}
	if len(m.imageMarkers) != 1 {
		t.Fatalf("markers = %+v, want the restored marker kept", m.imageMarkers)
	}
	notices := noticeTexts(m)
	if len(notices) == 0 || !strings.Contains(notices[len(notices)-1], "no failed image deliveries") {
		t.Fatalf("notices = %v, want a second retry reported as unavailable", notices)
	}
	if _, err := os.Stat(path); err != nil {
		t.Errorf("retiring the record deleted its store file: %v", err)
	}
}

func TestImageRetryAppendsToPopulatedDraft(t *testing.T) {
	t.Parallel()
	store, write := newMarkerStore(t)
	_, ref := write("a.png")
	m := newModel(Config{ImageStore: store}, nil)
	m.input.SetValue("keep this draft")
	existing := imageMarker{label: "[img-99]", image: agent.ImageBlock{ID: "img-99", Data: "keep"}}
	m.imageMarkers = []imageMarker{existing}
	m.applyEvent(recoveryEvent(output.ImageDeliveryRecord{
		ID:     "record-1",
		Text:   "restore me",
		Status: string(agent.ImageRecoveryFailed),
		Images: []output.ImageDeliveryRef{recoveryRef(ref)},
	}))

	m.executeImageRetryAction("")

	value := m.input.Value()
	if !strings.HasPrefix(value, "keep this draft\n") || !strings.Contains(value, "restore me") {
		t.Fatalf("composer = %q, want the draft followed by the restored item", value)
	}
	if len(m.imageMarkers) != 2 {
		t.Fatalf("markers = %+v, want draft marker and restored marker", m.imageMarkers)
	}
	if m.imageMarkers[0] != existing {
		t.Errorf("draft marker changed: %+v", m.imageMarkers[0])
	}
	if m.imageMarkers[1].label != "["+ref.ID+"]" || !m.imageMarkers[1].historyOwned {
		t.Fatalf("restored marker = %+v", m.imageMarkers[1])
	}
	if got := len(imageBlocksForText(value, m.imageMarkers)); got != 1 {
		t.Fatalf("submission images = %d, want only the restored image", got)
	}
}

func TestImageRetryMissingFileIsAllOrNothing(t *testing.T) {
	t.Parallel()
	store, write := newMarkerStore(t)
	_, first := write("a.png")
	missingPath, missing := write("b.png")
	if err := os.Remove(missingPath); err != nil {
		t.Fatalf("remove %s: %v", missingPath, err)
	}
	m := newModel(Config{ImageStore: store}, nil)
	m.input.SetValue("keep me")
	m.applyEvent(recoveryEvent(output.ImageDeliveryRecord{
		ID:     "record-1",
		Text:   "restore me",
		Status: string(agent.ImageRecoveryFailed),
		Images: []output.ImageDeliveryRef{recoveryRef(first), recoveryRef(missing)},
	}))

	m.executeImageRetryAction("")

	if got := m.input.Value(); got != "keep me" {
		t.Fatalf("composer = %q, want draft untouched", got)
	}
	if len(m.imageMarkers) != 0 {
		t.Fatalf("markers = %+v, want none after a failed all-or-nothing restore", m.imageMarkers)
	}
	if len(m.imageRecoveries) != 1 {
		t.Fatalf("recovery records = %d, want the record kept", len(m.imageRecoveries))
	}
	notices := noticeTexts(m)
	if len(notices) == 0 || !strings.Contains(notices[len(notices)-1], "image retry failed") {
		t.Fatalf("notices = %v, want a visible retry error", notices)
	}
}

func TestImageRetryWithoutStoreIsAllOrNothing(t *testing.T) {
	t.Parallel()
	m := newModel(Config{}, nil)
	m.input.SetValue("keep me")
	m.applyEvent(recoveryEvent(output.ImageDeliveryRecord{
		ID:     "record-1",
		Text:   "restore me",
		Status: string(agent.ImageRecoveryFailed),
		Images: []output.ImageDeliveryRef{{ID: "img-1"}},
	}))

	m.executeImageRetryAction("")

	if got := m.input.Value(); got != "keep me" {
		t.Fatalf("composer = %q, want draft untouched", got)
	}
	if len(m.imageMarkers) != 0 {
		t.Fatalf("markers = %+v, want none", m.imageMarkers)
	}
}

func TestHistoryOwnedMarkerRemovalKeepsStoreFile(t *testing.T) {
	t.Parallel()
	store, write := newMarkerStore(t)
	path, ref := write("a.png")
	marker := imageMarker{label: "[" + ref.ID + "]", image: agent.ImageBlock{ID: ref.ID, FilePath: path}, historyOwned: true}

	m := &Model{imageStore: store, imageMarkers: []imageMarker{marker}}
	m.removeMarkerImage(0)
	if _, err := os.Stat(path); err != nil {
		t.Errorf("history-owned file removed by removeMarkerImage: %v", err)
	}
	if _, ok := store.Get(ref.ID); !ok {
		t.Errorf("store lost history-owned image %s", ref.ID)
	}

	m = &Model{imageStore: store, imageMarkers: []imageMarker{marker}}
	m.removePendingImages()
	if _, err := os.Stat(path); err != nil {
		t.Errorf("history-owned file removed by removePendingImages: %v", err)
	}
	if _, ok := store.Get(ref.ID); !ok {
		t.Errorf("store lost history-owned image %s after discard", ref.ID)
	}
}

func TestImageRetrySelectsRecordByIndex(t *testing.T) {
	t.Parallel()
	m := &Model{imageRecoveries: []imageRecoveryBatch{
		{attemptID: "a", records: []output.ImageDeliveryRecord{{ID: "record-1"}, {ID: "record-2"}}},
		{attemptID: "b", records: []output.ImageDeliveryRecord{{ID: "record-3"}}},
	}}

	tests := []struct {
		arg     string
		want    string
		wantErr bool
	}{
		{arg: "", want: "record-3"},
		{arg: "1", want: "record-1"},
		{arg: "3", want: "record-3"},
		{arg: "4", wantErr: true},
		{arg: "nope", wantErr: true},
	}
	for _, tc := range tests {
		got, err := m.selectImageRecovery(tc.arg)
		if tc.wantErr {
			if err == nil {
				t.Errorf("selectImageRecovery(%q) error = nil, want an out-of-range error", tc.arg)
			}
			continue
		}
		if err != nil || got.ID != tc.want {
			t.Errorf("selectImageRecovery(%q) = %q, %v; want %q", tc.arg, got.ID, err, tc.want)
		}
	}

	if action := parseInputWithSkills("/image-retry", nil, nil); !action.imageRetry || action.imageRetryArg != "" {
		t.Errorf("parseInputWithSkills(/image-retry) = %+v", action)
	}
	if action := parseInputWithSkills("/image-retry 2", nil, nil); !action.imageRetry || action.imageRetryArg != "2" {
		t.Errorf("parseInputWithSkills(/image-retry 2) = %+v", action)
	}
}
