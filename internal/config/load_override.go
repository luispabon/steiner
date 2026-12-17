package config

import (
	"errors"
	"path/filepath"
	"strings"
)

// applyCLIOverrides applies command-line overrides to the config.
func applyCLIOverrides(cfg *Config, cli CLIOverrides) error {
	if cli.Profile != "" {
		if strings.TrimSpace(cli.Profile) == "" {
			return errors.New("profile name is required")
		}
		cfg.Selection.Profile = cli.Profile
	}
	if cli.Model != "" && IsValidModelReference(cfg, cli.Model) {
		cfg.Selection.ModelOverride = cli.Model
	}
	if cli.Verbose {
		cfg.Logging.Level = "debug"
	}
	if cli.Unsafe {
		cfg.Sandbox.Enabled = false
		cfg.Sandbox.DisabledBy = SandboxDisabledByCLIUnsafe
	}
	return nil
}

// normalizePaths expands ~ to home directory in path fields.
func normalizePaths(cfg *Config, homeDir string) {
	cfg.Logging.File = expandHomePath(cfg.Logging.File, homeDir)
	cfg.Logging.CompactionLogFile = expandHomePath(cfg.Logging.CompactionLogFile, homeDir)
	cfg.Diagnostics.Dir = expandHomePath(cfg.Diagnostics.Dir, homeDir)

	for i := range cfg.ProjectContext.ExtraFiles {
		cfg.ProjectContext.ExtraFiles[i] = expandHomePath(cfg.ProjectContext.ExtraFiles[i], homeDir)
	}
	for i := range cfg.ProjectContext.IgnoreFiles {
		cfg.ProjectContext.IgnoreFiles[i] = expandHomePath(cfg.ProjectContext.IgnoreFiles[i], homeDir)
	}
	for i := range cfg.Paths.WritablePaths {
		cfg.Paths.WritablePaths[i] = expandHomePath(cfg.Paths.WritablePaths[i], homeDir)
	}
	for i := range cfg.Paths.BlockedPaths {
		cfg.Paths.BlockedPaths[i] = expandHomePath(cfg.Paths.BlockedPaths[i], homeDir)
	}
	for i := range cfg.Paths.ExcludePaths {
		cfg.Paths.ExcludePaths[i] = expandHomePath(cfg.Paths.ExcludePaths[i], homeDir)
	}
	for name, tool := range cfg.Tools {
		tool.Exec = expandHomePath(tool.Exec, homeDir)
		cfg.Tools[name] = tool
	}
	for i := range cfg.Sandbox.HostMounts {
		cfg.Sandbox.HostMounts[i].Path = expandHomePath(cfg.Sandbox.HostMounts[i].Path, homeDir)
	}
	cfg.Sandbox.WindowsLauncherPath = expandHomePath(cfg.Sandbox.WindowsLauncherPath, homeDir)
	cfg.LSP.CacheDir = expandHomePath(cfg.LSP.CacheDir, homeDir)
}

func expandHomePath(path, homeDir string) string {
	if path == "" || !strings.HasPrefix(path, "~") {
		return path
	}
	if path == "~" {
		return homeDir
	}
	if strings.HasPrefix(path, "~/") && homeDir != "" {
		return filepath.Join(homeDir, path[2:])
	}
	return path
}

// environMap converts a slice of environment variables (KEY=VALUE) to a map.
func environMap(env []string) map[string]string {
	out := make(map[string]string, len(env))
	for _, entry := range env {
		key, value, ok := strings.Cut(entry, "=")
		if !ok {
			continue
		}
		out[key] = value
	}
	return out
}
