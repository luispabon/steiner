package modelcatalog

import (
	"context"
	"errors"
	"net/http"
	"sort"
	"strings"

	"github.com/luispabon/steiner/internal/config"
	"github.com/luispabon/steiner/internal/provider"
)

const claudeSubscriptionCatalogBaseURL = "claude-subscription://local"

var claudeSubscriptionCatalogDiscover = provider.DiscoverClaudeSubscriptionModels

// codexCatalogClientVersion is the Codex client version reported during catalog
// discovery. Codex gates catalog models on a compatible client version, so
// discovery sends this fixed value instead of Steiner's build version ("dev"
// for local builds).
const codexCatalogClientVersion = "0.153.0"

// NewRuntimeService creates the shared model catalog service and its provider
// endpoints. Discovery-disabled configurations retain a usable service and
// popularity store, but do not expose endpoints or perform discovery work.
func NewRuntimeService(cfg *config.Config, httpClient *http.Client) (*Service, []Endpoint, *Store) {
	popularity := NewStore("")
	enabled := cfg != nil && cfg.Models.DiscoveryEnabled
	cache := NewCache("")

	dispatcher := func(providerType string, client *http.Client) (Enumerator, error) {
		if providerType == string(config.ProviderTypeCodex) {
			return NewCodexEnumerator(client, codexCatalogClientVersion, codexCatalogCredentials), nil
		}
		if providerType == string(config.ProviderTypeClaudeSubscription) {
			return NewClaudeSubscriptionEnumerator(func(ctx context.Context) ([]DiscoveredModel, error) {
				models, err := claudeSubscriptionCatalogDiscover(ctx)
				if err != nil {
					return nil, err
				}
				converted := make([]DiscoveredModel, 0, len(models))
				for _, model := range models {
					converted = append(converted, DiscoveredModel{
						ID: model.ID, DisplayName: model.DisplayName, Description: model.Description,
						SupportedEfforts: model.SupportedEfforts,
					})
				}
				return converted, nil
			}), nil
		}
		return DefaultDispatcher(providerType, client)
	}
	service := NewService(dispatcher, cache, popularity, httpClient, enabled)
	if !enabled || cfg == nil {
		return service, nil, popularity
	}

	aliases := make([]string, 0, len(cfg.Providers))
	for alias := range cfg.Providers {
		aliases = append(aliases, alias)
	}
	sort.Strings(aliases)
	endpoints := make([]Endpoint, 0, len(aliases))
	for _, alias := range aliases {
		providerCfg := cfg.Providers[alias]
		if !SupportsType(providerCfg.Type) {
			continue
		}
		providerCfg = provider.ResolveProviderConfig(providerCfg)
		providerCfg.BaseURL = strings.TrimSpace(providerCfg.BaseURL)
		endpoint := Endpoint{Alias: alias, Type: string(providerCfg.Type), BaseURL: providerCfg.BaseURL, APIKey: providerCfg.APIKey, Headers: cloneStringMap(providerCfg.Headers)}
		if providerCfg.Type == config.ProviderTypeClaudeSubscription {
			endpoint.BaseURL = claudeSubscriptionCatalogBaseURL
		}
		if providerCfg.Type == config.ProviderTypeCodex {
			// Codex discovery always lists against the ChatGPT backend: the cached
			// fingerprint must not follow the configured host or the token's
			// exchanged API key.
			endpoint.BaseURL = provider.CodexChatGPTBackendURL
			endpoint.Prepare = func(ctx context.Context) (Endpoint, error) {
				return prepareCodexCatalogEndpoint(ctx, endpoint)
			}
		}
		endpoints = append(endpoints, endpoint)
	}
	return service, endpoints, popularity
}

// CatalogConfigCopy returns a copy of cfg whose subscription providers point at
// their catalog base URLs, matching the fingerprints stored in the catalog cache.
// The runtime config is left untouched.
func CatalogConfigCopy(cfg *config.Config) *config.Config {
	if cfg == nil {
		return nil
	}
	copied := *cfg
	copied.Providers = make(map[string]config.ProviderConfig, len(cfg.Providers))
	for alias, providerCfg := range cfg.Providers {
		providerCfg = provider.ResolveProviderConfig(providerCfg)
		if providerCfg.Type == config.ProviderTypeClaudeSubscription {
			providerCfg.BaseURL = claudeSubscriptionCatalogBaseURL
		}
		if providerCfg.Type == config.ProviderTypeCodex {
			providerCfg.BaseURL = provider.CodexChatGPTBackendURL
		}
		providerCfg.BaseURL = strings.TrimSpace(providerCfg.BaseURL)
		copied.Providers[alias] = providerCfg
	}
	return &copied
}

// prepareCodexCatalogEndpoint refreshes persisted OAuth and keeps the listing
// host on the ChatGPT backend. Token load, refresh, and auth failures abort the
// refresh rather than listing with stale credentials.
func prepareCodexCatalogEndpoint(ctx context.Context, endpoint Endpoint) (Endpoint, error) {
	if _, err := provider.ResolveCodexAuth(ctx, nil); err != nil {
		return endpoint, err
	}
	endpoint.BaseURL = provider.CodexChatGPTBackendURL
	return endpoint, nil
}

func codexCatalogCredentials(ctx context.Context) (string, string, error) {
	auth, err := provider.ResolveCodexAuth(ctx, nil)
	if err != nil {
		return "", "", err
	}
	if auth.AccountID == "" {
		return "", "", errors.New("codex token missing ChatGPT account metadata")
	}
	return auth.AccessToken, auth.AccountID, nil
}

func cloneStringMap(src map[string]string) map[string]string {
	dst := make(map[string]string, len(src))
	for key, value := range src {
		dst[key] = value
	}
	return dst
}
