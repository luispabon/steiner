package config

const (
	defaultSegmentMaxCount        = 8
	defaultSegmentMaxChainPercent = 12.5
	defaultSegmentMaxPostPercent  = 50
	maxSegmentCount               = 64
)

// SegmentedCompactionPolicy configures immutable summary segment compaction.
// Config files set the thresholds through context_management.compaction_segments;
// the zero value means unset, and internal/agent fills each zero field from
// DefaultSegmentedCompactionPolicy.
type SegmentedCompactionPolicy struct {
	MaxSegments              int     `yaml:"max_count"`                   // default 8, valid 1..64
	MaxChainPercent          float64 `yaml:"max_chain_percent"`           // default 12.5, valid (0,100]; percent of the compaction budget (D15)
	MaxPostCompactionPercent float64 `yaml:"max_post_compaction_percent"` // default 50, valid (0,100]; percent of the compaction budget (D15)
}

// DefaultSegmentedCompactionPolicy returns the thresholds that apply when the
// config sets none.
func DefaultSegmentedCompactionPolicy() SegmentedCompactionPolicy {
	return SegmentedCompactionPolicy{
		MaxSegments:              defaultSegmentMaxCount,
		MaxChainPercent:          defaultSegmentMaxChainPercent,
		MaxPostCompactionPercent: defaultSegmentMaxPostPercent,
	}
}
