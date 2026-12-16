package tui

import (
	"context"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/luispabon/steiner/internal/agent"
	"github.com/luispabon/steiner/internal/config"
	"github.com/luispabon/steiner/internal/interactive"
	"github.com/luispabon/steiner/internal/output"
	"github.com/luispabon/steiner/internal/provider"
	"github.com/luispabon/steiner/internal/tui/theme"
)

func TestOneshotAllowedAction(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name  string
		input string
		want  bool
	}{
		{name: "/exit is allowed", input: "/exit", want: true},
		{name: "/thinking is allowed", input: "/thinking", want: true},
		{name: "/accent is allowed", input: "/accent", want: true},
		{name: "/accent amber is allowed", input: "/accent amber", want: true},
		{name: "/accent foo prefix is allowed", input: "/accent foo", want: true},
		{name: "regression: /accented should NOT be allowed", input: "/accented", want: false},
		{name: "regression: /accentfoo should NOT be allowed", input: "/accentfoo", want: false},
		{name: "/oneshot is NOT allowed", input: "/oneshot do something", want: false},
		{name: "hello world is NOT allowed", input: "hello world", want: false},
		{name: "leading whitespace allowed", input: "  /exit", want: true},
		{name: "trailing whitespace allowed", input: "/exit  ", want: true},
		{name: "empty string is NOT allowed", input: "", want: false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got := oneshotAllowedAction(tc.input)
			if got != tc.want {
				t.Errorf("oneshotAllowedAction(%q) = %v, want %v", tc.input, got, tc.want)
			}
		})
	}
}

func TestHandleEnterRoutesToSteerDuringOneshot(t *testing.T) {
	t.Parallel()
	input := newModelInput()
	input.SetValue("hello")

	styles := testStyles(theme.AccentAmber)
	q := agent.NewSteerQueue()
	m := &Model{
		oneshotRunning: true,
		steers:         q,
		input:          input,
		content: contentBuffer{
			segments:      make([]contentSegment, 0),
			collapseState: make(map[int]bool),
			styles:        styles,
		},
		styles: styles,
	}

	_, cmd := m.handleEnter()
	if cmd != nil {
		t.Fatalf("handleEnter() returned a non-nil cmd, want nil (steer returns nil)")
	}
	queued := q.Snapshot()
	if len(queued) != 1 {
		t.Fatalf("steer queue len = %d, want 1", len(queued))
	}
	if queued[0].Text != "hello" {
		t.Fatalf("steer queue got %+v, want {hello}", queued[0])
	}
}

func TestSteerDoesNotGateMarkerAbsentFromDraftText(t *testing.T) {
	input := newModelInput()
	input.SetValue("plain steer")
	q := agent.NewSteerQueue()
	ctrl := &testController{steerQueue: q}
	vc := agent.NewVisionCapabilities(false)
	vc.SetDerived("text-only", agent.VisionIncapable)
	styles := testStyles(theme.AccentAmber)
	m := &Model{
		controller:         ctrl,
		steers:             q,
		input:              input,
		primaryModel:       "text-only",
		visionCapabilities: vc,
		imageMarkers:       []imageMarker{{label: "[img-1]", image: agent.ImageBlock{MediaType: "image/png", Data: "image-data"}}},
		content:            contentBuffer{segments: make([]contentSegment, 0), collapseState: make(map[int]bool), styles: styles},
		styles:             styles,
	}
	m.executeSteerAction()
	if q.Len() != 1 || len(q.Snapshot()[0].Images) != 0 {
		t.Fatalf("queued steer = %+v, want plain-text message without images", q.Snapshot())
	}
	if len(m.imageMarkers) != 0 || m.input.Value() != "" {
		t.Fatalf("markers=%d input=%q after text-only steer, want cleared", len(m.imageMarkers), m.input.Value())
	}
}

func TestHistoryRecallDoesNotReuseSameLabelPendingImage(t *testing.T) {
	input := newModelInput()
	ctrl := &testController{}
	vc := agent.NewVisionCapabilities(false)
	vc.SetDerived("text-only", agent.VisionIncapable)
	styles := testStyles(theme.AccentAmber)
	m := &Model{
		controller:         ctrl,
		input:              input,
		primaryModel:       "text-only",
		visionCapabilities: vc,
		fileHistory:        []string{"look [img-1]"},
		fileHistoryIdx:     -1,
		imageMarkers:       []imageMarker{{label: "[img-1]", image: agent.ImageBlock{MediaType: "image/png", Data: "fresh-image"}}},
		content:            contentBuffer{segments: make([]contentSegment, 0), collapseState: make(map[int]bool), styles: styles},
		styles:             styles,
	}
	m.input.SetValue("draft [img-1]")
	_, _ = m.handleKeyUp(tea.KeyPressMsg{Code: tea.KeyUp})
	if len(m.imageMarkers) != 0 || len(m.historyDraftMarkers) != 1 {
		t.Fatalf("markers recalled=%d saved draft markers=%d, want no history markers and one draft marker", len(m.imageMarkers), len(m.historyDraftMarkers))
	}
	updated, _ := m.handleEnter()
	m = updated.(*Model)
	if ctrl.countSubmitPrompt() != 1 || len(m.imageMarkers) != 0 {
		t.Fatalf("history submit calls=%d remaining markers=%d", ctrl.countSubmitPrompt(), len(m.imageMarkers))
	}
	for _, action := range ctrl.actions {
		if submit, ok := action.(interactive.SubmitPrompt); ok && len(submit.Images) != 0 {
			t.Fatalf("history text attached a pending image: %+v", submit.Images)
		}
	}
	if len(m.historyDraftMarkers) != 1 {
		t.Fatalf("saved draft marker refs = %d, want 1 while recalled prompt is active", len(m.historyDraftMarkers))
	}
}

func TestSubmitDoesNotGateMarkerAbsentFromSubmittedText(t *testing.T) {
	input := newModelInput()
	input.SetValue("plain text")
	ctrl := &testController{}
	vc := agent.NewVisionCapabilities(false)
	vc.SetDerived("text-only", agent.VisionIncapable)
	styles := testStyles(theme.AccentAmber)
	m := &Model{
		controller:         ctrl,
		input:              input,
		primaryModel:       "text-only",
		visionCapabilities: vc,
		imageMarkers:       []imageMarker{{label: "[img-1]", image: agent.ImageBlock{MediaType: "image/png", Data: "image-data"}}},
		content:            contentBuffer{segments: make([]contentSegment, 0), collapseState: make(map[int]bool), styles: styles},
		styles:             styles,
	}
	updated, _ := m.executeSubmitAction("plain text", "plain text")
	m = updated.(*Model)
	if len(m.imageMarkers) != 0 || m.input.Value() != "" {
		t.Fatalf("markers=%d input=%q after plain-text submit, want cleared", len(m.imageMarkers), m.input.Value())
	}
	if got := ctrl.countSubmitPrompt(); got != 1 {
		t.Fatalf("SubmitPrompt calls = %d, want 1", got)
	}
}

