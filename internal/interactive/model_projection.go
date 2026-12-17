package interactive

import (
	"slices"
	"strings"

	"github.com/luispabon/steiner/internal/config"
)

// ModelProjection holds the model lookup tables the TUI derives from the
// configured model definitions. Every field is nil when no models are defined.
type ModelProjection struct {
	// AliasNames lists the model aliases in sorted order.
	AliasNames []string
	// BackendAliases maps each model's backend ID to its alias.
	BackendAliases map[string]string
	// ContextSizes maps each alias with a positive context window to that window.
	ContextSizes map[string]int
	// BaseURLs maps each alias whose provider is configured to that provider's base URL.
	BaseURLs map[string]string
	// ProviderNames maps each alias whose provider is configured to the provider name.
	ProviderNames map[string]string
}

// BuildModelProjection derives a ModelProjection from cfg in one pass over the
// model definitions.
func BuildModelProjection(cfg config.Config) ModelProjection {
	defs := cfg.Models.Definitions
	if len(defs) == 0 {
		return ModelProjection{}
	}
	p := ModelProjection{
		AliasNames:     make([]string, 0, len(defs)),
		BackendAliases: make(map[string]string, len(defs)),
		ContextSizes:   make(map[string]int, len(defs)),
		BaseURLs:       make(map[string]string, len(defs)),
		ProviderNames:  make(map[string]string, len(defs)),
	}
	for alias, model := range defs {
		p.AliasNames = append(p.AliasNames, alias)
		p.BackendAliases[model.ID] = alias
		if model.Advanced.Limits.ContextWindow > 0 {
			p.ContextSizes[alias] = model.Advanced.Limits.ContextWindow
		}
		if provider, ok := cfg.Providers[model.Provider]; ok {
			p.BaseURLs[alias] = provider.BaseURL
			p.ProviderNames[alias] = model.Provider
		}
	}
	slices.Sort(p.AliasNames)
	return p
}

// ResumedModelState returns the model alias and provider details the TUI
// seeds after a session load, so the sidebar and status bar show the restored
// model before any event arrives. An empty alias resolves to the profile
// default model.
func ResumedModelState(cfg config.Config, alias string) (resolvedAlias, baseURL, providerName string) {
	resolvedAlias = strings.TrimSpace(alias)
	if resolvedAlias == "" {
		resolvedAlias = strings.TrimSpace(cfg.Models.Effective.DefaultModel)
	}
	if resolvedAlias == "" {
		return "", "", ""
	}
	projection := BuildModelProjection(cfg)
	if provider, ok := projection.ProviderNames[resolvedAlias]; ok {
		return resolvedAlias, projection.BaseURLs[resolvedAlias], provider
	}
	// Raw provider/model references are not model definitions, so the
	// projection cannot resolve them.
	model, _ := config.ResolveModelConfig(&cfg, resolvedAlias)
	if provider, ok := cfg.Providers[model.Provider]; ok {
		return resolvedAlias, provider.BaseURL, model.Provider
	}
	return resolvedAlias, "", ""
}

// SortedProfileNames returns the profile names in sorted order. It returns an
// empty, non-nil slice when profiles is empty.
func SortedProfileNames(profiles map[string]config.ModelProfile) []string {
	names := make([]string, 0, len(profiles))
	for name := range profiles {
		names = append(names, name)
	}
	slices.Sort(names)
	return names
}
