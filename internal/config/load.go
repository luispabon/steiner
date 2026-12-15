package config

import (
	"errors"
	"fmt"
	"os"
	"strings"
	"time"
)

var (
	userHomeDir = os.UserHomeDir
	getwd       = os.Getwd
)

// CLIOverrides contains command-line override values.
type CLIOverrides struct {
	ConfigPath string
	Model      string
	Profile    string
	Verbose    bool
	Unsafe     bool
	// Set holds raw --set PATH=VALUE assignments in command-line order.
	Set []string
}

// LoadOptions contains options for loading configuration.
type LoadOptions struct {
	GlobalConfigPath  string
	ProjectConfigPath string
	WorkingDir        string
	HomeDir           string
	Env               map[string]string
	CLI               CLIOverrides
	// ProjectTrust gates whether the project config layer may be applied.
	// The zero value refuses an existing project config.
	ProjectTrust ProjectTrust
}

// ProjectTrustIgnore skips the project config layer entirely: Load neither
// stats nor reads it, so project data cannot fail or alter the load.
const ProjectTrustIgnore ProjectTrust = ProjectTrustTrusted + 1

func loadEnvironment(env map[string]string) map[string]string {
	if env != nil {
		return env
	}
	return environMap(os.Environ())
}

// Load loads configuration from files, environment variables, and CLI overrides.
func Load(opts LoadOptions) (Config, error) {
	env := loadEnvironment(opts.Env)
	cfg := defaultConfig(env)

	homeDir, err := resolveHomeDir(opts.HomeDir, env)
	if err != nil {
		return Config{}, err
	}
	workingDir, err := resolveWorkingDir(opts.WorkingDir)
	if err != nil {
		return Config{}, err
	}

	for _, item := range selectConfigLayers(resolveConfigPaths(opts, homeDir, workingDir), opts.ProjectTrust) {
		if err := checkProjectTrust(item, opts.ProjectTrust); err != nil {
			return Config{}, err
		}
		patch, err := readConfigPatch(item.path, env, item.allowMissing)
		if err != nil {
			return Config{}, err
		}
		applyPatch(&cfg, patch)
		recordSandboxDisabledBy(&cfg, patch, sandboxFileDisabledBy(item.project))
	}

	sets, err := parseCLISetPatches(opts.CLI.Set)
	if err != nil {
		return Config{}, err
	}
	patches := make([]configPatch, len(sets))
	for i, set := range sets {
		patches[i] = set.patch
	}
	if err := applyEnvOverridesMasked(&cfg, env, envIntMaskFromPatches(patches...)); err != nil {
		return Config{}, err
	}
	for _, set := range sets {
		applyPatch(&cfg, set.patch)
		recordSandboxDisabledBy(&cfg, set.patch, SandboxDisabledByCLISet)
	}
	// STEINER_MODEL is an independent selector, so it is resolved against the
	// model catalog the file and set layers produced, not an earlier one.
	applyEnvModelOverride(&cfg, envLookup(env))
	if err := applyCLIOverrides(&cfg, opts.CLI); err != nil {
		return Config{}, cliSetFinalError(sets, err)
	}
	normalizePaths(&cfg, homeDir)
	normalizeExecutionModes(&cfg)
	applyMCPDefaults(&cfg.MCP)
	if err := validate(cfg, workingDir); err != nil {
		return Config{}, cliSetFinalError(sets, err)
	}

	effective, err := ResolveEffectiveAssignments(&cfg, cfg.Selection.Profile)
	if err != nil {
		return Config{}, cliSetFinalError(sets, err)
	}
	if cfg.Selection.ModelOverride != "" {
		effective.ActiveOrchestratorModel = cfg.Selection.ModelOverride
	}
	cfg.Models.Effective = effective

	return cfg, nil
}

// selectConfigLayers returns the ordered file layers to apply, dropping empty
// paths and, for ProjectTrustIgnore, the project layer before any I/O.
func selectConfigLayers(paths []configFilePatch, trust ProjectTrust) []configFilePatch {
	layers := make([]configFilePatch, 0, len(paths))
	for _, item := range paths {
		if item.path == "" {
			continue
		}
		if item.project && trust == ProjectTrustIgnore {
			continue
		}
		layers = append(layers, item)
	}
	return layers
}