func TestSkillImageAdmissionPrecedesSkillStateAndMode(t *testing.T) {
	input := newModelInput()
	input.SetValue("/plan [img-1]")
	ctrl := &testController{}
	vc := agent.NewVisionCapabilities(false)
	vc.SetDerived("text-only", agent.VisionIncapable)
	styles := testStyles(theme.AccentAmber)
	m := &Model{
		controller:         ctrl,
		input:              input,
		primaryModel:       "text-only",
		visionCapabilities: vc,
		skillNames:         []string{"plan"},
		imageMarkers:       []imageMarker{{label: "[img-1]", image: agent.ImageBlock{MediaType: "image/png", Data: "image-data"}}},
		content:            contentBuffer{segments: make([]contentSegment, 0), collapseState: make(map[int]bool), styles: styles},
		styles:             styles,
	}
	updated, _ := m.handleEnter()
	m = updated.(*Model)
	if len(m.imageMarkers) != 1 || m.input.Value() != "/plan [img-1]" {
		t.Fatalf("skill draft after denial: markers=%d input=%q", len(m.imageMarkers), m.input.Value())
	}
	if m.enabledSkills["plan"] || len(ctrl.actions) != 0 || len(ctrl.invokeSkillInputs()) != 0 {
		t.Fatalf("plan enabled=%v controller actions=%v skill invocations=%v, want no skill or mode changes", m.enabledSkills["plan"], ctrl.actions, ctrl.invokeSkillInputs())
	}
}

func TestInvokeSkillDuringPendingVisionChangeShowsNoticeAndKeepsDraft(t *testing.T) {
	input := newModelInput()
	input.SetValue("/plan [img-1]")
	ctrl := &testController{}
	vc := agent.NewVisionCapabilities(false)
	vc.SetDerived("current", agent.VisionCapable)
	styles := testStyles(theme.AccentAmber)
	m := &Model{
		controller:                    ctrl,
		input:                         input,
		primaryModel:                  "current",
		pendingVisionChangeDuringTurn: true,
		visionCapabilities:            vc,
		skillNames:                    []string{"plan"},
		imageMarkers:                  []imageMarker{{label: "[img-1]", image: agent.ImageBlock{MediaType: "image/png", Data: "image-data"}}},
		content:                       contentBuffer{segments: make([]contentSegment, 0), collapseState: make(map[int]bool), styles: styles},
		styles:                        styles,
	}
	updated, _ := m.executeInvokeSkillAction("plan", "[img-1]")
	m = updated.(*Model)
	if len(m.imageMarkers) != 1 || m.input.Value() != "/plan [img-1]" {
		t.Fatalf("skill draft after pending-vision denial: markers=%d input=%q", len(m.imageMarkers), m.input.Value())
	}
	if m.enabledSkills["plan"] || len(ctrl.actions) != 0 || len(ctrl.invokeSkillInputs()) != 0 {
		t.Fatalf("plan enabled=%v controller actions=%v skill invocations=%v, want no skill or mode changes", m.enabledSkills["plan"], ctrl.actions, ctrl.invokeSkillInputs())
	}
	if got := m.content.String(200); !strings.Contains(got, "Image not sent: a model change applies to the next run") {
		t.Fatalf("content = %q, want a pending-vision refusal notice", got)
	}
}

func TestActiveRunModelSwitchSetterLatchesImageSteer(t *testing.T) {
	ctrl := &testController{}
	vc := agent.NewVisionCapabilities(false)
	vc.SetDerived("current", agent.VisionCapable)
	vc.SetDerived("next", agent.VisionIncapable)
	m := newModel(Config{Controller: ctrl, VisionCapabilities: vc, Model: "current", CurrentModelAlias: "current", ModelNames: []string{"current", "next"}}, nil)
	m.applyEvent(output.NewRunStartedEvent("interactive", "current", "", 4, 256))
	m.commitModelSwitch("next", nil)
	if !m.pendingVisionChangeDuringTurn {
		t.Fatal("model switch did not latch image-steer refusal for current turn")
	}
	input := newModelInput()
	input.SetValue("look [img-1]")
	m.input = input
	m.imageMarkers = []imageMarker{{label: "[img-1]", image: agent.ImageBlock{MediaType: "image/png", Data: "image-data"}}}
	m.steers = agent.NewSteerQueue()
	m.executeSteerAction()
	if m.steers.Len() != 0 || len(m.imageMarkers) != 1 || !strings.Contains(m.content.String(80), "Image steer not sent") {
		t.Fatal("image steer was not visibly refused with draft intact")
	}
}

func TestActiveRunProfileSwitchSetterLatchesImageSteer(t *testing.T) {
	m := newSwitchTestModel(t, Config{Controller: &testController{}})
	m.rootTurnActive = true
	m.executeSwitchProfileAction("fast")
	if !m.pendingVisionChangeDuringTurn {
		t.Fatal("profile switch did not latch image-steer refusal for current turn")
	}
}

func TestActiveRunRejectsImageSteerAfterModelSwitchUntilRunFinishes(t *testing.T) {
	input := newModelInput()
	input.SetValue("look [img-1]")
	ctrl := &testController{config: config.Config{Models: config.ModelsConfig{Effective: config.EffectiveModelAssignments{ActiveOrchestratorModel: "sighted"}}}}
	q := agent.NewSteerQueue()
	vc := agent.NewVisionCapabilities(false)
	vc.SetDerived("sighted", agent.VisionCapable)
	vc.SetDerived("text-only", agent.VisionIncapable)
	styles := testStyles(theme.AccentAmber)
	m := &Model{
		controller:                    ctrl,
		steers:                        q,
		input:                         input,
		primaryModel:                  "text-only",
		currentModelAlias:             "text-only",
		ordinaryModelAlias:            "sighted",
		rootTurnActive:                true,
		pendingVisionChangeDuringTurn: true,
		visionCapabilities:            vc,
		imageMarkers:                  []imageMarker{{label: "[img-1]", image: agent.ImageBlock{MediaType: "image/png", Data: "image-data"}}},
		content:                       contentBuffer{segments: make([]contentSegment, 0), collapseState: make(map[int]bool), styles: styles},
		styles:                        styles,
	}
	m.executeSteerAction()
	if q.Len() != 0 || len(ctrl.actions) != 0 || len(m.imageMarkers) != 1 {
		t.Fatalf("steer queue=%d controller actions=%d markers=%d, want blocked draft intact", q.Len(), len(ctrl.actions), len(m.imageMarkers))
	}
	m.applyRunFinishedEvent(output.RunFinishedEvent{})
	m.controller = nil
	m.input.SetValue("look [img-1]")
	if got := m.admissionModelAlias(); got != "text-only" {
		t.Fatalf("admission alias after run finish = %q, want deferred model", got)
	}
}

