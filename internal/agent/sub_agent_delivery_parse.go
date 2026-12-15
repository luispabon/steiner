package agent

import (
	"strconv"
	"strings"
)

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
	deliveryEnvelopeCloseTag   = "\n</steiner-sub-agent-result>"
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
	m := subAgentResultEnvelopeOpenRE.FindStringSubmatchIndex(s)
	if m == nil {
		return DeliveredResult{}, 0, false
	}

	agentID, err := strconv.Unquote(s[m[2]:m[3]])
	if err != nil {
		return DeliveredResult{}, 0, false
	}
	agentType, err := strconv.Unquote(s[m[4]:m[5]])
	if err != nil {
		return DeliveredResult{}, 0, false
	}
	status, err := strconv.Unquote(s[m[6]:m[7]])
	if err != nil {
		return DeliveredResult{}, 0, false
	}
	callID, err := strconv.Unquote(s[m[8]:m[9]])
	if err != nil {
		return DeliveredResult{}, 0, false
	}

	size, err := strconv.Atoi(s[m[10]:m[11]])
	if err != nil {
		return DeliveredResult{}, 0, false
	}
	innerStart := m[1]
	if size < 0 || size > len(s)-innerStart {
		return DeliveredResult{}, 0, false
	}
	innerEnd := innerStart + size
	if !strings.HasPrefix(s[innerEnd:], deliveryEnvelopeCloseTag) {
		return DeliveredResult{}, 0, false
	}
	end := innerEnd + len(deliveryEnvelopeCloseTag)
	if end != len(s) && !strings.HasPrefix(s[end:], "\n\n") {
		return DeliveredResult{}, 0, false
	}

	return DeliveredResult{
		AgentID:      agentID,
		AgentType:    agentType,
		Status:       status,
		Body:         s[innerStart:innerEnd],
		ParentCallID: callID,
	}, end, true
}
