package tui

import (
	"errors"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"

	"github.com/luispabon/steiner/internal/agent"
	"github.com/luispabon/steiner/internal/interactive"
	"github.com/luispabon/steiner/internal/output"
	"github.com/luispabon/steiner/internal/provider"
)

// newSwitchTestModel builds a model with models small and large and profiles
// default and fast, sized so the view renders.
func newSwitchTestModel(t *testing.T, cfg Config) *Model {
	t.Helper()
	if cfg.Model == "" {
		cfg.Model = "small"
	}
	if cfg.CurrentModelAlias == "" {
		cfg.CurrentModelAlias = "small"
	}
	cfg.ModelNames = []string{"small", "large"}
	cfg.ProfileNames = []string{"default", "fast"}
	return updateModel(t, newModel(cfg, nil), tea.WindowSizeMsg{Width: 120, Height: 40})
}

func pressKeys(t *testing.T, m *Model, keys ...tea.KeyPressMsg) *Model {
	t.Helper()
	for _, k := range keys {
		m = updateModel(t, m, k)
	}
	return m
}

func keybindAlt(r rune) tea.KeyPressMsg {
	return tea.KeyPressMsg{Code: r, Mod: tea.ModAlt}
}

func keybindPickerOpen(m *Model, key rune) bool {
	if key == 'm' {
		return m.modelPicker.IsOpen()
	}
	return m.profilePicker.IsOpen()
}

func assertDraftKept(t *testing.T, m *Model) {
	t.Helper()
	if got := m.input.Value(); got != "draft text" {
		t.Fatalf("draft = %q, want %q", got, "draft text")
	}
	if got := m.input.Column(); got != 3 {
		t.Fatalf("cursor column = %d, want 3", got)
	}
}

var (
	keyDown  = tea.KeyPressMsg{Code: tea.KeyDown}
	keyEnter = tea.KeyPressMsg{Code: tea.KeyEnter}
	keyEsc   = tea.KeyPressMsg{Code: tea.KeyEsc}
	keyRight = tea.KeyPressMsg{Code: tea.KeyRight}
)

func TestKeybindPickersOpenAndEscKeepDraft(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		key  rune
		busy bool
	}{
		{name: "model idle", key: 'm'},
		{name: "model during run", key: 'm', busy: true},
		{name: "profile idle", key: 'p'},
		{name: "profile during run", key: 'p', busy: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			m := newSwitchTestModel(t, Config{Controller: &testController{}})
			m.activity.spinning = tc.busy
			m.input.SetValue("draft text")
			m.input.SetCursorColumn(3)

			m = pressKeys(t, m, keybindAlt(tc.key))
			if !keybindPickerOpen(m, tc.key) {
				t.Fatal("picker did not open")
			}
			assertDraftKept(t, m)

			m = pressKeys(t, m, keyEsc)
			if keybindPickerOpen(m, tc.key) {
				t.Fatal("picker still open after esc")
			}
			assertDraftKept(t, m)
		})
	}
}

func TestKeybindPickerEnterCommitsAndKeepsDraft(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name        string
		key         rune
		busy        bool
		wantPrimary string
		wantProfile string
	}{
		{name: "model idle", key: 'm', wantPrimary: "large"},
		{name: "model during run", key: 'm', busy: true, wantPrimary: "large"},
		{name: "profile idle", key: 'p', wantProfile: "fast"},
		{name: "profile during run", key: 'p', busy: true, wantProfile: "fast"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			m := newSwitchTestModel(t, Config{Controller: &testController{}})
			m.activity.spinning = tc.busy
			m.input.SetValue("draft text")
			m.input.SetCursorColumn(3)

			m = pressKeys(t, m, keybindAlt(tc.key), keyDown, keyEnter)
			if tc.wantPrimary != "" && m.primaryModel != tc.wantPrimary {
				t.Fatalf("primaryModel = %q, want %q", m.primaryModel, tc.wantPrimary)
			}
			if tc.wantProfile != "" && m.sidebar.profile != tc.wantProfile {
				t.Fatalf("profile = %q, want %q", m.sidebar.profile, tc.wantProfile)
			}
			if keybindPickerOpen(m, tc.key) {
				t.Fatal("picker still open after enter")
			}
			assertDraftKept(t, m)
		})
	}
}

