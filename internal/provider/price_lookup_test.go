package provider

import (
	"context"
	"reflect"
	"sync/atomic"
	"testing"

	"github.com/luispabon/steiner/internal/config"
	"github.com/luispabon/steiner/internal/metadata"
)

// priceLookupFixture is a models.dev-shaped document covering a named
// provider, an openrouter-style namespaced model ID, a model with no cost, and
// an all-zero (free) model.
const priceLookupFixture = `{
  "anthropic": {
    "npm": "@ai-sdk/anthropic",
    "models": {
      "claude-sonnet-5-5": {
        "cost": { "input": 3, "output": 15, "cache_read": 0.3, "cache_write": 3.75 }
      },
      "claude-free": { "cost": { "input": 0, "output": 0 } },
      "claude-no-cost": { "limit": { "context": 200000, "output": 8192 } }
    }
  },
  "openai": {
    "npm": "@ai-sdk/openai",
    "models": {
      "gpt-6-luna": {
        "cost": {
          "input": 0.1,
          "output": 0.5,
          "cache_read": 0.01,
          "cache_write": 0.125,
          "tiers": [
            { "input": 0.2, "output": 0.75, "tier": { "type": "context", "size": 272000 } }
          ]
        }
      },
      "shared-model": { "cost": { "input": 1, "output": 2 } }
    }
  },
  "openrouter": {
    "npm": "@openrouter/ai-sdk-provider",
    "models": {
      "anthropic/claude-sonnet-5-5": { "cost": { "input": 3.2, "output": 16 } },
      "shared-model": { "cost": { "input": 9, "output": 18 } }
    }
  }
}`

func pricePtr(v float64) *float64 { return &v }

func TestLookupModelPrice(t *testing.T) {
	idx := metadata.ParseIndex([]byte(priceLookupFixture))
	if idx.Malformed() {
		t.Fatal("fixture parsed as malformed")
	}

	anthropicPrice := &metadata.ModelPrice{
		Input: 3, Output: 15, CacheRead: pricePtr(0.3), CacheWrite: pricePtr(3.75),
	}
	openAIPrice := &metadata.ModelPrice{
		Input: 0.1, Output: 0.5, CacheRead: pricePtr(0.01), CacheWrite: pricePtr(0.125),
		Tiers: []metadata.PriceTier{{
			Size: 272000, Input: pricePtr(0.2), Output: pricePtr(0.75),
		}},
	}

	tests := []struct {
		name          string
		providerAlias string
		providerType  config.ProviderType
		modelID       string
		want          *metadata.ModelPrice
	}{
		{
			name:          "claude_subscription uses the anthropic provider key",
			providerAlias: "claude",
			providerType:  config.ProviderTypeClaudeSubscription,
			modelID:       "claude-sonnet-5-5",
			want:          anthropicPrice,
		},
		{
			name:          "anthropic uses its fixed provider key",
			providerAlias: "anthropic",
			providerType:  config.ProviderTypeAnthropic,
			modelID:       "claude-sonnet-5-5",
			want:          anthropicPrice,
		},
		{
			name:          "openai keeps context tiers",
			providerAlias: "openai",
			providerType:  config.ProviderTypeOpenAI,
			modelID:       "gpt-6-luna",
			want:          openAIPrice,
		},
		{
			name:          "codex resolves under the openai provider key",
			providerAlias: "codex",
			providerType:  config.ProviderTypeCodex,
			modelID:       "gpt-6-luna",
			want:          openAIPrice,
		},
		{
			name:          "openrouter namespaced model ID",
			providerAlias: "openrouter",
			providerType:  config.ProviderTypeOpenRouter,
			modelID:       "anthropic/claude-sonnet-5-5",
			want:          &metadata.ModelPrice{Input: 3.2, Output: 16},
		},
		{
			name:          "generic alias matching a provider key wins the strict lookup",
			providerAlias: "openrouter",
			providerType:  config.ProviderTypeLiteLLM,
			modelID:       "anthropic/claude-sonnet-5-5",
			want:          &metadata.ModelPrice{Input: 3.2, Output: 16},
		},
		{
			name:          "generic alias merging across providers is unpriced",
			providerAlias: "mybox",
			providerType:  config.ProviderTypeOllama,
			modelID:       "shared-model",
			want:          nil,
		},
		{
			name:          "generic alias whose model has one provider entry is still unpriced",
			providerAlias: "mybox",
			providerType:  config.ProviderTypeOpenAICompat,
			modelID:       "claude-sonnet-5-5",
			want:          nil,
		},
		{
			name:          "generic alias with no models.dev match is unpriced",
			providerAlias: "ollama",
			providerType:  config.ProviderTypeOllama,
			modelID:       "llama3",
			want:          nil,
		},
		{
			name:          "model without a cost object is unpriced",
			providerAlias: "anthropic",
			providerType:  config.ProviderTypeAnthropic,
			modelID:       "claude-no-cost",
			want:          nil,
		},
		{
			name:          "all-zero cost is a free price, not unpriced",
			providerAlias: "anthropic",
			providerType:  config.ProviderTypeAnthropic,
			modelID:       "claude-free",
			want:          &metadata.ModelPrice{Input: 0, Output: 0},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := lookupModelPrice(idx, tt.providerAlias, tt.providerType, tt.modelID)
			if !reflect.DeepEqual(got, tt.want) {
				t.Fatalf("lookupModelPrice(%q, %q, %q) = %#v, want %#v", tt.providerAlias, tt.providerType, tt.modelID, got, tt.want)
			}
		})
	}
}

