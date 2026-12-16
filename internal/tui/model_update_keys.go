package tui

import (
	"context"
	"errors"
	"fmt"

	"slices"
	"strings"
	"time"

	"github.com/luispabon/steiner/internal/agent"

	"charm.land/bubbles/v2/key"
	tea "charm.land/bubbletea/v2"

	"github.com/luispabon/steiner/internal/interactive"
)

func (m *Model) handleKeyMsg(msg tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	if shouldIgnoreLeakedMouseRunes(msg, m.recentMouseInput()) {
		return m, nil
	}
	if handled, next, cmd := m.handleOverlayKeyMsg(msg); handled {
		return next, cmd
	}
	if m.approval.active {
		return m.handleApprovalKey(msg)
	}

	m = m.resetCompletionState(msg)
	activeConversation := m.hasActiveConversation()
	if handled, next := m.handleConversationKeyMsg(msg, activeConversation); handled {
		return next, nil
	}
	if handled, next, cmd := m.handleNavigationKeyMsg(msg); handled {
		return next, cmd
	}
	return m.handleComposerKeyMsg(msg)
}

// recentMouseInput reports wheel or pointer motion within the window in which
// a split mouse escape sequence can leak into the composer as key runes.
func (m *Model) recentMouseInput() bool {
	recent := func(at time.Time) bool { return !at.IsZero() && time.Since(at) <= 200*time.Millisecond }
	return recent(m.lastWheelMouseAt) || recent(m.lastMouseMotionAt)
}

func (m *Model) handleOverlayKeyMsg(msg tea.KeyPressMsg) (bool, tea.Model, tea.Cmd) {
	for _, handler := range overlayKeyHandlers {
		if !handler.matches(m) {
			continue
		}
		cmd := handler.handle(m, msg)
		return true, m, cmd
	}
	return false, m, nil
}

func (m *Model) resetCompletionState(msg tea.KeyPressMsg) *Model {
	if msg.Code == tea.KeyTab {
		return m
	}
	m.completionCandidates = nil
	m.completionIdx = 0
	return m
}

func (m *Model) hasActiveConversation() bool {
	return m.content.streamingPhase != "" || m.status.mode == "running" || m.status.mode == "approval"
}

// isCtrl reports whether the key press is Ctrl+letter. Extra modifiers do not
// match, so ctrl+shift+c (a copy key in many terminals) never quits; lock
// states are ignored.
func isCtrl(msg tea.KeyPressMsg, letter rune) bool {
	return msg.Mod&^(tea.ModCapsLock|tea.ModNumLock|tea.ModScrollLock) == tea.ModCtrl && msg.Code == letter
}

// isAlt reports whether the key press is Alt+rune. Extra modifiers such as
// shift do not match, so alt+< and alt+> stay free; lock states are ignored.
func isAlt(msg tea.KeyPressMsg, r rune) bool {
	return msg.Mod&^(tea.ModCapsLock|tea.ModNumLock|tea.ModScrollLock) == tea.ModAlt && msg.Code == r
}

func (m *Model) handleConversationKeyMsg(msg tea.KeyPressMsg, activeConversation bool) (bool, tea.Model) {
	if msg.Code == tea.KeyEsc && m.helpVisible {
		m.helpVisible = false
		return true, m
	}
	if activeConversation && (msg.Code == tea.KeyEsc || isCtrl(msg, 'c') || isCtrl(msg, 'd')) {
		if m.content.HasActiveDelegations() {
			return true, m.openDelegateCancelModal()
		}
		return true, m.executeInterruptAction()
	}
	// During an active run, Enter queues a steer message instead of submitting normally.
	if activeConversation && msg.Code == tea.KeyEnter && !m.approval.active && !key.Matches(msg, m.input.KeyMap.InsertNewline) {
		return true, m.executeSteerAction()
	}
	return false, m
}

