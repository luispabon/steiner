package config

import (
	"strings"
	"testing"
)

// envIntDestination pairs one integer environment variable with a CLI
// assignment that sets the same config field.
type envIntDestination struct {
	name       string
	assignment string
	envName    string
	get        func(*Config) int
}

func envIntDestinations() []envIntDestination {
	return []envIntDestination{
		{
			name:       "sub agent max parallel dotted",
			assignment: "sub_agent.max_parallel=2",
			envName:    "STEINER_SUB_AGENTS_MAX_PARALLEL",
			get:        func(c *Config) int { return c.SubAgent.MaxParallel },
		},
		{
			name:       "sub agent max parallel parent object",
			assignment: `sub_agent={"max_parallel": 0}`,
			envName:    "STEINER_SUB_AGENTS_MAX_PARALLEL",
			get:        func(c *Config) int { return c.SubAgent.MaxParallel },
		},
		{
			name:       "tui fps",
			assignment: "tui.fps=30",
			envName:    "STEINER_TUI_FPS",
			get:        func(c *Config) int { return c.TUI.FPS },
		},
		{
			name:       "limits max turns",
			assignment: "limits.max_turns=5",
			envName:    "STEINER_MAX_TURNS",
			get:        func(c *Config) int { return c.Limits.MaxTurns },
		},
		{
			name:       "limits max tokens parent object",
			assignment: `limits={"max_tokens": 0}`,
			envName:    "STEINER_MAX_TOKENS",
			get:        func(c *Config) int { return c.Limits.MaxTokens },
		},
		{
			name:       "limits tool output max bytes",
			assignment: "limits.tool_output_max_bytes=2048",
			envName:    "STEINER_TOOL_OUTPUT_MAX_BYTES",
			get:        func(c *Config) int { return c.Limits.ToolOutputMaxBytes },
		},
		{
			name:       "limits max parallel tools",
			assignment: "limits.max_parallel_tools=2",
			envName:    "STEINER_MAX_PARALLEL_TOOLS",
			get:        func(c *Config) int { return c.Limits.MaxParallelTools },
		},
	}
}

func mustCLISetPatch(t *testing.T, raw string) configPatch {
	t.Helper()
	set, err := parseCLISet(raw)
	if err != nil {
		t.Fatalf("parseCLISet(%q) error = %v", raw, err)
	}
	return set.patch
}

func otherEnvIntName(t *testing.T, envName string) string {
	t.Helper()
	for _, d := range envIntDestinations() {
		if d.envName != envName {
			return d.envName
		}
	}
	t.Fatalf("no integer env destination other than %s", envName)
	return ""
}

func TestEnvIntMaskSkipsMaskedMalformedEnv(t *testing.T) {
	for _, tc := range envIntDestinations() {
		t.Run(tc.name, func(t *testing.T) {
			mask := envIntMaskFromPatches(mustCLISetPatch(t, tc.assignment))
			cfg := defaultConfig(nil)
			want := tc.get(&cfg)

			err := applyEnvOverridesMasked(&cfg, map[string]string{tc.envName: "not-a-number"}, mask)
			if err != nil {
				t.Fatalf("applyEnvOverridesMasked() error = %v; masked malformed env must be skipped", err)
			}
			if got := tc.get(&cfg); got != want {
				t.Errorf("%s = %d, want unchanged %d", tc.envName, got, want)
			}
		})
	}
}

func TestEnvIntMaskLeavesUnmaskedMalformedEnv(t *testing.T) {
	for _, tc := range envIntDestinations() {
		t.Run(tc.name, func(t *testing.T) {
			mask := envIntMaskFromPatches(mustCLISetPatch(t, tc.assignment))
			other := otherEnvIntName(t, tc.envName)
			cfg := defaultConfig(nil)

			err := applyEnvOverridesMasked(&cfg, map[string]string{
				tc.envName: "not-a-number",
				other:      "not-a-number",
			}, mask)
			if err == nil {
				t.Fatalf("applyEnvOverridesMasked() error = nil; unmasked malformed %s must fail", other)
			}
			if !strings.Contains(err.Error(), other) {
				t.Errorf("error = %q, want it to name %s", err, other)
			}
		})
	}
}

