package config

import (
	"errors"
	"fmt"
	"path/filepath"
	"reflect"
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

func TestApplyEnvOverridesMaskedWithoutMask(t *testing.T) {
	env := map[string]string{
		"STEINER_SUB_AGENTS_MAX_PARALLEL": "2",
		"STEINER_TUI_FPS":                 "30",
		"STEINER_MAX_TURNS":               "7",
		"STEINER_MAX_TOKENS":              "1234",
		"STEINER_TOOL_OUTPUT_MAX_BYTES":   "2048",
		"STEINER_MAX_PARALLEL_TOOLS":      "5",
	}
	cfg := defaultConfig(nil)
	if err := applyEnvOverridesMasked(&cfg, env, nil); err != nil {
		t.Fatalf("applyEnvOverridesMasked() error = %v", err)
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

func TestApplyEnvOverridesMaskedWithoutMaskRejectsMalformedEnv(t *testing.T) {
	for _, tc := range envIntDestinations() {
		t.Run(tc.name, func(t *testing.T) {
			cfg := defaultConfig(nil)
			err := applyEnvOverridesMasked(&cfg, map[string]string{tc.envName: "not-a-number"}, nil)
			if err == nil {
				t.Fatalf("applyEnvOverridesMasked() error = nil; malformed %s must fail", tc.envName)
			}
			if !strings.Contains(err.Error(), tc.envName) {
				t.Errorf("error = %q, want it to name %s", err, tc.envName)
			}
		})
	}
}

// cliSetBaseConfigYAML is the smallest fixture that passes validation: one
// provider, one model definition, and a default profile with one sub-agent.
const cliSetBaseConfigYAML = `providers:
  local:
    type: openai_compat
    base_url: http://localhost:11434/v1
models:
  definitions:
    default:
      provider: local
      id: base
  profiles:
    default:
      default_model: default
      sub_agents:
        code: default
`

// cliSetLoadOptions writes a global and a project config layer and returns
// load options for them. An empty layer is left absent.
func cliSetLoadOptions(t *testing.T, globalYAML, projectYAML string, env map[string]string, cli CLIOverrides) LoadOptions {
	t.Helper()
	if env == nil {
		env = map[string]string{}
	}
	tempDir := t.TempDir()
	homeDir := filepath.Join(tempDir, "home")
	projectDir := filepath.Join(tempDir, "project")
	if globalYAML != "" {
		path := filepath.Join(homeDir, ".config", "steiner", "config.yaml")
		mustMkdirAll(t, filepath.Dir(path))
		writeFile(t, path, globalYAML)
	}
	if projectYAML != "" {
		path := filepath.Join(projectDir, ".steiner", "config.yaml")
		mustMkdirAll(t, filepath.Dir(path))
		writeFile(t, path, projectYAML)
	}
	return LoadOptions{HomeDir: homeDir, WorkingDir: projectDir, Env: env, CLI: cli}
}

func loadCLISetConfigResult(t *testing.T, globalYAML, projectYAML string, env map[string]string, cli CLIOverrides) (Config, error) {
	t.Helper()
	return loadTrusted(cliSetLoadOptions(t, globalYAML, projectYAML, env, cli))
}

func loadCLISetConfig(t *testing.T, globalYAML, projectYAML string, env map[string]string, cli CLIOverrides) Config {
	t.Helper()
	cfg, err := loadCLISetConfigResult(t, globalYAML, projectYAML, env, cli)
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}
	return cfg
}

func TestLoadCLISetPrecedence(t *testing.T) {
	globalYAML := cliSetBaseConfigYAML + `sub_agent:
  max_parallel: 2
limits:
  max_turns: 20
  max_tokens: 1000
paths:
  project_root_only: true
logging:
  level: warn
`
	projectYAML := cliSetBaseConfigYAML + `sub_agent:
  max_parallel: 3
limits:
  max_turns: 30
paths:
  project_root_only: false
logging:
  level: error
`
	env := map[string]string{
		"STEINER_SUB_AGENTS_MAX_PARALLEL": "4",
		"STEINER_MAX_TURNS":               "40",
		"STEINER_LOG_LEVEL":               "debug",
		"STEINER_LOG_FILE":                "/tmp/steiner-cli-set.log",
	}
	cfg := loadCLISetConfig(t, globalYAML, projectYAML, env, CLIOverrides{Set: []string{
		"sub_agent.max_parallel=5",
		"limits.max_turns=10",
		"limits.max_tokens=2000",
		"limits.tool_output_max_bytes=8192",
		"limits.max_parallel_tools=2",
		"tui.fps=25",
		"logging.level=info",
	}})

	checks := []struct {
		name string
		got  any
		want any
	}{
		{"sub_agent.max_parallel", cfg.SubAgent.MaxParallel, 5},
		{"limits.max_turns", cfg.Limits.MaxTurns, 10},
		{"limits.max_tokens", cfg.Limits.MaxTokens, 2000},
		{"limits.tool_output_max_bytes", cfg.Limits.ToolOutputMaxBytes, 8192},
		{"limits.max_parallel_tools", cfg.Limits.MaxParallelTools, 2},
		{"tui.fps", cfg.TUI.FPS, 25},
		{"logging.level", cfg.Logging.Level, "info"},
		{"logging.file", cfg.Logging.File, "/tmp/steiner-cli-set.log"},
		{"paths.project_root_only", cfg.Paths.ProjectRootOnly, false},
	}
	for _, check := range checks {
		if check.got != check.want {
			t.Errorf("%s = %v, want %v", check.name, check.got, check.want)
		}
	}
}

func TestLoadCLISetOverridesMalformedSameFieldEnv(t *testing.T) {
	tests := []struct {
		name       string
		assignment string
		envName    string
		get        func(*Config) int
		want       int
	}{
		{name: "sub agent max parallel", assignment: "sub_agent.max_parallel=5", envName: "STEINER_SUB_AGENTS_MAX_PARALLEL", get: func(c *Config) int { return c.SubAgent.MaxParallel }, want: 5},
		{name: "sub agent max parallel parent object", assignment: `sub_agent={"max_parallel": 6}`, envName: "STEINER_SUB_AGENTS_MAX_PARALLEL", get: func(c *Config) int { return c.SubAgent.MaxParallel }, want: 6},
		{name: "tui fps", assignment: "tui.fps=24", envName: "STEINER_TUI_FPS", get: func(c *Config) int { return c.TUI.FPS }, want: 24},
		{name: "limits max turns zero", assignment: "limits.max_turns=0", envName: "STEINER_MAX_TURNS", get: func(c *Config) int { return c.Limits.MaxTurns }, want: 0},
		{name: "limits max turns parent object zero", assignment: `limits={"max_turns": 0}`, envName: "STEINER_MAX_TURNS", get: func(c *Config) int { return c.Limits.MaxTurns }, want: 0},
		{name: "limits max tokens", assignment: "limits.max_tokens=2048", envName: "STEINER_MAX_TOKENS", get: func(c *Config) int { return c.Limits.MaxTokens }, want: 2048},
		{name: "limits max tokens parent object", assignment: `limits={"max_tokens": 3000}`, envName: "STEINER_MAX_TOKENS", get: func(c *Config) int { return c.Limits.MaxTokens }, want: 3000},
		{name: "limits tool output max bytes", assignment: "limits.tool_output_max_bytes=1234", envName: "STEINER_TOOL_OUTPUT_MAX_BYTES", get: func(c *Config) int { return c.Limits.ToolOutputMaxBytes }, want: 1234},
		{name: "limits max parallel tools", assignment: "limits.max_parallel_tools=1", envName: "STEINER_MAX_PARALLEL_TOOLS", get: func(c *Config) int { return c.Limits.MaxParallelTools }, want: 1},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			env := map[string]string{tc.envName: "not-a-number"}
			cfg := loadCLISetConfig(t, "", cliSetBaseConfigYAML, env, CLIOverrides{Set: []string{tc.assignment}})
			if got := tc.get(&cfg); got != tc.want {
				t.Errorf("%s = %d, want %d", tc.envName, got, tc.want)
			}
			if _, err := loadCLISetConfigResult(t, "", cliSetBaseConfigYAML, env, CLIOverrides{}); err == nil {
				t.Errorf("Load() without --set error = nil; malformed %s must fail", tc.envName)
			}
		})
	}
}

