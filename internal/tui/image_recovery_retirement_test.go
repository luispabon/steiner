package tui

import (
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/luispabon/steiner/internal/agent"
	"github.com/luispabon/steiner/internal/output"
	"github.com/luispabon/steiner/internal/tui/theme"
)

func TestImageRetrySubmitRetiresRestoredRecordOnce(t *testing.T) {
	t.Parallel()
	store, write := newMarkerStore(t)
	_, first := write("a.png")
	_, second := write("b.png")
	ctrl := &testController{}
	m := newModel(Config{ImageStore: store, Controller: ctrl}, nil)
	m.applyEvent(recoveryEvent(
		output.ImageDeliveryRecord{
			ID:     "record-1",
			Text:   "resend these",
			Status: string(agent.ImageRecoveryFailed),
			Images: []output.ImageDeliveryRef{recoveryRef(first), recoveryRef(second)},
		},
		output.ImageDeliveryRecord{ID: "record-2", Text: "later", Status: string(agent.ImageRecoveryFailed), Images: []output.ImageDeliveryRef{{ID: "img-9"}}},
	))

	m.executeImageRetryAction("1")
	if len(m.imageMarkers) != 2 {
		t.Fatalf("restored markers = %+v, want both images of the record", m.imageMarkers)
	}

	m.executeSubmitAction(m.input.Value(), m.input.Value())

	submits := ctrl.submitPrompts()
	if len(submits) != 1 {
		t.Fatalf("SubmitPrompt calls = %d, want 1", len(submits))
	}
	if len(submits[0].Images) != 2 {
		t.Fatalf("submitted images = %+v, want both restored images", submits[0].Images)
	}
	if got, want := submits[0].RetiredImageRecoveryIDs, []string{"record-1"}; !slices.Equal(got, want) {
		t.Fatalf("retired recovery IDs = %q, want %q (unique per record)", got, want)
	}
}

func TestImageRetrySubmitRetiresOnlyIncludedRecords(t *testing.T) {
	t.Parallel()
	styles := testStyles(theme.AccentAmber)
	input := newModelInput()
	input.SetValue("[img-1] hello")
	ctrl := &testController{}
	m := &Model{
		controller: ctrl,
		input:      input,
		imageMarkers: []imageMarker{
			{label: "[img-1]", image: agent.ImageBlock{ID: "img-1", MediaType: "image/png", Data: "data"}, historyOwned: true, recoveryID: "record-1"},
			{label: "[img-2]", image: agent.ImageBlock{ID: "img-2", MediaType: "image/png", Data: "data"}, historyOwned: true, recoveryID: "record-2"},
		},
		content: contentBuffer{segments: make([]contentSegment, 0), collapseState: make(map[int]bool), styles: styles},
		styles:  styles,
	}

	m.executeSubmitAction(input.Value(), input.Value())

	submits := ctrl.submitPrompts()
	if len(submits) != 1 {
		t.Fatalf("SubmitPrompt calls = %d, want 1", len(submits))
	}
	if got, want := submits[0].RetiredImageRecoveryIDs, []string{"record-1"}; !slices.Equal(got, want) {
		t.Fatalf("retired recovery IDs = %q, want only the record whose image was sent", got)
	}
}

func TestImageRetrySubmitRefusedByAdmissionKeepsRecord(t *testing.T) {
	t.Parallel()
	styles := testStyles(theme.AccentAmber)
	input := newModelInput()
	input.SetValue("[img-1]")
	ctrl := &testController{}
	vc := agent.NewVisionCapabilities(false)
	vc.SetDerived("text-only", agent.VisionIncapable)
	m := &Model{
		controller:         ctrl,
		input:              input,
		primaryModel:       "text-only",
		visionCapabilities: vc,
		imageMarkers: []imageMarker{
			{label: "[img-1]", image: agent.ImageBlock{ID: "img-1", MediaType: "image/png", Data: "data"}, historyOwned: true, recoveryID: "record-1"},
		},
		content: contentBuffer{segments: make([]contentSegment, 0), collapseState: make(map[int]bool), styles: styles},
		styles:  styles,
	}

	m.executeSubmitAction(input.Value(), input.Value())

	if got := ctrl.countSubmitPrompt(); got != 0 {
		t.Fatalf("SubmitPrompt calls = %d, want none for a refused image submit", got)
	}
	if len(m.imageMarkers) != 1 || m.imageMarkers[0].recoveryID != "record-1" {
		t.Fatalf("markers = %+v, want the refused restored marker kept", m.imageMarkers)
	}
}