//nolint:gocyclo // navigation shortcuts intentionally stay explicit
func (m *Model) handleNavigationKeyMsg(msg tea.KeyPressMsg) (bool, tea.Model, tea.Cmd) {
	// Handle Ctrl-key shortcuts before the switch (msg.Code alone can't match ctrl keys).
	switch {
	case isCtrl(msg, 'c') || isCtrl(msg, 'd'):
		if m.exitFlowPhase == exitFlowPhaseCounting && m.exitCountCancel != nil {
			// Second Ctrl-C/D while counting worktrees: abort the count and quit.
			m.exitCountCancel()
			m.exitCountCancel = nil
			m.exitFlowPhase = exitFlowPhaseNone
			return true, m, tea.Quit
		}
		if m.controller == nil && m.worktreePlan == nil {
			return true, m, tea.Quit
		}
		if m.controller == nil {
			_, cmd := m.beginExitFlow()
			return true, m, cmd
		}
		if m.content.HasActiveDelegations() {
			return true, m.openDelegateCancelModal(), nil
		}
		if m.exitFlowPhase != exitFlowPhaseNone {
			return true, m, nil
		}
		return true, m.openExitModal(), nil
	case msg.Code == tea.KeyF1 && msg.Mod&tea.ModCtrl != 0:
		m.helpVisible = !m.helpVisible
		return true, m, nil
	case isCtrl(msg, 'b'):
		m.sidebar.Toggle()
		m.layout()
		return true, m, nil
	case isCtrl(msg, 't'):
		m.openContextOverlayImmediate()
		return true, m, nil
	case isCtrl(msg, 'o'):
		return true, m, m.openUsageOverlay()
	case isCtrl(msg, 'x'):
		m.content.ToggleLastDelegationOutput()
		m.syncViewport()
		return true, m, nil
	case isCtrl(msg, 'v'):
		next, cmd := m.handlePasteKey()
		return true, next, cmd
	case isCtrl(msg, 'g'):
		return true, m.executeTakeBackSteersAction(), nil
	case isAlt(msg, 'm'):
		m.openModelPickerFromKeybind()
		return true, m, nil
	case isAlt(msg, 'p'):
		m.openProfilePickerFromKeybind()
		return true, m, nil
	case isAlt(msg, 'e'):
		m.openDevLogOverlay()
		return true, m, nil
	case isAlt(msg, 'r'):
		if m.helpVisible {
			return false, m, nil
		}
		// Yield setAccentMsg directly instead of executeSetAccentAction, which
		// resets the composer; the draft and cursor must survive the shortcut.
		return true, m, func() tea.Msg { return setAccentMsg{preset: "random"} }
	}
	if handled, cmd := m.handleSubAgentNavKey(msg); handled {
		return true, m, cmd
	}
	switch msg.Code {
	case tea.KeyTab:
		if msg.Mod&tea.ModShift != 0 {
			next := m.executeToggleModeAction()
			return true, next, nil
		}
		next, cmd := m.handleTabKey(msg)
		return true, next, cmd
	case tea.KeyUp:
		next, cmd := m.handleKeyUp(msg)
		return true, next, cmd
	case tea.KeyDown:
		next, cmd := m.handleKeyDown(msg)
		return true, next, cmd
	case tea.KeyPgUp:
		m.scrollUp(max(1, m.viewport.Height()))
		return true, m, nil
	case tea.KeyPgDown:
		m.scrollDown(max(1, m.viewport.Height()))
		return true, m, nil
	case tea.KeyEsc:
		if m.content.HasActiveDelegations() {
			return true, m.openDelegateCancelModal(), nil
		}
		return m.handleSelectionEscKey()
	default:
		return false, m, nil
	}
}

// handlePasteKey handles Ctrl-V: blocks the paste with an inline notice when
// the current model can't view images and images cannot be routed to a vision
// sub-agent, otherwise proceeds with the normal clipboard paste.
func imageAdmissionDisposition(paste bool) string {
	if paste {
		return "paste ignored"
	}
	return "message not sent; image attachments remain in the draft"
}

func (m *Model) admissionModelAlias() string {
	if !m.oneshotRunning {
		if m.rootTurnActive && strings.TrimSpace(m.ordinaryModelAlias) != "" {
			return m.ordinaryModelAlias
		}
		if reader, ok := m.controller.(currentModelAliasProvider); ok {
			if alias := strings.TrimSpace(reader.CurrentModelAlias()); alias != "" {
				return alias
			}
		}
		if alias := strings.TrimSpace(m.ordinaryModelAlias); alias != "" {
			return alias
		}
	}
	return m.primaryModel
}

func (m *Model) handlePasteKey() (tea.Model, tea.Cmd) {
	if m.blockImageSubmission(nil, true) {
		return m, nil
	}
	return m, pasteImageCmd(m.imageStore)
}

