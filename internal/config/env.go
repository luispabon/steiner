package config

import (
	"fmt"
	"strconv"
	"strings"
	"time"
)

func applyEnvOverrides(cfg *Config, env map[string]string) error {
	if err := applyEnvOverridesMasked(cfg, env, nil); err != nil {
		return err
	}
	// The selector resolves against the catalog available at call time; Load
	// calls applyEnvModelOverride itself after the CLI patches are applied.
	return applyEnvModelOverride(cfg, envLookup(env))
}

// applyEnvOverridesMasked applies environment overrides, skipping the integer
// destinations that mask marks because a CLI patch assigns the same field. The
// STEINER_MODEL selector is applied separately: Load resolves it after the CLI
// patches build the model catalog.
func applyEnvOverridesMasked(cfg *Config, env map[string]string, mask envIntMask) error {
	lookup := envLookup(env)

	if err := applyEnvIntOverrides(cfg, lookup, mask); err != nil {
		return err
	}
	applyEnvLoggingOverrides(cfg, lookup)
	applyEnvSearchOverrides(cfg, lookup)

	return nil
}

func envLookup(env map[string]string) func(string) (string, bool) {
	return func(name string) (string, bool) {
		value, ok := env[name]
		return value, ok
	}
}

// envIntMask marks integer destinations that a CLI patch assigns. It is indexed
// like envIntOverrides, so each entry suppresses exactly its own variable.
type envIntMask []bool

// envIntOverrides maps each integer environment variable to its config
// destination and reports whether a decoded patch assigns that same field.
var envIntOverrides = []struct {
	name     string
	target   func(*Config) *int
	assigned func(configPatch) bool
}{
	{"STEINER_SUB_AGENTS_MAX_PARALLEL", func(c *Config) *int { return &c.SubAgent.MaxParallel }, func(p configPatch) bool { return p.SubAgent != nil && p.SubAgent.MaxParallel != nil }},
	{"STEINER_TUI_FPS", func(c *Config) *int { return &c.TUI.FPS }, func(p configPatch) bool { return p.TUI != nil && p.TUI.FPS != nil }},
	{"STEINER_MAX_TURNS", func(c *Config) *int { return &c.Limits.MaxTurns }, func(p configPatch) bool { return p.Limits != nil && p.Limits.MaxTurns != nil }},
	{"STEINER_MAX_TOKENS", func(c *Config) *int { return &c.Limits.MaxTokens }, func(p configPatch) bool { return p.Limits != nil && p.Limits.MaxTokens != nil }},
	{"STEINER_TOOL_OUTPUT_MAX_BYTES", func(c *Config) *int { return &c.Limits.ToolOutputMaxBytes }, func(p configPatch) bool { return p.Limits != nil && p.Limits.ToolOutputMaxBytes != nil }},
	{"STEINER_MAX_PARALLEL_TOOLS", func(c *Config) *int { return &c.Limits.MaxParallelTools }, func(p configPatch) bool { return p.Limits != nil && p.Limits.MaxParallelTools != nil }},
}

// envIntMaskFromPatches marks every integer destination assigned by any patch,
// including assignments that set a parent object.
func envIntMaskFromPatches(patches ...configPatch) envIntMask {
	mask := make(envIntMask, len(envIntOverrides))
	for _, patch := range patches {
		for i, override := range envIntOverrides {
			if override.assigned(patch) {
				mask[i] = true
			}
		}
	}
	return mask
}

// masked reports whether the destination at row i is masked. A nil or short
// mask reports false, preserving the unmasked behavior.
func (m envIntMask) masked(i int) bool {
	return i < len(m) && m[i]
}

func applyEnvIntOverrides(cfg *Config, lookup func(string) (string, bool), mask envIntMask) error {
	for i, override := range envIntOverrides {
		if mask.masked(i) {
			continue
		}
		if err := applyEnvIntOverride(override.target(cfg), override.name, lookup); err != nil {
			return err
		}
	}
	return nil
}

func applyEnvLoggingOverrides(cfg *Config, lookup func(string) (string, bool)) {
	if value, ok := lookup("STEINER_LOG_LEVEL"); ok {
		cfg.Logging.Level = value
	}
	if value, ok := lookup("STEINER_LOG_FILE"); ok {
		cfg.Logging.File = value
	}
	if value, ok := lookup("STEINER_COMPACTION_LOG_FILE"); ok {
		cfg.Logging.CompactionLogFile = value
	}
}

func applyEnvSearchOverrides(cfg *Config, lookup func(string) (string, bool)) {
	overrides := []struct {
		dst *string
		env string
	}{
		{&cfg.Search.KagiAPIKey, "KAGI_API_KEY"},
		{&cfg.Search.BraveAPIKey, "BRAVE_API_KEY"},
	}
	for _, o := range overrides {
		if *o.dst == "" {
			if v, ok := lookup(o.env); ok {
				*o.dst = v
			}
		}
	}
}

func applyEnvModelOverride(cfg *Config, lookup func(string) (string, bool)) error {
	value, ok := lookup("STEINER_MODEL")
	if !ok {
		return nil
	}
	if IsValidModelReference(cfg, value) {
		cfg.Selection.ModelOverride = value
	}
	return nil
}

func applyEnvIntOverride(target *int, name string, lookup func(string) (string, bool)) error {
	value, ok := lookup(name)
	if !ok {
		return nil
	}
	parsed, err := strconv.Atoi(value)
	if err != nil {
		return fmt.Errorf("invalid %s: %w", name, err)
	}
	*target = parsed
	return nil
}

func isEnvName(name string) bool {
	if name == "" {
		return false
	}
	for i := 0; i < len(name); i++ {
		if i == 0 {
			if !isEnvStart(name[i]) {
				return false
			}
			continue
		}
		if !isEnvContinue(name[i]) {
			return false
		}
	}
	return true
}

func isEnvStart(ch byte) bool {
	return ch == '_' || (ch >= 'A' && ch <= 'Z') || (ch >= 'a' && ch <= 'z')
}

func isEnvContinue(ch byte) bool {
	return isEnvStart(ch) || (ch >= '0' && ch <= '9')
}

func parseDurationString(value string) (time.Duration, error) {
	return time.ParseDuration(strings.TrimSpace(value))
}

func formatDurationNanos(nanos int64) string {
	return time.Duration(nanos).String()
}
