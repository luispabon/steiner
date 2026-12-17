package tui

import (
	"errors"
	"fmt"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/luispabon/steiner/internal/provider"
	"github.com/luispabon/steiner/internal/tui/prefs"
)

type syncDebounceFiredMsg struct{ seq int }

type modelReasoningResolvedMsg struct {
	capabilities map[string]provider.ReasoningCapabilities
	efforts      map[string]string
}

type updateCheckResultMsg struct {
	latestVersion string
	available     bool
}

type modelEntriesUpdatedMsg struct {
	entries []ModelEntry
	ok      bool
}

type controllerHandleFailedMsg struct{ err error }

// sessionLoadedMsg reports the model alias a loaded session restored, so the
// TUI can sync its model state without waiting for another event.
type sessionLoadedMsg struct{ alias string }

// sessionTickInterval is the cadence of the session timer display.
const sessionTickInterval = time.Second

func sessionTickCmd(gen int) tea.Cmd {
	return tea.Tick(sessionTickInterval, func(time.Time) tea.Msg {
		return sessionTickMsg{gen: gen}
	})
}

func syncDebounceCmd(seq int) tea.Cmd {
	return tea.Tick(50*time.Millisecond, func(_ time.Time) tea.Msg {
		return syncDebounceFiredMsg{seq: seq}
	})
}

// Update implements tea.Model.
func (m *Model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	if m.frame == nil {
		return m.update(msg)
	}
	start := time.Now()
	model, cmd := m.update(msg)
	m.frame.recordUpdate(msg, time.Since(start), m.snapshotFrame())
	return model, cmd
}

func (m *Model) update(msg tea.Msg) (tea.Model, tea.Cmd) {
	model, cmd := m.updateDispatch(msg)
	var cmds []tea.Cmd
	if cmd != nil {
		cmds = append(cmds, cmd)
	}
	if blinkCmd := model.(*Model).ensureComposerBlinking(); blinkCmd != nil {
		cmds = append(cmds, blinkCmd)
	}
	model.(*Model).reconcileRosterHover()
	if len(cmds) == 0 {
		return model, nil
	}
	return model, tea.Batch(cmds...)
}

// updateDispatch is the message dispatch logic for Update.
//
//nolint:gocyclo // message dispatch intentionally stays explicit
func (m *Model) updateDispatch(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case toggleThinkingMsg:
		return m.handleToggleThinkingMsg(msg)
	case setAccentMsg:
		return m.handleSetAccentMsg(msg)
	case tea.WindowSizeMsg:
		return m.handleWindowSizeMsg(msg)
	case worktreeCountMsg:
		return m.handleWorktreeCountMsg(msg)
	case runtimeEventMsg:
		return m.handleRuntimeEventMsg(msg)
	case bridgeClosedMsg:
		return m.handleBridgeClosedMsg(msg)
	case workflowHandoffSettledMsg:
		return m.handleWorkflowHandoffSettled(msg)
	case modelEntriesUpdatedMsg:
		return m.handleModelEntriesUpdatedMsg(msg)
	case clipboardFailedMsg:
		return m.handleClipboardFailedMsg(msg)
	case controllerHandleFailedMsg:
		return m.handleControllerHandleFailedMsg(msg)
	case sessionLoadedMsg:
		return m.handleSessionLoadedMsg(msg)
	case modelReasoningResolvedMsg:
		return m.handleModelReasoningResolvedMsg(msg)
	case quotaUpdateMsg:
		return m.handleQuotaUpdateMsg()
	case usageViewsLoadedMsg:
		return m.handleUsageViewsLoadedMsg(msg)
	case updateCheckResultMsg:
		return m.handleUpdateCheckResultMsg(msg)
	case releaseNotesResultMsg:
		return m.handleReleaseNotesResultMsg(msg)
	case clipboardImageMsg:
		return m.handleClipboardImageMsg(msg)
	case phaseTransitionFailedMsg:
		return m.handlePhaseTransitionFailedMsg(msg)
	case sidebarHoverMsg:
		return m.handleSidebarHoverMsg(msg)
	case mouseClickMsg, mouseMotionMsg, mouseReleaseMsg, mouseWheelMsg, dragAutoScrollTickMsg:
		return m.handleMouseEventMsg(msg)
	case fileSearchResultMsg:
		return m.handleFileSearchResultMsg(msg)
	case fileIndexUpdatedMsg:
		return m.handleFileIndexUpdatedMsg(msg)
	case tea.KeyPressMsg:
		return m.handleKeyMsg(msg)
	case tea.PasteMsg:
		return m.handlePasteMsg(msg)
	}
	return m.dispatchRefreshMsg(msg)
}

