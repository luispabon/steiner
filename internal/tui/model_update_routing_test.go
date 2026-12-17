package tui

import (
	"testing"

	tea "charm.land/bubbletea/v2"
)

// TestHandlePasteMsgPrecedence pins the routing order inside handlePasteMsg:
// an open overlay picker query owns the paste, then the file picker syncs from
// the composer it shares, then the composer itself.
func TestHandlePasteMsgPrecedence(t *testing.T) {
	t.Parallel()
	paste := func(t *testing.T, m *Model, content string) *Model {
		t.Helper()
		next, _ := m.handlePasteMsg(tea.PasteMsg{Content: content})
		updated, ok := next.(*Model)
		if !ok {
			t.Fatalf("unexpected model type %T", next)
		}
		return updated
	}

	t.Run("overlay picker query wins over file picker and composer", func(t *testing.T) {
		t.Parallel()
		m := newModel(Config{}, nil)
		m = updateModel(t, m, tea.WindowSizeMsg{Width: 120, Height: 40})
		m.input.SetValue("draft")
		m.modelPicker = m.modelPicker.Open([]string{"alpha"}, "alpha")
		m.filePicker = m.filePicker.Open(".")

		m = paste(t, m, "pasted")

		if got := m.modelPicker.query.Value(); got != "pasted" {
			t.Errorf("model picker query = %q, want pasted", got)
		}
		if got := m.input.Value(); got != "draft" {
			t.Errorf("composer = %q, want draft unchanged", got)
		}
		if got := m.filePicker.query; got != "" {
			t.Errorf("file picker query = %q, want empty", got)
		}
	})

	t.Run("file picker syncs from a composer paste", func(t *testing.T) {
		t.Parallel()
		m := newModel(Config{}, nil)
		m = updateModel(t, m, tea.WindowSizeMsg{Width: 120, Height: 40})
		m.input.SetValue("@")
		m.input.CursorEnd()
		m.filePicker = m.filePicker.Open(".")

		m = paste(t, m, "go")

		if got := m.input.Value(); got != "@go" {
			t.Errorf("composer = %q, want @go", got)
		}
		if got := m.filePicker.query; got != "go" {
			t.Errorf("file picker query = %q, want go: the paste skipped the file picker route", got)
		}
	})

	t.Run("no overlay sends the paste to the composer", func(t *testing.T) {
		t.Parallel()
		m := newModel(Config{}, nil)
		m = updateModel(t, m, tea.WindowSizeMsg{Width: 120, Height: 40})

		m = paste(t, m, "hello")

		if got := m.input.Value(); got != "hello" {
			t.Errorf("composer = %q, want hello", got)
		}
	})
}

func TestUpdateRoutesQuotaRefreshDoneMsg(t *testing.T) {
	t.Parallel()
	m := newModel(Config{}, nil)
	m = updateModel(t, m, tea.WindowSizeMsg{Width: 80, Height: 24})
	m.usageOverlay.inFlight = 1

	m = updateModel(t, m, quotaRefreshDoneMsg{})

	if m.usageOverlay.inFlight != 0 {
		t.Fatalf("usageOverlay.inFlight = %d, want 0: quotaRefreshDoneMsg fell through to the composer", m.usageOverlay.inFlight)
	}
}

func TestUpdateRoutesJumpFlashTickMsg(t *testing.T) {
	freezeDelegationClock(t)
	m := newJumpTestModel(t)
	key := addJumpCard(m, 1, "call-1", "")
	addJumpFiller(m, 30)
	m.syncViewport()
	if cmd := m.jumpToDelegation(key); cmd == nil {
		t.Fatal("setup: jumpToDelegation did not start a flash")
	}
	if !m.content.jumpFlash.on {
		t.Fatal("setup: jump flash not highlighted")
	}
	left := m.jumpFlashLeft

	m = updateModel(t, m, jumpFlashTickMsg{epoch: m.jumpFlashEpoch})

	if m.content.jumpFlash.on {
		t.Error("jumpFlashTickMsg fell through to the composer: flash still highlighted")
	}
	if m.jumpFlashLeft != left-1 {
		t.Errorf("jumpFlashLeft = %d, want %d", m.jumpFlashLeft, left-1)
	}
}
