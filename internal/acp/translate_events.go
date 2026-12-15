package acp

import (
	"fmt"
	"sort"
	"strings"

	sdk "github.com/caelis-labs/acp-go-sdk"

	"github.com/luispabon/steiner/internal/output"
)

const (
	compactionToolTitle = "Compacting context"
	mcpStateFailed      = "failed"
	mcpStateUnavailable = "unavailable"
)

// eventTranslation converts steiner output events into ACP session updates. The
// zero value is ready to use. It is stateful and not safe for concurrent use;
// the ordered session sink calls translate from one goroutine.
type eventTranslation struct {
	budget             output.ContextBudgetEvent
	hasBudget          bool
	replaying          bool
	compactionSeq      int
	activeCompactionID sdk.CompactionId
	compactionActive   bool
}

// translate maps one output event to zero or more ACP session updates. Updates
// are returned in send order and never include client prompts echoed back from
// live input events.
func (t *eventTranslation) translate(ev output.Event, caps clientCapabilities) []sdk.SessionUpdate {
	if ev.Scope.AgentID != "" {
		return nil
	}
	if updates, handled := t.translateDiagnostic(ev, caps); handled {
		return updates
	}
	return t.translateTyped(ev, caps)
}

func (t *eventTranslation) translateDiagnostic(ev output.Event, caps clientCapabilities) ([]sdk.SessionUpdate, bool) {
	if compaction, ok := output.AsContextCompactionEvent(ev.Payload); ok {
		return t.translateCompaction(compaction, caps), true
	}
	if budget, ok := output.AsContextBudgetEvent(ev.Payload); ok {
		t.rememberBudget(budget)
		return nil, true
	}
	return nil, false
}

func (t *eventTranslation) translateTyped(ev output.Event, caps clientCapabilities) []sdk.SessionUpdate {
	switch ev.Type {
	case output.EventTypeReplayStarted:
		t.replaying = true
		return nil
	case output.EventTypeReplayFinished:
		t.replaying = false
		return nil
	case output.EventTypeAssistantChunk:
		return translateAssistantChunk(ev.Payload)
	case output.EventTypeThinkingChunk:
		return translateThinkingChunk(ev.Payload)
	case output.EventTypeAssistantMessage:
		return t.translateAssistantMessage(ev.Payload)
	case output.EventTypeUserInput:
		return t.translateUserInput(ev.Payload)
	case output.EventTypeModelCallFinished:
		return t.translateModelCallFinished(ev.Payload)
	case output.EventTypeMCPStatus:
		return translateMCPStatus(ev.Payload, caps)
	default:
		return nil
	}
}

func translateAssistantChunk(payload any) []sdk.SessionUpdate {
	chunk, ok := payload.(output.AssistantChunkEvent)
	if !ok || chunk.Content == "" {
		return nil
	}
	return []sdk.SessionUpdate{sdk.UpdateAgentMessageText(chunk.Content)}
}

func translateThinkingChunk(payload any) []sdk.SessionUpdate {
	chunk, ok := payload.(output.ThinkingChunkEvent)
	if !ok || chunk.Content == "" {
		return nil
	}
	return []sdk.SessionUpdate{sdk.UpdateAgentThoughtText(chunk.Content)}
}

func (t *eventTranslation) translateAssistantMessage(payload any) []sdk.SessionUpdate {
	// Live calls stream chunks first; replay emits only the completed message.
	message, ok := payload.(output.AssistantMessageEvent)
	if !ok || message.Content == "" || !t.replaying {
		return nil
	}
	return []sdk.SessionUpdate{sdk.UpdateAgentMessageText(message.Content)}
}

func (t *eventTranslation) translateModelCallFinished(payload any) []sdk.SessionUpdate {
	finished, ok := payload.(output.ModelCallFinishedEvent)
	if !ok {
		return nil
	}
	return t.usageUpdates(finished)
}

func translateMCPStatus(payload any, caps clientCapabilities) []sdk.SessionUpdate {
	status, ok := payload.(output.MCPStatusEvent)
	if !ok {
		return nil
	}
	return mcpFailureUpdates(status, caps)
}