func (m *Model) blockImageSubmission(images []agent.ImageBlock, paste bool) bool {
	if (!paste && len(images) == 0) || m.visionCapabilities == nil ||
		m.visionCapabilities.Get(m.admissionModelAlias()) != agent.VisionIncapable ||
		m.visionCapabilities.SubAgentConfigured() {
		return false
	}
	var notice string
	alias := m.admissionModelAlias()
	if m.subAgentsEnabled {
		notice = fmt.Sprintf("  %s can't view images and the vision sub-agent's model can't accept them; %s. Set sub_agents.vision to a vision-capable model.", alias, imageAdmissionDisposition(paste))
	} else {
		notice = fmt.Sprintf("  %s can't view images and no vision sub-agent is available; %s. Enable sub-agent delegation to analyse images with the \"vision\" agent type.", alias, imageAdmissionDisposition(paste))
	}
	m.content.AppendLine(notice)
	m.syncViewport()
	return true
}

// handleSelectionEscKey clears an active selection when Esc is pressed.
// Returns false (not consumed) when no selection exists so Esc can fall through.
func (m *Model) handleSelectionEscKey() (bool, tea.Model, tea.Cmd) {
	if m.selection.hasSelection() {
		m.clearSelectionAndDrag()
		return true, m, nil
	}
	return false, m, nil
}

func (m *Model) openContextOverlayImmediate() {
	if m.controller == nil {
		return
	}
	m.contextOverlay = openContextReportOverlay(
		contextAgentsFromRoster(m.roster.snapshot()),
		m.width, m.height, m.styles, m.content.glamourStyleSheet,
	)
	m.requestContextReport(m.contextOverlay.selectedAgentID())
}

func (m *Model) handleComposerKeyMsg(msg tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	// Any key that isn't Up/Down history navigation (those route through
	// handleNavigationKeyMsg, never here) ends a history browse: the recalled
	// entry becomes the user's own draft, and Up/Down resume plain row-based
	// cursor movement on it.
	m.fileHistoryIdx = -1

	if msg.Code == tea.KeyEnter && (!m.approval.active && !key.Matches(msg, m.input.KeyMap.InsertNewline)) {
		return m.handleEnter()
	}

	if len(m.imageMarkers) > 0 {
		if result, handled := m.tryDeleteMarker(msg); handled {
			return result, nil
		}
	}

	if msg.Text != "" {
		for _, r := range msg.Text {
			if r == '/' && strings.TrimSpace(m.input.Value()) == "" {
				items := m.buildSlashOverlayItems()
				m.slashOverlay = m.slashOverlay.Open(items)
				m.slashOverlay.width = m.width
				m.slashOverlay.height = m.height
				var cmd tea.Cmd
				m.input, cmd = m.input.Update(msg)
				m.syncSlashOverlayWithComposer()
				return m, cmd
			}
			if r != '@' {
				continue
			}
			root := m.sidebar.workingDir
			if root == "" {
				root = "."
			}
			waitCmd := m.openFilePicker(root)
			var cmd tea.Cmd
			m.input, cmd = m.input.Update(msg)
			return m, tea.Batch(cmd, waitCmd, m.syncFilePickerWithComposer())
		}
	}

	cmd := m.updateComposerInput(msg)

	if len(m.imageMarkers) > 0 {
		m = m.applyMarkerPostEdit(msg)
	}

	var reopenCmd tea.Cmd
	m, reopenCmd = m.maybeReopenPickers()
	m.relayoutInput()
	return m, tea.Batch(cmd, reopenCmd)
}

func (m *Model) tryDeleteMarker(msg tea.KeyPressMsg) (*Model, bool) {
	value := m.input.Value()
	runeOff := cursorRuneOffset(value, m.input.Line(), m.cursorCol())

	if msg.Code == tea.KeyBackspace {
		if idx, _, atEnd, _ := markerAtCursor(value, runeOff, m.imageMarkers); atEnd && idx >= 0 {
			removedLen := len([]rune(m.imageMarkers[idx].label))
			value = removeMarkerFromValue(value, m.imageMarkers[idx])
			m.removeMarkerImage(idx)
			m.restoreCursorFromRuneOffset(value, runeOff-removedLen)
			m.relayoutInput()
			return m, true
		}
	}

	if msg.Code == tea.KeyDelete {
		if idx, atStart, _, _ := markerAtCursor(value, runeOff, m.imageMarkers); atStart && idx >= 0 {
			value = removeMarkerFromValue(value, m.imageMarkers[idx])
			m.removeMarkerImage(idx)
			m.restoreCursorFromRuneOffset(value, runeOff)
			m.relayoutInput()
			return m, true
		}
	}

	return m, false
}

