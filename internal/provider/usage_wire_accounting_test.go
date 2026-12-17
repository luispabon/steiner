package provider

import (
	"encoding/json"
	"testing"
)

func TestWireUsageStats(t *testing.T) {
	tests := []struct {
		name              string
		params            wireUsageStatsParams
		wantPrompt        int
		wantCompletion    int
		wantTotal         int
		wantReasoning     int
		wantCacheRead     int
		wantCacheCreation int
		wantCacheReported bool
		wantCost          *float64
	}{
		{
			name: "openai absent cache keeps reported total",
			params: wireUsageStatsParams{
				PromptTokens:     10,
				CompletionTokens: 4,
				TotalTokens:      14,
			},
			wantPrompt:     10,
			wantCompletion: 4,
			wantTotal:      14,
		},
		{
			name: "openai cache fields stay out of prompt and total",
			params: wireUsageStatsParams{
				PromptTokens:     10,
				CompletionTokens: 4,
				TotalTokens:      14,
				CacheRead:        intPtr(6),
				CacheWrite:       intPtr(3),
				CacheReported:    true,
			},
			wantPrompt:        10,
			wantCompletion:    4,
			wantTotal:         14,
			wantCacheRead:     6,
			wantCacheCreation: 3,
			wantCacheReported: true,
		},
		{
			name: "anthropic cache fields add to prompt and summed total",
			params: wireUsageStatsParams{
				PromptTokens:         10,
				CompletionTokens:     4,
				TotalTokens:          99,
				CacheRead:            intPtr(6),
				CacheWrite:           intPtr(3),
				CacheReported:        true,
				IncludeCacheInPrompt: true,
			},
			wantPrompt:        19,
			wantCompletion:    4,
			wantTotal:         23,
			wantCacheRead:     6,
			wantCacheCreation: 3,
			wantCacheReported: true,
		},
		{
			name: "anthropic reported zero cache is kept and reported",
			params: wireUsageStatsParams{
				PromptTokens:         10,
				CompletionTokens:     4,
				CacheRead:            intPtr(0),
				CacheWrite:           intPtr(0),
				CacheReported:        true,
				IncludeCacheInPrompt: true,
			},
			wantPrompt:        10,
			wantCompletion:    4,
			wantTotal:         14,
			wantCacheReported: true,
		},
		{
			name: "anthropic single cache component adds to prompt",
			params: wireUsageStatsParams{
				PromptTokens:         10,
				CompletionTokens:     4,
				CacheRead:            intPtr(5),
				CacheReported:        true,
				IncludeCacheInPrompt: true,
			},
			wantPrompt:        15,
			wantCompletion:    4,
			wantTotal:         19,
			wantCacheRead:     5,
			wantCacheReported: true,
		},
		{
			name: "cache reported flag passes through without cache fields",
			params: wireUsageStatsParams{
				PromptTokens:     10,
				CompletionTokens: 4,
				TotalTokens:      14,
				CacheReported:    true,
			},
			wantPrompt:        10,
			wantCompletion:    4,
			wantTotal:         14,
			wantCacheReported: true,
		},
		{
			name: "positive reasoning is kept",
			params: wireUsageStatsParams{
				PromptTokens:     10,
				CompletionTokens: 9,
				TotalTokens:      19,
				ReasoningTokens:  4,
			},
			wantPrompt:     10,
			wantCompletion: 9,
			wantTotal:      19,
			wantReasoning:  4,
		},
		{
			name: "negative reasoning clamps to zero",
			params: wireUsageStatsParams{
				PromptTokens:     10,
				CompletionTokens: 9,
				TotalTokens:      19,
				ReasoningTokens:  -3,
			},
			wantPrompt:     10,
			wantCompletion: 9,
			wantTotal:      19,
		},
		{
			name: "numeric cost is decoded",
			params: wireUsageStatsParams{
				PromptTokens:     1,
				CompletionTokens: 1,
				TotalTokens:      2,
				Cost:             json.RawMessage(`0.00042`),
			},
			wantPrompt:     1,
			wantCompletion: 1,
			wantTotal:      2,
			wantCost:       floatPtr(0.00042),
		},
		{
			name: "zero cost is decoded",
			params: wireUsageStatsParams{
				PromptTokens:     1,
				CompletionTokens: 1,
				TotalTokens:      2,
				Cost:             json.RawMessage(`0`),
			},
			wantPrompt:     1,
			wantCompletion: 1,
			wantTotal:      2,
			wantCost:       floatPtr(0),
		},
		{
			name: "nil cost stays nil",
			params: wireUsageStatsParams{
				PromptTokens:     1,
				CompletionTokens: 1,
				TotalTokens:      2,
			},
			wantPrompt:     1,
			wantCompletion: 1,
			wantTotal:      2,
		},
		{
			name: "null cost stays nil",
			params: wireUsageStatsParams{
				PromptTokens:     1,
				CompletionTokens: 1,
				TotalTokens:      2,
				Cost:             json.RawMessage(`null`),
			},
			wantPrompt:     1,
			wantCompletion: 1,
			wantTotal:      2,
		},
		{
			name: "non-numeric cost stays nil",
			params: wireUsageStatsParams{
				PromptTokens:     1,
				CompletionTokens: 1,
				TotalTokens:      2,
				Cost:             json.RawMessage(`{"total":0.5}`),
			},
			wantPrompt:     1,
			wantCompletion: 1,
			wantTotal:      2,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := wireUsageStats(tt.params)
			if got.PromptTokens != tt.wantPrompt {
				t.Errorf("PromptTokens = %d, want %d", got.PromptTokens, tt.wantPrompt)
			}
			if got.CompletionTokens != tt.wantCompletion {
				t.Errorf("CompletionTokens = %d, want %d", got.CompletionTokens, tt.wantCompletion)
			}
			if got.TotalTokens != tt.wantTotal {
				t.Errorf("TotalTokens = %d, want %d", got.TotalTokens, tt.wantTotal)
			}
			if got.ReasoningTokens != tt.wantReasoning {
				t.Errorf("ReasoningTokens = %d, want %d", got.ReasoningTokens, tt.wantReasoning)
			}
			if got.CacheReadInputTokens != tt.wantCacheRead {
				t.Errorf("CacheReadInputTokens = %d, want %d", got.CacheReadInputTokens, tt.wantCacheRead)
			}
			if got.CacheCreationInputTokens != tt.wantCacheCreation {
				t.Errorf("CacheCreationInputTokens = %d, want %d", got.CacheCreationInputTokens, tt.wantCacheCreation)
			}
			if got.CacheReported != tt.wantCacheReported {
				t.Errorf("CacheReported = %v, want %v", got.CacheReported, tt.wantCacheReported)
			}
			if !costPtrEqual(got.CostUSD, tt.wantCost) {
				t.Errorf("CostUSD = %v, want %v", got.CostUSD, tt.wantCost)
			}
		})
	}
}