func TestSubmitBlocksKnownIncapableImageWithoutClearingDraft(t *testing.T) {
	input := newModelInput()
	input.SetValue("describe image [img-1]")
	ctrl := &testController{}
	styles := testStyles(theme.AccentAmber)
	vc := agent.NewVisionCapabilities(false)
	vc.SetDerived("text-only", agent.VisionIncapable)
	m := &Model{
		controller:         ctrl,
		input:              input,
		primaryModel:       "text-only",
		visionCapabilities: vc,
		imageMarkers:       []imageMarker{{label: "[img-1]", image: agent.ImageBlock{MediaType: "image/png", Data: "image-data"}}},
		content:            contentBuffer{segments: make([]contentSegment, 0), collapseState: make(map[int]bool), styles: styles},
		styles:             styles,
	}
	updated, _ := m.executeSubmitAction("describe image [img-1]", "describe image [img-1]")
	m = updated.(*Model)
	if len(m.imageMarkers) != 1 || m.input.Value() != "describe image [img-1]" {
		t.Fatalf("pending draft after blocked submit: markers=%d input=%q", len(m.imageMarkers), m.input.Value())
	}
	if len(ctrl.actions) != 0 {
		t.Fatalf("controller actions = %d, want none", len(ctrl.actions))
	}
}

func TestSubmitDuringPendingVisionChangeShowsNoticeAndKeepsDraft(t *testing.T) {
	input := newModelInput()
	input.SetValue("describe image [img-1]")
	ctrl := &testController{}
	vc := agent.NewVisionCapabilities(false)
	vc.SetDerived("current", agent.VisionCapable)
	styles := testStyles(theme.AccentAmber)
	m := &Model{
		controller:                    ctrl,
		input:                         input,
		primaryModel:                  "current",
		pendingVisionChangeDuringTurn: true,
		visionCapabilities:            vc,
		imageMarkers:                  []imageMarker{{label: "[img-1]", image: agent.ImageBlock{MediaType: "image/png", Data: "image-data"}}},
		content:                       contentBuffer{segments: make([]contentSegment, 0), collapseState: make(map[int]bool), styles: styles},
		styles:                        styles,
	}
	updated, _ := m.executeSubmitAction("describe image [img-1]", "describe image [img-1]")
	m = updated.(*Model)
	if len(m.imageMarkers) != 1 || m.input.Value() != "describe image [img-1]" {
		t.Fatalf("draft after pending-vision denial: markers=%d input=%q", len(m.imageMarkers), m.input.Value())
	}
	if ctrl.countSubmitPrompt() != 0 {
		t.Fatalf("SubmitPrompt calls = %d, want none", ctrl.countSubmitPrompt())
	}
	if !m.pendingVisionChangeDuringTurn {
		t.Fatal("pendingVisionChangeDuringTurn = false after refusal, want preserved")
	}
	if got := m.content.String(200); !strings.Contains(got, "Image not sent: a model change applies to the next run") {
		t.Fatalf("content = %q, want a pending-vision refusal notice", got)
	}
}

func TestSteerSubmissionBlocksKnownIncapableImage(t *testing.T) {
	input := newModelInput()
	input.SetValue("describe image [img-1]")
	ctrl := &testController{}
	q := agent.NewSteerQueue()
	styles := testStyles(theme.AccentAmber)
	vc := agent.NewVisionCapabilities(false)
	vc.SetDerived("text-only", agent.VisionIncapable)
	m := &Model{
		controller:         ctrl,
		steers:             q,
		input:              input,
		primaryModel:       "text-only",
		visionCapabilities: vc,
		imageMarkers:       []imageMarker{{label: "[img-1]", image: agent.ImageBlock{MediaType: "image/png", Data: "image-data"}}},
		content:            contentBuffer{segments: make([]contentSegment, 0), collapseState: make(map[int]bool), styles: styles},
		styles:             styles,
	}
	m.executeSteerAction()
	if len(m.imageMarkers) != 1 || m.input.Value() != "describe image [img-1]" {
		t.Fatalf("pending draft after blocked steer: markers=%d input=%q", len(m.imageMarkers), m.input.Value())
	}
	if q.Len() != 0 || len(ctrl.actions) != 0 {
		t.Fatalf("steer queue=%d controller actions=%d, want none", q.Len(), len(ctrl.actions))
	}
}

func TestSteerActionCapturesImagesForOneshot(t *testing.T) {
	t.Parallel()
	input := newModelInput()
	input.SetValue("describe this")
	input.InsertString(" [img-1]")

	q := agent.NewSteerQueue()
	styles := testStyles(theme.AccentAmber)
	m := &Model{
		oneshotRunning: true,
		steers:         q,
		input:          input,
		imageMarkers: []imageMarker{
			{label: "[img-1]", image: agent.ImageBlock{MediaType: "image/png", Data: "queued-image-data"}},
		},
		content: contentBuffer{
			segments:      make([]contentSegment, 0),
			collapseState: make(map[int]bool),
			styles:        styles,
		},
		styles: styles,
	}

	updated := m.executeSteerAction()
	m = updated.(*Model)

	if len(m.imageMarkers) != 0 {
		t.Fatalf("imageMarkers = %d, want 0 after steer", len(m.imageMarkers))
	}

	queued := q.Snapshot()
	if len(queued) != 1 {
		t.Fatalf("steer queue len = %d, want 1", len(queued))
	}
	msg := queued[0]
	if msg.Text != "describe this [img-1]" {
		t.Errorf("steer text = %q, want %q", msg.Text, "describe this [img-1]")
	}
	if len(msg.Images) != 1 {
		t.Fatalf("steer images = %d, want 1", len(msg.Images))
	}
	if msg.Images[0].Data != "queued-image-data" {
		t.Errorf("steer image data = %q, want %q", msg.Images[0].Data, "queued-image-data")
	}
}