func (t *eventTranslation) translateUserInput(payload any) []sdk.SessionUpdate {
	input, ok := payload.(output.UserInputEvent)
	if !ok {
		return nil
	}
	// Live user_input acknowledges a client prompt; echoing it as a user chunk
	// would duplicate the prompt the client already has in its transcript.
	if !t.replaying && input.Mode != "resume" {
		return nil
	}
	var updates []sdk.SessionUpdate
	if input.Content != "" {
		updates = append(updates, sdk.UpdateUserMessageText(input.Content))
	}
	for _, image := range input.Images {
		if image.Data == "" || image.MediaType == "" {
			continue
		}
		updates = append(updates, sdk.UpdateUserMessage(sdk.ImageBlock(image.Data, image.MediaType)))
	}
	return updates
}

func (t *eventTranslation) rememberBudget(budget output.ContextBudgetEvent) {
	if budget.ContextTokens <= 0 && budget.PromptTokens <= 0 && budget.ContextWindow <= 0 {
		return
	}
	t.budget = budget
	t.hasBudget = true
}

func (t *eventTranslation) usageUpdates(payload output.ModelCallFinishedEvent) []sdk.SessionUpdate {
	if !t.hasBudget || t.budget.ContextWindow <= 0 {
		return nil
	}
	used := t.budget.ContextTokens
	if used <= 0 {
		used = t.budget.PromptTokens
	}
	if used <= 0 {
		used = payload.PromptTokens
	}
	if used < 0 {
		used = 0
	}
	return []sdk.SessionUpdate{{
		UsageUpdate: &sdk.SessionUsageUpdate{
			SessionUpdate: "usage_update",
			Used:          uint64(used),
			Size:          uint64(t.budget.ContextWindow),
		},
	}}
}

func (t *eventTranslation) translateCompaction(payload output.ContextCompactionEvent, caps clientCapabilities) []sdk.SessionUpdate {
	status := compactionStatus(payload)
	if status == sdk.CompactionStatusInProgress {
		if t.compactionActive {
			return nil
		}
		id := t.nextCompactionID()
		t.compactionActive = true
		t.activeCompactionID = id
		if caps.compaction {
			return []sdk.SessionUpdate{compactionUpdate(id, status)}
		}
		return []sdk.SessionUpdate{syntheticCompactionStart(id)}
	}

	started := t.compactionActive
	id := t.activeCompactionID
	if !started {
		id = t.nextCompactionID()
	}
	t.compactionActive = false
	t.activeCompactionID = ""
	if caps.compaction {
		return standardCompactionFinish(id, status, payload)
	}
	return syntheticCompactionFinish(id, status, payload, started)
}

func (t *eventTranslation) nextCompactionID() sdk.CompactionId {
	t.compactionSeq++
	return sdk.CompactionId(fmt.Sprintf("compaction-%d", t.compactionSeq))
}

func compactionStatus(payload output.ContextCompactionEvent) sdk.CompactionStatus {
	switch strings.ToLower(strings.TrimSpace(payload.Severity)) {
	case "compacting":
		return sdk.CompactionStatusInProgress
	case "skipped":
		if strings.EqualFold(strings.TrimSpace(payload.CompactionResult), output.CompactionResultFailed) {
			return sdk.CompactionStatusFailed
		}
		return sdk.CompactionStatusCancelled
	default:
		return sdk.CompactionStatusCompleted
	}
}

func compactionUpdate(id sdk.CompactionId, status sdk.CompactionStatus) sdk.SessionUpdate {
	return sdk.SessionUpdate{CompactionUpdate: &sdk.SessionCompactionUpdate{
		CompactionId:  id,
		Status:        status,
		SessionUpdate: "compaction_update",
	}}
}

func standardCompactionFinish(id sdk.CompactionId, status sdk.CompactionStatus, payload output.ContextCompactionEvent) []sdk.SessionUpdate {
	var updates []sdk.SessionUpdate
	if status == sdk.CompactionStatusCompleted {
		if summary := compactionSummaryText(payload); summary != "" {
			updates = append(updates, sdk.SessionUpdate{
				CompactionSummaryChunk: &sdk.SessionUpdateCompactionSummaryChunk{
					CompactionId:  id,
					Content:       sdk.TextBlock(summary),
					SessionUpdate: "compaction_summary_chunk",
				},
			})
		}
	}
	return append(updates, compactionUpdate(id, status))
}