// parseCLISetPatches decodes each raw --set assignment exactly once, in
// command-line order, keeping the rendered path for value-free diagnostics. A
// failure names its 1-based occurrence; the parser's errors never echo the
// assignment text.
func parseCLISetPatches(assignments []string) ([]cliSetPatch, error) {
	if len(assignments) == 0 {
		return nil, nil
	}
	sets := make([]cliSetPatch, 0, len(assignments))
	for i, assignment := range assignments {
		set, err := parseCLISet(assignment)
		if err != nil {
			return nil, fmt.Errorf("set assignment %d: %w", i+1, err)
		}
		sets = append(sets, set)
	}
	return sets, nil
}

// cliSetCombinedErrorCategory is the fixed, value-free label for a failure
// after CLI assignments were applied. The resolved config may quote values
// from those assignments or from file and environment fields combined with
// them, so only a message marked via cliSetSafeError may be reported.
const cliSetCombinedErrorCategory = "invalid combined config after --set"

// cliSetCombinedError reports a late load failure. It carries the fixed
// category, an optional safe detail, and the rendered assignment paths.
type cliSetCombinedError struct {
	// detail is the marked-safe message; empty keeps the error generic.
	detail string
	paths  []string
}

func (e *cliSetCombinedError) Error() string {
	msg := cliSetCombinedErrorCategory
	if e.detail != "" {
		msg += ": " + e.detail
	}
	return fmt.Sprintf("%s (supplied paths: %s)", msg, strings.Join(e.paths, ", "))
}

// cliSetFinalError returns err unchanged when no assignment was applied and a
// value-free error otherwise. A marked-safe error contributes only its own
// text, never the outer wrapped chain's, which could interpolate a name. The
// returned error deliberately does not wrap err: unwrapping would expose
// resolved values from the assignments or from combined file and environment
// fields.
func cliSetFinalError(sets []cliSetPatch, err error) error {
	if err == nil || len(sets) == 0 {
		return err
	}
	paths := make([]string, len(sets))
	for i, set := range sets {
		paths[i] = set.path
	}
	detail := ""
	var safe *cliSetSafeError
	if errors.As(err, &safe) {
		detail = strings.TrimPrefix(safe.Error(), invalidConfigPrefix)
	}
	return &cliSetCombinedError{detail: detail, paths: paths}
}

// checkProjectTrust refuses an existing, untrusted project config layer. A
// missing project config is always allowed; readConfigPatch handles that
// case (empty patch, or the existing "does not exist" error for an explicit
// --config path). Load skips the project layer before this check when
// ProjectTrust is ProjectTrustIgnore.
func checkProjectTrust(item configFilePatch, trust ProjectTrust) error {
	if !item.project || trust == ProjectTrustTrusted {
		return nil
	}
	switch _, statErr := os.Stat(item.path); {
	case statErr == nil:
		return fmt.Errorf("load project config %q: %w", item.path, ErrProjectUntrusted)
	case os.IsNotExist(statErr):
		return nil
	default:
		return fmt.Errorf("stat project config %q: %w", item.path, statErr)
	}
}

// recordSandboxDisabledBy sets cfg.Sandbox.DisabledBy to source when patch
// disables the sandbox and clears it when patch enables the sandbox, leaving
// it untouched if patch doesn't set sandbox.enabled.
func recordSandboxDisabledBy(cfg *Config, patch configPatch, source string) {
	if patch.Sandbox == nil || patch.Sandbox.Enabled == nil {
		return
	}
	if *patch.Sandbox.Enabled {
		cfg.Sandbox.DisabledBy = ""
		return
	}
	cfg.Sandbox.DisabledBy = source
}

func sandboxFileDisabledBy(project bool) string {
	if project {
		return SandboxDisabledByProjectConfig
	}
	return SandboxDisabledByGlobalConfig
}

func normalizeExecutionModes(cfg *Config) {
	if cfg.Modes.Default == "" {
		cfg.Modes.Default = ExecutionModeBuild
	}
}

// defaultMCPConnectTimeout is the default per-server MCP connect timeout used
// when a server omits connect_timeout (or sets it to zero). 15s mirrors
// crush's default (issue #409 range 5-30s).
const defaultMCPConnectTimeout = 15 * time.Second

// applyMCPDefaults normalizes per-server MCP defaults after patching.
func applyMCPDefaults(cfg *MCPConfig) {
	for name, srv := range cfg.Servers {
		if srv.Transport == "" {
			srv.Transport = "stdio"
			cfg.Servers[name] = srv
		}
		if srv.Approval == "" {
			srv.Approval = "ask"
			cfg.Servers[name] = srv
		}
		if srv.ConnectTimeout.IsZero() {
			srv.ConnectTimeout = Duration{value: int64(defaultMCPConnectTimeout), set: true}
			cfg.Servers[name] = srv
		}
	}
}