func otherEnvIntAssignment(t *testing.T, envName string) string {
	t.Helper()
	for _, d := range envIntDestinations() {
		if d.envName != envName {
			return d.assignment
		}
	}
	t.Fatalf("no integer env destination other than %s", envName)
	return ""
}

func TestLoadCLISetLeavesUnrelatedMalformedEnv(t *testing.T) {
	for _, tc := range envIntDestinations() {
		t.Run(tc.name, func(t *testing.T) {
			_, err := loadCLISetConfigResult(t, "", cliSetBaseConfigYAML,
				map[string]string{tc.envName: "not-a-number"},
				CLIOverrides{Set: []string{otherEnvIntAssignment(t, tc.envName)}})
			if err == nil {
				t.Fatalf("Load() error = nil; an unrelated malformed %s must fail", tc.envName)
			}
			if !strings.Contains(err.Error(), tc.envName) {
				t.Errorf("error = %q, want it to name %s", err, tc.envName)
			}
		})
	}
}

func TestLoadCLISetAppliesAssignmentsInOrder(t *testing.T) {
	tests := []struct {
		name  string
		set   []string
		check func(*testing.T, Config)
	}{
		{
			name: "later scalar wins",
			set:  []string{"logging.level=warn", "logging.level=error"},
			check: func(t *testing.T, cfg Config) {
				if got := cfg.Logging.Level; got != "error" {
					t.Errorf("logging.level = %q, want error", got)
				}
			},
		},
		{
			name: "list replacement keeps commas",
			set:  []string{`paths.exclude_patterns=["**/a/**"]`, `paths.exclude_patterns=["**/b,b/**", "**/c/**"]`},
			check: func(t *testing.T, cfg Config) {
				want := []string{"**/b,b/**", "**/c/**"}
				if got := cfg.Paths.ExcludePatterns; !reflect.DeepEqual(got, want) {
					t.Errorf("paths.exclude_patterns = %#v, want %#v", got, want)
				}
			},
		},
		{
			name: "empty list clears",
			set:  []string{`paths.exclude_patterns=["**/a/**"]`, `paths.exclude_patterns=[]`},
			check: func(t *testing.T, cfg Config) {
				if got := cfg.Paths.ExcludePatterns; len(got) != 0 {
					t.Errorf("paths.exclude_patterns = %#v, want empty", got)
				}
			},
		},
		{
			name: "bool assignment applies",
			set:  []string{"sandbox.enabled=false"},
			check: func(t *testing.T, cfg Config) {
				if got := cfg.Sandbox.Enabled; got {
					t.Error("sandbox.enabled = true, want false")
				}
			},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			cfg := loadCLISetConfig(t, "", cliSetBaseConfigYAML, nil, CLIOverrides{Set: tc.set})
			tc.check(t, cfg)
		})
	}
}

