package output

import (
	"fmt"
	"reflect"
	"strings"

	"github.com/luispabon/steiner/internal/evt"
	"github.com/luispabon/steiner/internal/toolpreview"
	"github.com/luispabon/steiner/internal/usagestats"
)

func renderEvent(event evt.Event) Segment {
	if renderer, ok := eventRenderers[reflect.TypeOf(event.Payload)]; ok {
		return renderer(event)
	}
	return renderUnknownEvent(event)
}

func typedRenderer[T any](render func(T) Segment) func(evt.Event) Segment {
	return func(event evt.Event) Segment {
		return render(event.Payload.(T))
	}
}

var eventRenderers = map[reflect.Type]func(evt.Event) Segment{
	reflect.TypeOf(evt.RunStartedEvent{}):         typedRenderer(renderRunStartedEvent),
	reflect.TypeOf(evt.AssistantMessageEvent{}):   typedRenderer(renderAssistantMessageEvent),
	reflect.TypeOf(evt.AssistantChunkEvent{}):     typedRenderer(renderAssistantChunkEvent),
	reflect.TypeOf(evt.ThinkingChunkEvent{}):      typedRenderer(renderThinkingChunkEvent),
	reflect.TypeOf(evt.ProviderDiagnosticEvent{}): typedRenderer(renderProviderDiagnosticEvent),
	reflect.TypeOf(evt.ContextReportEvent{}): func(event evt.Event) Segment {
		payload := event.Payload.(evt.ContextReportEvent)
		return Segment{Channel: ChannelAssistant, Label: "context", Text: payload.Content}
	},
	reflect.TypeOf(evt.ModelCallStartedEvent{}):             typedRenderer(renderModelCallStartedEvent),
	reflect.TypeOf(evt.ModelCallFinishedEvent{}):            typedRenderer(renderModelCallFinishedEvent),
	reflect.TypeOf(evt.ToolCallStartedEvent{}):              typedRenderer(renderToolCallStartedEvent),
	reflect.TypeOf(evt.ToolCallQueuedEvent{}):               typedRenderer(renderToolCallQueuedEvent),
	reflect.TypeOf(evt.ToolCallFinishedEvent{}):             typedRenderer(renderToolCallFinishedEvent),
	reflect.TypeOf(evt.BashArtifactTruncatedEvent{}):        typedRenderer(renderBashArtifactTruncatedEvent),
	reflect.TypeOf(evt.DelegationAcceptedEvent{}):           typedRenderer(renderDelegationAcceptedEvent),
	reflect.TypeOf(evt.DelegationCompleteEvent{}):           typedRenderer(renderDelegationCompleteEvent),
	reflect.TypeOf(evt.AdvisorStartedEvent{}):               typedRenderer(renderAdvisorStartedEvent),
	reflect.TypeOf(evt.AdvisorCompleteEvent{}):              typedRenderer(renderAdvisorCompleteEvent),
	reflect.TypeOf(evt.AdvisorBudgetExhaustedEvent{}):       typedRenderer(renderAdvisorBudgetExhaustedEvent),
	reflect.TypeOf(evt.AdvisorPendingInvestigationsEvent{}): typedRenderer(renderAdvisorPendingInvestigationsEvent),
	reflect.TypeOf(evt.PhaseTransitionEvent{}):              typedRenderer(renderPhaseTransitionEvent),
	reflect.TypeOf(evt.PhaseIndicatorEvent{}):               typedRenderer(renderPhaseIndicatorEvent),
	reflect.TypeOf(evt.ApprovalEvent{}): func(event evt.Event) Segment {
		return renderApprovalEvent(event, event.Payload.(evt.ApprovalEvent))
	},
	reflect.TypeOf(evt.WorkflowHandoffEvent{}):       typedRenderer(renderWorkflowHandoffEvent),
	reflect.TypeOf(evt.StopReasonEvent{}):            typedRenderer(renderStopReasonEvent),
	reflect.TypeOf(evt.UserInputEvent{}):             typedRenderer(renderUserInputEvent),
	reflect.TypeOf(evt.APIRequestEvent{}):            typedRenderer(renderAPIRequestEvent),
	reflect.TypeOf(evt.APIResponseEvent{}):           typedRenderer(renderAPIResponseEvent),
	reflect.TypeOf(evt.ContextDiagnosticsEvent{}):    typedRenderer(renderLegacyContextDiagnosticsEvent),
	reflect.TypeOf(evt.ContextCompactionEvent{}):     typedRenderer(renderContextCompactionEvent),
	reflect.TypeOf(evt.ContextSessionHealthEvent{}):  typedRenderer(renderContextSessionHealthEvent),
	reflect.TypeOf(evt.ContextBudgetEvent{}):         typedRenderer(renderContextBudgetEvent),
	reflect.TypeOf(evt.ContextFileAnnotationEvent{}): typedRenderer(renderContextFileAnnotationEvent),
	reflect.TypeOf(evt.ConfigWarningEvent{}):         typedRenderer(renderConfigWarningEvent),
	reflect.TypeOf(evt.SkillTruncatedEvent{}):        typedRenderer(renderSkillTruncatedEvent),
	reflect.TypeOf(evt.SkillStateEvent{}):            typedRenderer(renderSkillStateEvent),
	// Replay boundaries are display-only and render no text.
	reflect.TypeOf(evt.ReplayStartedEvent{}):  func(evt.Event) Segment { return Segment{} },
	reflect.TypeOf(evt.ReplayFinishedEvent{}): func(evt.Event) Segment { return Segment{} },
	// The failure record is consumed by the transcript lane that owns image
	// delivery display; until that lane exists it renders no line.
	reflect.TypeOf(evt.ImageDeliveryFailedEvent{}): func(evt.Event) Segment { return Segment{} },
}

