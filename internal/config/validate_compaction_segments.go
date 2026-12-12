package config

import "fmt"

// Messages for context_management.compaction_segments violations. Validation and
// its tests share one literal per message.
const (
	compactionSegmentsMaxCountFormat           = "context_management.compaction_segments.max_count must be between 1 and %d"
	compactionSegmentsMaxChainPercentMessage   = "context_management.compaction_segments.max_chain_percent must be greater than 0 and at most 100"
	compactionSegmentsMaxPostCompactionMessage = "context_management.compaction_segments.max_post_compaction_percent must be greater than 0 and at most 100"
)

// validateCompactionSegmentsConfig checks the compaction_segments thresholds. The
// percentages use a negated in-range test so NaN and infinity fail without their
// own branches.
func validateCompactionSegmentsConfig(problems *validationProblems, cfg SegmentedCompactionPolicy) {
	if cfg.MaxSegments < 1 || cfg.MaxSegments > maxSegmentCount {
		problems.addUnsafe(fmt.Sprintf(compactionSegmentsMaxCountFormat, maxSegmentCount))
	}
	if !(cfg.MaxChainPercent > 0 && cfg.MaxChainPercent <= 100) {
		problems.addUnsafe(compactionSegmentsMaxChainPercentMessage)
	}
	if !(cfg.MaxPostCompactionPercent > 0 && cfg.MaxPostCompactionPercent <= 100) {
		problems.addUnsafe(compactionSegmentsMaxPostCompactionMessage)
	}
}