func TestLoadCLISetMergesTypedMapEntries(t *testing.T) {
	cfg := loadCLISetConfig(t, "", cliSetBaseConfigYAML, nil, CLIOverrides{Set: []string{
		"providers.local.base_url=http://set.example/v1",
		"models.profiles.default.sub_agents.explore=default",
	}})

	provider := cfg.Providers["local"]
	if got, want := provider.BaseURL, "http://set.example/v1"; got != want {
		t.Errorf("providers.local.base_url = %q, want %q", got, want)
	}
	if got, want := provider.Type, ProviderTypeOpenAICompat; got != want {
		t.Errorf("providers.local.type = %q, want %q", got, want)
	}
	agents := cfg.Models.Profiles["default"].SubAgents
	if agents["code"] != "default" || agents["explore"] != "default" {
		t.Errorf("models.profiles.default.sub_agents = %#v, want code and explore preserved", agents)
	}
}

// cliSetMapsBaseYAML carries the four replacement maps (model params, model
// extra_params, custom tool parameters, and provider headers) plus a merging
// map.
const cliSetMapsBaseYAML = `providers:
  local:
    type: openai_compat
    base_url: http://localhost:11434/v1
    headers:
      X-Api-Version: v1
      X-Keep: keep
models:
  definitions:
    default:
      provider: local
      id: base
      params:
        temperature: 0.1
        top_p: 0.5
      extra_params:
        seed: 1
        label: keep
  profiles:
    default:
      default_model: default
      sub_agents:
        code: default
tools:
  example:
    exec: echo
    timeout: 5s
    parameters:
      temperature: 0.1
      top_p: 0.5
`

func TestLoadCLISetReplacementMaps(t *testing.T) {
	tests := []struct {
		name  string
		set   []string
		check func(*testing.T, Config)
	}{
		{
			name: "nested params assignment drops siblings",
			set:  []string{"models.definitions.default.params.temperature=0.9"},
			check: func(t *testing.T, cfg Config) {
				want := map[string]any{"temperature": 0.9}
				if got := cfg.Models.Definitions["default"].Params; !reflect.DeepEqual(got, want) {
					t.Errorf("models.definitions.default.params = %#v, want %#v", got, want)
				}
			},
		},
		{
			name: "empty params object clears the map",
			set:  []string{"models.definitions.default.params={}"},
			check: func(t *testing.T, cfg Config) {
				if got := cfg.Models.Definitions["default"].Params; len(got) != 0 {
					t.Errorf("models.definitions.default.params = %#v, want empty", got)
				}
			},
		},
		{
			name: "empty extra_params object clears the map",
			set:  []string{"models.definitions.default.extra_params={}"},
			check: func(t *testing.T, cfg Config) {
				if got := cfg.Models.Definitions["default"].ExtraParams; len(got) != 0 {
					t.Errorf("models.definitions.default.extra_params = %#v, want empty", got)
				}
			},
		},
		{
			name: "nested extra_params assignment drops siblings",
			set:  []string{"models.definitions.default.extra_params.seed=1"},
			check: func(t *testing.T, cfg Config) {
				want := map[string]any{"seed": 1}
				if got := cfg.Models.Definitions["default"].ExtraParams; !reflect.DeepEqual(got, want) {
					t.Errorf("models.definitions.default.extra_params = %#v, want %#v", got, want)
				}
			},
		},
		{
			name: "non-empty params object replaces the map",
			set:  []string{"models.definitions.default.params={top_p: 0.9}"},
			check: func(t *testing.T, cfg Config) {
				want := map[string]any{"top_p": 0.9}
				if got := cfg.Models.Definitions["default"].Params; !reflect.DeepEqual(got, want) {
					t.Errorf("models.definitions.default.params = %#v, want %#v", got, want)
				}
			},
		},
		{
			name: "non-empty extra_params object replaces the map",
			set:  []string{"models.definitions.default.extra_params={seed: 2}"},
			check: func(t *testing.T, cfg Config) {
				want := map[string]any{"seed": 2}
				if got := cfg.Models.Definitions["default"].ExtraParams; !reflect.DeepEqual(got, want) {
					t.Errorf("models.definitions.default.extra_params = %#v, want %#v", got, want)
				}
			},
		},
		{
			name: "nested tool parameters assignment drops siblings",
			set:  []string{"tools.example.parameters.top_p=0.9"},
			check: func(t *testing.T, cfg Config) {
				want := map[string]any{"top_p": 0.9}
				if got := cfg.Tools["example"].Parameters; !reflect.DeepEqual(got, want) {
					t.Errorf("tools.example.parameters = %#v, want %#v", got, want)
				}
			},
		},
		{
			name: "headers map assignment drops siblings",
			set:  []string{"providers.local.headers={X-Only: only}"},
			check: func(t *testing.T, cfg Config) {
				want := map[string]string{"X-Only": "only"}
				if got := cfg.Providers["local"].Headers; !reflect.DeepEqual(got, want) {
					t.Errorf("providers.local.headers = %#v, want %#v", got, want)
				}
			},
		},
		{
			name: "nested header assignment drops siblings",
			set:  []string{"providers.local.headers.X-Api-Version=v2"},
			check: func(t *testing.T, cfg Config) {
				want := map[string]string{"X-Api-Version": "v2"}
				if got := cfg.Providers["local"].Headers; !reflect.DeepEqual(got, want) {
					t.Errorf("providers.local.headers = %#v, want %#v", got, want)
				}
			},
		},
		{
			name: "empty headers object clears the map",
			set:  []string{"providers.local.headers={}"},
			check: func(t *testing.T, cfg Config) {
				if got := cfg.Providers["local"].Headers; len(got) != 0 {
					t.Errorf("providers.local.headers = %#v, want empty", got)
				}
			},
		},
		{
			name: "empty merge map object keeps entries",
			set:  []string{"models.profiles.default.sub_agents={}"},
			check: func(t *testing.T, cfg Config) {
				if got := cfg.Models.Profiles["default"].SubAgents["code"]; got != "default" {
					t.Errorf("models.profiles.default.sub_agents[code] = %q, want default", got)
				}
			},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			cfg := loadCLISetConfig(t, "", cliSetMapsBaseYAML, nil, CLIOverrides{Set: tc.set})
			tc.check(t, cfg)
		})
	}
}

