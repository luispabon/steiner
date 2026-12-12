package config

import (
	"fmt"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
)

// validAgentTypes mirrors delegation.AllAgentTypes to avoid a circular import
// (internal/delegation imports internal/config).
var validAgentTypes = map[string]bool{
	"explore":      true,
	"research":     true,
	"code":         true,
	"documentor":   true,
	"evaluate":     true,
	"sanity_check": true,
	"review":       true,
	"vision":       true,
}

// agentTypeNames returns the valid agent type names in sorted order, so
// validation messages list them deterministically without restating the set.
func agentTypeNames() string {
	names := make([]string, 0, len(validAgentTypes))
	for name := range validAgentTypes {
		names = append(names, name)
	}
	sort.Strings(names)
	return strings.Join(names, ", ")
}

var validOneShotPhases = map[string]bool{
	"plan":      true,
	"implement": true,
	"review":    true,
}

func validateSubAgentConfig(problems *validationProblems, cfg SubAgentConfig) {
	if cfg.MaxParallel == 0 {
		problems.add("sub_agent.max_parallel must be at least 1 (0 previously had no runtime effect; use 1 for serial delegation, or a higher value for bounded concurrency)")
	} else if cfg.MaxParallel < 0 {
		problems.add("sub_agent.max_parallel must be at least 1")
	}
	if !cfg.OrchestrationLevel.Valid() {
		problems.addUnsafe(fmt.Sprintf("sub_agent.orchestration_level must be one of: low, standard (got %q)", cfg.OrchestrationLevel))
	}
	if !cfg.Enabled {
		return
	}
	if cfg.MaxTurns < MinSubAgentMaxTurns {
		problems.addUnsafe(fmt.Sprintf("sub_agent.max_turns must be at least %d when enabled", MinSubAgentMaxTurns))
	}
	if cfg.MaxTokens < 1 {
		problems.add("sub_agent.max_tokens must be at least 1 when enabled")
	}
	if cfg.MaxFollowUps < 1 {
		problems.add("sub_agent.max_follow_ups must be at least 1 when enabled")
	}
}

func validateAdvisorConfig(problems *validationProblems, cfg AdvisorConfig) {
	if cfg.Enabled {
		if cfg.MaxUsesPerRun < 1 {
			problems.add("advisor.max_uses_per_run must be at least 1 when enabled")
		}
		if cfg.MaxUsesPerSubAgent < 1 {
			problems.add("advisor.max_uses_per_sub_agent must be at least 1 when enabled")
		}
	}
	if cfg.MaxTokens != nil && *cfg.MaxTokens < 1 {
		problems.add("advisor.max_tokens must be greater than zero when set")
	}
	if cfg.ContextReductionThresholdTokens != 0 && cfg.ContextReductionThresholdTokens < minAdvisorContextReductionThresholdTokens {
		problems.addUnsafe(fmt.Sprintf("advisor.context_reduction_threshold_tokens must be 0 (disabled) or at least %d (got %d)", minAdvisorContextReductionThresholdTokens, cfg.ContextReductionThresholdTokens))
	}
	if cfg.Timeout != nil && cfg.Timeout.IsZero() {
		problems.add("advisor.timeout must be greater than zero when set")
	}
}

func validateProjectContextConfig(problems *validationProblems, cfg ProjectContextConfig) {
	if cfg.MaxBytes < 1 {
		problems.add("project_context.max_bytes must be at least 1")
	}
}

func validateLoggingConfig(problems *validationProblems, cfg LoggingConfig) {
	if err := validateLoggingLevel(cfg.Level); err != nil {
		problems.addUnsafe(err.Error())
	}
	if strings.TrimSpace(cfg.File) == "" {
		problems.add("logging.file is required")
	}
}

// reservedToolNames lists built-in tool names that must not be overridden
// by user config tools. Source of truth: internal/tool/builtin/builtins.go
// (the ToolDef.Name values returned by Builtins). This set is declared here
// to avoid an import cycle (internal/tool imports internal/config).
var reservedToolNames = map[string]bool{
	"read":             true,
	"glob":             true,
	"grep":             true,
	"bash":             true,
	"mutate":           true,
	"fetch_url":        true,
	"workflow_handoff": true,
}

