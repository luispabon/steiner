package usagestats

import (
	"sync"

	"github.com/luispabon/steiner/internal/config"
	"github.com/luispabon/steiner/internal/metadata"
)

// ModelPriceLookup resolves one model's models.dev price. available is false
// when the models.dev index could not be consulted yet, as opposed to a
// consulted index carrying no price for the model.
type ModelPriceLookup func(providerAlias string, providerType config.ProviderType, backendModelID string) (*metadata.ModelPrice, bool)

// modelPricer implements Pricer from models.dev prices served by the session's
// model resolver, so pricing shares the resolver's single models.dev index.
// Results are memoized per provider and model; an unavailable index is never
// memoized, so calls recorded before the warm-up finishes can still be priced
// later while the negative model lookup stays cached.
type modelPricer struct {
	lookup ModelPriceLookup

	mu     sync.Mutex
	prices map[modelPriceKey]modelPrice
}

type modelPriceKey struct {
	providerAlias          string
	configuredProviderType string
	backendModelID         string
}

// modelPrice is a memoized outcome: rates apply only when priced is true.
type modelPrice struct {
	rates  Rates
	priced bool
}

// NewModelPricer returns a pricer that calls lookup for models.dev prices.
func NewModelPricer(lookup ModelPriceLookup) Pricer {
	return &modelPricer{lookup: lookup, prices: make(map[modelPriceKey]modelPrice)}
}

// Price implements Pricer. It keys on the configured provider type, the same
// source context-window resolution uses, because a transport override can
// change the effective type without changing which models.dev profile applies
// to the alias.
func (p *modelPricer) Price(obs Observation) (Rates, bool) {
	if p == nil || p.lookup == nil {
		return Rates{}, false
	}
	key := modelPriceKey{
		providerAlias:          obs.ProviderAlias,
		configuredProviderType: obs.ConfiguredProviderType,
		backendModelID:         obs.BackendModelID,
	}
	p.mu.Lock()
	cached, ok := p.prices[key]
	p.mu.Unlock()
	if ok {
		return cached.rates, cached.priced
	}

	price, available := p.lookup(obs.ProviderAlias, config.ProviderType(obs.ConfiguredProviderType), obs.BackendModelID)
	if !available {
		return Rates{}, false
	}
	entry := modelPrice{priced: price != nil}
	if price != nil {
		entry.rates = modelPriceRates(*price)
	}
	p.mu.Lock()
	p.prices[key] = entry
	p.mu.Unlock()
	return entry.rates, entry.priced
}

// modelPriceRates converts a models.dev price into per-million-token rates for
// one call, copying the context tiers so a caller cannot mutate the cached
// price.
func modelPriceRates(price metadata.ModelPrice) Rates {
	rates := Rates{
		Input:      price.Input,
		Output:     price.Output,
		CacheRead:  price.CacheRead,
		CacheWrite: price.CacheWrite,
	}
	if len(price.Tiers) > 0 {
		rates.Tiers = make([]RateTier, 0, len(price.Tiers))
		for _, tier := range price.Tiers {
			rates.Tiers = append(rates.Tiers, RateTier{
				Size:       tier.Size,
				Input:      tier.Input,
				Output:     tier.Output,
				CacheRead:  tier.CacheRead,
				CacheWrite: tier.CacheWrite,
			})
		}
	}
	return rates
}