// TestLoadCLISetExpandsHomeInPathFields pins that a path supplied through
// --set still gets ~/ expansion during normalization.
func TestLoadCLISetExpandsHomeInPathFields(t *testing.T) {
	opts := cliSetLoadOptions(t, "", cliSetBaseConfigYAML, nil, CLIOverrides{Set: []string{
		"logging.file=~/logs/steiner-set.log",
	}})
	cfg, err := loadTrusted(opts)
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}
	want := filepath.Join(opts.HomeDir, "logs", "steiner-set.log")
	if got := cfg.Logging.File; got != want {
		t.Errorf("logging.file = %q, want %q", got, want)
	}
}

func TestLoadCLISetRepairsSemanticInvalidValue(t *testing.T) {
	cfg := loadCLISetConfig(t, "", cliSetBaseConfigYAML, nil, CLIOverrides{Set: []string{
		"limits.max_tokens=0",
		"limits.max_tokens=500",
	}})
	if got := cfg.Limits.MaxTokens; got != 500 {
		t.Errorf("limits.max_tokens = %d, want 500 after the repair", got)
	}

	_, err := loadCLISetConfigResult(t, "", cliSetBaseConfigYAML, nil, CLIOverrides{Set: []string{"limits.max_tokens=0"}})
	if err == nil {
		t.Fatal("Load() error = nil, want a validation failure")
	}
	if !strings.HasPrefix(err.Error(), cliSetCombinedErrorCategory) || !strings.Contains(err.Error(), "limits.max_tokens") {
		t.Fatalf("Load() error = %v, want the value-free combined config error naming limits.max_tokens", err)
	}
	if !strings.Contains(err.Error(), "limits.max_tokens must be at least 1") {
		t.Errorf("Load() error = %v, want the fixed limits message surfaced", err)
	}
}

// TestLoadCLISetNestedNullLeavesTypedLeafUnset pins the planned contract: a
// nested null is unset for a typed patch leaf, so it assigns nothing and does
// not mask the same-field environment value.
func TestLoadCLISetNestedNullLeavesTypedLeafUnset(t *testing.T) {
	assignment := `limits={max_turns: null}`

	cfg := loadCLISetConfig(t, "", cliSetBaseConfigYAML, nil, CLIOverrides{Set: []string{assignment}})
	if got := cfg.Limits.MaxTurns; got != 50 {
		t.Errorf("limits.max_turns = %d, want the default 50 left unset", got)
	}

	env := map[string]string{"STEINER_MAX_TURNS": "40"}
	cfg = loadCLISetConfig(t, "", cliSetBaseConfigYAML, env, CLIOverrides{Set: []string{assignment}})
	if got := cfg.Limits.MaxTurns; got != 40 {
		t.Errorf("limits.max_turns = %d, want 40 from the environment", got)
	}

	_, err := loadCLISetConfigResult(t, "", cliSetBaseConfigYAML,
		map[string]string{"STEINER_MAX_TURNS": "not-a-number"},
		CLIOverrides{Set: []string{assignment}})
	if err == nil || !strings.Contains(err.Error(), "STEINER_MAX_TURNS") {
		t.Fatalf("Load() error = %v, want STEINER_MAX_TURNS failure because the null leaf masks nothing", err)
	}
}

func TestLoadCLISetModelSelectorUsesCombinedCatalog(t *testing.T) {
	defineEnvModel := []string{
		"models.definitions.envmodel.provider=local",
		"models.definitions.envmodel.id=env-backend",
	}
	tests := []struct {
		name         string
		env          map[string]string
		model        string
		wantOverride string
		wantActive   string
	}{
		{
			name:         "env selector resolves against set catalog",
			env:          map[string]string{"STEINER_MODEL": "envmodel"},
			wantOverride: "envmodel",
			wantActive:   "envmodel",
		},
		{
			name:         "unknown env selector is ignored",
			env:          map[string]string{"STEINER_MODEL": "missing"},
			wantOverride: "",
			wantActive:   "default",
		},
		{
			name:         "model flag wins",
			env:          map[string]string{"STEINER_MODEL": "envmodel"},
			model:        "default",
			wantOverride: "default",
			wantActive:   "default",
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			cfg := loadCLISetConfig(t, "", cliSetBaseConfigYAML, tc.env, CLIOverrides{Model: tc.model, Set: defineEnvModel})
			if got := cfg.Selection.ModelOverride; got != tc.wantOverride {
				t.Errorf("selection.model_override = %q, want %q", got, tc.wantOverride)
			}
			if got := cfg.Models.Effective.ActiveOrchestratorModel; got != tc.wantActive {
				t.Errorf("effective.active_orchestrator_model = %q, want %q", got, tc.wantActive)
			}
			if got, want := cfg.Models.Definitions["envmodel"].ID, "env-backend"; got != want {
				t.Errorf("models.definitions.envmodel.id = %q, want %q", got, want)
			}
		})
	}
}

