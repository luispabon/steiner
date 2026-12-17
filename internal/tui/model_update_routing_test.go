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
	t.Run("without an open overlay it only settles inFlight", func(t *testing.T) {
		t.Parallel()
		m := newModel(Config{}, nil)
		m = updateModel(t, m, tea.WindowSizeMsg{Width: 80, Height: 24})
		m.usageOverlay.inFlight = 1
		// Mark the blink ticker running so ensureComposerBlinking cannot add a
		// blink command to the routes under test.
		m.composerBlinking = true

		m, cmd := updateModelCmds(t, m, quotaRefreshDoneMsg{})

		if m.usageOverlay.inFlight != 0 {
			t.Fatalf("usageOverlay.inFlight = %d, want 0: quotaRefreshDoneMsg fell through to the composer", m.usageOverlay.inFlight)
		}
		if cmd != nil {
			t.Errorf("quotaRefreshDoneMsg returned cmd %v, want nil without an open overlay", cmd)
		}
	})

	t.Run("open overlay loads views", func(t *testing.T) {
		t.Parallel()
		m := newUsageTestModel(newUsageTestService(&usageTestFetcher{}), 0)
		_ = m.openUsageOverlay()
		if !m.usageOverlay.IsOpen() || m.usageOverlay.inFlight != 1 {
			t.Fatalf("setup: overlay open=%v inFlight=%d, want open with one refresh", m.usageOverlay.IsOpen(), m.usageOverlay.inFlight)
		}
		// Mark the blink ticker running so ensureComposerBlinking cannot add a
		// blink command to the routes under test.
		m.composerBlinking = true

		m, cmd := updateModelCmds(t, m, quotaRefreshDoneMsg{})

		if m.usageOverlay.inFlight != 0 {
			t.Errorf("usageOverlay.inFlight = %d, want 0", m.usageOverlay.inFlight)
		}
		msgs := usageRunCmds(cmd)
		if len(msgs) != 1 {
			t.Fatalf("quotaRefreshDoneMsg commands = %d, want one views load", len(msgs))
		}
		msg, ok := msgs[0].(usageViewsLoadedMsg)
		if !ok {
			t.Fatalf("quotaRefreshDoneMsg command produced %T, want usageViewsLoadedMsg", msgs[0])
		}
		m = updateModel(t, m, msg)
		if len(m.usageOverlay.views) != 1 {
			t.Errorf("overlay views = %d, want 1 after the routed load", len(m.usageOverlay.views))
		}
	})
}

func TestUpdateRoutesJumpFlashTickMsg(t *testing.T) {
	freezeDelegationClock(t)
	m := newJumpTestModel(t)
	// Stop Update from adding a composer blink command, so the returned command
	// proves the jump flash tick re-armed.
	m.composerBlinking = true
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

	m, cmd := updateModelCmds(t, m, jumpFlashTickMsg{epoch: m.jumpFlashEpoch})

	if m.content.jumpFlash.on {
		t.Error("jumpFlashTickMsg fell through to the composer: flash still highlighted")
	}
	if m.jumpFlashLeft != left-1 {
		t.Errorf("jumpFlashLeft = %d, want %d", m.jumpFlashLeft, left-1)
	}
	// The re-armed tick is a tea.Tick closure that blocks for jumpFlashInterval,
	// so this asserts only that a command was returned without executing it.
	if cmd == nil {
		t.Fatal("jumpFlashTickMsg returned nil cmd, want a re-armed tick")
	}

	flashOn, flashLeft := m.content.jumpFlash.on, m.jumpFlashLeft
	m, cmd = updateModelCmds(t, m, jumpFlashTickMsg{epoch: m.jumpFlashEpoch - 1})
	if cmd != nil {
		t.Errorf("stale jumpFlashTickMsg returned cmd %v, want nil", cmd)
	}
	if m.content.jumpFlash.on != flashOn || m.jumpFlashLeft != flashLeft {
		t.Errorf("stale jumpFlashTickMsg mutated flash: on=%v left=%d, want on=%v left=%d", m.content.jumpFlash.on, m.jumpFlashLeft, flashOn, flashLeft)
	}
}