func TestKeybindModelReasoningConfirmKeepsDraft(t *testing.T) {
	t.Parallel()
	ctrl := &conversationTestController{conversation: []agent.Message{{Role: "user"}}}
	m := newSwitchTestModel(t, Config{
		Controller: ctrl,
		ModelReasoningCapabilities: map[string]provider.ReasoningCapabilities{
			"large": {SupportedEfforts: []string{"low", "medium", "high"}},
		},
	})
	m.input.SetValue("draft text")
	m.input.SetCursorColumn(3)

	m = pressKeys(t, m, keybindAlt('m'), keyDown, keyEnter)
	if !m.reasoningPicker.IsOpen() {
		t.Fatal("reasoning step did not open")
	}
	m = pressKeys(t, m, keyDown, keyDown, keyEnter)
	if !m.modelSwitchConfirm.IsOpen() {
		t.Fatal("confirm modal did not open for a switch with a non-empty conversation")
	}
	assertDraftKept(t, m)

	m = pressKeys(t, m, keyRight, keyEnter)
	sw := ctrl.switchModelActions()
	if len(sw) != 1 || sw[0].Name != "large" || sw[0].Reasoning == nil || sw[0].Reasoning.Effort != "medium" {
		t.Fatalf("SwitchModel actions = %+v, want one for large at medium", sw)
	}
	assertDraftKept(t, m)
}

func TestKeybindModelSwitchFailureKeepsDraft(t *testing.T) {
	t.Parallel()
	ctrl := &testController{switchModelErr: errors.New("switch rejected")}
	m := newSwitchTestModel(t, Config{Controller: ctrl})
	m.input.SetValue("draft text")
	m.input.SetCursorColumn(3)

	m = pressKeys(t, m, keybindAlt('m'), keyDown, keyEnter)
	if m.primaryModel != "small" {
		t.Fatalf("primaryModel = %q, want small after a failed switch", m.primaryModel)
	}
	assertDraftKept(t, m)
	if !strings.Contains(stripANSI(m.View().Content), "model large is not configured") {
		t.Fatal("failed switch did not report the status line")
	}
}

func TestRequestModelSwitchConfirmGate(t *testing.T) {
	t.Parallel()
	msgs := []agent.Message{{Role: "user"}}
	effort := &provider.ReasoningOverride{Kind: provider.ReasoningOverrideEffort, Effort: "high"}
	for _, tc := range []struct {
		name         string
		conversation []agent.Message
		busy         bool
		target       string
		reasoning    *provider.ReasoningOverride
		wantConfirm  bool
		wantBody     string
	}{
		{name: "empty conversation commits", target: "large"},
		{name: "non-empty conversation confirms", conversation: msgs, target: "large", wantConfirm: true, wantBody: "Invalidates the prompt cache."},
		{name: "busy run says applies to next run", conversation: msgs, busy: true, target: "large", wantConfirm: true, wantBody: "Invalidates the prompt cache. Applies to the next run."},
		{name: "same model without reasoning commits", conversation: msgs, target: "small"},
		{name: "same model with new reasoning confirms", conversation: msgs, target: "small", reasoning: effort, wantConfirm: true, wantBody: "Invalidates the prompt cache."},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctrl := &conversationTestController{conversation: tc.conversation}
			m := newSwitchTestModel(t, Config{Controller: ctrl})
			if tc.busy {
				m.applyEvent(output.NewRunStartedEvent("interactive", "small", "", 4, 256))
			}

			m.requestModelSwitch(tc.target, tc.reasoning)

			if got := m.modelSwitchConfirm.IsOpen(); got != tc.wantConfirm {
				t.Fatalf("confirm open = %t, want %t", got, tc.wantConfirm)
			}
			if tc.wantConfirm {
				if got := m.modelSwitchConfirm.spec.Body; got != tc.wantBody {
					t.Fatalf("body = %q, want %q", got, tc.wantBody)
				}
				if got := m.modelSwitchConfirm.spec.RightLabel; got != "Switch" {
					t.Fatalf("right label = %q, want %q", got, "Switch")
				}
				if n := len(ctrl.switchModelActions()); n != 0 {
					t.Fatalf("SwitchModel actions = %d before confirm, want 0", n)
				}
				return
			}
			if n := len(ctrl.switchModelActions()); n != 1 {
				t.Fatalf("SwitchModel actions = %d, want 1", n)
			}
		})
	}
}

