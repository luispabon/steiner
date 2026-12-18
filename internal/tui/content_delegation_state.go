package tui

import (
	"fmt"
	"strings"

	"github.com/luispabon/steiner/internal/delegation"
	"github.com/luispabon/steiner/internal/evt"
)

const (
	delegationOperationPreviewMaxRunes = 60
)

func (dd *delegationDisplayState) appendOrMergeThinkingEntry(text string, source evt.ChunkSource) *delegationTranscriptEntry {
	if last := dd.lastEntry(); last != nil &&
		last.kind == delegationTranscriptEntryThinking &&
		last.source == source {
		last.body += text
		return last
	}
	idx := dd.appendTranscriptEntry(delegationTranscriptEntry{
		kind:   delegationTranscriptEntryThinking,
		body:   text,
		source: source,
	})
	return &dd.entries[idx]
}

func (dd *delegationDisplayState) appendOrMergeAssistantEntry(content string) *delegationTranscriptEntry {
	if last := dd.lastEntry(); last != nil && last.kind == delegationTranscriptEntryAssistant {
		last.body += content
		return last
	}
	idx := dd.appendTranscriptEntry(delegationTranscriptEntry{
		kind: delegationTranscriptEntryAssistant,
		body: content,
	})
	return &dd.entries[idx]
}

func (dd *delegationDisplayState) appendTranscriptEntry(entry delegationTranscriptEntry) int {
	dd.entries = append(dd.entries, entry)
	dd.trimTranscriptEntries()
	return len(dd.entries) - 1
}

func (dd *delegationDisplayState) trimTranscriptEntries() {
	if len(dd.entries) <= delegationTranscriptLimit {
		return
	}
	drop := len(dd.entries) - delegationTranscriptLimit
	dd.entries = append([]delegationTranscriptEntry(nil), dd.entries[drop:]...)
	if len(dd.childToolEntries) == 0 {
		return
	}
	for callID, idx := range dd.childToolEntries {
		idx -= drop
		if idx < 0 || idx >= len(dd.entries) {
			delete(dd.childToolEntries, callID)
			continue
		}
		dd.childToolEntries[callID] = idx
	}
}

func (dd *delegationDisplayState) ensureChildToolEntries() {
	if dd.childToolEntries == nil {
		dd.childToolEntries = make(map[string]int)
	}
}

func (dd *delegationDisplayState) lastEntry() *delegationTranscriptEntry {
	if len(dd.entries) == 0 {
		return nil
	}
	return &dd.entries[len(dd.entries)-1]
}

func (dd *delegationDisplayState) findChildToolEntry(callID string) (int, bool) {
	if callID == "" {
		return 0, false
	}
	if len(dd.childToolEntries) == 0 {
		return 0, false
	}
	idx, ok := dd.childToolEntries[callID]
	if !ok || idx < 0 || idx >= len(dd.entries) {
		return 0, false
	}
	entry := dd.entries[idx]
	if entry.kind != delegationTranscriptEntryTool || entry.callID != callID {
		return 0, false
	}
	return idx, true
}

func formatElapsed(startNano, endNano int64) string {
	ns := endNano - startNano
	if ns < 0 {
		ns = 0
	}
	ms := ns / 1_000_000
	if ms < 1000 {
		return fmt.Sprintf("%dms", ms)
	}
	s := ms / 1000
	if s < 60 {
		return fmt.Sprintf("%ds", s)
	}
	return fmt.Sprintf("%dm%ds", s/60, s%60)
}

func formatCountdown(deadlineNano, nowNano int64) string {
	remaining := deadlineNano - nowNano
	if remaining < 0 {
		remaining = 0
	}
	return fmt.Sprintf("%.1fs", float64(remaining)/1e9)
}

func previewDelegationOperation(tool, args string) string {
	head := strings.TrimSpace(tool)
	tail := normalizeDelegationText(args)
	switch {
	case head == "" && tail == "":
		return ""
	case tail == "":
		return previewDelegationText(head)
	case head == "":
		return previewDelegationText(tail)
	default:
		return previewDelegationText(head + ": " + tail)
	}
}

func previewDelegationText(text string) string {
	normalized := normalizedDisplayText(text)
	runes := []rune(normalized)
	if len(runes) <= delegationOperationPreviewMaxRunes {
		return normalized
	}
	return string(runes[:delegationOperationPreviewMaxRunes-3]) + "..."
}

func normalizeDelegationText(text string) string {
	return strings.Join(strings.Fields(strings.TrimSpace(text)), " ")
}

// extractFollowUpAgentID extracts the agent_id from follow_up tool arguments.
func extractFollowUpAgentID(args map[string]any) string {
	if args == nil {
		return ""
	}
	agentID, ok := args["agent_id"].(string)
	if !ok {
		return ""
	}
	return strings.TrimSpace(agentID)
}

// applyStructuredBrief applies a structured brief to a delegationDisplayState,
// populating its prompt and brief fields.
func (dd *delegationDisplayState) applyStructuredBrief(b delegation.StructuredDelegateBrief) {
	dd.promptText = b.Objective
	dd.briefObjective = b.Objective
	dd.briefContext = b.Context
	dd.briefDeliverable = b.Deliverable
	dd.briefConstraints = b.Constraints
	dd.briefSuccessCriteria = b.SuccessCriteria
	dd.briefChecks = b.Checks
	dd.briefContextFrom = b.ContextFrom
	dd.briefWorktreeFrom = b.WorktreeFrom
}

// clearBrief zeroes every structured brief field on the card so a reused
// display state cannot render brief sections or label the prompt Objective.
func (dd *delegationDisplayState) clearBrief() {
	dd.briefObjective = ""
	dd.briefContext = ""
	dd.briefDeliverable = ""
	dd.briefConstraints = nil
	dd.briefSuccessCriteria = nil
	dd.briefChecks = nil
	dd.briefContextFrom = nil
	dd.briefWorktreeFrom = ""
}

// applyFollowUpDisplay applies a follow_up call's display fields, clearing any
// structured brief state a reused card may hold so the expanded prompt can
// never render brief sections or label the message Objective.
func (dd *delegationDisplayState) applyFollowUpDisplay(display delegation.FollowUpDisplay, agentID string) {
	dd.isFollowUp = true
	dd.followUpAgentID = agentID
	dd.followUpFrom = display.ContextFrom
	dd.promptText = display.Message
	dd.clearBrief()
}

// promptPreviewText returns previewDelegationText(dd.promptText), cached by the
// prompt it was computed from so expanded cards do not re-sanitize the prompt on
// every frame. The zero value is consistent: an empty prompt previews to "", so
// no separate valid flag is needed.
func (dd *delegationDisplayState) promptPreviewText() string {
	if dd.promptPreviewSrc != dd.promptText {
		dd.promptPreview = previewDelegationText(dd.promptText)
		dd.promptPreviewSrc = dd.promptText
	}
	return dd.promptPreview
}
