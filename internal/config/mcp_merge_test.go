package config

import "testing"

func TestMergeMCPServers(t *testing.T) {
	configured := map[string]MCPServerConfig{
		"shared":   {Args: []string{"configured"}, Env: map[string]string{"key": "configured"}},
		"z-shared": {Command: "configured"},
	}
	extra := map[string]MCPServerConfig{
		"z-shared": {Command: "z-extra"},
		"shared":   {Args: []string{"extra"}},
		"a-shared": {Command: "a-extra"},
		"custom":   {Args: []string{"extra"}, Env: map[string]string{"key": "extra"}},
	}
	merged, skipped := MergeMCPServers(configured, extra)
	if len(skipped) != 2 || skipped[0] != "shared" || skipped[1] != "z-shared" {
		t.Fatalf("skipped = %v, want [shared z-shared]", skipped)
	}
	if got := merged["shared"].Args[0]; got != "configured" {
		t.Fatalf("collision args = %q, want configured", got)
	}
	if merged["custom"].Args[0] != "extra" || merged["a-shared"].Command != "a-extra" {
		t.Fatalf("merged entries = %#v", merged)
	}
	merged["shared"].Args[0] = "changed"
	merged["shared"].Env["key"] = "changed"
	merged["custom"].Args[0] = "changed"
	merged["custom"].Env["key"] = "changed"
	if configured["shared"].Args[0] != "configured" || configured["shared"].Env["key"] != "configured" {
		t.Fatal("configured fields alias merged fields")
	}
	if extra["custom"].Args[0] != "extra" || extra["custom"].Env["key"] != "extra" {
		t.Fatal("extra fields alias merged fields")
	}
}

func TestMergeMCPServersEmptyExtraPreservesInput(t *testing.T) {
	configured := map[string]MCPServerConfig{"server": {Args: []string{"arg"}}}
	for _, extra := range []map[string]MCPServerConfig{nil, {}} {
		merged, skipped := MergeMCPServers(configured, extra)
		if merged["server"].Args[0] != "arg" || len(merged) != 1 || skipped != nil {
			t.Fatalf("MergeMCPServers() = (%v, %v), want unchanged config and nil skipped", merged, skipped)
		}
		merged["other"] = MCPServerConfig{}
		if _, exists := configured["other"]; !exists {
			t.Fatal("empty overlay must return the original configured map")
		}
		delete(configured, "other")
	}
}

func TestCloneMCPServerConfigPreservesNilFields(t *testing.T) {
	clone := CloneMCPServerConfig(MCPServerConfig{})
	if clone.Args != nil || clone.Env != nil || clone.Headers != nil || clone.AllowedTools != nil || clone.BlockedTools != nil || clone.SubAgents != nil {
		t.Fatalf("clone has non-nil zero fields: %#v", clone)
	}
}