func TestSteerActionRecordsPromptHistory(t *testing.T) {
	t.Parallel()
	input := newModelInput()
	input.SetValue("  steer this  ")

	q := agent.NewSteerQueue()
	ctrl := &testController{steerQueue: q}
	styles := testStyles(theme.AccentAmber)
	m := &Model{
		steers:     q,
		controller: ctrl,
		input:      input,
		content: contentBuffer{
			segments:      make([]contentSegment, 0),
			collapseState: make(map[int]bool),
			styles:        styles,
		},
		styles: styles,
	}

	m.executeSteerAction()

	queued := q.Snapshot()
	if len(queued) != 1 {
		t.Fatalf("steer queue len = %d, want 1", len(queued))
	}
	inputs := ctrl.steerInputs()
	if len(inputs) != 1 || inputs[0].Text != "steer this" {
		t.Fatalf("steer inputs = %+v, want one trimmed steer", inputs)
	}

	ctrl.mu.Lock()
	actions := ctrl.actions
	ctrl.mu.Unlock()
	if len(actions) != 2 {
		t.Fatalf("controller actions = %d, want 2 (NotifySteer, RecordPromptHistory)", len(actions))
	}
	if _, ok := actions[0].(interactive.NotifySteer); !ok {
		t.Fatalf("action[0] = %T, want interactive.NotifySteer", actions[0])
	}
	recorded, ok := actions[1].(interactive.RecordPromptHistory)
	if !ok {
		t.Fatalf("action[1] = %T, want interactive.RecordPromptHistory", actions[1])
	}
	if recorded.Text != "steer this" {
		t.Errorf("recorded text = %q, want %q", recorded.Text, "steer this")
	}
}

func TestSteerActionDuringOneshotNotifiesTheController(t *testing.T) {
	t.Parallel()
	input := newModelInput()
	input.SetValue("steer the phase")

	ctrl := &testController{}
	styles := testStyles(theme.AccentAmber)
	m := &Model{
		oneshotRunning: true,
		steers:         agent.NewSteerQueue(),
		controller:     ctrl,
		input:          input,
		content: contentBuffer{
			segments:      make([]contentSegment, 0),
			collapseState: make(map[int]bool),
			styles:        styles,
		},
		styles: styles,
	}

	m.executeSteerAction()

	ctrl.mu.Lock()
	actions := ctrl.actions
	ctrl.mu.Unlock()
	if len(actions) != 2 {
		t.Fatalf("controller actions = %d, want 2 (NotifySteer, RecordPromptHistory)", len(actions))
	}
	if _, ok := actions[0].(interactive.NotifySteer); !ok {
		t.Fatalf("action[0] = %T, want interactive.NotifySteer routed to the phase by the session", actions[0])
	}
}

func TestSteerActionWhitespaceOnlyInputDoesNothing(t *testing.T) {
	t.Parallel()
	input := newModelInput()
	input.SetValue("   ")

	q := agent.NewSteerQueue()
	ctrl := &testController{}
	styles := testStyles(theme.AccentAmber)
	m := &Model{
		steers:     q,
		controller: ctrl,
		input:      input,
		content: contentBuffer{
			segments:      make([]contentSegment, 0),
			collapseState: make(map[int]bool),
			styles:        styles,
		},
		styles: styles,
	}

	m.executeSteerAction()

	if got := q.Len(); got != 0 {
		t.Fatalf("steer queue len = %d, want 0", got)
	}
	ctrl.mu.Lock()
	actionCount := len(ctrl.actions)
	ctrl.mu.Unlock()
	if actionCount != 0 {
		t.Fatalf("controller actions = %d, want 0", actionCount)
	}
}

func TestSteerActionControllerErrorStillQueuesSteer(t *testing.T) {
	t.Parallel()
	input := newModelInput()
	input.SetValue("steer with failure [img-1]")

	q := agent.NewSteerQueue()
	steerErr := fmt.Errorf("record failed")
	ctrl := &testController{err: steerErr, steerQueue: q}
	styles := testStyles(theme.AccentAmber)
	m := &Model{
		controller:   ctrl,
		steers:       q,
		input:        input,
		imageMarkers: []imageMarker{{label: "[img-1]", image: agent.ImageBlock{MediaType: "image/png", Data: "image-data"}}},
		content: contentBuffer{
			segments:      make([]contentSegment, 0),
			collapseState: make(map[int]bool),
			styles:        styles,
		},
		styles: styles,
	}

	updated := m.executeSteerAction()
	m = updated.(*Model)

	queued := q.Snapshot()
	if len(queued) != 1 {
		t.Fatalf("steer queue len = %d, want 1", len(queued))
	}
	if got := m.content.String(80); !strings.Contains(got, steerErr.Error()) {
		t.Errorf("content = %q, want queued steer warning", got)
	}
	if m.input.Value() != "" || len(m.imageMarkers) != 0 {
		t.Fatalf("queued warning left draft: input=%q markers=%d, want cleared", m.input.Value(), len(m.imageMarkers))
	}
}

func TestSteerActionRejectedWhenSessionHasNoActiveRun(t *testing.T) {
	t.Parallel()
	sess, err := interactive.NewSession(interactive.Dependencies{BaseEvents: output.NoopSink{}})
	if err != nil {
		t.Fatalf("NewSession() error = %v", err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		sess.Close(ctx)
	})
	q := sess.ActiveRunController().SteerQueue()
	input := newModelInput()
	input.SetValue("orphan steer [img-1]")
	styles := testStyles(theme.AccentAmber)
	m := &Model{
		controller:   sess,
		steers:       q,
		input:        input,
		imageMarkers: []imageMarker{{label: "[img-1]", image: agent.ImageBlock{MediaType: "image/png", Data: "image-data"}}},
		content:      contentBuffer{segments: make([]contentSegment, 0), collapseState: make(map[int]bool), styles: styles},
		styles:       styles,
	}

	updated := m.executeSteerAction()
	m = updated.(*Model)

	if q.Len() != 0 {
		t.Fatalf("steer queue len = %d, want none for a rejected steer", q.Len())
	}
	if got := m.content.String(200); !strings.Contains(got, "no active run or phase to receive a steer") {
		t.Fatalf("content = %q, want the inactive session admission error", got)
	}
	if m.input.Value() != "orphan steer [img-1]" {
		t.Fatalf("input value = %q, want the refused draft kept", m.input.Value())
	}
	if len(m.imageMarkers) != 1 || m.imageMarkers[0].label != "[img-1]" {
		t.Fatalf("image markers = %+v, want the refused draft images kept", m.imageMarkers)
	}
}