// removeMarkerImage forgets the marker's image and drops it from the pending
// list without relabelling the survivors.
func (m *Model) removeMarkerImage(idx int) {
	if idx < 0 || idx >= len(m.imageMarkers) {
		return
	}
	m.removeStoreImage(m.imageMarkers[idx])
	m.imageMarkers = slices.Delete(m.imageMarkers, idx, idx+1)
}

func (m *Model) applyMarkerPostEdit(msg tea.KeyPressMsg) *Model {
	direction := 0
	switch msg.Code {
	case tea.KeyLeft:
		direction = -1
	case tea.KeyRight:
		direction = 1
	}
	switch classifyWordEditKey(msg) {
	case wordEditMoveBack:
		direction = -1
	case wordEditMoveForward:
		direction = 1
	}
	if direction != 0 {
		value := m.input.Value()
		runeOff := cursorRuneOffset(value, m.input.Line(), m.cursorCol())
		newOff := snapCursorPastMarkers(value, runeOff, m.imageMarkers, direction)
		if newOff != runeOff {
			m.restoreCursorFromRuneOffset(value, newOff)
		}
	}

	if isEditKey(msg) {
		value := m.input.Value()
		newValue, newMarkers := reconcileMarkers(value, m.imageMarkers)
		m.removeVanishedMarkers(newMarkers)
		if newValue != value {
			runeOff := cursorRuneOffset(value, m.input.Line(), m.cursorCol())
			m.imageMarkers = newMarkers
			m.input.SetValue(newValue)
			maxOff := len([]rune(newValue))
			if runeOff > maxOff {
				runeOff = maxOff
			}
			m.restoreCursorFromRuneOffset(newValue, runeOff)
		} else {
			m.imageMarkers = newMarkers
		}
	}

	return m
}

func isEditKey(msg tea.KeyPressMsg) bool {
	switch msg.Code {
	case tea.KeyBackspace, tea.KeyDelete:
		return true
	}
	switch classifyWordEditKey(msg) {
	case wordEditDeleteBack, wordEditDeletePathBack, wordEditDeleteForward:
		return true
	}
	if isCtrl(msg, 'k') || isCtrl(msg, 'u') {
		return true
	}
	// Also check for printable characters (tea.KeyRunes equivalent)
	if msg.Text != "" {
		return true
	}
	return false
}

func (m *Model) maybeReopenPickers() (*Model, tea.Cmd) {
	fileCmd := m.reopenFilePicker()

	if !m.slashOverlay.IsOpen() && len(m.slashOverlay.allItems) > 0 {
		if _, start, _, ok := m.activeComposerToken('/'); ok && start == 0 {
			m.slashOverlay.OverlayShell = m.slashOverlay.openShell()
			m.slashOverlay.width = m.width
			m.slashOverlay.height = m.height
			m.syncSlashOverlayWithComposer()
		}
	}
	return m, fileCmd
}

func (m *Model) handleTabKey(msg tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	current := m.input.Value()
	if !strings.HasPrefix(current, "/") {
		var cmd tea.Cmd
		m.input, cmd = m.input.Update(msg)
		return m, cmd
	}
	candidates := m.completionCandidates
	if len(candidates) == 0 {
		candidates = buildCompletionCandidates(current, m.skillNames, m.oneshotRunning)
		if len(candidates) == 0 {
			return m, nil
		}
		m.completionCandidates = candidates
		m.completionIdx = 0
	} else {
		m.completionIdx = (m.completionIdx + 1) % len(candidates)
	}
	m.input.SetValue(candidates[m.completionIdx])
	m.input.CursorEnd()
	return m, nil
}

func (m *Model) handleKeyUp(msg tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	if m.fileHistoryIdx == -1 && !m.cursorOnTopInputRow() {
		var cmd tea.Cmd
		m.input, cmd = m.input.Update(msg)
		return m, cmd
	}
	if m.fileHistoryIdx >= 0 && m.fileHistoryIdx < len(m.fileHistory)-1 {
		m.fileHistoryIdx++
		m.input.SetValue(m.fileHistory[m.fileHistoryIdx])
		m.imageMarkers = nil
		return m, nil
	}
	if len(m.fileHistory) > 0 && m.fileHistoryIdx < 0 {
		m.historyDraft = m.input.Value()
		m.historyDraftMarkers = append([]imageMarker(nil), m.imageMarkers...)
		m.fileHistoryIdx = 0
		m.input.SetValue(m.fileHistory[0])
		m.imageMarkers = nil
		return m, nil
	}
	m.fileHistoryIdx = -1
	var cmd tea.Cmd
	m.input, cmd = m.input.Update(msg)
	return m, cmd
}

