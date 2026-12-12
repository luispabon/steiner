package interactive

import (
	"strings"

	"github.com/luispabon/steiner/internal/agent"
	"github.com/luispabon/steiner/internal/output"
)

// replayCompactionRun emits one compaction result for a stored run of summary
// messages. Live emits one result per compaction, while a segmented session
// stores the whole chain plus its mutable tail, so replay reports the run as a
// single result instead of one banner per stored message.
func (s *Session) replayCompactionRun(run []agent.Message) {
	text := replayCompactionText(run)
	if text == "" {
		return
	}
	s.events.Emit(output.NewContextDiagnosticsEvent(output.ContextDiagnosticsEvent{Kind: "compaction", Severity: "done", SummaryText: text}))
}

// replayCompactionText returns the summary text a stored summary run reports. A
// live compaction event carries the latest summary body, then the history note
// and the latest-request block of the mutable tail, so replay keeps the last
// segment's body plus the tail and omits earlier segments. A run without
// segments reports its summaries as stored. Only the segment header is trimmed:
// the blank line a block-only tail opens with is what SplitRequestBlock finds.
func replayCompactionText(run []agent.Message) string {
	lastSegment := -1
	for i, msg := range run {
		if msg.Segment != nil {
			lastSegment = i
		}
	}

	var b strings.Builder
	endsBlank := false
	for i, msg := range run {
		if msg.Segment != nil && i != lastSegment {
			continue
		}
		part := msg.Content
		if msg.Segment != nil {
			part = strings.TrimPrefix(part, agent.SegmentHeader(msg.Segment.Sequence))
		}
		if strings.TrimSpace(part) == "" {
			continue
		}
		if b.Len() > 0 && !endsBlank && !strings.HasPrefix(part, "\n\n") {
			b.WriteString("\n\n")
		}
		b.WriteString(part)
		endsBlank = strings.HasSuffix(part, "\n\n")
	}
	return b.String()
}