func appendField(parts []string, key, value string) []string {
	if value == "" {
		return parts
	}
	return append(parts, fmt.Sprintf("%s=%s", key, value))
}

func appendIntField(parts []string, key string, value int) []string {
	if value <= 0 {
		return parts
	}
	return append(parts, fmt.Sprintf("%s=%d", key, value))
}

func errorChannel(hasErr bool) (Channel, string) {
	if hasErr {
		return ChannelError, "error"
	}
	return ChannelStatus, "status"
}

func advisorHeader(label, model string, useNumber, maxUses int) []string {
	parts := []string{label}
	parts = appendField(parts, "model", model)
	if maxUses > 0 {
		parts = append(parts, fmt.Sprintf("use=%d/%d", useNumber, maxUses))
	}
	return parts
}

func renderRunStartedEvent(payload evt.RunStartedEvent) Segment {
	parts := []string{"run started"}
	parts = appendField(parts, "mode", payload.Mode)
	parts = appendField(parts, "model", payload.Model)
	parts = appendField(parts, "prompt", payload.Prompt)
	parts = appendIntField(parts, "turn_limit", payload.MaxTurns)
	parts = appendIntField(parts, "token_limit", payload.MaxTokens)
	return Segment{Channel: ChannelStatus, Label: "status", Text: strings.Join(parts, " ")}
}

func renderAssistantMessageEvent(payload evt.AssistantMessageEvent) Segment {
	parts := []string{}
	parts = appendIntField(parts, "turn", payload.Turn)
	parts = appendField(parts, "role", payload.Role)
	parts = appendField(parts, "content", payload.Content)
	return Segment{Channel: ChannelAssistant, Label: "assistant", Text: strings.Join(parts, " ")}
}

func renderAssistantChunkEvent(payload evt.AssistantChunkEvent) Segment {
	parts := []string{}
	parts = appendIntField(parts, "turn", payload.Turn)
	parts = appendField(parts, "source", string(payload.Source))
	parts = appendField(parts, "chunk", payload.Content)
	return Segment{Channel: ChannelAssistant, Label: "assistant", Text: strings.Join(parts, " ")}
}

func renderThinkingChunkEvent(payload evt.ThinkingChunkEvent) Segment {
	parts := []string{}
	parts = appendIntField(parts, "turn", payload.Turn)
	parts = appendField(parts, "source", string(payload.Source))
	parts = appendField(parts, "thinking", payload.Content)
	return Segment{Channel: ChannelStatus, Label: "thinking", Text: strings.Join(parts, " ")}
}

func renderProviderDiagnosticEvent(payload evt.ProviderDiagnosticEvent) Segment {
	if suppressInTranscript(payload) {
		return Segment{}
	}
	parts := []string{"provider"}
	parts = appendIntField(parts, "turn", payload.Turn)
	if payload.Severity != "" {
		parts = append(parts, payload.Severity)
	}
	if payload.Partial {
		parts = append(parts, "partial=true")
	}
	parts = appendField(parts, "message", payload.Message)
	return Segment{Channel: ChannelStatus, Label: "status", Text: strings.Join(parts, " ")}
}

