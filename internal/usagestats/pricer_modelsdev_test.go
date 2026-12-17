package usagestats

import (
	"context"
	"reflect"
	"testing"

	"github.com/luispabon/steiner/internal/config"
	"github.com/luispabon/steiner/internal/metadata"
	"github.com/luispabon/steiner/internal/provider"
)

func TestModelPriceRatesCopiesPrice(t *testing.T) {
	tests := []struct {
		name  string
		price metadata.ModelPrice
		want  Rates
	}{
		{
			name:  "base rates only",
			price: metadata.ModelPrice{Input: 3, Output: 15},
			want:  Rates{Input: 3, Output: 15},
		},
		{
			name: "cache rates",
			price: metadata.ModelPrice{
				Input: 1, Output: 2, CacheRead: floatPtr(0.1), CacheWrite: floatPtr(0.2),
			},
			want: Rates{Input: 1, Output: 2, CacheRead: floatPtr(0.1), CacheWrite: floatPtr(0.2)},
		},
		{
			name: "context tiers",
			price: metadata.ModelPrice{
				Input: 1, Output: 2,
				Tiers: []metadata.PriceTier{{Size: 272000, Input: floatPtr(2), Output: floatPtr(3)}},
			},
			want: Rates{
				Input: 1, Output: 2,
				Tiers: []RateTier{{Size: 272000, Input: floatPtr(2), Output: floatPtr(3)}},
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := modelPriceRates(tt.price)
			if !reflect.DeepEqual(got, tt.want) {
				t.Fatalf("modelPriceRates() = %#v, want %#v", got, tt.want)
			}
		})
	}
}

// modelPriceResult is one scripted answer for recordingLookup.
type modelPriceResult struct {
	price     *metadata.ModelPrice
	available bool
}

// recordingLookup returns a ModelPriceLookup that records how often it is
// called and answers from a per-call plan, falling back to the last result.
func recordingLookup(calls *int, results ...modelPriceResult) ModelPriceLookup {
	return func(string, config.ProviderType, string) (*metadata.ModelPrice, bool) {
		index := min(*calls, len(results)-1)
		(*calls)++
		return results[index].price, results[index].available
	}
}

func TestModelPricerMemoizesPricedModels(t *testing.T) {
	calls := 0
	price := &metadata.ModelPrice{Input: 3, Output: 15}
	pricer := NewModelPricer(recordingLookup(&calls, modelPriceResult{price: price, available: true}))
	obs := Observation{
		ProviderAlias: "alpha", ProviderType: string(config.ProviderTypeAnthropic),
		ConfiguredProviderType: string(config.ProviderTypeAnthropic), BackendModelID: "claude-sonnet-5-5",
	}

	for i := 0; i < 2; i++ {
		rates, ok := pricer.Price(obs)
		if !ok || rates.Input != 3 || rates.Output != 15 {
			t.Fatalf("call %d rates = (%#v, %t), want the fixture rates", i, rates, ok)
		}
	}
	if calls != 1 {
		t.Fatalf("lookup calls = %d, want 1 after memoizing the model", calls)
	}

	// A different model is a different key and pays one more lookup.
	obs.BackendModelID = "other"
	if _, ok := pricer.Price(obs); !ok {
		t.Fatal("second model ok = false, want true")
	}
	if calls != 2 {
		t.Fatalf("lookup calls = %d, want 2 after a second model", calls)
	}
}

func TestModelPricerMemoizesUnpricedModels(t *testing.T) {
	calls := 0
	pricer := NewModelPricer(recordingLookup(&calls, modelPriceResult{available: true}))
	obs := Observation{
		ProviderAlias: "alpha", ProviderType: string(config.ProviderTypeOllama),
		ConfiguredProviderType: string(config.ProviderTypeOllama), BackendModelID: "llama3",
	}

	for i := 0; i < 2; i++ {
		if rates, ok := pricer.Price(obs); ok || !reflect.DeepEqual(rates, Rates{}) {
			t.Fatalf("call %d = (%#v, %t), want unpriced", i, rates, ok)
		}
	}
	if calls != 1 {
		t.Fatalf("lookup calls = %d, want 1 for a consulted index with no price", calls)
	}
}

