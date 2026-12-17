package tui

import (
	"context"
	"fmt"
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/luispabon/steiner/internal/interactive"
	"github.com/luispabon/steiner/internal/output"
)

// clearConversationStateWithError refuses to clear while a run is in
// progress and reports whether the controller accepted the clear. The
// controller remains authoritative: a rejected clear leaves the transcript
// intact.
func (m *Model) clearConversationStateWithError() (tea.Model, bool, error) {
	if m.clearBusy() {
		m.refuseWhileBusy("clear")
		m.syncInputChrome()
		return m, false, nil
	}
	err := m.performClearConversationState()
	if err == nil && m.recorder != nil {
		m.recorder.ResetSession()
		m.syncSidebar()
	}
	return m, err == nil, err
}

// performClearConversationState clears the controller before resetting TUI
// state. It does not check whether a run is active; callers own that decision.
func (m *Model) performClearConversationState() error {
	if m.controller != nil {
		if err := m.controller.Handle(context.Background(), interactive.ClearConversation{}); err != nil {
			m.appendError(err)
			m.syncViewport()
			return err
		}
	}
	m.resetConversationUI()
	return nil
}

// resetConversationUI resets conversation content and TUI chrome without
// issuing a controller request. Callers use it after an atomic clear operation.
func (m *Model) resetConversationUI() {
	m.resetSessionUI(true)
}

// resetSessionUI resets the session display. clearDraft also drops the composer
// text and pending images; a cancelled handoff keeps them, since the user may
// have typed them while the settlement ran.
func (m *Model) resetSessionUI(clearDraft bool) {
	if m.sessionResetCleanup != nil {
		m.sessionResetCleanup()
	}
	m.resetSessionClock()
	m.status.mode = ""
	if clearDraft {
		m.removePendingImages()
	}
	m.resetConversationDisplay()
	// A cleared conversation leaves no live cache estimate.
	m.clearPromptCacheEstimate(time.Now())
	if clearDraft {
		m.input.Reset()
	}
	m.syncInputChrome()
	m.syncViewport()
}

// resetConversationDisplay drops the transcript and the display state derived
// from it. It does not touch the image store (callers decide whether pending
// images are deleted or merely forgotten). It leaves the composer, status mode and session cleanup callbacks
// alone, so it is safe to run mid-stream when a loaded session replaces the
// conversation.
func (m *Model) resetConversationDisplay() {
	m.lastToggle.valid = false
	m.pin = viewPin{}
	m.content.Clear()
	m.imageRecoveries = nil
	m.imageDeliveryWarningAttempt = ""
	m.jumpTarget = occurrenceKey{}
	m.jumpAt = time.Time{}
	m.jumpFlashLeft = 0
	m.jumpFlashEpoch++
	m.convState = output.ConversationStateEvent{}
	m.convStateSeen = false
	m.convLabelShown = false
	m.clearStrandedResults()
	m.roster = subAgentRoster{}
	// Roster observation is the only other sidebar refresh trigger, so the
	// reset refreshes it here: an open report overlay would otherwise keep
	// rows for agents the cleared conversation no longer has.
	m.refreshContextAgentsIfOpen()
	m.selection = m.selection.clear()
	m.clearDragState()
	m.activity = m.activity.clear()
	m.status.approvalActive = false
	m.status.streaming = false
	m.approval = approvalState{}
	m.interruptPending = false
	m.sidebar.promptUsed = 0
	m.sidebar.budgetUsed = 0
	m.status.promptUsed = 0
	m.status.contextMeasured = false
	m.sidebar.perfDurationMs = 0
	m.sidebar.perfTTFTMs = 0
	m.sidebar.perfOutputTPS = 0
	m.sidebar.currentTurn = 0
	m.sidebar.maxTurns = 0
	for name := range m.enabledSkills {
		m.enabledSkills[name] = false
	}
	if m.sidebar.contextBudget > 0 {
		m.status.context = fmt.Sprintf("ctx 0/%d", m.sidebar.contextBudget)
	} else {
		m.status.context = ""
	}
	m.setCompaction(compactionState{})
	m.syncSidebar()
}
