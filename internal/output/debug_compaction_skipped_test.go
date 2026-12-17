package output

import (
	"strings"
	"testing"

	"github.com/luispabon/steiner/internal/evt"
)

func TestFormatCompactionSkippedSummary(t *testing.T) {
	skipped := evt.ContextDiagnosticsEvent{
		Kind:     "compaction",
		Scope:    "conversation",
		Turn:     3,
		Severity: "skipped",
		Notes:    []string{"compaction skipped: no stage applied"},
	}
	applied := evt.ContextDiagnosticsEvent{
		Kind:               "compaction",
		Scope:              "conversation",
		Turn:               3,
		Severity:           "ok",
		SummarizedMessages: 4,
	}

	tests := []struct {
		name        string
		payload     evt.ContextDiagnosticsEvent
		wantPrefix  string
		wantContain []string
		wantAbsent  []string
	}{
		{
			name:        "skipped reports no compaction",
			payload:     skipped,
			wantPrefix:  "skipped: compaction turn 3",
			wantContain: []string{"compaction skipped: no stage applied"},
			wantAbsent:  []string{"compacted "},
		},
		{
			name:        "applied keeps summarized counts",
			payload:     applied,
			wantPrefix:  "ok: compaction turn 3",
			wantContain: []string{"4 messages summarized"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := formatContextDiagnosticsEvent(tt.payload)
			if !strings.HasPrefix(got, tt.wantPrefix) {
				t.Errorf("summary = %q, want prefix %q", got, tt.wantPrefix)
			}
			for _, want := range tt.wantContain {
				if !strings.Contains(got, want) {
					t.Errorf("summary = %q, want %q", got, want)
				}
			}
			for _, bad := range tt.wantAbsent {
				if strings.Contains(got, bad) {
					t.Errorf("summary = %q, must not contain %q", got, bad)
				}
			}
		})
	}
}