func TestModelPricerDoesNotMemoizeUnavailableIndex(t *testing.T) {
	calls := 0
	price := &metadata.ModelPrice{Input: 1, Output: 2}
	pricer := NewModelPricer(recordingLookup(&calls,
		modelPriceResult{available: false},
		modelPriceResult{price: price, available: true},
	))
	obs := Observation{
		ProviderAlias: "alpha", ProviderType: string(config.ProviderTypeOpenAI),
		ConfiguredProviderType: string(config.ProviderTypeOpenAI), BackendModelID: "gpt-6-luna",
	}

	if _, ok := pricer.Price(obs); ok {
		t.Fatal("first call ok = true, want unpriced while models.dev is unavailable")
	}
	rates, ok := pricer.Price(obs)
	if !ok || rates.Input != 1 || rates.Output != 2 {
		t.Fatalf("second call = (%#v, %t), want the price once metadata is available", rates, ok)
	}
	if calls != 2 {
		t.Fatalf("lookup calls = %d, want 2 because the unavailable result must not be cached", calls)
	}
}

func TestModelPricerNilLookup(t *testing.T) {
	pricer := NewModelPricer(nil)
	if rates, ok := pricer.Price(Observation{}); ok || !reflect.DeepEqual(rates, Rates{}) {
		t.Fatalf("nil lookup = (%#v, %t), want unpriced", rates, ok)
	}
	var nilPricer *modelPricer
	if _, ok := nilPricer.Price(Observation{}); ok {
		t.Fatal("nil pricer ok = true, want unpriced")
	}
}

// pricingFixture prices one model under the anthropic profile and one through
// an openrouter-style namespaced ID.
const pricingFixture = `{
  "anthropic": {
    "models": { "claude-sonnet-5-5": { "cost": { "input": 3, "output": 15 } } }
  },
  "openrouter": {
    "models": { "anthropic/claude-sonnet-5-5": { "cost": { "input": 3.2, "output": 16 } } }
  }
}`

// TestModelPricerUsesConfiguredProviderType proves pricing follows the
// configured provider profile, matching context-window resolution, not the
// effective type a transport override can change.
func TestModelPricerUsesConfiguredProviderType(t *testing.T) {
	resolver := provider.NewResolver(provider.ResolverOptions{ModelsDev: func(context.Context) metadata.LoadResult {
		return metadata.LoadResult{Data: []byte(pricingFixture)}
	}})
	<-resolver.WarmModelsDev(context.Background())
	pricer := NewModelPricer(resolver.ModelPrice)

	tests := []struct {
		name string
		obs  Observation
		want Rates
		ok   bool
	}{
		{
			name: "generic alias overridden to anthropic prices as generic",
			obs: Observation{
				ProviderAlias: "mybox", ProviderType: string(config.ProviderTypeAnthropic),
				ConfiguredProviderType: string(config.ProviderTypeOpenAICompat), BackendModelID: "claude-sonnet-5-5",
			},
		},
		{
			name: "generic alias naming a models.dev provider stays priced",
			obs: Observation{
				ProviderAlias: "openrouter", ProviderType: string(config.ProviderTypeAnthropic),
				ConfiguredProviderType: string(config.ProviderTypeLiteLLM), BackendModelID: "anthropic/claude-sonnet-5-5",
			},
			want: Rates{Input: 3.2, Output: 16},
			ok:   true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rates, ok := pricer.Price(tt.obs)
			if ok != tt.ok || !reflect.DeepEqual(rates, tt.want) {
				t.Fatalf("Price() = (%#v, %t), want (%#v, %t)", rates, ok, tt.want, tt.ok)
			}
		})
	}
}