func renderLegacyContextDiagnosticsEvent(payload evt.ContextDiagnosticsEvent) Segment {
	return Segment{Channel: ChannelStatus, Label: "context", Text: formatContextDiagnosticsEvent(payload)}
}

func renderContextCompactionEvent(payload evt.ContextCompactionEvent) Segment {
	return Segment{Channel: ChannelStatus, Label: "context", Text: formatAnyContextDiagnosticsEvent(payload)}
}

func renderContextSessionHealthEvent(payload evt.ContextSessionHealthEvent) Segment {
	return Segment{Channel: ChannelStatus, Label: "context", Text: formatAnyContextDiagnosticsEvent(payload)}
}

func renderContextBudgetEvent(payload evt.ContextBudgetEvent) Segment {
	return Segment{Channel: ChannelStatus, Label: "context", Text: formatAnyContextDiagnosticsEvent(payload)}
}

func renderContextFileAnnotationEvent(payload evt.ContextFileAnnotationEvent) Segment {
	return Segment{Channel: ChannelStatus, Label: "context", Text: formatAnyContextDiagnosticsEvent(payload)}
}

func renderConfigWarningEvent(payload evt.ConfigWarningEvent) Segment {
	return Segment{Channel: ChannelStatus, Label: "status", Text: payload.Message}
}

func renderSkillTruncatedEvent(payload evt.SkillTruncatedEvent) Segment {
	return Segment{Channel: ChannelStatus, Label: "status", Text: payload.Message()}
}

func renderSkillStateEvent(payload evt.SkillStateEvent) Segment {
	return Segment{Channel: ChannelStatus, Label: "status", Text: "skill " + payload.Name + " " + payload.State}
}

func renderModelCallStartedEvent(payload evt.ModelCallStartedEvent) Segment {
	return Segment{
		Channel: ChannelStatus,
		Label:   "status",
		Text:    fmt.Sprintf("model turn=%d started messages=%d model=%s", payload.Turn, payload.MessageCount, fallback(payload.Model, "unknown")),
	}
}

func renderModelCallFinishedEvent(payload evt.ModelCallFinishedEvent) Segment {
	parts := []string{
		fmt.Sprintf("model turn=%d finished", payload.Turn),
	}
	parts = appendField(parts, "model", payload.Model)
	parts = appendField(parts, "finish", payload.FinishReason)
	parts = appendIntField(parts, "tool_calls", payload.ToolCalls)
	parts = appendIntField(parts, "tokens", payload.CompletionTokens)
	parts = appendIntField(parts, "prompt_tokens", payload.PromptTokens)
	parts = appendIntField(parts, "cache_read_tokens", payload.CacheReadTokens)
	parts = appendIntField(parts, "cache_create_tokens", payload.CacheCreateTokens)
	channel, label := errorChannel(payload.Error != "")
	if payload.Error != "" {
		parts = append(parts, fmt.Sprintf("error=%s", payload.Error))
	}
	return Segment{Channel: channel, Label: label, Text: strings.Join(parts, " ")}
}

// maxRenderedToolFieldRunes bounds the tool arguments, tool result, and
// unknown-event payload text rendered into a single terminal line. Tool output
// can be megabytes; the full value stays in the session log and the model
// context, the terminal line only needs enough to identify the call.
//
// TruncateWithEllipsis collapses whitespace (strings.Fields) even when it does
// not truncate, so rendered args and results lose their line breaks. That is
// deliberate: the previous raw appendField emitted newlines into the middle of
// a line in a line-oriented stream, which corrupted the format. Do not "fix"
// this back to preserve whitespace.
const maxRenderedToolFieldRunes = 2048

func renderToolCallStartedEvent(payload evt.ToolCallStartedEvent) Segment {
	parts := []string{
		fmt.Sprintf("turn=%d start", payload.Turn),
	}
	parts = appendField(parts, "tool", payload.Tool)
	parts = appendField(parts, "id", payload.CallID)
	if len(payload.Arguments) > 0 {
		parts = append(parts, fmt.Sprintf("args=%s", evt.TruncateWithEllipsis(CompactJSON(payload.Arguments), maxRenderedToolFieldRunes)))
	}
	return Segment{Channel: ChannelTool, Label: "tool", Text: strings.Join(parts, " ")}
}