type nonQueuedSteerController struct {
	err error
}

func (c *nonQueuedSteerController) Handle(context.Context, interactive.Action) error { return nil }

func (c *nonQueuedSteerController) Steer(context.Context, interactive.SteerInput) error {
	return c.err
}

func TestSteerActionKeepsDraftOnNonQueuedControllerError(t *testing.T) {
	t.Parallel()
	input := newModelInput()
	input.SetValue("refused steer [img-1]")
	q := agent.NewSteerQueue()
	ctrl := &nonQueuedSteerController{err: fmt.Errorf("steer refused before enqueue")}
	styles := testStyles(theme.AccentAmber)
	m := &Model{
		controller:   ctrl,
		steers:       q,
		input:        input,
		imageMarkers: []imageMarker{{label: "[img-1]", image: agent.ImageBlock{MediaType: "image/png", Data: "image-data"}}},
		content:      contentBuffer{segments: make([]contentSegment, 0), collapseState: make(map[int]bool), styles: styles},
		styles:       styles,
	}

	updated := m.executeSteerAction()
	m = updated.(*Model)

	if q.Len() != 0 {
		t.Fatalf("steer queue len = %d, want none for a refused steer", q.Len())
	}
	if got := m.content.String(200); !strings.Contains(got, "steer refused before enqueue") {
		t.Fatalf("content = %q, want the controller refusal", got)
	}
	if m.input.Value() != "refused steer [img-1]" {
		t.Fatalf("input value = %q, want the refused draft kept", m.input.Value())
	}
	if len(m.imageMarkers) != 1 || m.imageMarkers[0].label != "[img-1]" {
		t.Fatalf("image markers = %+v, want the refused draft images kept", m.imageMarkers)
	}
}

func TestHandleEnterRoutesToSteerDuringBusyRegularRun(t *testing.T) {
	t.Parallel()
	q := agent.NewSteerQueue()
	ctrl := &testController{steerQueue: q}
	m := newModel(Config{
		Controller: ctrl,
		SteerQueue: q,
	}, nil)
	m = updateModel(t, m, tea.WindowSizeMsg{Width: 80, Height: 10})
	m = updateModel(t, m, runtimeEventMsg{Event: output.NewRunStartedEvent("interactive", "gpt-test", "", 4, 256)})
	m.input.SetValue("hello")

	updateModel(t, m, tea.KeyPressMsg{Code: tea.KeyEnter})

	if got := q.Len(); got != 1 {
		t.Fatalf("steer queue len = %d, want 1 (busy regular run must queue steer)", got)
	}
	if ctrl.countSubmitPrompt() != 0 {
		t.Fatalf("SubmitPrompt count = %d, want 0 (busy regular run must not submit)", ctrl.countSubmitPrompt())
	}
}

func TestSteerQueueSharedBetweenComposerAndOneshotRun(t *testing.T) {
	t.Parallel()
	sess, err := interactive.NewSession(interactive.Dependencies{BaseEvents: output.NoopSink{}})
	if err != nil {
		t.Fatalf("NewSession() error = %v", err)
	}
	queue := sess.ActiveRunController().SteerQueue()

	m := newModel(Config{Controller: sess, SteerQueue: queue}, nil)
	m = updateModel(t, m, tea.WindowSizeMsg{Width: 80, Height: 10})

	// Queue twice while an oneshot run is active. The session routes the
	// notices to the running phase and its own driver leaves the queue alone.
	phase := &notifyCountingPhase{}
	defer sess.SetActivePhaseControl(phase)()
	m.oneshotRunning = true
	m.input.SetValue("first oneshot steer")
	m = updateModel(t, m, tea.KeyPressMsg{Code: tea.KeyEnter})
	m.input.SetValue("second oneshot steer")
	updateModel(t, m, tea.KeyPressMsg{Code: tea.KeyEnter})

	// Both messages must land in the exact queue instance the oneshot run
	// drains from — proving the composer never uses a second instance.
	got := sess.ActiveRunController().SteerQueue().Drain()
	if len(got) != 2 || got[0].Text != "first oneshot steer" || got[1].Text != "second oneshot steer" {
		t.Fatalf("Drain() = %+v, want [{first oneshot steer} {second oneshot steer}]", got)
	}
	if n := phase.notices.Load(); n != 2 {
		t.Fatalf("phase notices = %d, want 2", n)
	}
}

type notifyCountingPhase struct{ notices atomic.Int32 }

func (p *notifyCountingPhase) Submit(string, []agent.ImageBlock) {}
func (p *notifyCountingPhase) NotifySteer()                      { p.notices.Add(1) }
func (p *notifyCountingPhase) StopTurn()                         {}
func (p *notifyCountingPhase) CancelAgent(string, bool) error    { return nil }
func (p *notifyCountingPhase) CancelAll() error                  { return nil }

func newMinimalModel(inputValue string) *Model {
	inp := newModelInput()
	inp.SetValue(inputValue)
	styles := testStyles(theme.AccentAmber)
	return &Model{
		input:            inp,
		styles:           styles,
		subAgentsEnabled: true,
		content: contentBuffer{
			segments:      make([]contentSegment, 0),
			collapseState: make(map[int]bool),
			styles:        styles,
		},
	}
}

func TestLaunchOneshotActionClearsComposer(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name    string
		factory OneshotRunnerFactoryBuilder
	}{
		{name: "nil factory", factory: nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			m := newMinimalModel("/oneshot build the thing")
			m.oneshotRunnerFactory = tc.factory
			updated, _ := m.executeLaunchOneshotAction("build the thing")
			got := updated.(*Model).input.Value()
			if got != "" {
				t.Errorf("input after oneshot dispatch = %q, want empty", got)
			}
		})
	}
}

func TestResumeOneshotActionClearsComposer(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name    string
		factory OneshotRunnerFactoryBuilder
	}{
		{name: "nil factory", factory: nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			m := newMinimalModel("/oneshot --resume abc123")
			m.oneshotRunnerFactory = tc.factory
			updated, _ := m.executeResumeOneshotAction("abc123")
			got := updated.(*Model).input.Value()
			if got != "" {
				t.Errorf("input after resume dispatch = %q, want empty", got)
			}
		})
	}
}