// dispatchRefreshMsg is the second routing stage of updateDispatch: it handles
// timer and refresh messages and falls back to the composer for any message no
// stage claimed.
func (m *Model) dispatchRefreshMsg(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tickMsg:
		return m.handleTickMsg(msg)
	case sessionTickMsg:
		return m.handleSessionTickMsg(msg)
	case composerBlinkMsg:
		return m.handleComposerBlinkMsg(msg)
	case gitRefreshDoneMsg:
		return m.handleGitRefreshDoneMsg()
	case quotaRefreshDoneMsg:
		return m.handleQuotaRefreshDoneMsg()
	case syncDebounceFiredMsg:
		return m.handleSyncDebounceFiredMsg(msg)
	case resizeReflowFiredMsg:
		return m.handleResizeReflowFiredMsg(msg)
	case jumpFlashTickMsg:
		return m.handleJumpFlashTick(msg)
	}

	var cmd tea.Cmd
	m.input, cmd = m.input.Update(msg)
	return m, cmd
}

// handlePasteMsg routes a paste to the open overlay that owns a pickerQuery,
// then to the open file picker, then to the composer.
func (m *Model) handlePasteMsg(msg tea.PasteMsg) (tea.Model, tea.Cmd) {
	if cmd, ok := m.pasteToPickerQuery(msg); ok {
		return m, cmd
	}
	if m.filePicker.IsOpen() {
		return m, m.applyFilePickerEdit(msg)
	}
	var cmd tea.Cmd
	m.input, cmd = m.input.Update(msg)
	m.relayoutInput()
	return m, cmd
}

// pasteToPickerQuery sends a paste to the open overlay that owns a pickerQuery.
// The file picker and slash overlay mirror the composer text, so their pastes
// stay in the composer.
//
//nolint:gocyclo // one explicit branch per picker keeps the precedence obvious
func (m *Model) pasteToPickerQuery(msg tea.PasteMsg) (tea.Cmd, bool) {
	var cmd tea.Cmd
	switch {
	case m.modelPicker.IsOpen():
		m.modelPicker, cmd = m.modelPicker.Update(msg)
	case m.sessionPicker.IsOpen():
		m.sessionPicker, cmd = m.sessionPicker.Update(msg)
	case m.subAgentPicker.IsOpen():
		m.subAgentPicker, cmd = m.subAgentPicker.Update(msg)
	case m.oneshotResumePicker.IsOpen():
		m.oneshotResumePicker, cmd = m.oneshotResumePicker.Update(msg)
	case m.planPicker.IsOpen():
		m.planPicker, cmd = m.planPicker.Update(msg)
	case m.accentPicker.IsOpen():
		m.accentPicker, cmd = m.accentPicker.Update(msg)
	case m.reasoningPicker.IsOpen():
		m.reasoningPicker, cmd = m.reasoningPicker.Update(msg)
	case m.profilePicker.IsOpen():
		contentWidth := m.contentWidth()
		if !m.profilePicker.layout(contentWidth, m.height, m.overlayAnchorOffset(contentWidth)).valid {
			// The picker is not drawn; consume the paste so it cannot filter
			// entries the user cannot see and does not reach the composer.
			return nil, true
		}
		m.profilePicker, cmd = m.profilePicker.Update(msg)
	default:
		return nil, false
	}
	return cmd, true
}