func compactionSummaryText(payload output.ContextCompactionEvent) string {
	if text := strings.TrimSpace(payload.SummaryText); text != "" {
		return text
	}
	return strings.TrimSpace(payload.SummaryPreview)
}

func syntheticCompactionStart(id sdk.CompactionId) sdk.SessionUpdate {
	return sdk.StartToolCall(sdk.ToolCallId(id), compactionToolTitle,
		sdk.WithStartKind(sdk.ToolKindOther),
		sdk.WithStartStatus(sdk.ToolCallStatusInProgress))
}

func syntheticCompactionFinish(id sdk.CompactionId, status sdk.CompactionStatus, payload output.ContextCompactionEvent, started bool) []sdk.SessionUpdate {
	updates := make([]sdk.SessionUpdate, 0, 2)
	if !started {
		updates = append(updates, syntheticCompactionStart(id))
	}
	opts := []sdk.ToolCallUpdateOpt{sdk.WithUpdateStatus(compactionToolStatus(status))}
	if preview := compactionToolPreview(payload, status); preview != "" {
		opts = append(opts, sdk.WithUpdateContent([]sdk.ToolCallContent{sdk.ToolContent(sdk.TextBlock(preview))}))
	}
	return append(updates, sdk.UpdateToolCall(sdk.ToolCallId(id), opts...))
}

func compactionToolStatus(status sdk.CompactionStatus) sdk.ToolCallStatus {
	switch status {
	case sdk.CompactionStatusInProgress:
		return sdk.ToolCallStatusInProgress
	case sdk.CompactionStatusFailed:
		return sdk.ToolCallStatusFailed
	default:
		return sdk.ToolCallStatusCompleted
	}
}

func compactionToolPreview(payload output.ContextCompactionEvent, status sdk.CompactionStatus) string {
	switch status {
	case sdk.CompactionStatusCancelled:
		return "compaction skipped"
	case sdk.CompactionStatusFailed:
		if preview := compactionPreviewText(payload); preview != "" {
			return preview
		}
		return "compaction failed"
	default:
		return compactionPreviewText(payload)
	}
}

func compactionPreviewText(payload output.ContextCompactionEvent) string {
	preview := payload.SummaryPreview
	if strings.TrimSpace(preview) == "" {
		preview = payload.SummaryText
	}
	return output.TruncateWithEllipsis(preview, 160)
}

func mcpFailureUpdates(payload output.MCPStatusEvent, caps clientCapabilities) []sdk.SessionUpdate {
	if len(payload.Servers) == 0 {
		return nil
	}
	names := make([]string, 0, len(payload.Servers))
	for name, server := range payload.Servers {
		if mcpFailureState(server.State) {
			names = append(names, name)
		}
	}
	if len(names) == 0 {
		return nil
	}
	sort.Strings(names)
	updates := make([]sdk.SessionUpdate, 0, len(names))
	for _, name := range names {
		state := payload.Servers[name].State
		line := mcpFailureLine(name, state)
		if !caps.notices {
			updates = append(updates, sdk.UpdateAgentMessageText(line))
			continue
		}
		updates = append(updates, sdk.SessionUpdate{Notice: &sdk.SessionUpdateNotice{
			Title:         line,
			Severity:      mcpFailureSeverity(state),
			SessionUpdate: "notice",
		}})
	}
	return updates
}

func mcpFailureState(state string) bool {
	return state == mcpStateFailed || state == mcpStateUnavailable
}

func mcpFailureLine(name, state string) string {
	safeName := output.TruncateWithEllipsis(name, 80)
	if state == mcpStateUnavailable {
		return fmt.Sprintf("MCP server %q is unavailable", safeName)
	}
	return fmt.Sprintf("MCP server %q failed to connect", safeName)
}

func mcpFailureSeverity(state string) sdk.NoticeSeverity {
	if state == mcpStateUnavailable {
		return sdk.NoticeSeverityWarning
	}
	return sdk.NoticeSeverityError
}