func TestEnvIntMaskAccumulatesPatches(t *testing.T) {
	patches := []configPatch{
		mustCLISetPatch(t, "sub_agent.max_parallel=2"),
		mustCLISetPatch(t, "tui.fps=30"),
		mustCLISetPatch(t, "limits.max_parallel_tools=2"),
	}
	mask := envIntMaskFromPatches(patches...)
	if got, want := len(mask), len(envIntOverrides); got != want {
		t.Fatalf("len(mask) = %d, want %d", got, want)
	}

	env := map[string]string{
		"STEINER_SUB_AGENTS_MAX_PARALLEL": "not-a-number",
		"STEINER_TUI_FPS":                 "not-a-number",
		"STEINER_MAX_PARALLEL_TOOLS":      "not-a-number",
	}
	cfg := defaultConfig(nil)
	if err := applyEnvOverridesMasked(&cfg, env, mask); err != nil {
		t.Fatalf("applyEnvOverridesMasked() error = %v; all three destinations are masked", err)
	}

	env["STEINER_MAX_TURNS"] = "not-a-number"
	cfg = defaultConfig(nil)
	err := applyEnvOverridesMasked(&cfg, env, mask)
	if err == nil {
		t.Fatal("applyEnvOverridesMasked() error = nil; unmasked malformed STEINER_MAX_TURNS must fail")
	}
	if !strings.Contains(err.Error(), "STEINER_MAX_TURNS") {
		t.Errorf("error = %q, want it to name STEINER_MAX_TURNS", err)
	}
}

func TestEnvIntMaskFromNoPatchesIsEmpty(t *testing.T) {
	mask := envIntMaskFromPatches()
	if got, want := len(mask), len(envIntOverrides); got != want {
		t.Fatalf("len(mask) = %d, want %d", got, want)
	}
	for i := range mask {
		if mask[i] {
			t.Errorf("mask[%d] = true, want false", i)
		}
	}

	cfg := defaultConfig(nil)
	err := applyEnvOverridesMasked(&cfg, map[string]string{"STEINER_TUI_FPS": "not-a-number"}, mask)
	if err == nil {
		t.Fatal("applyEnvOverridesMasked() error = nil; empty mask must leave env parsing unchanged")
	}
}

func TestEnvIntMaskIgnoresUnrelatedPatchFields(t *testing.T) {
	mask := envIntMaskFromPatches(mustCLISetPatch(t, "limits.model_call_timeout=1s"))
	for i := range envIntOverrides {
		if mask.masked(i) {
			t.Errorf("mask.masked(%d) = true for a patch that assigns no integer destination", i)
		}
	}
}

func TestApplyEnvOverridesWithoutMask(t *testing.T) {
	env := map[string]string{
		"STEINER_SUB_AGENTS_MAX_PARALLEL": "2",
		"STEINER_TUI_FPS":                 "30",
		"STEINER_MAX_TURNS":               "7",
		"STEINER_MAX_TOKENS":              "1234",
		"STEINER_TOOL_OUTPUT_MAX_BYTES":   "2048",
		"STEINER_MAX_PARALLEL_TOOLS":      "5",
	}
	cfg := defaultConfig(nil)
	if err := applyEnvOverrides(&cfg, env); err != nil {
		t.Fatalf("applyEnvOverrides() error = %v", err)
	}

	checks := []struct {
		name string
		got  int
		want int
	}{
		{"sub_agent.max_parallel", cfg.SubAgent.MaxParallel, 2},
		{"tui.fps", cfg.TUI.FPS, 30},
		{"limits.max_turns", cfg.Limits.MaxTurns, 7},
		{"limits.max_tokens", cfg.Limits.MaxTokens, 1234},
		{"limits.tool_output_max_bytes", cfg.Limits.ToolOutputMaxBytes, 2048},
		{"limits.max_parallel_tools", cfg.Limits.MaxParallelTools, 5},
	}
	for _, check := range checks {
		if check.got != check.want {
			t.Errorf("%s = %d, want %d", check.name, check.got, check.want)
		}
	}
}

func TestApplyEnvOverridesWithoutMaskRejectsMalformedEnv(t *testing.T) {
	for _, tc := range envIntDestinations() {
		t.Run(tc.name, func(t *testing.T) {
			cfg := defaultConfig(nil)
			err := applyEnvOverrides(&cfg, map[string]string{tc.envName: "not-a-number"})
			if err == nil {
				t.Fatalf("applyEnvOverrides() error = nil; malformed %s must fail", tc.envName)
			}
			if !strings.Contains(err.Error(), tc.envName) {
				t.Errorf("error = %q, want it to name %s", err, tc.envName)
			}
		})
	}
}
