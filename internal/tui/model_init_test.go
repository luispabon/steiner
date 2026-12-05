package tui

import (
	"strings"
	"testing"

	"github.com/luispabon/steiner/internal/config"
	"github.com/luispabon/steiner/internal/tui/theme"
)

func TestConfigureModelStateSeedsOrchestrationLevel(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name             string
		subAgentsEnabled bool
		level            string
		wantSidebar      string
	}{
		{
			name:             "sub-agents enabled seeds sidebar with level",
			subAgentsEnabled: true,
			level:            "low",
			wantSidebar:      "low",
		},
		{
			name:             "sub-agents disabled seeds sidebar empty regardless of level",
			subAgentsEnabled: false,
			level:            "low",
			wantSidebar:      "",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			m := newModel(Config{
				SubAgentsEnabled:   tt.subAgentsEnabled,
				OrchestrationLevel: tt.level,
			}, nil)

			if m.subAgentsEnabled != tt.subAgentsEnabled {
				t.Errorf("subAgentsEnabled = %v, want %v", m.subAgentsEnabled, tt.subAgentsEnabled)
			}
			if string(m.orchestrationLevel) != tt.level {
				t.Errorf("orchestrationLevel = %q, want %q", m.orchestrationLevel, tt.level)
			}
			if m.sidebar.orchestrationLevel != tt.wantSidebar {
				t.Errorf("sidebar.orchestrationLevel = %q, want %q", m.sidebar.orchestrationLevel, tt.wantSidebar)
			}
		})
	}
}

func TestResolveAccentPreset(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name           string
		preset         string
		randFn         func(int) int
		wantInPresets  bool
		wantExactValue string
	}{
		{
			name:          "random resolves to a member of AccentPresets",
			preset:        "random",
			randFn:        func(_ int) int { return 0 }, // always pick first
			wantInPresets: true,
		},
		{
			name:          "random with different seed can pick different preset",
			preset:        "random",
			randFn:        func(n int) int { return n - 1 }, // always pick last
			wantInPresets: true,
		},
		{
			name:           "known preset returns its hex value",
			preset:         "amber",
			randFn:         func(_ int) int { return 0 },
			wantExactValue: "#E8814B",
		},
		{
			name:           "known preset violet",
			preset:         "violet",
			randFn:         func(_ int) int { return 0 },
			wantExactValue: "#9D8DF1",
		},
		{
			name:           "unknown preset returns empty string",
			preset:         "notapreset",
			randFn:         func(_ int) int { return 0 },
			wantExactValue: "",
		},
		{
			name:           "empty preset returns empty string",
			preset:         "",
			randFn:         func(_ int) int { return 0 },
			wantExactValue: "",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got := resolveAccentPreset(tt.preset, tt.randFn)

			if tt.wantExactValue != "" {
				if got != tt.wantExactValue {
					t.Errorf("resolveAccentPreset(%q, ...) = %q, want %q", tt.preset, got, tt.wantExactValue)
				}
			} else if tt.wantInPresets {
				// Check if the result is in AccentPresets values
				found := false
				for _, v := range theme.AccentPresets {
					if got == v {
						found = true
						break
					}
				}
				if !found {
					t.Errorf("resolveAccentPreset(%q, ...) = %q, which is not in AccentPresets", tt.preset, got)
				}
			}
		})
	}
}

func TestConfigureModelStateSandboxNoticeNamesDisablingSource(t *testing.T) {
	t.Parallel()
	const (
		genericBypassed = "sandbox bypassed: running with --unsafe or sandbox.enabled=false. Bash and subprocess tools run unsandboxed."
		cliSetBypassed  = "sandbox bypassed by --set sandbox.enabled=false. Bash and subprocess tools run unsandboxed."
		unavailable     = "sandbox unavailable: bubblewrap is not supported on this platform. Bash and subprocess tools run unsandboxed."
	)
	tests := []struct {
		name       string
		status     string
		disabledBy string
		want       string
		absent     string
	}{
		{
			name:       "cli set names --set",
			status:     "bypassed",
			disabledBy: config.SandboxDisabledByCLISet,
			want:       cliSetBypassed,
			absent:     genericBypassed,
		},
		{
			name:       "unsafe source keeps generic bypassed notice",
			status:     "bypassed",
			disabledBy: config.SandboxDisabledByCLIUnsafe,
			want:       genericBypassed,
			absent:     "by --set",
		},
		{
			name:       "project config source keeps generic bypassed notice",
			status:     "bypassed",
			disabledBy: config.SandboxDisabledByProjectConfig,
			want:       genericBypassed,
			absent:     "by --set",
		},
		{
			name:   "unknown source keeps generic bypassed notice",
			status: "bypassed",
			want:   genericBypassed,
			absent: "by --set",
		},
		{
			name:       "unavailable notice unchanged",
			status:     "unavailable",
			disabledBy: config.SandboxDisabledByCLISet,
			want:       unavailable,
			absent:     "by --set",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			m := newModel(Config{SandboxStatus: tt.status, SandboxDisabledBy: tt.disabledBy}, nil)
			var lines []string
			for _, seg := range m.content.segments {
				if seg.kind == segmentStatus {
					lines = append(lines, seg.text)
				}
			}
			joined := strings.Join(lines, "\n")
			if !strings.Contains(joined, tt.want) {
				t.Errorf("sandbox status segments = %q, want to contain %q", joined, tt.want)
			}
			if strings.Contains(joined, tt.absent) {
				t.Errorf("sandbox status segments = %q, must not contain %q", joined, tt.absent)
			}
		})
	}
}

func TestResolveAccentPresetRandomDeterministic(t *testing.T) {
	// Test that random selection is deterministic given the same randFn
	t.Parallel()
	callCount := 0
	randFn := func(_ int) int {
		callCount++
		return 0
	}

	result1 := resolveAccentPreset("random", randFn)
	callCount = 0
	result2 := resolveAccentPreset("random", randFn)

	if result1 != result2 {
		t.Errorf("resolveAccentPreset with same randFn should give same result: got %q and %q", result1, result2)
	}

	if callCount == 0 {
		t.Error("randFn was not called")
	}
}