// TestLoadCLISetModelSelectorOverridesSetProfileModel pins the load order:
// STEINER_MODEL is resolved after the --set patches, so it overrides a profile
// default_model assigned with --set, while --model still wins over it.
func TestLoadCLISetModelSelectorOverridesSetProfileModel(t *testing.T) {
	sets := []string{
		"models.definitions.envmodel.provider=local",
		"models.definitions.envmodel.id=env-backend",
		"models.definitions.setmodel.provider=local",
		"models.definitions.setmodel.id=set-backend",
		"models.profiles.default.default_model=setmodel",
	}
	tests := []struct {
		name         string
		env          map[string]string
		model        string
		wantOverride string
		wantActive   string
	}{
		{
			name:       "set profile model is active without the selector",
			wantActive: "setmodel",
		},
		{
			name:         "env selector overrides the set profile model",
			env:          map[string]string{"STEINER_MODEL": "envmodel"},
			wantOverride: "envmodel",
			wantActive:   "envmodel",
		},
		{
			name:         "model flag overrides the env selector",
			env:          map[string]string{"STEINER_MODEL": "envmodel"},
			model:        "setmodel",
			wantOverride: "setmodel",
			wantActive:   "setmodel",
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			cfg := loadCLISetConfig(t, "", cliSetBaseConfigYAML, tc.env, CLIOverrides{Model: tc.model, Set: sets})
			if got, want := cfg.Models.Profiles["default"].DefaultModel, "setmodel"; got != want {
				t.Errorf("models.profiles.default.default_model = %q, want the --set value %q", got, want)
			}
			if got := cfg.Selection.ModelOverride; got != tc.wantOverride {
				t.Errorf("selection.model_override = %q, want %q", got, tc.wantOverride)
			}
			if got := cfg.Models.Effective.ActiveOrchestratorModel; got != tc.wantActive {
				t.Errorf("effective.active_orchestrator_model = %q, want %q", got, tc.wantActive)
			}
		})
	}
}

func TestLoadCLISetErrorsNameOccurrenceWithoutValue(t *testing.T) {
	tests := []struct {
		name   string
		set    []string
		want   []string
		absent []string
	}{
		{
			name: "syntax failure at first occurrence",
			set:  []string{"logging.level"},
			want: []string{"set assignment 1", "missing '='"},
		},
		{
			name:   "decode failure names second occurrence",
			set:    []string{"logging.level=warn", "limits.max_tokens=not-a-number"},
			want:   []string{"set assignment 2", "value does not match the config schema"},
			absent: []string{"not-a-number"},
		},
		{
			name:   "credential field",
			set:    []string{"search.kagi_api_key=secret-kagi-value"},
			want:   []string{"credential fields cannot be set"},
			absent: []string{"secret-kagi-value"},
		},
		{
			name:   "malformed YAML",
			set:    []string{"tui.fps={unclosed"},
			want:   []string{"set assignment 1", "malformed YAML"},
			absent: []string{"unclosed"},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			_, err := loadCLISetConfigResult(t, "", cliSetBaseConfigYAML, nil, CLIOverrides{Set: tc.set})
			if err == nil {
				t.Fatal("Load() error = nil, want a failure")
			}
			for _, want := range tc.want {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("error = %q, want substring %q", err, want)
				}
			}
			for _, absent := range tc.absent {
				if strings.Contains(err.Error(), absent) {
					t.Errorf("error = %q, must not contain %q", err, absent)
				}
			}
		})
	}
}

func TestLoadCLISetDedicatedFlagsWin(t *testing.T) {
	cfg := loadCLISetConfig(t, "", cliSetBaseConfigYAML, nil, CLIOverrides{
		Verbose: true,
		Model:   "default",
		Set:     []string{"logging.level=warn"},
	})
	if got := cfg.Logging.Level; got != "debug" {
		t.Errorf("logging.level = %q, want debug from --verbose", got)
	}
	if got := cfg.Selection.ModelOverride; got != "default" {
		t.Errorf("selection.model_override = %q, want default from --model", got)
	}
}

func TestLoadWithoutCLISetAppliesEnv(t *testing.T) {
	cfg := loadCLISetConfig(t, "", cliSetBaseConfigYAML, map[string]string{
		"STEINER_SUB_AGENTS_MAX_PARALLEL": "4",
		"STEINER_MAX_TURNS":               "30",
		"STEINER_MODEL":                   "default",
	}, CLIOverrides{})

	if got := cfg.SubAgent.MaxParallel; got != 4 {
		t.Errorf("sub_agent.max_parallel = %d, want 4", got)
	}
	if got := cfg.Limits.MaxTurns; got != 30 {
		t.Errorf("limits.max_turns = %d, want 30", got)
	}
	if got := cfg.Selection.ModelOverride; got != "default" {
		t.Errorf("selection.model_override = %q, want default", got)
	}
	if got := cfg.Models.Effective.ActiveOrchestratorModel; got != "default" {
		t.Errorf("effective.active_orchestrator_model = %q, want default", got)
	}
}