func renderToolCallQueuedEvent(payload evt.ToolCallQueuedEvent) Segment {
	parts := []string{
		fmt.Sprintf("turn=%d queued", payload.Turn),
	}
	parts = appendField(parts, "tool", payload.Tool)
	parts = appendField(parts, "id", payload.CallID)
	if len(payload.Arguments) > 0 {
		parts = append(parts, fmt.Sprintf("args=%s", evt.TruncateWithEllipsis(CompactJSON(payload.Arguments), maxRenderedToolFieldRunes)))
	}
	return Segment{Channel: ChannelTool, Label: "tool", Text: strings.Join(parts, " ")}
}

func renderToolCallFinishedEvent(payload evt.ToolCallFinishedEvent) Segment {
	parts := []string{
		fmt.Sprintf("turn=%d end", payload.Turn),
	}
	parts = appendField(parts, "tool", payload.Tool)
	parts = appendField(parts, "id", payload.CallID)
	parts = appendField(parts, "result", evt.TruncateWithEllipsis(payload.Result, maxRenderedToolFieldRunes))
	channel := ChannelTool
	label := "tool"
	if payload.Error != "" {
		channel, label = errorChannel(true)
		parts = append(parts, fmt.Sprintf("error=%s", payload.Error))
	}
	return Segment{Channel: channel, Label: label, Text: strings.Join(parts, " ")}
}

func renderBashArtifactTruncatedEvent(payload evt.BashArtifactTruncatedEvent) Segment {
	return Segment{Channel: ChannelStatus, Label: "bash artifact", Text: payload.Message}
}

func renderDelegationAcceptedEvent(payload evt.DelegationAcceptedEvent) Segment {
	parts := []string{}
	parts = appendField(parts, "call", payload.CallID)
	parts = appendField(parts, "agent", payload.AgentID)
	parts = appendField(parts, "batch", payload.BatchID)
	parts = appendField(parts, "group", payload.Group)
	return Segment{Channel: ChannelStatus, Label: "delegation accepted", Text: strings.Join(parts, " ")}
}

func renderDelegationCompleteEvent(payload evt.DelegationCompleteEvent) Segment {
	parts := []string{payload.AgentID}
	parts = appendField(parts, "status", payload.Status)
	parts = appendIntField(parts, "turns", payload.TurnCount)
	parts = appendIntField(parts, "tokens", payload.TokenCount)
	inTokens := payload.InputTokens + payload.CacheReadTokens + payload.CacheCreateTokens
	parts = appendIntField(parts, "tokens_in", inTokens)
	parts = appendIntField(parts, "tokens_out", payload.TokenCount)
	parts = appendIntField(parts, "tokens_total", inTokens+payload.TokenCount)
	parts = appendIntField(parts, "tool_calls", payload.ToolCallCount)
	if rate, ok := usagestats.ReportedHitRate(payload.CacheReadTokens, payload.CacheReportedInputTokens); ok {
		parts = appendField(parts, "cache", fmt.Sprintf("%.1f%%", rate*100))
	}
	return Segment{Channel: ChannelStatus, Label: "delegation complete", Text: strings.Join(parts, " ")}
}

func renderAdvisorStartedEvent(payload evt.AdvisorStartedEvent) Segment {
	parts := advisorHeader("advisor started", payload.Model, payload.UseNumber, payload.MaxUses)
	return Segment{Channel: ChannelStatus, Label: "advisor", Text: strings.Join(parts, " ")}
}

func renderAdvisorCompleteEvent(payload evt.AdvisorCompleteEvent) Segment {
	parts := advisorHeader("advisor complete", payload.Model, payload.UseNumber, payload.MaxUses)
	parts = appendField(parts, "note", evt.TruncateWithEllipsis(payload.Note, 240))
	if payload.Truncated {
		parts = append(parts, "truncated=true")
	}
	if rate, ok := usagestats.ReportedHitRate(payload.CacheReadTokens, payload.CacheReportedInputTokens); ok {
		parts = appendField(parts, "cache", fmt.Sprintf("%.1f%%", rate*100))
	}
	channel := ChannelStatus
	label := "advisor"
	if payload.Error != "" {
		channel, label = errorChannel(true)
		parts = append(parts, fmt.Sprintf("error=%s", payload.Error))
	}
	return Segment{Channel: channel, Label: label, Text: strings.Join(parts, " ")}
}