func TestModelSwitchConfirmModalResolution(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name       string
		keys       []tea.KeyPressMsg
		wantSwitch bool
	}{
		{name: "right then enter switches", keys: []tea.KeyPressMsg{keyRight, keyEnter}, wantSwitch: true},
		{name: "enter on default cancels", keys: []tea.KeyPressMsg{keyEnter}},
		{name: "esc cancels", keys: []tea.KeyPressMsg{keyEsc}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctrl := &conversationTestController{conversation: []agent.Message{{Role: "user"}}}
			m := newSwitchTestModel(t, Config{Controller: ctrl})
			m.requestModelSwitch("large", nil)

			m = pressKeys(t, m, tc.keys...)

			if m.modelSwitchConfirm.IsOpen() {
				t.Fatal("confirm modal still open")
			}
			if m.pendingModelName != "" || m.pendingModelReasoning != nil {
				t.Fatalf("pending switch not cleared: name=%q reasoning=%+v", m.pendingModelName, m.pendingModelReasoning)
			}
			wantPrimary := "small"
			wantActions := 0
			if tc.wantSwitch {
				wantPrimary = "large"
				wantActions = 1
			}
			if m.primaryModel != wantPrimary {
				t.Fatalf("primaryModel = %q, want %q", m.primaryModel, wantPrimary)
			}
			if n := len(ctrl.switchModelActions()); n != wantActions {
				t.Fatalf("SwitchModel actions = %d, want %d", n, wantActions)
			}
		})
	}
}

func TestModelSwitchBusyConfirmReportsNextRun(t *testing.T) {
	t.Parallel()
	ctrl := &conversationTestController{conversation: []agent.Message{{Role: "user"}}}
	m := newSwitchTestModel(t, Config{Controller: ctrl})
	m.applyEvent(output.NewRunStartedEvent("interactive", "small", "", 4, 256))

	m.requestModelSwitch("large", nil)
	m = pressKeys(t, m, keyRight, keyEnter)

	if !strings.Contains(stripANSI(m.View().Content), "model switched to large (applies to the next run)") {
		t.Fatal("status line does not say the switch applies to the next run")
	}
}

func TestTypedModelCommandWithConversationConfirms(t *testing.T) {
	t.Parallel()
	ctrl := &conversationTestController{conversation: []agent.Message{{Role: "user"}}}
	m := newSwitchTestModel(t, Config{Controller: ctrl})
	m.input.SetValue("/model large")

	m = pressKeys(t, m, keyEnter)
	if !m.modelSwitchConfirm.IsOpen() {
		t.Fatal("confirm modal did not open for typed /model")
	}
	if got := m.input.Value(); got != "" {
		t.Fatalf("composer = %q after typed /model, want empty", got)
	}

	pressKeys(t, m, keyRight, keyEnter)
	if n := len(ctrl.switchModelActions()); n != 1 {
		t.Fatalf("SwitchModel actions = %d, want 1", n)
	}
}