// cursorOnTopInputRow reports whether the caret sits on the first visual row of
// the composer. m.input.Line() counts logical lines split on "\n", so a wrapped
// draft reports Line() == 0 from every wrapped row; the textarea's RowOffset is
// the soft-wrapped row the caret occupies and the row Up moves through, so the
// history-recall gate keys off that.
func (m *Model) cursorOnTopInputRow() bool {
	return m.input.Line() == 0 && m.input.LineInfo().RowOffset == 0
}

func (m *Model) handleKeyDown(msg tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	if m.fileHistoryIdx > 0 {
		m.fileHistoryIdx--
		m.input.SetValue(m.fileHistory[m.fileHistoryIdx])
		m.imageMarkers = nil
		return m, nil
	}
	if m.fileHistoryIdx == 0 {
		m.input.SetValue(m.historyDraft)
		m.fileHistoryIdx = -1
		m.imageMarkers = m.historyDraftMarkers
		m.historyDraftMarkers = nil
		return m, nil
	}
	m.fileHistoryIdx = -1
	var cmd tea.Cmd
	m.input, cmd = m.input.Update(msg)
	return m, cmd
}

// steerController is the optional controller capability that admits a steer
// through the session. *interactive.Session implements it.
type steerController interface {
	Steer(ctx context.Context, in interactive.SteerInput) error
}

func (m *Model) executeSteerAction() tea.Model {
	text := strings.TrimSpace(m.input.Value())
	if text == "" {
		return m
	}
	images := imageBlocksForText(text, m.imageMarkers)
	if m.pendingVisionChangeDuringTurn && len(images) > 0 {
		m.content.AppendLine("  Image steer not sent because the model or vision route changed for the next turn; attachments remain in the draft.")
		m.syncViewport()
		return m
	}
	if m.blockImageSubmission(images, false) {
		return m
	}
	if controller, ok := m.controller.(steerController); ok {
		// A steer never retires a restored recovery record: taking it back with
		// ctrl+g must leave the record recoverable.
		if err := controller.Steer(context.Background(), interactive.SteerInput{Text: text, Images: images}); err != nil {
			m.appendError(err)
			var queued *interactive.SteerQueuedError
			if !errors.As(err, &queued) {
				// A refused steer never entered the queue, so keep the exact draft
				// and attachments instead of losing them.
				m.syncViewport()
				return m
			}
		}
	} else if m.steers != nil {
		// Controller-less models keep local queued-message presentation
		// without a session to admit the steer.
		m.steers.Add(agent.SteerMessage{Text: text, Images: images})
	}
	// A queued steer is submitted input, so a pending automatic release-notes
	// display is skipped for this start.
	m.releaseNotesSuppressed = true
	m.input.Reset()
	m.imageMarkers = nil
	m.syncInputChrome()
	m.syncViewport()
	m.relayoutInput()
	return m
}

func (m *Model) executeTakeBackSteersAction() tea.Model {
	if m.steers == nil {
		return m
	}
	drained := m.steers.Drain()
	if len(drained) == 0 {
		return m
	}
	draft := m.input.Value()
	all := drained
	if strings.TrimSpace(draft) != "" {
		all = append(all, agent.SteerMessage{Text: draft, Images: m.pendingImageBlocks()})
	}
	merged := agent.MergeSteers(all)

	owned := m.historyOwnedImageIDs()
	recoveries := m.imageRecoveryRecordIDsByImage()
	markers := make([]imageMarker, 0, len(merged.Images))
	for i := range merged.Images {
		imageID := merged.Images[i].ID
		label := m.markerLabel(&merged.Images[i])
		_, historyOwned := owned[imageID]
		// A taken-back steer, or the draft appended after it, keeps the record
		// it came from so submitting it again retires that record.
		markers = append(markers, imageMarker{label: label, image: merged.Images[i], historyOwned: historyOwned, recoveryID: recoveries[imageID]})
	}

	m.input.SetValue(merged.Content)
	m.imageMarkers = markers
	m.input.CursorEnd()

	m.syncInputChrome()
	m.relayoutInput()
	m.syncViewport()
	return m
}
