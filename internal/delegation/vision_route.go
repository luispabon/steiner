package delegation

import (
	"strings"

	"github.com/luispabon/steiner/internal/agent"
	"github.com/luispabon/steiner/internal/config"
)

// VisionRouteAlias returns the model alias automatic image routing would use.
// An unset vision assignment falls back to the profile default, and an empty
// default falls back to the active orchestrator model, matching the parent
// model the vision tool inherits when no alias resolves.
func VisionRouteAlias(effective config.EffectiveModelAssignments) string {
	if alias := VisionModelAlias(effective); alias != "" {
		return alias
	}
	if alias := strings.TrimSpace(effective.ActiveOrchestratorModel); alias != "" {
		return alias
	}
	return strings.TrimSpace(effective.DefaultModel)
}

// SeedConfiguredVision records explicit vision facts for every configured
// alias.
func SeedConfiguredVision(definitions map[string]config.ModelConfig, vc *agent.VisionCapabilities) {
	if vc == nil {
		return
	}
	for alias, definition := range definitions {
		if state := agent.VisionStateFromPtr(definition.Vision); state != agent.VisionUnknown {
			vc.SetDerived(alias, state)
		}
	}
}

// SyncVisionRouteAvailability records the current vision route and delegation
// availability on the tracker. A known static config vision pointer is derived
// first so the tracker can decide availability, and SetDerived leaves runtime
// latches intact. It reads only tracker state and static config, never the
// network.
func SyncVisionRouteAvailability(cfg config.Config, imageStore *agent.ImageStore, vc *agent.VisionCapabilities) {
	if vc == nil {
		return
	}
	route := VisionRouteAlias(cfg.Models.Effective)
	if definition, ok := cfg.Models.Definitions[route]; ok {
		if state := agent.VisionStateFromPtr(definition.Vision); state != agent.VisionUnknown {
			vc.SetDerived(route, state)
		}
	}
	vc.SetVisionRoute(VisionSubAgentAvailable(cfg.SubAgent.Enabled, imageStore), route)
}