func (m *Model) handleGitRefreshDoneMsg() (tea.Model, tea.Cmd) {
	m.syncSidebar()
	return m, nil
}

func (m *Model) handleClipboardFailedMsg(msg clipboardFailedMsg) (tea.Model, tea.Cmd) {
	m.appendError(msg.err)
	m.syncViewport()
	return m, nil
}

func (m *Model) handleControllerHandleFailedMsg(msg controllerHandleFailedMsg) (tea.Model, tea.Cmd) {
	m.appendError(msg.err)
	m.syncViewport()
	return m, nil
}

// handleSessionLoadedMsg syncs the model state to the alias a loaded session
// restored. The model budget and reasoning label come from the same maps the
// model picker uses.
func (m *Model) handleSessionLoadedMsg(msg sessionLoadedMsg) (tea.Model, tea.Cmd) {
	if alias := strings.TrimSpace(msg.alias); alias != "" {
		m.ordinaryModelAlias = alias
		m.applyModelSelection(alias, m.modelBaseURLs[alias])
	}
	m.syncViewport()
	return m, nil
}

func (m *Model) handlePhaseTransitionFailedMsg(msg phaseTransitionFailedMsg) (tea.Model, tea.Cmd) {
	m.content.AppendLine(fmt.Sprintf("status: phase transition failed: %v", msg.err))
	return m, nil
}

func (m *Model) handleSidebarHoverMsg(msg sidebarHoverMsg) (tea.Model, tea.Cmd) {
	m.sidebar.rosterHover = msg.agentID
	return m, nil
}

func (m *Model) handleModelEntriesUpdatedMsg(msg modelEntriesUpdatedMsg) (tea.Model, tea.Cmd) {
	if !msg.ok {
		m.modelEntriesUpdates = nil
		return m, nil
	}
	m.modelEntries = cloneModelEntries(msg.entries)
	if m.modelPicker.IsOpen() {
		m.modelPicker = m.modelPicker.ReplaceEntries(m.modelEntries)
	}
	if m.modelEntriesUpdates == nil {
		return m, nil
	}
	return m, waitForModelEntries(m.modelEntriesUpdates)
}

func (m *Model) handleSyncDebounceFiredMsg(msg syncDebounceFiredMsg) (tea.Model, tea.Cmd) {
	if msg.seq == m.syncDebounceSeq && m.contentDirty {
		m.syncViewport()
		m.contentDirty = false
	}
	return m, nil
}

func (m *Model) handleModelReasoningResolvedMsg(msg modelReasoningResolvedMsg) (tea.Model, tea.Cmd) {
	m.modelReasoningCapabilities = msg.capabilities
	m.modelReasoningEfforts = msg.efforts
	m.reasoningBatchResolved = true
	m.reasoningLabels = newReasoningLabels(m.modelReasoningEfforts, m.modelReasoningCapabilities)
	m.status.reasoning = m.reasoningLabels[m.currentModelAlias]
	m.sidebar.reasoning = m.reasoningLabels[m.currentModelAlias]
	m.syncSidebar()
	return m, nil
}

func (m *Model) handleUpdateCheckResultMsg(msg updateCheckResultMsg) (tea.Model, tea.Cmd) {
	if msg.available {
		m.sidebar.updateAvailable = msg.available
		m.sidebar.latestVersion = msg.latestVersion
		m.syncSidebar()
	}
	return m, nil
}

// sessionBusy reports whether a run, tool call, delegation, compaction or
// oneshot is in flight, so session-mutating actions must be refused.
func (m *Model) sessionBusy() bool {
	return m.pendingWorkflowHandoffLaunch != nil || m.asyncConversationBusy() || m.content.HasActiveDelegations() || m.hostWorkBusy()
}