func renderAdvisorBudgetExhaustedEvent(payload evt.AdvisorBudgetExhaustedEvent) Segment {
	parts := []string{"advisor budget exhausted"}
	parts = appendField(parts, "model", payload.Model)
	if payload.MaxUses > 0 {
		parts = append(parts, fmt.Sprintf("use=%d/%d", payload.Used, payload.MaxUses))
	}
	parts = appendField(parts, "message", payload.Message)
	return Segment{Channel: ChannelStatus, Label: "advisor", Text: strings.Join(parts, " ")}
}

// advisorPendingLabelReplacer keeps a model-supplied pending label on one
// display line; SanitizeDisplayText leaves newlines and tabs in place.
var advisorPendingLabelReplacer = strings.NewReplacer("\n", " ", "\t", " ", "\r", " ")

func renderAdvisorPendingInvestigationsEvent(payload evt.AdvisorPendingInvestigationsEvent) Segment {
	parts := []string{"advisor not called"}
	labels := make([]string, 0, len(payload.Pending))
	for _, label := range payload.Pending {
		label = strings.TrimSpace(advisorPendingLabelReplacer.Replace(toolpreview.SanitizeDisplayText(label)))
		if label != "" {
			labels = append(labels, label)
		}
	}
	parts = appendField(parts, "pending", strings.Join(labels, ", "))
	return Segment{Channel: ChannelStatus, Label: "advisor", Text: strings.Join(parts, " ")}
}

func renderPhaseTransitionEvent(payload evt.PhaseTransitionEvent) Segment {
	parts := []string{"phase transition"}
	if payload.From != "" || payload.To != "" {
		parts = append(parts, fmt.Sprintf("%s -> %s", fallback(payload.From, "?"), fallback(payload.To, "?")))
	}
	if payload.Status != "" {
		parts = append(parts, payload.Status)
	}
	if payload.Model != "" {
		parts = append(parts, fmt.Sprintf("model=%s", payload.Model))
	}
	if payload.SessionID != "" {
		parts = append(parts, fmt.Sprintf("session=%s", payload.SessionID))
	}
	if payload.RunID != "" {
		parts = append(parts, fmt.Sprintf("run=%s", payload.RunID))
	}
	return Segment{Channel: ChannelStatus, Label: "phase", Text: strings.Join(parts, " ")}
}

func renderPhaseIndicatorEvent(payload evt.PhaseIndicatorEvent) Segment {
	parts := []string{"phase"}
	if payload.Phase != "" {
		parts = append(parts, payload.Phase)
	}
	if payload.State != "" {
		parts = append(parts, payload.State)
	}
	if payload.Message != "" {
		parts = append(parts, payload.Message)
	}
	if payload.RunID != "" {
		parts = append(parts, fmt.Sprintf("run=%s", payload.RunID))
	}
	return Segment{Channel: ChannelStatus, Label: "phase", Text: strings.Join(parts, " ")}
}

func renderApprovalEvent(event evt.Event, payload evt.ApprovalEvent) Segment {
	status := "requested"
	switch event.Type {
	case evt.EventTypeApprovalAccepted:
		status = "accepted"
	case evt.EventTypeApprovalDenied:
		status = "denied"
	}
	parts := []string{
		fmt.Sprintf("turn=%d %s", payload.Turn, status),
	}
	parts = appendField(parts, "tool", payload.Tool)
	parts = appendField(parts, "mode", payload.Mode)
	parts = appendField(parts, "args", payload.Preview)
	parts = appendField(parts, "message", payload.Message)
	if payload.NoPersist {
		// The prompt offers no session grant; the command runs again on approval.
		parts = append(parts, "one_time=true (command runs again)")
	}
	text := strings.Join(parts, " ")
	if lines := approvalOutsidePathLines(payload.DeniedPaths, payload.DeniedPathCount); len(lines) > 0 {
		text += "\noutside paths:\n  " + strings.Join(lines, "\n  ")
	}
	return Segment{Channel: ChannelApproval, Label: "approval", Text: text}
}

