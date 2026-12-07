package main

import (
	"strings"

	"github.com/luispabon/steiner/internal/agent"
	"github.com/luispabon/steiner/internal/config"
	"github.com/luispabon/steiner/internal/delegation"
)

// visionRouteAlias returns the model alias automatic image routing would use.
// An unset vision assignment falls back to the profile default, and an empty
// default falls back to the active orchestrator model, matching the parent
// model the vision tool inherits when no alias resolves.
func visionRouteAlias(effective config.EffectiveModelAssignments) string {
	if alias := delegation.VisionModelAlias(effective); alias != "" {
		return alias
	}
	if alias := strings.TrimSpace(effective.ActiveOrchestratorModel); alias != "" {
		return alias
	}
	return strings.TrimSpace(effective.DefaultModel)
}

// seedConfiguredVision records explicit vision facts for every configured alias.
func seedConfiguredVision(definitions map[string]config.ModelConfig, vc *agent.VisionCapabilities) {
	if vc == nil {
		return
	}
	for alias, definition := range definitions {
		if state := agent.VisionStateFromPtr(definition.Vision); state != agent.VisionUnknown {
			vc.SetDerived(alias, state)
		}
	}
}

// syncVisionRouteAvailability records the current vision route and delegation
// availability on the tracker. A known static config vision pointer is derived
// first so the tracker can decide availability, and SetDerived leaves runtime
// latches intact. It reads only tracker state and static config, never the
// network.
func syncVisionRouteAvailability(cfg config.Config, imageStore *agent.ImageStore, vc *agent.VisionCapabilities) {
	if vc == nil {
		return
	}
	route := visionRouteAlias(cfg.Models.Effective)
	if definition, ok := cfg.Models.Definitions[route]; ok {
		if state := agent.VisionStateFromPtr(definition.Vision); state != agent.VisionUnknown {
			vc.SetDerived(route, state)
		}
	}
	vc.SetVisionRoute(delegation.VisionSubAgentAvailable(cfg.SubAgent.Enabled, imageStore), route)
}