func TestLoadWithoutCLISetRejectsMalformedEnv(t *testing.T) {
	_, err := loadCLISetConfigResult(t, "", cliSetBaseConfigYAML, map[string]string{"STEINER_TUI_FPS": "not-a-number"}, CLIOverrides{})
	if err == nil || !strings.Contains(err.Error(), "STEINER_TUI_FPS") {
		t.Fatalf("Load() error = %v, want STEINER_TUI_FPS failure", err)
	}
}

func TestLoadCLISetRespectsProjectTrust(t *testing.T) {
	opts := cliSetLoadOptions(t, "", cliSetBaseConfigYAML, nil, CLIOverrides{Set: []string{"sub_agent.max_parallel=2"}})
	if _, err := Load(opts); !errors.Is(err, ErrProjectUntrusted) {
		t.Fatalf("Load() error = %v, want ErrProjectUntrusted", err)
	}
}

func TestLoadCLISetRecordsSandboxDisabledBy(t *testing.T) {
	const fileDisable = cliSetBaseConfigYAML + "sandbox:\n  enabled: false\n"
	tests := []struct {
		name        string
		global      string
		project     string
		set         []string
		unsafe      bool
		wantEnabled bool
		wantSource  string
	}{
		{
			name:       "direct assignment disables",
			set:        []string{"sandbox.enabled=false"},
			wantSource: SandboxDisabledByCLISet,
		},
		{
			name:       "parent object assignment disables",
			set:        []string{`sandbox={"enabled": false}`},
			wantSource: SandboxDisabledByCLISet,
		},
		{
			name:        "later enable clears source",
			set:         []string{"sandbox.enabled=false", "sandbox.enabled=true"},
			wantEnabled: true,
			wantSource:  "",
		},
		{
			name:       "later disable after enable sets source",
			set:        []string{"sandbox.enabled=true", "sandbox.enabled=false"},
			wantSource: SandboxDisabledByCLISet,
		},
		{
			name:       "global disable overwritten by cli disable",
			global:     fileDisable,
			set:        []string{"sandbox.enabled=false"},
			wantSource: SandboxDisabledByCLISet,
		},
		{
			name:        "project disable cleared by cli enable",
			project:     fileDisable,
			set:         []string{"sandbox.enabled=true"},
			wantEnabled: true,
			wantSource:  "",
		},
		{
			name:       "untoggled patch inherits global disable source",
			global:     fileDisable,
			set:        []string{"sandbox.env_passthrough_all=true"},
			wantSource: SandboxDisabledByGlobalConfig,
		},
		{
			name:       "untoggled patch keeps project disable source",
			project:    fileDisable,
			set:        []string{"sandbox.warning_on_unsupported_platform=false"},
			wantSource: SandboxDisabledByProjectConfig,
		},
		{
			name:        "untoggled patch leaves default source empty",
			set:         []string{"sandbox.env_passthrough_all=true"},
			wantEnabled: true,
			wantSource:  "",
		},
		{
			name:       "unsafe wins after set disable",
			set:        []string{"sandbox.enabled=false"},
			unsafe:     true,
			wantSource: SandboxDisabledByCLIUnsafe,
		},
		{
			name:       "unsafe wins after set enable",
			global:     fileDisable,
			set:        []string{"sandbox.enabled=true"},
			unsafe:     true,
			wantSource: SandboxDisabledByCLIUnsafe,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			cfg := loadCLISetConfig(t, tc.global, tc.project, nil, CLIOverrides{Set: tc.set, Unsafe: tc.unsafe})
			if got := cfg.Sandbox.Enabled; got != tc.wantEnabled {
				t.Errorf("Sandbox.Enabled = %v, want %v", got, tc.wantEnabled)
			}
			if got := cfg.Sandbox.DisabledBy; got != tc.wantSource {
				t.Errorf("Sandbox.DisabledBy = %q, want %q", got, tc.wantSource)
			}
		})
	}
}