func TestLookupModelPriceUnavailable(t *testing.T) {
	if got := lookupModelPrice(nil, "openai", config.ProviderTypeOpenAI, "gpt-6-luna"); got != nil {
		t.Fatalf("nil index price = %#v, want nil", got)
	}
	malformed := metadata.ParseIndex([]byte("not json"))
	if got := lookupModelPrice(malformed, "openai", config.ProviderTypeOpenAI, "gpt-6-luna"); got != nil {
		t.Fatalf("malformed index price = %#v, want nil", got)
	}
}

func TestResolverModelPriceAvailability(t *testing.T) {
	t.Run("warmed index is available", func(t *testing.T) {
		resolver := NewResolver(ResolverOptions{ModelsDev: func(context.Context) metadata.LoadResult {
			return metadata.LoadResult{Data: []byte(priceLookupFixture)}
		}})
		<-resolver.WarmModelsDev(context.Background())
		price, available := resolver.ModelPrice("openai", config.ProviderTypeOpenAI, "gpt-6-luna")
		if !available {
			t.Fatal("available = false, want true for a loaded index")
		}
		if price == nil || price.Input != 0.1 {
			t.Fatalf("price = %#v, want the fixture's gpt-6-luna price", price)
		}
		// A miss on a loaded index is still an available lookup; the price is
		// what is missing, not the index.
		if price, available := resolver.ModelPrice("openai", config.ProviderTypeOpenAI, "absent"); !available || price != nil {
			t.Fatalf("absent model = (%#v, %t), want (nil, true)", price, available)
		}
	})

	t.Run("unloaded index is unavailable and stays unloaded", func(t *testing.T) {
		var loads atomic.Int32
		resolver := NewResolver(ResolverOptions{ModelsDev: func(context.Context) metadata.LoadResult {
			loads.Add(1)
			return metadata.LoadResult{Data: []byte(priceLookupFixture)}
		}})
		price, available := resolver.ModelPrice("openai", config.ProviderTypeOpenAI, "gpt-6-luna")
		if price != nil || available {
			t.Fatalf("unloaded index = (%#v, %t), want (nil, false)", price, available)
		}
		if got := loads.Load(); got != 0 {
			t.Fatalf("loads = %d, want 0: ModelPrice must not start a models.dev load", got)
		}
	})

	t.Run("warm-up load stops with its context", func(t *testing.T) {
		started := make(chan struct{})
		resolver := NewResolver(ResolverOptions{ModelsDev: func(ctx context.Context) metadata.LoadResult {
			close(started)
			<-ctx.Done()
			return metadata.LoadResult{}
		}})
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		done := resolver.WarmModelsDev(ctx)
		<-started
		// Completion tracks the load, not the cancellation: it stays open while
		// the loader is still running.
		select {
		case <-done:
			t.Fatal("warm-up completion closed while its load was still running")
		default:
		}
		cancel()
		<-done
		if price, available := resolver.ModelPrice("openai", config.ProviderTypeOpenAI, "gpt-6-luna"); price != nil || available {
			t.Fatalf("cancelled warm-up = (%#v, %t), want (nil, false)", price, available)
		}
	})

	t.Run("nil resolver is unavailable", func(t *testing.T) {
		var resolver *Resolver
		if price, available := resolver.ModelPrice("openai", config.ProviderTypeOpenAI, "gpt-6-luna"); price != nil || available {
			t.Fatalf("nil resolver = (%#v, %t), want (nil, false)", price, available)
		}
		requireClosedWarmUp(t, "nil resolver", resolver.WarmModelsDev(context.Background()))
		requireClosedWarmUp(t, "resolver without a loader", (&Resolver{}).WarmModelsDev(context.Background()))
	})
}

// requireClosedWarmUp asserts that a warm-up completion signal exists and is
// already closed, so no shutdown can block waiting on it.
func requireClosedWarmUp(t *testing.T, name string, done <-chan struct{}) {
	t.Helper()
	if done == nil {
		t.Fatalf("%s warm-up completion = nil, want a closed channel", name)
	}
	select {
	case <-done:
	default:
		t.Fatalf("%s warm-up completion is open, want closed", name)
	}
}
