package delegation

import (
	"fmt"
	"strings"
	"sync"

	"github.com/luispabon/steiner/internal/output"
	"github.com/luispabon/steiner/internal/provider"
)

// buildModelResolver returns a function that resolves a model alias to its provider and model metadata.
// The parent SessionID passed to ProviderFactory is transport affinity for the
// parent run (including OpenCode's X-Opencode-Session); child and advisor
// PromptCacheKeys remain separately scoped by their agent type.
func buildModelResolver(deps DelegateDeps) func(string) (provider.Provider, provider.ResolvedModel, error) {
	return buildModelResolverWithResolve(deps, deps.ResolveModel)
}

// buildModelResolverWithResolve wraps resolve (backed by the session's
// memoized, single-flight provider.Resolver) with warning-emission dedup:
// each alias's warnings are emitted at most once per call to this function
// (i.e. once per registry build), even though the underlying resolve may be
// called again on cache miss.
func buildModelResolverWithResolve(deps DelegateDeps, resolve func(string) (provider.ResolvedModel, error)) func(string) (provider.Provider, provider.ResolvedModel, error) {
	var warned sync.Map
	return func(alias string) (provider.Provider, provider.ResolvedModel, error) {
		alias = strings.TrimSpace(alias)
		resolved, err := resolve(alias)
		if err != nil {
			return nil, provider.ResolvedModel{}, err
		}
		if _, loaded := warned.LoadOrStore(alias, struct{}{}); !loaded {
			emitModelWarnings(deps.Events, resolved)
		}
		if deps.ProviderFactory == nil {
			return deps.Provider, resolved, nil
		}
		p, err := deps.ProviderFactory(resolved, deps.SessionID)
		if err != nil {
			return nil, provider.ResolvedModel{}, err
		}
		return p, resolved, nil
	}
}

func emitModelWarnings(events output.EventSink, model provider.ResolvedModel) {
	if events == nil {
		return
	}
	for _, warning := range model.Warnings {
		events.Emit(output.NewConfigWarningEvent(warning))
	}
}

func resolveToolProvider(current provider.Provider, currentModel provider.ResolvedModel, target provider.ResolvedModel, providerFactory func(provider.ResolvedModel, string) (provider.Provider, error), sessionID string) (provider.Provider, error) {
	if providerFactory != nil {
		// Keep parent SessionID as transport affinity; advisor's PromptCacheKey
		// is allocated separately and is not a replacement for this ID.
		return buildOwnedProvider(providerFactory, target, sessionID)
	}
	if current != nil && currentModel.ProviderAlias == target.ProviderAlias && currentModel.EffectiveProviderType == target.EffectiveProviderType {
		return current, nil
	}
	return nil, fmt.Errorf("provider factory is required for advisor model %q", target.Alias)
}