func TestModelKeybindBlockedByOpenOverlays(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		setup func(m *Model)
	}{
		{name: "approval active", setup: func(m *Model) { m.approval.active = true }},
		{name: "model switch confirm open", setup: func(m *Model) { m.requestModelSwitch("large", nil) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctrl := &conversationTestController{conversation: []agent.Message{{Role: "user"}}}
			m := newSwitchTestModel(t, Config{Controller: ctrl})
			tc.setup(m)

			m = pressKeys(t, m, keybindAlt('m'))
			if m.modelPicker.IsOpen() {
				t.Fatal("model picker opened over an active overlay or approval")
			}
		})
	}
}

func TestHelpListsModelAndProfileKeybinds(t *testing.T) {
	t.Parallel()
	m := newSwitchTestModel(t, Config{})
	m = updateModel(t, m, tea.WindowSizeMsg{Width: 110, Height: 80})
	m.helpVisible = true

	if !strings.Contains(stripANSI(m.View().Content), "alt+m / alt+p") {
		t.Fatal("help overlay does not list alt+m / alt+p")
	}
}

func TestProfilePickerShiftScrollsDetailsWithoutChangingSelection(t *testing.T) {
	t.Parallel()
	previews := pickerPreviewMap("default", "fast")
	m := newSwitchTestModel(t, Config{Controller: &testController{}, ProfilePreviews: previews})
	m = updateModel(t, m, tea.WindowSizeMsg{Width: 120, Height: 20})
	m.input.SetValue("draft text")
	m.input.SetCursorColumn(3)

	m = pressKeys(t, m, keybindAlt('p'))
	selection := m.profilePicker.selection
	contentWidth := m.contentWidth()
	anchor := m.overlayAnchorOffset(contentWidth)
	layout := m.profilePicker.layout(contentWidth, m.height, anchor)
	rows := m.profilePicker.previewRows(layout.detailWidth)
	if layout.detailRows == 0 || len(rows) <= layout.detailRows {
		t.Fatalf("preview rows = %d, detail rows = %d, want an overflowing preview", len(rows), layout.detailRows)
	}

	m = pressKeys(t, m, tea.KeyPressMsg{Code: tea.KeyDown, Mod: tea.ModShift})
	if m.profilePicker.previewScroll != 1 {
		t.Fatalf("previewScroll = %d, want 1 after shift+down", m.profilePicker.previewScroll)
	}
	if m.profilePicker.selection != selection {
		t.Fatalf("selection = %d, want unchanged %d", m.profilePicker.selection, selection)
	}
	if m.profilePicker.query.Value() != "" {
		t.Fatalf("query = %q, want empty", m.profilePicker.query.Value())
	}
	assertDraftKept(t, m)

	m = pressKeys(t, m, tea.KeyPressMsg{Code: tea.KeyUp, Mod: tea.ModShift})
	if m.profilePicker.previewScroll != 0 {
		t.Fatalf("previewScroll = %d, want 0 after shift+up", m.profilePicker.previewScroll)
	}
}

func TestProfilePickerEnterKeepsFullClippedName(t *testing.T) {
	t.Parallel()
	longName := "profile-with-a-name-too-long-for-the-picker"
	for _, tc := range []struct {
		name  string
		width int
	}{
		{name: "stacked", width: 40},
		{name: "split", width: 120},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctrl := &testController{}
			m := newModel(Config{
				Controller:      ctrl,
				ProfileNames:    []string{"default", longName},
				ProfilePreviews: pickerPreviewMap(longName),
			}, nil)
			m = updateModel(t, m, tea.WindowSizeMsg{Width: tc.width, Height: 24})

			m = pressKeys(t, m, keybindAlt('p'), keyDown)
			layout := m.profilePicker.layout(m.contentWidth(), m.height, m.overlayAnchorOffset(m.contentWidth()))
			if got := layout.split; got != (tc.name == "split") {
				t.Fatalf("layout split = %v at width %d, want %v", got, tc.width, tc.name == "split")
			}
			view := stripANSI(m.profilePicker.ViewWithGeometry(m.contentWidth(), m.height, m.overlayAnchorOffset(m.contentWidth())))
			if !strings.Contains(view, "…") {
				t.Fatalf("long profile name was not clipped in the list:\n%s", view)
			}

			pressKeys(t, m, keyEnter)
			var switched []string
			for _, action := range ctrl.actions {
				if profile, ok := action.(interactive.SwitchProfile); ok {
					switched = append(switched, profile.Name)
				}
			}
			if len(switched) != 1 || switched[0] != longName {
				t.Fatalf("SwitchProfile actions = %v, want the full name %q", switched, longName)
			}
		})
	}
}