// approvalPathReplacer keeps an untrusted path on one display line.
var approvalPathReplacer = strings.NewReplacer("\n", " ", "\t", " ", "\r", " ")

// approvalOutsidePathLines renders the outside paths an approval would
// authorize, one per line, then a count of any paths beyond the collected
// list. Paths are model-supplied, so each is sanitized onto a single line; a
// path is never truncated.
func approvalOutsidePathLines(paths []string, count int) []string {
	if len(paths) == 0 {
		return nil
	}
	lines := make([]string, 0, len(paths)+1)
	for _, path := range paths {
		line := strings.TrimSpace(approvalPathReplacer.Replace(toolpreview.SanitizeDisplayText(path)))
		if line != "" {
			lines = append(lines, line)
		}
	}
	if remaining := count - len(paths); remaining > 0 {
		lines = append(lines, fmt.Sprintf("and %d more outside the project", remaining))
	}
	if len(lines) == 0 {
		return nil
	}
	return lines
}

func renderWorkflowHandoffEvent(payload evt.WorkflowHandoffEvent) Segment {
	parts := []string{"workflow handoff"}
	if payload.Decision != "" {
		parts = append(parts, payload.Decision)
	}
	parts = appendField(parts, "next", payload.Next)
	parts = appendField(parts, "target", payload.Target)
	parts = appendField(parts, "message", payload.Message)
	return Segment{Channel: ChannelStatus, Label: "handoff", Text: strings.Join(parts, " ")}
}

func renderStopReasonEvent(payload evt.StopReasonEvent) Segment {
	parts := []string{}
	if payload.Summary != "" {
		parts = append(parts, payload.Summary)
	}
	if payload.Summary == "" && payload.Reason != "" {
		parts = append(parts, "reason="+payload.Reason)
	}
	if payload.Action != "" {
		parts = append(parts, "next: "+payload.Action)
	}
	channel := ChannelStatus
	label := "status"
	if payload.Error != "" {
		channel = ChannelError
		label = "error"
		parts = append(parts, "error: "+payload.Error)
	}
	return Segment{Channel: channel, Label: label, Text: strings.Join(parts, " ")}
}

func renderUserInputEvent(payload evt.UserInputEvent) Segment {
	parts := []string{}
	parts = appendField(parts, "mode", payload.Mode)
	parts = appendField(parts, "content", payload.Content)
	return Segment{Channel: ChannelStatus, Label: "input", Text: strings.Join(parts, " ")}
}

func renderAPIRequestEvent(payload evt.APIRequestEvent) Segment {
	parts := []string{}
	parts = appendField(parts, "model", payload.Model)
	return Segment{Channel: ChannelStatus, Label: "api", Text: joinOrFallback(parts, "request")}
}

func renderAPIResponseEvent(payload evt.APIResponseEvent) Segment {
	parts := []string{}
	parts = appendField(parts, "finish", payload.FinishReason)
	channel := ChannelStatus
	label := "api"
	if payload.Error != "" {
		channel, label = errorChannel(true)
		parts = append(parts, fmt.Sprintf("error=%s", payload.Error))
	}
	text := joinOrFallback(parts, "response")
	return Segment{Channel: channel, Label: label, Text: text}
}

func renderUnknownEvent(event evt.Event) Segment {
	if event.Type == "" {
		return Segment{}
	}
	if event.Payload == nil {
		return Segment{Channel: ChannelStatus, Label: "status", Text: event.Type}
	}
	return Segment{Channel: ChannelStatus, Label: "status", Text: fmt.Sprintf("%s %s", event.Type, evt.TruncateWithEllipsis(CompactJSON(event.Payload), maxRenderedToolFieldRunes))}
}

// FormatEvent renders an event into the plain-text line shown in stream output.
func FormatEvent(event evt.Event) string {
	return formatSegment(renderEvent(event))
}

func formatSegment(segment Segment) string {
	text := strings.TrimSpace(segment.Text)
	if text == "" {
		return ""
	}
	label := strings.TrimSpace(segment.Label)
	if label == "" {
		return text
	}
	return label + ": " + text
}

func fallback(value, defaultValue string) string {
	if strings.TrimSpace(value) == "" {
		return defaultValue
	}
	return value
}

func joinOrFallback(parts []string, fallback string) string {
	if len(parts) == 0 {
		return fallback
	}
	return strings.Join(parts, " ")
}
