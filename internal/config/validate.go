package config

import (
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"
)

// validationProblems collects the problems validate reports. A problem added
// with add carries only source-authored text, so the combined error may be
// reported under --set; addUnsafe records a problem that interpolates config
// data, which keeps the whole combined error generic.
type validationProblems struct {
	messages []string
	unsafe   bool
}

// add records a problem whose text is a fixed message.
func (p *validationProblems) add(msg cliSetSafeMessage) {
	p.messages = append(p.messages, string(msg))
}

// addUnsafe records a problem whose text interpolates config data.
func (p *validationProblems) addUnsafe(msg string) {
	p.messages = append(p.messages, msg)
	p.unsafe = true
}

// invalidConfigPrefix begins the combined validation message. cliSetFinalError
// trims it, because its own category already reports the config as invalid.
const invalidConfigPrefix = "invalid config: "

// validate checks cfg for problems. projectRoot is the resolved working
// directory; it may be empty, which skips checks that need it.
func validate(cfg Config, projectRoot string) error {
	var problems validationProblems

	validateProfilesConfig(&problems, cfg)
	validateProvidersConfig(&problems, cfg.Providers)
	validateTUIConfig(&problems, cfg.TUI)
	validateModelsConfig(&problems, cfg.Models.Definitions, cfg.Providers)
	validateLimitsConfig(&problems, cfg.Limits)
	validateProjectContextConfig(&problems, cfg.ProjectContext)
	validateLoggingConfig(&problems, cfg.Logging)
	validateDiagnosticsConfig(&problems, cfg.Diagnostics, projectRoot)
	validateToolsConfig(&problems, cfg.Tools)
	validateSandboxConfig(&problems, cfg.Sandbox)
	validateSearchConfig(&problems, cfg.Search)
	validateMCPConfig(&problems, cfg.MCP)
	if err := validateLSP(cfg.LSP); err != nil {
		problems.addUnsafe(err.Error())
	}
	validateDesktopNotificationsConfig(&problems, cfg.DesktopNotifications)
	validateUpdateCheckConfig(&problems, cfg.UpdateCheck)
	validateModesConfig(&problems, cfg.Modes)
	validateShellConfig(&problems, cfg.Shell)
	validateCompactionSegmentsConfig(&problems, cfg.ContextManagement.CompactionSegments)

	if len(problems.messages) == 0 {
		return nil
	}
	joined := invalidConfigPrefix + strings.Join(problems.messages, "; ")
	if problems.unsafe {
		return errors.New(joined)
	}
	return newCLISetSafeError(cliSetSafeMessage(joined))
}

func validateProfilesConfig(problems *validationProblems, cfg Config) {
	names := make([]string, 0, len(cfg.Models.Profiles))
	for name := range cfg.Models.Profiles {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		if strings.TrimSpace(cfg.Models.Profiles[name].DefaultModel) == "" {
			problems.addUnsafe(fmt.Sprintf("models.profiles.%s.default_model is required", name))
			continue
		}
		if _, err := ResolveEffectiveAssignments(&cfg, name); err != nil {
			problems.addUnsafe(err.Error())
		}
	}

	validateSubAgentConfig(problems, cfg.SubAgent)
	validateAdvisorConfig(problems, cfg.Advisor)
}

var validWorkflowHandoffDestinations = map[string]bool{
	"implement": true,
	"review":    true,
	"build":     true,
}

// validateModelReferenceMap checks that every key in aliases is a member of
// validKeys and that every value names a model alias or provider/model-id reference.
func validateModelReferenceMap(problems *validationProblems, mapName, keyLabel string, aliases map[string]string, validKeys map[string]bool, cfg Config) {
	for key, alias := range aliases {
		if !validKeys[key] {
			problems.addUnsafe(fmt.Sprintf("%s contains unknown %s %q", mapName, keyLabel, key))
			continue
		}
		if alias == "" {
			continue // empty alias means no assignment; the role inherits the profile default.
		}
		if !IsValidModelReference(&cfg, alias) {
			problems.addUnsafe(fmt.Sprintf("%s[%q] %q is not defined in models.definitions or providers", mapName, key, alias))
		}
	}
}

func validateLoggingLevel(level string) error {
	switch strings.ToLower(strings.TrimSpace(level)) {
	case "trace", "debug", "info", "warn", "error":
		return nil
	default:
		return fmt.Errorf("logging.level %q is not supported", level)
	}
}

func validateLimitsConfig(problems *validationProblems, cfg LimitsConfig) {
	if cfg.MaxTurns < 0 {
		problems.add("limits.max_turns must be non-negative")
	}
	if cfg.MaxTokens < 1 {
		problems.add("limits.max_tokens must be at least 1")
	}
	if cfg.ToolTimeoutDefault.Duration() <= 0 {
		problems.add("limits.tool_timeout_default must be greater than zero")
	}
	if cfg.ToolOutputMaxBytes < 1 {
		problems.add("limits.tool_output_max_bytes must be at least 1")
	}
	if cfg.MaxParallelTools == 0 {
		problems.add("limits.max_parallel_tools must be at least 1 (0 previously meant unbounded; use 1 for the equivalent serial behaviour, or a higher value for bounded concurrency)")
	} else if cfg.MaxParallelTools < 0 {
		problems.add("limits.max_parallel_tools must be at least 1")
	}
	for name, timeout := range cfg.ToolTimeouts {
		if name == "" {
			problems.add("limits.tool_timeouts contains an empty tool name")
			continue
		}
		if timeout.Duration() <= 0 {
			problems.addUnsafe(fmt.Sprintf("limits.tool_timeouts[%q] must be greater than zero", name))
			continue
		}
		// The Bash cap must be a whole number of seconds; other tools may keep
		// sub-second timeouts.
		if name == "bash" && timeout.Duration()%int64(time.Second) != 0 {
			problems.addUnsafe(fmt.Sprintf("limits.tool_timeouts[%q] must be a whole number of seconds", name))
		}
	}
}

func validateDesktopNotificationsConfig(problems *validationProblems, cfg desktopNotificationsConfig) {
	if cfg.Duration < 0 {
		problems.add("desktop_notifications.duration must be non-negative")
	}
}

func validateUpdateCheckConfig(problems *validationProblems, cfg UpdateCheckConfig) {
	if cfg.IntervalHours < 0 {
		problems.add("update_check.interval_hours must be non-negative")
	}
}