func TestProfilePickerOpeningPathsCarryPreviews(t *testing.T) {
	t.Parallel()
	previews := pickerPreviewMap("default", "fast")
	for _, tc := range []struct {
		name string
		open func(*Model)
	}{
		{name: "slash helper", open: func(m *Model) { m.openProfilePickerFromSlashCommand() }},
		{name: "slash action", open: func(m *Model) { m.executeOpenProfilePickerAction() }},
		{name: "keybind", open: func(m *Model) { m.openProfilePickerFromKeybind() }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			m := newModel(Config{
				Controller:      &testController{},
				ProfileNames:    []string{"default", "fast"},
				ProfilePreviews: previews,
			}, nil)
			m = updateModel(t, m, tea.WindowSizeMsg{Width: 80, Height: 30})
			tc.open(m)
			if !m.profilePicker.IsOpen() {
				t.Fatal("picker did not open")
			}
			if _, ok := m.profilePicker.selectedPreview(); !ok {
				t.Fatal("picker opened without the selected profile preview")
			}
			if m.profilePicker.width != m.contentWidth() {
				t.Fatalf("picker width = %d, want content width %d", m.profilePicker.width, m.contentWidth())
			}
		})
	}
}

func TestProfilePickerHiddenIgnoresKeysExceptEsc(t *testing.T) {
	t.Parallel()
	ctrl := &testController{}
	m := newModel(Config{
		Controller:      ctrl,
		ProfileNames:    []string{"default", "fast"},
		ProfilePreviews: pickerPreviewMap("default", "fast"),
	}, nil)
	m = updateModel(t, m, tea.WindowSizeMsg{Width: 20, Height: 5})
	m.input.SetValue("draft text")
	m.input.SetCursorColumn(3)
	m = pressKeys(t, m, keybindAlt('p'))

	contentWidth := m.contentWidth()
	if layout := m.profilePicker.layout(contentWidth, m.height, m.overlayAnchorOffset(contentWidth)); layout.valid {
		t.Fatalf("setup: picker must be hidden, layout = %+v", layout)
	}
	selection := m.profilePicker.selection
	m = pressKeys(t, m, keyDown, keyEnter, tea.KeyPressMsg{Code: 'f', Text: "f"})
	if !m.profilePicker.IsOpen() {
		t.Fatal("hidden picker closed on enter")
	}
	if m.profilePicker.selection != selection {
		t.Fatalf("selection = %d, want unchanged %d", m.profilePicker.selection, selection)
	}
	if m.profilePicker.query.Value() != "" {
		t.Fatalf("hidden picker filtered on %q", m.profilePicker.query.Value())
	}
	for _, action := range ctrl.actions {
		if _, ok := action.(interactive.SwitchProfile); ok {
			t.Fatal("hidden picker activated a profile")
		}
	}
	assertDraftKept(t, m)

	m = pressKeys(t, m, keyEsc)
	if m.profilePicker.IsOpen() {
		t.Fatal("hidden picker did not close on esc")
	}
	assertDraftKept(t, m)
}

