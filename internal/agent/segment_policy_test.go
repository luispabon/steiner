package agent

import (
	"testing"

	"github.com/luispabon/steiner/internal/config"
)

// TestSegmentPolicyFillsUnsetFields pins the default-filling rule: a zero field
// is unset and takes the documented default, while every explicit field is kept.
func TestSegmentPolicyFillsUnsetFields(t *testing.T) {
	defaults := config.DefaultSegmentedCompactionPolicy()
	tests := []struct {
		name   string
		policy config.SegmentedCompactionPolicy
		want   config.SegmentedCompactionPolicy
	}{
		{
			name:   "zero policy yields defaults",
			policy: config.SegmentedCompactionPolicy{},
			want:   defaults,
		},
		{
			name:   "explicit fields are kept",
			policy: config.SegmentedCompactionPolicy{Enabled: true, MaxSegments: 3, MaxChainPercent: 20, MaxPostCompactionPercent: 60},
			want:   config.SegmentedCompactionPolicy{Enabled: true, MaxSegments: 3, MaxChainPercent: 20, MaxPostCompactionPercent: 60},
		},
		{
			name:   "partial policy keeps its explicit field",
			policy: config.SegmentedCompactionPolicy{MaxSegments: 2},
			want:   config.SegmentedCompactionPolicy{MaxSegments: 2, MaxChainPercent: defaults.MaxChainPercent, MaxPostCompactionPercent: defaults.MaxPostCompactionPercent},
		},
		{
			name:   "zero percent keeps the explicit count and post bound",
			policy: config.SegmentedCompactionPolicy{MaxSegments: 4, MaxPostCompactionPercent: 25},
			want:   config.SegmentedCompactionPolicy{MaxSegments: 4, MaxChainPercent: defaults.MaxChainPercent, MaxPostCompactionPercent: 25},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := segmentPolicy(RunRequest{SegmentedCompaction: tc.policy}); got != tc.want {
				t.Fatalf("segmentPolicy = %+v, want %+v", got, tc.want)
			}
		})
	}
}