// TestLoadCLISetFinalErrorsAreValueFree pins D8: once any --set assignment is
// applied, final validation and profile resolution report the supplied paths
// and, when every problem is a fixed message, that message. A problem that
// interpolates a value, name, or parser text keeps the whole combined error
// generic, because combined validation can name data from files and the
// environment as well as from the assignments.
func TestLoadCLISetFinalErrorsAreValueFree(t *testing.T) {
	const (
		cliSentinel     = "sentinel-cli-invalid-7a1c"
		fileSentinel    = "sentinel-file-invalid-3b9d"
		envSentinel     = "sentinel-env-invalid-5e2f"
		modelSentinel   = "sentinel-model-invalid-8c4a"
		profileSentinel = "sentinel-profile-invalid-1d6b"
	)
	fileInvalid := cliSetBaseConfigYAML + "logging:\n  level: " + fileSentinel + "\n"

	tests := []struct {
		name       string
		global     string
		env        map[string]string
		cli        CLIOverrides
		noSetCLI   CLIOverrides
		wantPaths  []string
		sentinel   string
		wantDetail string
		noSetWant  []string
	}{
		{
			name:      "CLI validator value",
			cli:       CLIOverrides{Set: []string{"logging.level=" + cliSentinel, "limits.max_tokens=100"}},
			wantPaths: []string{"logging.level", "limits.max_tokens"},
			sentinel:  cliSentinel,
		},
		{
			name:      "file value reached by combined validation",
			global:    fileInvalid,
			cli:       CLIOverrides{Set: []string{"limits.max_tokens=100"}},
			wantPaths: []string{"limits.max_tokens"},
			sentinel:  fileSentinel,
			noSetWant: []string{fileSentinel, "is not supported"},
		},
		{
			name:      "environment value reached by combined validation",
			env:       map[string]string{"STEINER_LOG_LEVEL": envSentinel},
			cli:       CLIOverrides{Set: []string{"limits.max_tokens=100"}},
			wantPaths: []string{"limits.max_tokens"},
			sentinel:  envSentinel,
			noSetWant: []string{envSentinel, "is not supported"},
		},
		{
			name:      "profile model reference",
			cli:       CLIOverrides{Set: []string{"models.profiles.default.default_model=" + modelSentinel, "limits.max_tokens=100"}},
			wantPaths: []string{"models.profiles.default.default_model", "limits.max_tokens"},
			sentinel:  modelSentinel,
		},
		{
			name:      "selected profile resolution",
			cli:       CLIOverrides{Profile: profileSentinel, Set: []string{"limits.max_tokens=100"}},
			noSetCLI:  CLIOverrides{Profile: profileSentinel},
			wantPaths: []string{"limits.max_tokens"},
			sentinel:  profileSentinel,
			noSetWant: []string{profileSentinel, "profile is not defined"},
		},
		{
			name:       "literal validator message from the assignment",
			cli:        CLIOverrides{Set: []string{"limits.max_tokens=0"}},
			wantPaths:  []string{"limits.max_tokens"},
			wantDetail: "limits.max_tokens must be at least 1",
		},
		{
			name:       "literal validator message from a field outside the assignment",
			global:     cliSetBaseConfigYAML + "limits:\n  max_turns: -1\n",
			cli:        CLIOverrides{Set: []string{"limits.max_tokens=100"}},
			wantPaths:  []string{"limits.max_tokens"},
			wantDetail: "limits.max_turns must be non-negative",
			noSetWant:  []string{"limits.max_turns must be non-negative"},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if tc.noSetWant == nil {
				if _, err := loadCLISetConfigResult(t, tc.global, "", tc.env, tc.noSetCLI); err != nil {
					t.Fatalf("Load() without --set error = %v, want success", err)
				}
			} else {
				_, err := loadCLISetConfigResult(t, tc.global, "", tc.env, tc.noSetCLI)
				if err == nil {
					t.Fatal("Load() without --set error = nil, want the unchanged diagnostic")
				}
				for _, want := range tc.noSetWant {
					if !strings.Contains(err.Error(), want) {
						t.Errorf("no-set error = %q, want substring %q", err, want)
					}
				}
			}

			_, err := loadCLISetConfigResult(t, tc.global, "", tc.env, tc.cli)
			if err == nil {
				t.Fatal("Load() with --set error = nil, want a failure")
			}
			if !strings.HasPrefix(err.Error(), cliSetCombinedErrorCategory) {
				t.Errorf("error = %q, want the %q category", err, cliSetCombinedErrorCategory)
			}
			if tc.sentinel != "" && strings.Contains(err.Error(), tc.sentinel) {
				t.Errorf("error = %q, must not contain resolved value %q", err, tc.sentinel)
			}
			if tc.wantDetail == "" {
				if strings.Contains(err.Error(), "invalid config:") {
					t.Errorf("error = %q, want a generic combined config error", err)
				}
			} else if !strings.Contains(err.Error(), tc.wantDetail) {
				t.Errorf("error = %q, want the safe detail %q", err, tc.wantDetail)
			}
			for _, path := range tc.wantPaths {
				if !strings.Contains(err.Error(), path) {
					t.Errorf("error = %q, want supplied path %q", err, path)
				}
			}
			if unwrapped := errors.Unwrap(err); unwrapped != nil {
				t.Errorf("errors.Unwrap(error) = %v, want nil so the raw error cannot surface", unwrapped)
			}
		})
	}
}

// TestLoadCLISetFixedTextErrorFormat pins the exact final error text. Without
// --set the validation message and its prefix are unchanged; with --set the
// category replaces that prefix instead of repeating it.
func TestLoadCLISetFixedTextErrorFormat(t *testing.T) {
	const detail = "limits.max_turns must be non-negative"

	t.Run("without --set", func(t *testing.T) {
		_, err := loadCLISetConfigResult(t, cliSetBaseConfigYAML+"limits:\n  max_turns: -1\n", "", nil, CLIOverrides{})
		if err == nil {
			t.Fatal("Load() error = nil, want a validation failure")
		}
		if got, want := err.Error(), invalidConfigPrefix+detail; got != want {
			t.Errorf("Load() error = %q, want %q", got, want)
		}
	})

	t.Run("with --set", func(t *testing.T) {
		_, err := loadCLISetConfigResult(t, "", cliSetBaseConfigYAML, nil, CLIOverrides{Set: []string{"limits.max_turns=-1"}})
		if err == nil {
			t.Fatal("Load() error = nil, want a validation failure")
		}
		want := cliSetCombinedErrorCategory + ": " + detail + " (supplied paths: limits.max_turns)"
		if got := err.Error(); got != want {
			t.Errorf("Load() error = %q, want %q", got, want)
		}
	})
}

