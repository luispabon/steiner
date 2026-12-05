package config

import (
	"fmt"
)

func validateSearchConfig(problems *validationProblems, cfg SearchConfig) {
	if cfg.Backend == "" {
		return
	}

	validBackends := map[string]bool{
		"kagi":    true,
		"brave":   true,
		"searxng": true,
	}
	if !validBackends[cfg.Backend] {
		problems.addUnsafe(fmt.Sprintf("search.backend %q is not supported", cfg.Backend))
		return
	}

	switch cfg.Backend {
	case "kagi":
		if cfg.KagiAPIKey == "" {
			problems.add("search.backend is \"kagi\" but kagi_api_key is not set")
		}
	case "brave":
		if cfg.BraveAPIKey == "" {
			problems.add("search.backend is \"brave\" but brave_api_key is not set")
		}
	case "searxng":
		if cfg.SearxngURL == "" {
			problems.add("search.backend is \"searxng\" but search.searxng_url is not set")
		}
	}
}
