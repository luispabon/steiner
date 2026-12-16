package agent

import "strings"

// DeliveredResult is one sub-agent result parsed out of a delivery message.
// Body is the length-delimited envelope payload, including the framing lines
// RenderSubAgentResultEnvelope writes around the completion body.
// ParentCallID is the envelope call_id, empty when the envelope has none.
type DeliveredResult struct {
	AgentID      string
	AgentType    string
	Status       string
	Body         string
	ParentCallID string
}

const (
	deliveryEnvelopeOpenPrefix = "<steiner-sub-agent-result "
	deliveryPendingOpenTag     = "<steiner-sub-agents-pending>"
	deliveryPendingCloseTag    = "</steiner-sub-agents-pending>"
)

// ParseDeliveryMessage parses content built by BuildDeliveryMessage into the
// user's own text and the sub-agent results it carries. Envelopes and pending
// lines never appear in userText. It reports ok=false when content holds no
// result envelope, and returns zero values when an envelope is malformed (bad
// attributes, invalid or out-of-range byte length, missing close tag, or
// missing part separator) or a pending line is unclosed.
func ParseDeliveryMessage(content string) (string, []DeliveredResult, bool) {
	var segments []string
	var results []DeliveredResult
	textStart := 0
	flush := func(end int) {
		if seg := strings.TrimSpace(content[textStart:end]); seg != "" {
			segments = append(segments, seg)
		}
	}

	for i := 0; i < len(content); {
		switch {
		case strings.HasPrefix(content[i:], deliveryPendingOpenTag):
			rel := strings.Index(content[i+len(deliveryPendingOpenTag):], deliveryPendingCloseTag)
			if rel < 0 {
				return "", nil, false
			}
			flush(i)
			i += len(deliveryPendingOpenTag) + rel + len(deliveryPendingCloseTag)
			textStart = i
		case strings.HasPrefix(content[i:], deliveryEnvelopeOpenPrefix):
			result, consumed, ok := parseDeliveredResultAt(content[i:])
			if !ok {
				return "", nil, false
			}
			flush(i)
			results = append(results, result)
			i += consumed
			textStart = i
		default:
			i++
		}
	}
	flush(len(content))

	if len(results) == 0 {
		return "", nil, false
	}
	return strings.Join(segments, "\n\n"), results, true
}

// parseDeliveredResultAt parses one envelope at the start of s and returns the
// number of bytes it spans. The envelope must end at the end of s or be
// followed by the "\n\n" separator BuildDeliveryMessage joins parts with.
func parseDeliveredResultAt(s string) (DeliveredResult, int, bool) {
	span, ok := decodeEnvelopeAt(s)
	if !ok {
		return DeliveredResult{}, 0, false
	}
	if span.end != len(s) && !strings.HasPrefix(s[span.end:], "\n\n") {
		return DeliveredResult{}, 0, false
	}

	return DeliveredResult{
		AgentID:      span.AgentID,
		AgentType:    span.AgentType,
		Status:       span.Status,
		Body:         span.Inner,
		ParentCallID: span.CallID,
	}, span.end, true
}
