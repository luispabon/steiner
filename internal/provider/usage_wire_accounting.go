package provider

import "encoding/json"

// wireUsageStatsParams carries the provider-specific pieces shared by every
// wire usage conversion. Cache fields are presence-aware pointers so a
// reported zero stays distinct from an absent field; Cost is raw so a
// provider-specific shape cannot fail the decode.
type wireUsageStatsParams struct {
	PromptTokens     int
	CompletionTokens int
	// TotalTokens is the provider-reported total. IncludeCacheInPrompt
	// providers sum their own input and output components instead.
	TotalTokens     int
	ReasoningTokens int
	CacheRead       *int
	CacheWrite      *int
	CacheReported   bool
	// IncludeCacheInPrompt adds the cache components to PromptTokens for
	// providers whose input tokens exclude the cached portion. Their total is
	// then the summed prompt and completion tokens.
	IncludeCacheInPrompt bool
	Cost                 json.RawMessage
}

// wireUsageStats normalizes one provider usage object into UsageStats. It owns
// the cache presence, reasoning clamp, total and cost rules shared by the
// Anthropic, claudesub, OpenAI and Responses usage decodes.
func wireUsageStats(p wireUsageStatsParams) *UsageStats {
	stats := &UsageStats{
		PromptTokens:     p.PromptTokens,
		CompletionTokens: p.CompletionTokens,
		ReasoningTokens:  clampReasoningTokens(p.ReasoningTokens),
		TotalTokens:      p.TotalTokens,
		CacheReported:    p.CacheReported,
		CostUSD:          usageCostUSD(p.Cost),
	}
	if p.CacheRead != nil {
		stats.CacheReadInputTokens = *p.CacheRead
		if p.IncludeCacheInPrompt {
			stats.PromptTokens += *p.CacheRead
		}
	}
	if p.CacheWrite != nil {
		stats.CacheCreationInputTokens = *p.CacheWrite
		if p.IncludeCacheInPrompt {
			stats.PromptTokens += *p.CacheWrite
		}
	}
	if p.IncludeCacheInPrompt {
		stats.TotalTokens = stats.PromptTokens + stats.CompletionTokens
	}
	return stats
}