func TestPrepareOneshotRunRefusesWhenSubAgentsDisabled(t *testing.T) {
	t.Parallel()
	m := newMinimalModel("/oneshot build the thing")
	m.subAgentsEnabled = false

	updated, ok := m.prepareOneshotRun()
	if ok {
		t.Fatalf("prepareOneshotRun() ok = true, want false when sub-agents are disabled")
	}
	if updated.oneshotRunning {
		t.Errorf("oneshotRunning = true, want false")
	}
	if len(updated.content.segments) != 1 {
		t.Fatalf("segments count = %d, want 1", len(updated.content.segments))
	}
	want := "oneshot unavailable: sub-agents are disabled in config"
	if got := updated.content.segments[0].text; got != want {
		t.Errorf("content = %q, want %q", got, want)
	}
	if got := updated.input.Value(); got != "" {
		t.Errorf("input after refusal = %q, want empty", got)
	}
}

func TestPrepareOneshotRunProceedsPastGuardWhenSubAgentsEnabled(t *testing.T) {
	t.Parallel()
	m := newMinimalModel("/oneshot build the thing")

	updated, ok := m.prepareOneshotRun()
	if ok {
		t.Fatalf("prepareOneshotRun() ok = true, want false (no runner factory wired in this test)")
	}
	if len(updated.content.segments) != 1 {
		t.Fatalf("segments count = %d, want 1", len(updated.content.segments))
	}
	got := updated.content.segments[0].text
	if got == "oneshot unavailable: sub-agents are disabled in config" {
		t.Errorf("content = %q, guard fired even though sub-agents are enabled", got)
	}
	want := "oneshot runner factory not configured"
	if got != want {
		t.Errorf("content = %q, want %q", got, want)
	}
}

func TestOpenOneshotResumePickerRefusesWhenSubAgentsDisabled(t *testing.T) {
	t.Parallel()
	m := newMinimalModel("")
	m.subAgentsEnabled = false

	opened := m.openOneshotResumePicker()
	if opened {
		t.Fatalf("openOneshotResumePicker() = true, want false when sub-agents are disabled")
	}
	if len(m.content.segments) != 1 {
		t.Fatalf("segments count = %d, want 1", len(m.content.segments))
	}
	want := "oneshot unavailable: sub-agents are disabled in config"
	if got := m.content.segments[0].text; got != want {
		t.Errorf("content = %q, want %q", got, want)
	}
}

func TestBuildSlashOverlayItemsAllowlistDuringOneshot(t *testing.T) {
	t.Parallel()
	m := &Model{oneshotRunning: true}
	items := m.buildSlashOverlayItems()
	if len(items) != 3 {
		t.Fatalf("got %d items, want 3", len(items))
	}
	got := make([]string, len(items))
	for i, item := range items {
		got[i] = item.command
	}
	want := []string{"/exit", "/thinking", "/accent"}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("item[%d] = %q, want %q", i, got[i], want[i])
		}
	}
}

func TestNoArgSkillInvocationEnablesAndSubmits(t *testing.T) {
	t.Parallel()
	ctrl := &testController{}
	m := newModel(Config{
		SkillNames: []string{"myskill"},
		Controller: ctrl,
	}, nil)
	m = updateModel(t, m, tea.WindowSizeMsg{Width: 80, Height: 10})

	m.input.SetValue("/myskill")
	m = updateModel(t, m, tea.KeyPressMsg{Code: tea.KeyEnter})

	if !m.enabledSkills["myskill"] {
		t.Fatal("enabledSkills[myskill] = false, want true after no-arg invocation")
	}
	if ctrl.countSubmitPrompt() != 1 {
		t.Fatalf("SubmitPrompt count = %d, want 1 (skill must submit immediately)", ctrl.countSubmitPrompt())
	}
	prompts := ctrl.submitPrompts()
	if prompts[0].Text != "/myskill" {
		t.Fatalf("submitted text = %q, want %q", prompts[0].Text, "/myskill")
	}
}

func TestArgSkillInvocationEnablesAndSubmitsArgs(t *testing.T) {
	t.Parallel()
	ctrl := &testController{}
	m := newModel(Config{
		SkillNames: []string{"myskill"},
		Controller: ctrl,
	}, nil)
	m = updateModel(t, m, tea.WindowSizeMsg{Width: 80, Height: 10})

	m.input.SetValue("/myskill do the thing")
	m = updateModel(t, m, tea.KeyPressMsg{Code: tea.KeyEnter})

	if !m.enabledSkills["myskill"] {
		t.Fatal("enabledSkills[myskill] = false, want true after args invocation")
	}
	if ctrl.countSubmitPrompt() != 1 {
		t.Fatalf("SubmitPrompt count = %d, want 1", ctrl.countSubmitPrompt())
	}
	prompts := ctrl.submitPrompts()
	if prompts[0].Text != "/myskill do the thing" {
		t.Fatalf("submitted text = %q, want %q", prompts[0].Text, "/myskill do the thing")
	}
}

func TestSkillInvocationSwitchesExecutionMode(t *testing.T) {
	t.Parallel()
	tests := []struct {
		skill      string
		wantMode   config.ExecutionMode
		wantSwitch bool
	}{
		{"plan", config.ExecutionModePlan, true},
		{"implement", config.ExecutionModeBuild, true},
		{"review", config.ExecutionModeBuild, true},
		{"someCustomSkill", config.ExecutionModeBuild, true},
		{"security-audit", "", false},
	}
	for _, tt := range tests {
		t.Run(tt.skill, func(t *testing.T) {
			t.Parallel()
			ctrl := &testController{}
			m := newModel(Config{
				SkillNames: []string{tt.skill},
				Controller: ctrl,
			}, nil)
			m = updateModel(t, m, tea.WindowSizeMsg{Width: 80, Height: 10})

			m.input.SetValue("/" + tt.skill + " some args")
			updateModel(t, m, tea.KeyPressMsg{Code: tea.KeyEnter})

			var got []config.ExecutionMode
			for _, a := range ctrl.actions {
				if sm, ok := a.(interactive.SwitchMode); ok {
					got = append(got, sm.Mode)
				}
			}
			if !tt.wantSwitch {
				if len(got) != 0 {
					t.Fatalf("SwitchMode actions = %#v, want none for %q", got, tt.skill)
				}
				return
			}
			if len(got) != 1 || got[0] != tt.wantMode {
				t.Fatalf("SwitchMode actions = %#v, want exactly one with mode %q", got, tt.wantMode)
			}
		})
	}
}

