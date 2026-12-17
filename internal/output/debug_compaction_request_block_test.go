package output

import (
	"strings"
	"testing"

	"github.com/luispabon/steiner/internal/evt"
)

func TestFormatCompactionDiagnosticsReportsRequestBlock(t *testing.T) {
	t.Parallel()

	withBlock := formatContextDiagnosticsEvent(evt.ContextDiagnosticsEvent{
		Kind:          "compaction",
		Severity:      "done",
		RequestBlock:  evt.RequestBlockNew,
		SummaryBytes:  120,
		RetainedUnits: 3,
	})
	if !strings.Contains(withBlock, "latest request kept verbatim (new)") {
		t.Fatalf("compaction summary = %q, want the request block note", withBlock)
	}

	dropped := formatContextDiagnosticsEvent(evt.ContextDiagnosticsEvent{
		Kind:          "compaction",
		Severity:      "done",
		RequestBlock:  evt.RequestBlockDropped,
		SummaryBytes:  120,
		RetainedUnits: 1,
	})
	if !strings.Contains(dropped, "latest request dropped to fit") {
		t.Fatalf("compaction summary = %q, want the dropped note", dropped)
	}
	if strings.Contains(dropped, "kept verbatim") {
		t.Fatalf("compaction summary = %q, want no kept-verbatim note for a dropped block", dropped)
	}

	withoutBlock := formatContextDiagnosticsEvent(evt.ContextDiagnosticsEvent{
		Kind:         "compaction",
		Severity:     "done",
		RequestBlock: evt.RequestBlockNone,
	})
	if strings.Contains(withoutBlock, "latest request") {
		t.Fatalf("compaction summary = %q, want no request block note", withoutBlock)
	}
}