// TestLoadCLISetMixedProblemAggregateStaysGeneric pins that one fixed-text
// problem and one problem interpolating config data keep the whole --set error
// generic, so no config data or partial detail is surfaced.
func TestLoadCLISetMixedProblemAggregateStaysGeneric(t *testing.T) {
	const sentinel = "sentinel-log-level-9f3e"
	global := cliSetBaseConfigYAML + "logging:\n  level: " + sentinel + "\n"

	_, noSetErr := loadCLISetConfigResult(t, global, "", nil, CLIOverrides{})
	if noSetErr == nil || !strings.Contains(noSetErr.Error(), sentinel) {
		t.Fatalf("Load() without --set error = %v, want the interpolated level", noSetErr)
	}

	_, err := loadCLISetConfigResult(t, global, "", nil, CLIOverrides{Set: []string{"limits.max_turns=-1"}})
	if err == nil {
		t.Fatal("Load() with --set error = nil, want a validation failure")
	}
	want := cliSetCombinedErrorCategory + " (supplied paths: limits.max_turns)"
	if got := err.Error(); got != want {
		t.Errorf("Load() error = %q, want %q", got, want)
	}
	for _, absent := range []string{sentinel, "max_turns must be non-negative"} {
		if strings.Contains(err.Error(), absent) {
			t.Errorf("error = %q, must not contain %q", err, absent)
		}
	}
	if unwrapped := errors.Unwrap(err); unwrapped != nil {
		t.Errorf("errors.Unwrap(error) = %v, want nil", unwrapped)
	}
}

func TestLoadCLISetWrapsApplyOverrideError(t *testing.T) {
	_, err := loadCLISetConfigResult(t, "", cliSetBaseConfigYAML, nil, CLIOverrides{
		Profile: " \t ",
		Set:     []string{"limits.max_tokens=100"},
	})
	if err == nil {
		t.Fatal("Load() error = nil, want applyCLIOverrides failure")
	}
	if !strings.HasPrefix(err.Error(), cliSetCombinedErrorCategory) || !strings.Contains(err.Error(), "limits.max_tokens") {
		t.Errorf("error = %q, want the fixed category and the supplied path", err)
	}
	if strings.Contains(err.Error(), "profile name is required") {
		t.Errorf("error = %q, must not expose the underlying error", err)
	}
	if unwrapped := errors.Unwrap(err); unwrapped != nil {
		t.Errorf("errors.Unwrap(error) = %v, want nil", unwrapped)
	}

	_, noSetErr := loadCLISetConfigResult(t, "", cliSetBaseConfigYAML, nil, CLIOverrides{Profile: " \t "})
	if noSetErr == nil || noSetErr.Error() != "profile name is required" {
		t.Fatalf("Load() without --set error = %v, want the unchanged profile name error", noSetErr)
	}
}

// TestCLISetFinalErrorUsesOnlyMarkedText pins that a marked-safe error
// contributes only its own message even when an outer wrapper interpolates a
// name: the generic category plus the supplied paths is all that remains.
func TestCLISetFinalErrorUsesOnlyMarkedText(t *testing.T) {
	sets := []cliSetPatch{{path: "limits.max_tokens"}}
	outer := fmt.Errorf("invalid config for %q: %w", "profile-name", newCLISetSafeError("limits.max_turns must be non-negative"))
	err := cliSetFinalError(sets, outer)
	want := "invalid combined config after --set: limits.max_turns must be non-negative (supplied paths: limits.max_tokens)"
	if got := err.Error(); got != want {
		t.Errorf("cliSetFinalError() = %q, want %q", got, want)
	}
	if unwrapped := errors.Unwrap(err); unwrapped != nil {
		t.Errorf("errors.Unwrap(error) = %v, want nil", unwrapped)
	}
}

// TestLoadCLISetPreservesTrustAndFileErrors checks that the value-free final
// error does not swallow diagnostics raised before CLI patches are applied.
func TestLoadCLISetPreservesTrustAndFileErrors(t *testing.T) {
	t.Run("untrusted project", func(t *testing.T) {
		opts := cliSetLoadOptions(t, "", cliSetBaseConfigYAML, nil, CLIOverrides{})
		_, wantErr := Load(opts)
		if !errors.Is(wantErr, ErrProjectUntrusted) {
			t.Fatalf("Load() without --set error = %v, want ErrProjectUntrusted", wantErr)
		}
		opts.CLI.Set = []string{"logging.level=warn"}
		_, gotErr := Load(opts)
		if gotErr == nil || gotErr.Error() != wantErr.Error() {
			t.Fatalf("Load() with --set error = %v, want unchanged %v", gotErr, wantErr)
		}
		if !errors.Is(gotErr, ErrProjectUntrusted) {
			t.Error("errors.Is(error, ErrProjectUntrusted) = false, want true")
		}
	})

	t.Run("malformed base file", func(t *testing.T) {
		const malformed = "logging: [unterminated\n"
		opts := cliSetLoadOptions(t, malformed, "", nil, CLIOverrides{})
		_, wantErr := loadTrusted(opts)
		if wantErr == nil {
			t.Fatal("Load() without --set error = nil, want the malformed file error")
		}
		opts.CLI.Set = []string{"logging.level=warn"}
		_, gotErr := loadTrusted(opts)
		if gotErr == nil || gotErr.Error() != wantErr.Error() {
			t.Fatalf("Load() with --set error = %v, want unchanged %v", gotErr, wantErr)
		}
		if !strings.Contains(gotErr.Error(), "parse config") || !strings.Contains(gotErr.Error(), "yaml:") {
			t.Errorf("error = %q, want the existing YAML diagnostic", gotErr)
		}
	})
}
