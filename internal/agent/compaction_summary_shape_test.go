package agent

import (
	"strings"
)

// storedSummary splits a compacted conversation's summary prefix into the
// summarizer body and the latest-request block. The first summary message is the
// immutable segment, whose body follows its "Segment N." header; the optional
// second one is the mutable tail, which carries the history note and the block.
// The plain fallback stores the same text in one message. It reports ok only when
// the prefix carries a request block.
func storedSummary(prefix []Message) (body, request string, ok bool) {
	var parts []string
	for _, message := range prefix {
		if message.Role != MessageRoleSummary {
			break
		}
		text, block, hasBlock := SplitRequestBlock(message.Content)
		if hasBlock {
			request, ok = block, true
		}
		if trimmed := strings.TrimSpace(text); trimmed != "" {
			parts = append(parts, trimmed)
		}
	}
	body = strings.Join(parts, "\n\n")
	if header, rest, found := strings.Cut(body, "\n\n"); found && strings.HasPrefix(header, "Segment ") {
		body = rest
	}
	return body, request, ok
}

// storedSegmentSummary returns the newest immutable segment's body and the
// latest-request block the mutable tail carries. It is what a stored summary
// "says": older segments and the tail are not part of it. The plain fallback
// stores both in one message.
func storedSegmentSummary(prefix []Message) (body, request string, ok bool) {
	found := false
	for _, message := range prefix {
		if message.Role != MessageRoleSummary {
			break
		}
		text, block, hasBlock := SplitRequestBlock(message.Content)
		if hasBlock {
			request, ok = block, true
		}
		if message.Segment != nil {
			body, found = trimSummarySegmentHeader(strings.TrimSpace(text)), true
		} else if !found {
			body = strings.TrimSpace(text)
		}
	}
	return body, request, ok
}

// trimSummarySegmentHeader drops a leading "Segment N." header from a segment
// body.
func trimSummarySegmentHeader(text string) string {
	if header, rest, found := strings.Cut(text, "\n\n"); found && strings.HasPrefix(header, "Segment ") {
		return rest
	}
	return text
}

// summaryPrefixLen returns the number of leading summary messages a compacted
// conversation carries: the immutable segments plus the mutable tail.
func summaryPrefixLen(conversation []Message) int {
	count := 0
	for count < len(conversation) && conversation[count].Role == MessageRoleSummary {
		count++
	}
	return count
}

// summaryPrefixContents returns the contents of a compacted conversation's
// summary prefix, segments and mutable tail in order.
func summaryPrefixContents(conversation []Message) []string {
	contents := make([]string, 0, summaryPrefixLen(conversation))
	for _, message := range conversation[:summaryPrefixLen(conversation)] {
		contents = append(contents, message.Content)
	}
	return contents
}
