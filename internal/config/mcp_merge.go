package config

import (
	"maps"
	"slices"
)

// CloneMCPServerConfig returns a copy of srv with its reference fields cloned.
func CloneMCPServerConfig(srv MCPServerConfig) MCPServerConfig {
	srv.Args = slices.Clone(srv.Args)
	srv.Env = maps.Clone(srv.Env)
	srv.Headers = maps.Clone(srv.Headers)
	srv.AllowedTools = slices.Clone(srv.AllowedTools)
	srv.BlockedTools = slices.Clone(srv.BlockedTools)
	srv.SubAgents = slices.Clone(srv.SubAgents)
	return srv
}

// MergeMCPServers overlays extra servers onto configured servers. Configured
// entries win collisions. It returns sorted names of extra entries skipped due
// to collisions. With no extras, it returns configured unchanged.
func MergeMCPServers(configured, extra map[string]MCPServerConfig) (map[string]MCPServerConfig, []string) {
	if len(extra) == 0 {
		return configured, nil
	}
	merged := make(map[string]MCPServerConfig, len(configured)+len(extra))
	for name, srv := range configured {
		merged[name] = CloneMCPServerConfig(srv)
	}
	names := make([]string, 0, len(extra))
	for name := range extra {
		names = append(names, name)
	}
	slices.Sort(names)
	var skipped []string
	for _, name := range names {
		if _, exists := merged[name]; exists {
			skipped = append(skipped, name)
			continue
		}
		merged[name] = CloneMCPServerConfig(extra[name])
	}
	return merged, skipped
}
