package provider

import "strings"

// extractThinkingPayload returns the text carried by a thinking block payload.
// Mistral sends the payload as a string or a list of typed blocks; text blocks
// and untyped items contribute their text, while other types are skipped.
func extractThinkingPayload(value any) string {
	switch v := value.(type) {
	case string:
		return v
	case []any:
		var sb strings.Builder
		for _, item := range v {
			m, ok := item.(map[string]any)
			if !ok {
				continue
			}
			if t, _ := m["type"].(string); t != "" && t != "text" {
				continue
			}
			if text, ok := m["text"].(string); ok {
				sb.WriteString(text)
			}
		}
		return sb.String()
	default:
		return ""
	}
}

func extractReasoningDetailsText(value any) string {
	var builder strings.Builder
	appendReasoningDetailsText(&builder, value)
	return builder.String()
}

func appendReasoningDetailsText(builder *strings.Builder, value any) {
	switch v := value.(type) {
	case nil:
		return
	case string:
		builder.WriteString(v)
	case []any:
		for _, item := range v {
			appendReasoningDetailsText(builder, item)
		}
	case map[string]any:
		appendReasoningDetailMapText(builder, v)
	}
}

func appendReasoningDetailMapText(builder *strings.Builder, detail map[string]any) {
	for _, key := range []string{"text", "thinking", "reasoning", "content", "value", "summary_text"} {
		value, ok := detail[key]
		if !ok {
			continue
		}
		appendReasoningDetailsText(builder, value)
		return
	}

	if summary, ok := detail["summary"].([]any); ok {
		for _, item := range summary {
			appendReasoningDetailsText(builder, item)
		}
	}
}

// stringOrEmpty converts a value to a string, returning empty string for nil or non-string types
func stringOrEmpty(value any) string {
	switch v := value.(type) {
	case nil:
		return ""
	case string:
		return v
	case *string:
		if v == nil {
			return ""
		}
		return *v
	default:
		return ""
	}
}

// extractMessageContent extracts text content from a message content value.
// Handles both plain strings and structured content arrays.
func extractMessageContent(value any) string {
	if s := stringOrEmpty(value); s != "" {
		return s
	}
	items, ok := value.([]any)
	if !ok {
		return ""
	}
	var sb strings.Builder
	for _, item := range items {
		m, ok := item.(map[string]any)
		if !ok {
			continue
		}
		t, _ := m["type"].(string)
		// Untyped parts carry text too; the streaming path accepts them.
		if t == "" || t == "text" || t == "output_text" {
			if text, ok := m["text"].(string); ok {
				sb.WriteString(text)
			}
		}
	}
	return sb.String()
}

// extractMessageReasoning returns reasoning from structured content thinking
// blocks, which Mistral uses instead of a reasoning_content field.
func extractMessageReasoning(value any) string {
	items, ok := value.([]any)
	if !ok {
		return ""
	}
	var sb strings.Builder
	for _, item := range items {
		m, ok := item.(map[string]any)
		if !ok {
			continue
		}
		t, _ := m["type"].(string)
		if t != "thinking" && t != "thinking_delta" {
			continue
		}
		sb.WriteString(extractThinkingPayload(m["thinking"]))
	}
	return sb.String()
}
