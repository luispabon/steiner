package acp

import (
	"strings"
	"time"
	"unicode/utf8"
)

const (
	// cancelledDelegationSummary is the parent-facing summary of a delegation
	// the user cancelled.
	cancelledDelegationSummary = "Cancelled by user"
	// delegationSummaryPreviewRunes bounds the output preview inside a settled
	// delegation's parent tool-call summary.
	delegationSummaryPreviewRunes = 600
	// delegationSummaryErrorRunes bounds the failure text inside a settled
	// delegation's parent tool-call summary.
	delegationSummaryErrorRunes = 600
	// delegationSummaryTruncatedNote marks a preview cut by the rune bound.
	delegationSummaryTruncatedNote = "..."
)

// delegationCompletionSummary builds the bounded parent-facing summary of a
// delegation the child finished: status, duration and an output preview.
// status is the delegation status string; failedDeliveredStatus decides
// separately whether the status fails the parent call, so live and replay
// agree.
func delegationCompletionSummary(status string, durationMs int64, outputText string) string {
	trimmedStatus := strings.ToLower(strings.TrimSpace(status))
	if trimmedStatus == "cancelled" {
		return cancelledDelegationSummary
	}
	head := delegationStatusLabel(trimmedStatus)
	if duration := formatDelegationDuration(durationMs); duration != "" {
		head += " in " + duration
	}
	preview := boundDelegationPreview(outputText, delegationSummaryPreviewRunes)
	if preview == "" {
		return head
	}
	return head + "\n\n" + preview
}

// delegationFailureSummary builds the bounded parent-facing summary of a
// failed delegation: the failure text and the duration.
func delegationFailureSummary(errText string, durationMs int64) string {
	head := "failed"
	if duration := formatDelegationDuration(durationMs); duration != "" {
		head += " in " + duration
	}
	body := boundDelegationPreview(errText, delegationSummaryErrorRunes)
	if body == "" {
		return head
	}
	return head + ": " + body
}

// delegationStatusLabel renders a delegation status for the summary head.
func delegationStatusLabel(status string) string {
	label := strings.ToLower(strings.TrimSpace(status))
	switch label {
	case "", "complete", "completed", "ok":
		return "completed"
	default:
		return label
	}
}

// formatDelegationDuration renders a millisecond duration for a delegation
// summary, returning an empty string when the duration is unknown.
func formatDelegationDuration(durationMs int64) string {
	if durationMs <= 0 {
		return ""
	}
	duration := time.Duration(durationMs) * time.Millisecond
	if duration < time.Second {
		return duration.String()
	}
	return duration.Round(100 * time.Millisecond).String()
}

// boundDelegationPreview trims text for a summary, keeping line breaks and
// cutting on a rune boundary. Empty text stays empty.
func boundDelegationPreview(text string, maxRunes int) string {
	trimmed := strings.TrimSpace(strings.ToValidUTF8(text, "\uFFFD"))
	if trimmed == "" || maxRunes <= 0 {
		return ""
	}
	if utf8.RuneCountInString(trimmed) <= maxRunes {
		return trimmed
	}
	runes := []rune(trimmed)
	cut := strings.TrimSpace(string(runes[:maxRunes]))
	if cut == "" {
		return delegationSummaryTruncatedNote
	}
	return cut + delegationSummaryTruncatedNote
}