func TestInvokeSkillRoutesThroughSessionCapability(t *testing.T) {
	t.Parallel()
	ctrl := &recordingSkillInvoker{}
	m := newModel(Config{
		SkillNames: []string{"plan", "review"},
		Controller: ctrl,
	}, nil)
	m = updateModel(t, m, tea.WindowSizeMsg{Width: 80, Height: 10})
	m.setEnabledSkills([]string{"review"})
	m.imageMarkers = []imageMarker{{
		label:      "[img-1]",
		image:      agent.ImageBlock{MediaType: "image/png", Data: "aW1n"},
		recoveryID: "record-1",
	}}

	m.input.SetValue("/plan [img-1] fix it")
	m = updateModel(t, m, tea.KeyPressMsg{Code: tea.KeyEnter})

	if len(ctrl.invocations) != 1 {
		t.Fatalf("skill invocations = %+v, want one", ctrl.invocations)
	}
	inv := ctrl.invocations[0]
	if inv.Name != "plan" || inv.Args != "[img-1] fix it" {
		t.Fatalf("invocation = %+v, want plan with its args", inv)
	}
	if len(inv.Images) != 1 || inv.Images[0].Data != "aW1n" {
		t.Fatalf("invocation images = %+v, want the marked image", inv.Images)
	}
	if len(inv.RetiredImageRecoveryIDs) != 1 || inv.RetiredImageRecoveryIDs[0] != "record-1" {
		t.Fatalf("invocation retired recoveries = %v, want record-1", inv.RetiredImageRecoveryIDs)
	}
	if len(ctrl.actions) != 0 {
		t.Fatalf("controller actions = %#v, want none dispatched around the capability", ctrl.actions)
	}
	if !m.enabledSkills["plan"] || m.enabledSkills["review"] {
		t.Fatalf("enabled skills = %v, want plan selected exclusively", m.enabledSkills)
	}
	if got := m.sidebar.activeSkill; got != "plan" {
		t.Fatalf("sidebar.activeSkill = %q, want plan", got)
	}
	if m.input.Value() != "" || len(m.imageMarkers) != 0 {
		t.Fatalf("draft after invocation: input=%q markers=%d, want cleared", m.input.Value(), len(m.imageMarkers))
	}
	if got := stripANSI(m.content.String(400)); !strings.Contains(got, "/plan [img-1] fix it") {
		t.Fatalf("content = %q, want the submitted slash text in the transcript", got)
	}
}

func TestInvokeSkillCapabilityErrorRestoresDraftWithoutPromptLine(t *testing.T) {
	t.Parallel()
	ctrl := &recordingSkillInvoker{invokeErr: fmt.Errorf("load skill plan: missing")}
	m := newModel(Config{
		SkillNames: []string{"plan"},
		Controller: ctrl,
	}, nil)
	m = updateModel(t, m, tea.WindowSizeMsg{Width: 80, Height: 10})

	m.input.SetValue("/plan ship it")
	m = updateModel(t, m, tea.KeyPressMsg{Code: tea.KeyEnter})

	got := stripANSI(m.content.String(400))
	if !strings.Contains(got, "load skill plan: missing") {
		t.Fatalf("content = %q, want the capability error", got)
	}
	if strings.Contains(got, "/plan ship it") {
		t.Fatalf("content = %q, want no presented prompt line for a refused invocation", got)
	}
	if m.input.Value() != "/plan ship it" {
		t.Fatalf("input value = %q, want the refused draft restored", m.input.Value())
	}
	if m.rootTurnActive || m.sessionStartedAt != nil {
		t.Fatalf("refusal left the begun turn active: rootTurnActive=%v sessionStartedAt=%v", m.rootTurnActive, m.sessionStartedAt)
	}
}

func TestBuildSlashOverlayItemsIncludesTokenStats(t *testing.T) {
	t.Parallel()
	m := &Model{}
	items := m.buildSlashOverlayItems()

	found := false
	for _, item := range items {
		if item.command == "/token-stats" {
			found = true
			if item.name != "Token stats" {
				t.Errorf("name = %q, want %q", item.name, "Token stats")
			}
			if item.desc != "show token usage stats" {
				t.Errorf("desc = %q, want %q", item.desc, "show token usage stats")
			}
			break
		}
	}
	if !found {
		t.Fatal("/token-stats not found in overlay items")
	}
}

func TestProfileSlashCommandDispatchesSwitch(t *testing.T) {
	t.Parallel()
	ctrl := &testController{}
	m := newModel(Config{Controller: ctrl, ProfileName: "default"}, nil)
	m = updateModel(t, m, tea.WindowSizeMsg{Width: 80, Height: 10})
	if got, want := m.sidebar.profile, "default"; got != want {
		t.Fatalf("initial sidebar profile = %q, want %q", got, want)
	}

	m.input.SetValue("/profile fast")
	m = updateModel(t, m, tea.KeyPressMsg{Code: tea.KeyEnter})

	var got []interactive.SwitchProfile
	for _, action := range ctrl.actions {
		if profile, ok := action.(interactive.SwitchProfile); ok {
			got = append(got, profile)
		}
	}
	if len(got) != 1 || got[0].Name != "fast" {
		t.Fatalf("SwitchProfile actions = %#v, want one action for fast", got)
	}
	if got, want := m.sidebar.profile, "fast"; got != want {
		t.Fatalf("sidebar profile after switch = %q, want %q", got, want)
	}
	if got := m.content.segments[len(m.content.segments)-1].text; got != "profile switched to fast" {
		t.Fatalf("success status = %q, want profile switched status", got)
	}
	if m.input.Value() != "" {
		t.Fatalf("input value = %q, want empty", m.input.Value())
	}
}

func TestProfileSlashCommandWithoutNameOpensPicker(t *testing.T) {
	t.Parallel()
	ctrl := &testController{}
	m := newModel(Config{Controller: ctrl, ProfileNames: []string{"default", "fast"}}, nil)
	m = updateModel(t, m, tea.WindowSizeMsg{Width: 80, Height: 10})

	m.input.SetValue("/profile")
	m = updateModel(t, m, tea.KeyPressMsg{Code: tea.KeyEnter})

	for _, action := range ctrl.actions {
		if _, ok := action.(interactive.SwitchProfile); ok {
			t.Fatal("SwitchProfile dispatched without a profile name")
		}
	}
	if !m.profilePicker.IsOpen() {
		t.Fatal("expected profile picker to be open")
	}
	if m.input.Value() != "/profile " {
		t.Fatalf("input value = %q, want %q", m.input.Value(), "/profile ")
	}
}

