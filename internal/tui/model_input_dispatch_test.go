package tui

import (
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"

	"github.com/luispabon/steiner/internal/interactive"
)

func newDispatchTestModel(t *testing.T, cfg Config) *Model {
	t.Helper()
	return updateModel(t, newModel(cfg, nil), tea.WindowSizeMsg{Width: 80, Height: 24})
}

func TestDispatchInputActionPrecedence(t *testing.T) {
	t.Parallel()

	t.Run("quit beats clear and submit", func(t *testing.T) {
		t.Parallel()
		ctrl := &testController{}
		m := newDispatchTestModel(t, Config{Controller: ctrl})
		m.input.SetValue("draft")

		_, cmd := m.dispatchInputAction(inputAction{quit: true, clear: true, submit: "draft"})

		if cmd != nil {
			t.Fatalf("dispatch cmd = %v, want nil", cmd)
		}
		if got := ctrl.countRequestExit(); got != 1 {
			t.Fatalf("RequestExit actions = %d, want 1", got)
		}
		if got := ctrl.countByType(interactive.ClearConversation{}); got != 0 {
			t.Fatalf("ClearConversation actions = %d, want 0", got)
		}
		if got := ctrl.countSubmitPrompt(); got != 0 {
			t.Fatalf("SubmitPrompt actions = %d, want 0", got)
		}
	})

	t.Run("switchModel beats openProfilePicker", func(t *testing.T) {
		t.Parallel()
		ctrl := &testController{}
		m := newSwitchTestModel(t, Config{Controller: ctrl})
		m.input.SetValue("draft")

		updated, _ := m.dispatchInputAction(inputAction{switchModel: "large", openProfilePicker: true})
		m = updated.(*Model)

		actions := ctrl.switchModelActions()
		if len(actions) != 1 || actions[0].Name != "large" {
			t.Fatalf("SwitchModel actions = %+v, want one for large", actions)
		}
		if m.profilePicker.IsOpen() {
			t.Fatal("profile picker opened, want switchModel to win")
		}
		if got := m.input.Value(); got != "" {
			t.Fatalf("input = %q, want empty after switchModel dispatch", got)
		}
	})

	t.Run("invalidOrchestrationLevel beats listFiles", func(t *testing.T) {
		t.Parallel()
		ctrl := &testController{}
		m := newDispatchTestModel(t, Config{Controller: ctrl})
		m.input.SetValue("draft")

		updated, _ := m.dispatchInputAction(inputAction{
			invalidOrchestrationLevel: "bogus",
			listFiles:                 true,
			listFilesPath:             t.TempDir(),
		})
		m = updated.(*Model)

		if m.fileList.IsOpen() {
			t.Fatal("file list overlay opened, want invalidOrchestrationLevel to win")
		}
		if got := m.content.String(80); !strings.Contains(got, `invalid orchestration level "bogus"`) {
			t.Fatalf("content = %q, want invalid orchestration level status", got)
		}
	})
}

func TestDispatchInputActionResetsComposerForSwitchEntries(t *testing.T) {
	t.Parallel()

	t.Run("switchModel", func(t *testing.T) {
		t.Parallel()
		ctrl := &testController{}
		m := newSwitchTestModel(t, Config{Controller: ctrl})
		m.input.SetValue("draft")

		updated, _ := m.dispatchInputAction(inputAction{switchModel: "large"})
		m = updated.(*Model)

		if got := m.input.Value(); got != "" {
			t.Fatalf("input = %q, want empty after switchModel dispatch", got)
		}
		if actions := ctrl.switchModelActions(); len(actions) != 1 || actions[0].Name != "large" {
			t.Fatalf("SwitchModel actions = %+v, want one for large", actions)
		}
	})

	t.Run("switchProfile", func(t *testing.T) {
		t.Parallel()
		ctrl := &testController{}
		m := newSwitchTestModel(t, Config{Controller: ctrl})
		m.input.SetValue("draft")

		updated, _ := m.dispatchInputAction(inputAction{switchProfile: "fast"})
		m = updated.(*Model)

		if got := m.input.Value(); got != "" {
			t.Fatalf("input = %q, want empty after switchProfile dispatch", got)
		}
		switched := false
		for _, action := range ctrl.actions {
			if profile, ok := action.(interactive.SwitchProfile); ok && profile.Name == "fast" {
				switched = true
			}
		}
		if !switched {
			t.Fatalf("controller actions = %+v, want SwitchProfile fast", ctrl.actions)
		}
	})
}

func TestDispatchInputActionUnmatchedReturnsModelAndNilCmd(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name   string
		action inputAction
	}{
		{name: "zero action", action: inputAction{}},
		{name: "only non-dispatch fields set", action: inputAction{
			compactionSteering: "steering",
			listFilesPath:      "some/path",
			invokeSkillArgs:    "args",
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctrl := &testController{}
			m := newDispatchTestModel(t, Config{Controller: ctrl})
			m.input.SetValue("draft")

			next, cmd := m.dispatchInputAction(tc.action)

			if next != m {
				t.Fatal("returned model differs from receiver, want unchanged model")
			}
			if cmd != nil {
				t.Fatalf("cmd = %v, want nil", cmd)
			}
			if len(ctrl.actions) != 0 {
				t.Fatalf("controller actions = %+v, want none", ctrl.actions)
			}
			if got := m.input.Value(); got != "draft" {
				t.Fatalf("input = %q, want draft untouched", got)
			}
		})
	}
}
