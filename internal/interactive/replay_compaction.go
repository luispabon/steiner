package interactive

import (
	"fmt"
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

// replayCompactionText joins the summary text of a stored summary run. It drops
// the header an immutable segment carries, because a live compaction event
// reports the summary body alone.
func replayCompactionText(run []agent.Message) string {
	parts := make([]string, 0, len(run))
	for _, msg := range run {
		text := msg.Content
		if msg.Segment != nil {
			text = strings.TrimPrefix(text, replaySegmentHeader(msg.Segment.Sequence))
		}
		if text = strings.TrimSpace(text); text != "" {
			parts = append(parts, text)
		}
	}
	return strings.Join(parts, "\n\n")
}

// replaySegmentHeader mirrors segmentHeader in internal/agent, which is
// unexported; the two must stay in sync.
func replaySegmentHeader(seq int) string {
	return fmt.Sprintf("Segment %d. Later segments override earlier conflicting state.\n\n", seq)
}
