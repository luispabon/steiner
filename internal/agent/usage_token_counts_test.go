package agent

import (
	"testing"

	"github.com/luispabon/steiner/internal/provider"
)

func TestUsageTokenCounts(t *testing.T) {
	tests := []struct {
		name         string
		usage        *provider.UsageStats
		wantInput    int
		wantRead     int
		wantCreate   int
		wantReported int
	}{
		{name: "nil usage"},
		{name: "provider reported no cache data", usage: &provider.UsageStats{PromptTokens: 100}, wantInput: 100},
		{name: "cache flag with zero tokens reports the prompt total", usage: &provider.UsageStats{PromptTokens: 100, CacheReported: true}, wantInput: 100, wantReported: 100},
		{name: "positive cache tokens infer reporting", usage: &provider.UsageStats{PromptTokens: 100, CacheReadInputTokens: 60, CacheCreationInputTokens: 10}, wantInput: 30, wantRead: 60, wantCreate: 10, wantReported: 100},
		{name: "cache tokens beyond the prompt total floor input at zero", usage: &provider.UsageStats{PromptTokens: 20, CacheReadInputTokens: 30, CacheReported: true}, wantRead: 30, wantReported: 30},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			input, read, create, reported := UsageTokenCounts(tc.usage)
			if input != tc.wantInput || read != tc.wantRead || create != tc.wantCreate || reported != tc.wantReported {
				t.Errorf("UsageTokenCounts() = (%d, %d, %d, %d), want (%d, %d, %d, %d)",
					input, read, create, reported, tc.wantInput, tc.wantRead, tc.wantCreate, tc.wantReported)
			}
		})
	}
}
