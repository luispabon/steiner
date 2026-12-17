package delegation

import (
	"testing"

	"github.com/luispabon/steiner/internal/agent"
	"github.com/luispabon/steiner/internal/config"
)

func TestSyncVisionRouteAvailability(t *testing.T) {
	vision := func(v bool) *bool { return &v }
	tests := []struct {
		name        string
		enabled     bool
		withStore   bool
		definitions map[string]config.ModelConfig
		effective   config.EffectiveModelAssignments
		latched     []string
		wantAlias   string
		want        bool
	}{
		{
			name:      "delegation disabled",
			enabled:   false,
			withStore: true,
			definitions: map[string]config.ModelConfig{
				"text-only": {Provider: "local", ID: "text-id", Vision: vision(false)},
			},
			effective: config.EffectiveModelAssignments{DefaultModel: "text-only"},
			wantAlias: "text-only",
			want:      false,
		},
		{
			name:      "image store missing",
			enabled:   true,
			withStore: false,
			definitions: map[string]config.ModelConfig{
				"sighted": {Provider: "local", ID: "sighted-id", Vision: vision(true)},
			},
			effective: config.EffectiveModelAssignments{DefaultModel: "sighted"},
			wantAlias: "sighted",
			want:      false,
		},
		{
			name:      "explicit capable config",
			enabled:   true,
			withStore: true,
			definitions: map[string]config.ModelConfig{
				"text-only": {Provider: "local", ID: "text-id", Vision: vision(false)},
				"sighted":   {Provider: "local", ID: "sighted-id", Vision: vision(true)},
			},
			effective: config.EffectiveModelAssignments{
				DefaultModel: "text-only",
				SubAgents:    map[string]string{"vision": "sighted"},
			},
			wantAlias: "sighted",
			want:      true,
		},
		{
			name:      "explicit incapable config",
			enabled:   true,
			withStore: true,
			definitions: map[string]config.ModelConfig{
				"sighted":   {Provider: "local", ID: "sighted-id", Vision: vision(true)},
				"text-only": {Provider: "local", ID: "text-id", Vision: vision(false)},
			},
			effective: config.EffectiveModelAssignments{
				DefaultModel: "sighted",
				SubAgents:    map[string]string{"vision": "text-only"},
			},
			wantAlias: "text-only",
			want:      false,
		},
		{
			name:      "inherited default matches incapable primary",
			enabled:   true,
			withStore: true,
			definitions: map[string]config.ModelConfig{
				"text-only": {Provider: "local", ID: "text-id", Vision: vision(false)},
			},
			effective: config.EffectiveModelAssignments{
				DefaultModel:            "text-only",
				ActiveOrchestratorModel: "text-only",
			},
			wantAlias: "text-only",
			want:      false,
		},
		{
			name:      "active alias used when default empty",
			enabled:   true,
			withStore: true,
			definitions: map[string]config.ModelConfig{
				"text-only": {Provider: "local", ID: "text-id", Vision: vision(false)},
			},
			effective: config.EffectiveModelAssignments{
				ActiveOrchestratorModel: "text-only",
			},
			wantAlias: "text-only",
			want:      false,
		},
		{
			name:      "unknown route stays usable",
			enabled:   true,
			withStore: true,
			definitions: map[string]config.ModelConfig{
				"mystery": {Provider: "local", ID: "mystery-id"},
			},
			effective: config.EffectiveModelAssignments{DefaultModel: "mystery"},
			wantAlias: "mystery",
			want:      true,
		},
		{
			name:      "latched route overrides capable config",
			enabled:   true,
			withStore: true,
			definitions: map[string]config.ModelConfig{
				"sighted": {Provider: "local", ID: "sighted-id", Vision: vision(true)},
			},
			effective: config.EffectiveModelAssignments{DefaultModel: "sighted"},
			latched:   []string{"sighted"},
			wantAlias: "sighted",
			want:      false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var store *agent.ImageStore
			if tt.withStore {
				store = agent.NewImageStore(t.TempDir())
			}
			cfg := config.Config{
				SubAgent: config.SubAgentConfig{Enabled: tt.enabled},
				Models:   config.ModelsConfig{Definitions: tt.definitions, Effective: tt.effective},
			}
			vc := agent.NewVisionCapabilities(false)
			for _, route := range tt.latched {
				vc.LatchIncapable(route)
			}

			alias := VisionRouteAlias(cfg.Models.Effective)
			if got := alias; got != tt.wantAlias {
				t.Fatalf("VisionRouteAlias() = %q, want %q", got, tt.wantAlias)
			}

			SyncVisionRouteAvailability(cfg, store, vc)
			if got := vc.SubAgentConfigured(); got != tt.want {
				t.Fatalf("SubAgentConfigured() = %t after sync, want %t", got, tt.want)
			}
		})
	}
}

func TestSeedConfiguredVision(t *testing.T) {
	vision := func(value bool) *bool { return &value }
	vc := agent.NewVisionCapabilities(false)
	vc.LatchIncapable("latched")
	vc.SetDerived("metadata", agent.VisionCapable)
	SeedConfiguredVision(map[string]config.ModelConfig{
		"capable":   {Vision: vision(true)},
		"incapable": {Vision: vision(false)},
		"unknown":   {},
		"latched":   {Vision: vision(true)},
		"metadata":  {},
	}, vc)
	for alias, want := range map[string]agent.VisionState{
		"capable":   agent.VisionCapable,
		"incapable": agent.VisionIncapable,
		"unknown":   agent.VisionUnknown,
		"latched":   agent.VisionIncapable,
		"metadata":  agent.VisionCapable,
	} {
		if got := vc.Get(alias); got != want {
			t.Errorf("Get(%q) = %v, want %v", alias, got, want)
		}
	}
	SeedConfiguredVision(nil, nil)
}

func TestSyncVisionRouteAvailabilityLatchFlipsWithoutResync(t *testing.T) {
	store := agent.NewImageStore(t.TempDir())
	cfg := config.Config{
		SubAgent: config.SubAgentConfig{Enabled: true},
		Models: config.ModelsConfig{
			Definitions: map[string]config.ModelConfig{
				"mystery": {Provider: "local", ID: "mystery-id"},
			},
			Effective: config.EffectiveModelAssignments{DefaultModel: "mystery"},
		},
	}
	vc := agent.NewVisionCapabilities(false)
	SyncVisionRouteAvailability(cfg, store, vc)
	if !vc.SubAgentConfigured() {
		t.Fatal("SubAgentConfigured() = false after sync with an unknown route, want true")
	}

	vc.LatchIncapable("mystery")
	if vc.SubAgentConfigured() {
		t.Fatal("SubAgentConfigured() = true after a runtime latch without resync, want false")
	}
}