// ReservedToolNames returns a sorted copy of the built-in tool names that
// config tools may not override. The set mirrors internal/tool/builtin/builtins.go
// and is declared here to avoid an import cycle.
func ReservedToolNames() []string {
	names := make([]string, 0, len(reservedToolNames))
	for name := range reservedToolNames {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

func validateToolsConfig(problems *validationProblems, tools map[string]ToolConfig) {
	for name, tool := range tools {
		if reservedToolNames[name] {
			problems.addUnsafe(fmt.Sprintf("tools[%q]: name is reserved by a built-in tool", name))
		}
		if strings.TrimSpace(name) == "" {
			problems.add("tools contains an empty tool name")
		}
		if strings.TrimSpace(tool.Exec) == "" {
			problems.addUnsafe(fmt.Sprintf("tools[%q].exec is required", name))
		}
		if tool.Timeout.IsZero() {
			problems.addUnsafe(fmt.Sprintf("tools[%q].timeout must be greater than zero", name))
		}
	}
}

func validateShellConfig(problems *validationProblems, cfg ShellConfig) {
	// An empty path means platform default resolution; the resolver checks
	// that the chosen executable exists when it launches.
	if cfg.BashPath == "" || filepath.IsAbs(cfg.BashPath) {
		return
	}
	problems.add("shell.bash_path must be an absolute path")
}

// isLauncherAbsPath reports whether path is a fully qualified path that a
// Windows host can launch from. sandbox.windows_launcher_path targets Windows,
// so a config loaded on another host must still accept the drive and UNC forms
// a Windows host uses, and native absolute paths stay valid off Windows.
func isLauncherAbsPath(path string) bool {
	if isWindowsAbsPath(path) {
		return true
	}
	// On Windows filepath.IsAbs is not enough: it accepts UNC spellings with
	// no share and other forms that cannot name a launcher.
	return runtime.GOOS != "windows" && filepath.IsAbs(path)
}

// isWindowsAbsPath reports whether path is a drive-qualified or UNC absolute
// path: a letter drive followed by a separator, or two separators, a server
// and a non-empty share.
func isWindowsAbsPath(path string) bool {
	if len(path) >= 3 && isASCIILetter(path[0]) && path[1] == ':' {
		return path[2] == '\\' || path[2] == '/'
	}
	if len(path) < 2 || !isWindowsSeparator(path[0]) || !isWindowsSeparator(path[1]) {
		return false
	}
	parts := strings.FieldsFunc(path[2:], func(r rune) bool { return r == '\\' || r == '/' })
	return len(parts) >= 2
}

func isWindowsSeparator(b byte) bool {
	return b == '\\' || b == '/'
}

func isASCIILetter(b byte) bool {
	return 'a' <= b && b <= 'z' || 'A' <= b && b <= 'Z'
}

func validateSandboxConfig(problems *validationProblems, cfg SandboxConfig) {
	if cfg.WindowsLauncherPath != "" && !isLauncherAbsPath(cfg.WindowsLauncherPath) {
		problems.add("sandbox.windows_launcher_path must be an absolute path")
	}
	for i, entry := range cfg.EnvPassthrough {
		trimmed := strings.TrimSpace(entry)
		if trimmed == "" {
			problems.addUnsafe(fmt.Sprintf("sandbox.env_passthrough[%d] (%q): must not be empty", i, entry))
			continue
		}
		if trimmed == "*" {
			problems.addUnsafe(fmt.Sprintf("sandbox.env_passthrough[%d] (%q): a bare '*' would pass through the entire environment; use sandbox.env_passthrough_all instead", i, entry))
			continue
		}
		if strings.Contains(trimmed, "=") {
			problems.addUnsafe(fmt.Sprintf("sandbox.env_passthrough[%d] (%q): must not contain '='", i, entry))
			continue
		}
		if strings.Contains(strings.TrimSuffix(trimmed, "*"), "*") {
			problems.addUnsafe(fmt.Sprintf("sandbox.env_passthrough[%d] (%q): '*' is only permitted as the final character", i, entry))
		}
	}
}