// hostWorkBusy reports the busy signals owned outside the conversation
// driver's state.
func (m *Model) hostWorkBusy() bool {
	return m.content.HasActiveToolCalls() || m.activity.busy() || m.compaction.Active() || m.oneshotRunning
}

// refuseWhileBusy appends the busy notice for the named action and resets the
// composer.
func (m *Model) refuseWhileBusy(action string) {
	m.content.AppendLine("status: cannot " + action + " while a run is in progress")
	m.input.Reset()
	m.relayoutInput()
	m.syncViewport()
}

func (m *Model) handleToggleThinkingMsg(_ toggleThinkingMsg) (tea.Model, tea.Cmd) {
	m.showThinking = !m.showThinking
	m.content.showThinking = m.showThinking
	if err := prefs.SetShowThinking(m.showThinking); err != nil {
		m.content.AppendNotice(noticeWarn, fmt.Sprintf("prefs save failed: %v", err), "")
	}
	for i := range m.content.segments {
		if m.content.segments[i].kind == segmentThinkingBlock {
			m.content.segments[i].renderDirty = true
		}
	}
	m.content.gen++
	m.syncViewport()
	return m, nil
}

func (m *Model) handleSessionTickMsg(msg sessionTickMsg) (tea.Model, tea.Cmd) {
	if msg.gen != m.sessionTickGen {
		// A timer chain armed for a replaced session; let it expire.
		return m, nil
	}
	// Refresh the cache estimate before the sidebar sync so an idle session
	// flips to expired without waiting for another model call.
	m.syncPromptCacheAt(time.Now())
	m.syncSidebar()
	if m.sessionStartedAt == nil {
		return m, nil
	}
	return m, sessionTickCmd(msg.gen)
}

func (m *Model) handleComposerBlinkMsg(_ composerBlinkMsg) (tea.Model, tea.Cmd) {
	if !m.input.Focused() {
		m.composerBlinking = false
		return m, nil
	}
	m.composerBlinkOn = !m.composerBlinkOn
	return m, composerBlinkCmd()
}

func (m *Model) handleRuntimeEventMsg(msg runtimeEventMsg) (tea.Model, tea.Cmd) {
	eventCmd := m.applyEvent(msg.Event)
	var cmds []tea.Cmd
	if eventCmd != nil {
		cmds = append(cmds, eventCmd)
	}
	if tickCmd := m.ensureTicking(); tickCmd != nil {
		cmds = append(cmds, tickCmd)
	}
	if m.external != nil {
		cmds = append(cmds, waitForExternalMsg(m.external))
	}
	return m, tea.Batch(cmds...)
}

func (m *Model) handleBridgeClosedMsg(_ bridgeClosedMsg) (tea.Model, tea.Cmd) {
	m.cancelWorkflowHandoffSettlement()
	m.closeFileIndex()
	return m, nil
}

func (m *Model) handleClipboardImageMsg(msg clipboardImageMsg) (tea.Model, tea.Cmd) {
	if msg.err != nil {
		if !errors.Is(msg.err, ErrClipboardNoImage) {
			m.appendError(msg.err)
			m.syncViewport()
		}
		return m, nil
	}
	label := m.markerLabel(&msg.block)
	m.imageMarkers = append(m.imageMarkers, imageMarker{label: label, image: msg.block})
	m.input.InsertString(label)
	m.syncInputChrome()
	return m, nil
}

// appendError renders err as an error notice in the content view and records
// the full, untrimmed message in the dev log. A leading "status: " prefix is
// dropped from the notice because the notice glyph already marks the line.
func (m *Model) appendError(err error) {
	m.recordDevLog(devLogParams{Severity: devLogError, Source: "tui", Message: err.Error()})
	m.content.AppendNotice(noticeError, strings.TrimPrefix(err.Error(), "status: "), "")
}