func TestProfilePickerHiddenIgnoresPaste(t *testing.T) {
	t.Parallel()
	ctrl := &testController{}
	m := newModel(Config{
		Controller:      ctrl,
		ProfileNames:    []string{"default", "fast"},
		ProfilePreviews: pickerPreviewMap("default", "fast"),
	}, nil)
	m = updateModel(t, m, tea.WindowSizeMsg{Width: 20, Height: 5})
	m.input.SetValue("draft text")
	m.input.SetCursorColumn(3)
	m = pressKeys(t, m, keybindAlt('p'))

	contentWidth := m.contentWidth()
	if layout := m.profilePicker.layout(contentWidth, m.height, m.overlayAnchorOffset(contentWidth)); layout.valid {
		t.Fatalf("setup: picker must be hidden, layout = %+v", layout)
	}
	selection := m.profilePicker.selection
	m = updateModel(t, m, tea.PasteMsg{Content: "fa"})
	if !m.profilePicker.IsOpen() {
		t.Fatal("hidden picker closed on paste")
	}
	if m.profilePicker.selection != selection {
		t.Fatalf("selection = %d, want unchanged %d after paste", m.profilePicker.selection, selection)
	}
	if m.profilePicker.query.Value() != "" {
		t.Fatalf("hidden picker filtered on %q after paste", m.profilePicker.query.Value())
	}
	for _, action := range ctrl.actions {
		if _, ok := action.(interactive.SwitchProfile); ok {
			t.Fatal("hidden picker activated a profile on paste")
		}
	}
	assertDraftKept(t, m)
}

func TestProfilePickerVisiblePasteFilters(t *testing.T) {
	t.Parallel()
	m := newSwitchTestModel(t, Config{Controller: &testController{}, ProfilePreviews: pickerPreviewMap("default", "fast")})
	m.input.SetValue("draft text")
	m.input.SetCursorColumn(3)
	m = pressKeys(t, m, keybindAlt('p'))

	contentWidth := m.contentWidth()
	if layout := m.profilePicker.layout(contentWidth, m.height, m.overlayAnchorOffset(contentWidth)); !layout.valid {
		t.Fatalf("setup: picker must be visible, layout = %+v", layout)
	}
	m = updateModel(t, m, tea.PasteMsg{Content: "fa"})
	if !m.profilePicker.IsOpen() {
		t.Fatal("visible picker closed on paste")
	}
	if got := m.profilePicker.query.Value(); got != "fa" {
		t.Fatalf("query = %q, want %q after paste", got, "fa")
	}
	if name, ok := m.profilePicker.SelectedName(); !ok || name != "fast" {
		t.Fatalf("selected = %q (ok=%v), want %q after paste", name, ok, "fast")
	}
	assertDraftKept(t, m)
}

func TestOneshotModelSwitchRestoresNewOrdinaryAlias(t *testing.T) {
	t.Parallel()
	m := newSwitchTestModel(t, Config{Controller: &testController{}})
	if got := m.ordinaryModelAlias; got != "small" {
		t.Fatalf("setup: ordinaryModelAlias = %q, want small", got)
	}
	m.oneshotRunning = true

	m.requestModelSwitch("large", nil)
	if !m.modelSwitchConfirm.IsOpen() {
		t.Fatal("confirm modal did not open for a oneshot model switch")
	}
	m = pressKeys(t, m, keyRight, keyEnter)

	if got := m.ordinaryModelAlias; got != "large" {
		t.Fatalf("ordinaryModelAlias = %q, want large after switch during oneshot", got)
	}
	if !m.pendingVisionChangeDuringTurn {
		t.Fatal("pendingVisionChangeDuringTurn = false, want latched during oneshot")
	}

	m.applyEvent(output.NewOneshotFinishedEvent("run-x", nil))
	if m.oneshotRunning {
		t.Fatal("oneshotRunning = true after OneshotFinishedEvent")
	}
	if m.primaryModel != "large" || m.currentModelAlias != "large" {
		t.Fatalf("model after oneshot finish = (%q, %q), want large", m.primaryModel, m.currentModelAlias)
	}
}