// TestImageRetrySteerKeepsRecordThroughTakeBack keeps retirement on the prompt
// path. A steer may be taken back with ctrl+g, so it must never retire the
// restored record, and the record must still resolve after a resume.
func TestImageRetrySteerKeepsRecordThroughTakeBack(t *testing.T) {
	t.Parallel()
	store, write := newMarkerStore(t)
	path, ref := write("a.png")
	queue := agent.NewSteerQueue()
	ctrl := &testController{steerQueue: queue}
	record := output.ImageDeliveryRecord{
		ID:     "record-1",
		Text:   "resend me",
		Status: string(agent.ImageRecoveryFailed),
		Images: []output.ImageDeliveryRef{recoveryRef(ref)},
	}
	m := newModel(Config{ImageStore: store, Controller: ctrl, SteerQueue: queue}, nil)
	m.applyEvent(recoveryEvent(record))

	m.executeImageRetryAction("")
	m.executeSteerAction()
	if queue.Len() != 1 {
		t.Fatalf("queued steers = %d, want the restored image steer", queue.Len())
	}
	if got := len(ctrl.notifySteers()); got != 1 {
		t.Fatalf("NotifySteer calls = %d, want 1", got)
	}
	if got := ctrl.countSubmitPrompt(); got != 0 {
		t.Fatalf("SubmitPrompt calls = %d, want none for a steer", got)
	}

	m = m.executeTakeBackSteersAction().(*Model)
	if len(m.imageMarkers) != 1 || !m.imageMarkers[0].historyOwned {
		t.Fatalf("taken-back markers = %+v, want the restored image still history-owned", m.imageMarkers)
	}
	m.removeMarkerImage(0)
	if _, err := os.Stat(path); err != nil {
		t.Errorf("discarding a taken-back marker deleted its store file: %v", err)
	}

	// A resumed model replays the persisted record, so /image-retry resolves it.
	resumed := newModel(Config{ImageStore: store, Controller: &testController{}}, nil)
	resumed.applyEvent(recoveryEvent(record))
	resumed.executeImageRetryAction("")
	if !strings.Contains(resumed.input.Value(), "resend me") {
		t.Fatalf("resumed composer = %q, want the persisted record restored", resumed.input.Value())
	}
	if len(resumed.imageMarkers) != 1 || resumed.imageMarkers[0].recoveryID != "record-1" {
		t.Fatalf("resumed markers = %+v, want record-1 restored", resumed.imageMarkers)
	}
}

func TestImageRetryDiscardWithoutSubmitSendsNothing(t *testing.T) {
	t.Parallel()
	store, write := newMarkerStore(t)
	path, ref := write("a.png")
	ctrl := &testController{}
	m := &Model{
		controller: ctrl,
		imageStore: store,
		imageMarkers: []imageMarker{
			{label: "[" + ref.ID + "]", image: agent.ImageBlock{ID: ref.ID}, historyOwned: true, recoveryID: "record-1"},
		},
	}

	m.removePendingImages()

	if len(ctrl.submitPrompts()) != 0 || len(ctrl.notifySteers()) != 0 {
		t.Fatalf("discarding sent actions: submits=%+v notifies=%+v", ctrl.submitPrompts(), ctrl.notifySteers())
	}
	if _, err := os.Stat(path); err != nil {
		t.Errorf("discarding a restored marker deleted its store file: %v", err)
	}
}

// TestTakeBackThenSubmitRetiresRestoredRecord covers the take-back rebuild: the
// restored marker lost its record ID when the steer was queued, so submitting
// the taken-back prompt must still retire that record. A steer itself never
// populates a retirement field.
func TestTakeBackThenSubmitRetiresRestoredRecord(t *testing.T) {
	t.Parallel()
	store, write := newMarkerStore(t)
	_, ref := write("a.png")
	queue := agent.NewSteerQueue()
	ctrl := &testController{steerQueue: queue}
	m := newModel(Config{ImageStore: store, Controller: ctrl, SteerQueue: queue}, nil)
	m.applyEvent(recoveryEvent(output.ImageDeliveryRecord{
		ID:     "record-1",
		Text:   "resend me",
		Status: string(agent.ImageRecoveryFailed),
		Images: []output.ImageDeliveryRef{recoveryRef(ref)},
	}))

	m.executeImageRetryAction("")
	m.executeSteerAction()
	if queue.Len() != 1 {
		t.Fatalf("queued steers = %d, want the restored image steer", queue.Len())
	}
	if got := ctrl.countSubmitPrompt(); got != 0 {
		t.Fatalf("SubmitPrompt calls = %d, want a steer to retire nothing", got)
	}

	m = m.executeTakeBackSteersAction().(*Model)
	if len(m.imageMarkers) != 1 {
		t.Fatalf("taken-back markers = %+v, want the restored image", m.imageMarkers)
	}
	if got := m.imageMarkers[0].recoveryID; got != "record-1" {
		t.Fatalf("taken-back marker recovery ID = %q, want record-1", got)
	}

	m.handleEnter()
	submits := ctrl.submitPrompts()
	if len(submits) != 1 {
		t.Fatalf("SubmitPrompt calls = %d, want the taken-back prompt submitted once", len(submits))
	}
	if got, want := submits[0].RetiredImageRecoveryIDs, []string{"record-1"}; !slices.Equal(got, want) {
		t.Fatalf("retired recovery IDs = %q, want %q", got, want)
	}
}

// TestRestoreImageRecoveryMarkersStampsExistingMarker covers the found branch:
// an image already pending in the composer is marked history-owned and stamped
// with the record instead of being duplicated.
func TestRestoreImageRecoveryMarkersStampsExistingMarker(t *testing.T) {
	t.Parallel()
	image := agent.ImageBlock{ID: "img-1", MediaType: "image/png", Data: "data"}
	m := &Model{imageMarkers: []imageMarker{{label: "[img-1]", image: image}}}

	m.restoreImageRecoveryMarkers("record-1", []agent.ImageBlock{image})

	if len(m.imageMarkers) != 1 {
		t.Fatalf("markers = %+v, want the existing marker kept", m.imageMarkers)
	}
	marker := m.imageMarkers[0]
	if !marker.historyOwned || marker.recoveryID != "record-1" {
		t.Fatalf("marker = %+v, want history-owned with recovery ID record-1", marker)
	}
}
