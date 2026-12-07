package tui

import (
	"os"
	"slices"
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

	updated, _ := m.executeSubmitAction(m.input.Value(), m.input.Value())
	m = updated.(*Model)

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

	updated, _ := m.executeSubmitAction(input.Value(), input.Value())
	m = updated.(*Model)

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

	updated, _ := m.executeSubmitAction(input.Value(), input.Value())
	m = updated.(*Model)

	if got := ctrl.countSubmitPrompt(); got != 0 {
		t.Fatalf("SubmitPrompt calls = %d, want none for a refused image submit", got)
	}
	if len(m.imageMarkers) != 1 || m.imageMarkers[0].recoveryID != "record-1" {
		t.Fatalf("markers = %+v, want the refused restored marker kept", m.imageMarkers)
	}
}

func TestImageRetrySteerRetiresRestoredRecord(t *testing.T) {
	t.Parallel()
	styles := testStyles(theme.AccentAmber)
	input := newModelInput()
	input.SetValue("[img-1] steer this")
	ctrl := &testController{}
	queue := agent.NewSteerQueue()
	m := &Model{
		controller: ctrl,
		steers:     queue,
		input:      input,
		imageMarkers: []imageMarker{
			{label: "[img-1]", image: agent.ImageBlock{ID: "img-1", MediaType: "image/png", Data: "data"}, historyOwned: true, recoveryID: "record-1"},
		},
		content: contentBuffer{segments: make([]contentSegment, 0), collapseState: make(map[int]bool), styles: styles},
		styles:  styles,
	}

	m.executeSteerAction()

	if queue.Len() != 1 {
		t.Fatalf("queued steers = %d, want the restored image steer", queue.Len())
	}
	notifies := ctrl.notifySteers()
	if len(notifies) != 1 {
		t.Fatalf("NotifySteer calls = %d, want 1", len(notifies))
	}
	if got, want := notifies[0].RetiredImageRecoveryIDs, []string{"record-1"}; !slices.Equal(got, want) {
		t.Fatalf("steer retired recovery IDs = %q, want %q", got, want)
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
