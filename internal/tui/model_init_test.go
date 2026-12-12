package tui

import (
	"strings"
	"testing"

	"github.com/luispabon/steiner/internal/config"
	"github.com/luispabon/steiner/internal/interactive"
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
		unavailable     = "sandbox unavailable: bwrap not found on PATH: install bubblewrap. Bash and subprocess tools run unsandboxed."
		activeNotice    = "sandbox active (Microsoft MXC). MXC documents required diagnostic events that exclude commands, paths and output; see docs/user/sandboxing.md#windows Docker access is not restricted on Windows."
	)
	tests := []struct {
		name        string
		status      string
		disabledBy  string
		detail      string
		notice      string
		want        string
		wantExactly int
		absent      string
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
			name:       "unavailable notice uses the real reason",
			status:     "unavailable",
			disabledBy: config.SandboxDisabledByCLISet,
			detail:     "bwrap not found on PATH: install bubblewrap",
			want:       unavailable,
			absent:     "bubblewrap is not supported on this platform",
		},
		{
			name:        "active Windows notice shown once",
			status:      "active",
			notice:      activeNotice,
			want:        activeNotice,
			wantExactly: 1,
			absent:      "bubblewrap",
		},
		{
			name:   "active Linux sandbox stays silent",
			status: "active",
			absent: "sandbox active",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			m := newModel(Config{
				SandboxStatus:       tt.status,
				SandboxDisabledBy:   tt.disabledBy,
				SandboxDetail:       tt.detail,
				SandboxActiveNotice: tt.notice,
			}, nil)
			var lines []string
			for _, seg := range m.content.segments {
				if seg.kind == segmentStatus {
					lines = append(lines, seg.text)
				}
			}
			joined := strings.Join(lines, "\n")
			if tt.want != "" && !strings.Contains(joined, tt.want) {
				t.Errorf("sandbox status segments = %q, want to contain %q", joined, tt.want)
			}
			if tt.wantExactly > 0 && strings.Count(joined, tt.want) != tt.wantExactly {
				t.Errorf("sandbox status segments = %q, want %q exactly %d times", joined, tt.want, tt.wantExactly)
			}
			if tt.absent != "" && strings.Contains(joined, tt.absent) {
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

func TestProfilePreviewsSeededFromConfig(t *testing.T) {
	t.Parallel()
	names := []string{"fast"}
	previews := interactive.BuildProfilePreviews(map[string]config.ModelProfile{
		"fast": {
			DefaultModel: "gpt-fast",
			Advisor:      "gpt-adv",
			SubAgents:    map[string]string{"review": "gpt-review"},
		},
	})
	tests := []struct {
		name            string
		previews        map[string]interactive.ProfilePreview
		wantNames       []string
		wantNilPreviews bool
		wantDefault     string
		wantAdvisor     interactive.ProfileAssignment
	}{
		{
			name:        "configured profiles reach the model",
			previews:    previews,
			wantNames:   names,
			wantDefault: "gpt-fast",
			wantAdvisor: interactive.ProfileAssignment{Reference: "gpt-adv"},
		},
		{
			name:            "nil previews keep names-only config",
			wantNames:       names,
			wantNilPreviews: true,
		},
		{
			name:      "empty non-nil previews keep names-only config",
			previews:  interactive.BuildProfilePreviews(nil),
			wantNames: names,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			m := newModel(Config{ProfileNames: names, ProfilePreviews: tt.previews}, nil)

			if len(m.profileNames) != len(tt.wantNames) || m.profileNames[0] != tt.wantNames[0] {
				t.Errorf("profileNames = %v, want %v", m.profileNames, tt.wantNames)
			}
			if tt.wantNilPreviews {
				if m.profilePreviews != nil {
					t.Errorf("profilePreviews = %v, want nil", m.profilePreviews)
				}
				return
			}
			if m.profilePreviews == nil {
				t.Fatal("profilePreviews = nil, want non-nil")
			}
			if len(tt.previews) == 0 {
				if len(m.profilePreviews) != 0 {
					t.Errorf("profilePreviews = %v, want empty", m.profilePreviews)
				}
				return
			}
			got, ok := m.profilePreviews["fast"]
			if !ok {
				t.Fatalf("profilePreviews missing %q: %v", "fast", m.profilePreviews)
			}
			if got.DefaultModel.Reference != tt.wantDefault {
				t.Errorf("DefaultModel.Reference = %q, want %q", got.DefaultModel.Reference, tt.wantDefault)
			}
			if got.Advisor != tt.wantAdvisor {
				t.Errorf("Advisor = %+v, want %+v", got.Advisor, tt.wantAdvisor)
			}
			var review interactive.ProfileAssignment
			for _, role := range got.SubAgents {
				if role.Key == "review" {
					review = role.Assignment
				}
			}
			if review.Reference != "gpt-review" {
				t.Errorf("sub-agent review = %+v, want reference %q", review, "gpt-review")
			}
		})
	}
}