func TestProfileSlashCommandDisplaysControllerError(t *testing.T) {
	t.Parallel()
	ctrl := &testController{err: fmt.Errorf("profile switch failed")}
	m := newModel(Config{Controller: ctrl}, nil)
	m = updateModel(t, m, tea.WindowSizeMsg{Width: 80, Height: 10})

	m.input.SetValue("/profile fast")
	m = updateModel(t, m, tea.KeyPressMsg{Code: tea.KeyEnter})

	if got := stripANSI(m.content.segments[len(m.content.segments)-1].text); !strings.Contains(got, "profile switch failed") {
		t.Fatalf("error status = %q, want to contain profile switch failed", got)
	}
	if m.input.Value() != "" {
		t.Fatalf("input value = %q, want empty", m.input.Value())
	}
}

// recordingSkillInvoker records the session capability call while keeping
// Handle observable, proving the TUI routes skill invocation through InvokeSkill.
type recordingSkillInvoker struct {
	actions     []interactive.Action
	invocations []interactive.SkillInvocation
	invokeErr   error
}

func (c *recordingSkillInvoker) Handle(_ context.Context, action interactive.Action) error {
	c.actions = append(c.actions, action)
	return nil
}

func (c *recordingSkillInvoker) InvokeSkill(_ context.Context, in interactive.SkillInvocation) error {
	c.invocations = append(c.invocations, in)
	return c.invokeErr
}

// fakeController is a minimal Controller implementation for testing incompatible controller types.
type fakeController struct{}

func (c *fakeController) Handle(context.Context, interactive.Action) error {
	return nil
}

func (c *fakeController) WorkflowHandoffModelSelection(string) interactive.WorkflowHandoffModelSelection {
	return interactive.WorkflowHandoffModelSelection{}
}

func (c *fakeController) CurrentReasoningOverride() provider.ReasoningOverride {
	return provider.ReasoningOverride{}
}

var _ interactive.Controller = (*fakeController)(nil)

func TestSessionControllerWithIncompatibleType(t *testing.T) {
	t.Parallel()
	fake := &fakeController{}
	sess, ok := sessionController(fake)
	if ok {
		t.Fatal("sessionController accepted incompatible controller, want false")
	}
	if sess != nil {
		t.Fatalf("sessionController returned non-nil session, want nil")
	}
}

func TestSessionControllerWithNil(t *testing.T) {
	t.Parallel()
	sess, ok := sessionController(nil)
	if ok {
		t.Fatal("sessionController accepted nil, want false")
	}
	if sess != nil {
		t.Fatalf("sessionController returned non-nil session, want nil")
	}
}

func TestOpenOneshotResumePickerRejectsIncompatibleController(t *testing.T) {
	t.Parallel()
	fake := &fakeController{}
	m := newModel(Config{Controller: fake, SubAgentsEnabled: true}, nil)
	m = updateModel(t, m, tea.WindowSizeMsg{Width: 80, Height: 10})

	opened := m.openOneshotResumePicker()
	if opened {
		t.Fatal("openOneshotResumePicker succeeded with incompatible controller, want false")
	}
	lastSegment := m.content.segments[len(m.content.segments)-1]
	if !strings.Contains(lastSegment.text, "controller does not support this action") {
		t.Fatalf("status message = %q, want to contain controller does not support this action", lastSegment.text)
	}
}

func TestUpdateSkillStateUnknownSkillRejectsToggle(t *testing.T) {
	t.Parallel()
	ctrl := &testController{}
	m := newModel(Config{Controller: ctrl}, nil)
	m.skillNames = []string{"known-skill"}

	// Attempt to enable an unknown skill
	m = m.updateSkillState("unknown-skill", true)

	// Should have appended a "not configured" status message
	lastSegment := m.content.segments[len(m.content.segments)-1]
	if !strings.Contains(lastSegment.text, "not configured") {
		t.Errorf("status message = %q, want to contain 'not configured'", lastSegment.text)
	}

	// Should NOT have sent a SetSkillEnabled action
	if len(ctrl.actions) != 0 {
		t.Errorf("controller.actions = %d, want 0 (no SetSkillEnabled sent)", len(ctrl.actions))
	}
}

func TestUpdateSkillStateKnownSkillAllowsToggle(t *testing.T) {
	t.Parallel()
	ctrl := &testController{}
	m := newModel(Config{Controller: ctrl}, nil)
	m.skillNames = []string{"known-skill"}

	// Enable a known skill
	m = m.updateSkillState("known-skill", true)

	// Should have appended an "enabled" status message
	lastSegment := m.content.segments[len(m.content.segments)-1]
	if !strings.Contains(lastSegment.text, "enabled") {
		t.Errorf("status message = %q, want to contain 'enabled'", lastSegment.text)
	}

	// Should have sent a SetSkillEnabled action
	if len(ctrl.actions) != 1 {
		t.Fatalf("controller.actions = %d, want 1", len(ctrl.actions))
	}
}

func TestClearConversationClearsSharedSteerQueueAndResetsState(t *testing.T) {
	t.Parallel()
	sess, err := interactive.NewSession(interactive.Dependencies{BaseEvents: output.NoopSink{}})
	if err != nil {
		t.Fatalf("NewSession() error = %v", err)
	}
	queue := sess.ActiveRunController().SteerQueue()
	queue.Add(agent.SteerMessage{Text: "parked steer"})

	m := newModel(Config{Controller: sess, SteerQueue: queue}, nil)
	m = updateModel(t, m, tea.WindowSizeMsg{Width: 80, Height: 10})
	m.applyConversationState(output.ConversationStateEvent{State: conversationStateWaiting, Held: true, Pending: 1})

	if err := m.performClearConversationState(); err != nil {
		t.Fatalf("performClearConversationState() = %v", err)
	}
	if got := m.steers.Len(); got != 0 {
		t.Fatalf("steer queue len = %d, want 0 after clear", got)
	}
	if m.convStateSeen {
		t.Fatal("conversation state was not reset after clear")
	}
}
