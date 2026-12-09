//go:build windows

package builtin

import (
	"path/filepath"
	"strings"
)

// gitBashEnv builds the environment for a Git for Windows bash: startup hooks
// are stripped, the first installed MSYS2 toolchain is selected, and its bin
// plus usr\bin go first on PATH.
func gitBashEnv(root string, probe bashProbe) []string {
	env := withoutEnvKeys(stripBashStartupVars(probe.environ), "MSYSTEM", "PATH")
	pathParts := make([]string, 0, 3)
	for _, toolchain := range gitBashToolchains {
		// A missing toolchain directory just means it is not installed.
		if probe.statExists(filepath.Join(root, toolchain)) != nil {
			continue
		}
		env = append(env, "MSYSTEM="+strings.ToUpper(toolchain))
		pathParts = append(pathParts, filepath.Join(root, toolchain, "bin"))
		break
	}
	pathParts = append(pathParts, filepath.Join(root, "usr", "bin"))
	if existing := envValue(probe.environ, "PATH"); existing != "" {
		pathParts = append(pathParts, existing)
	}
	return append(env, "PATH="+strings.Join(pathParts, ";"))
}

// stripBashStartupVars drops BASH_ENV and ENV. Bash sources both before its
// regular startup files, so an inherited value would run host code in every
// steiner shell. The result stays non-nil even when everything is stripped:
// nil means "inherit" and would bring the hooks back.
func stripBashStartupVars(environ []string) []string {
	return withoutEnvKeys(environ, "BASH_ENV", "ENV")
}

// withoutEnvKeys returns environ minus entries whose name matches keys.
func withoutEnvKeys(environ []string, keys ...string) []string {
	out := make([]string, 0, len(environ))
	for _, entry := range environ {
		if matchesEnvKey(entry, keys) {
			continue
		}
		out = append(out, entry)
	}
	return out
}

// matchesEnvKey compares entry's name to keys case-insensitively, because
// Windows environment names are case-insensitive.
func matchesEnvKey(entry string, keys []string) bool {
	name, _, found := strings.Cut(entry, "=")
	if !found {
		return false
	}
	for _, key := range keys {
		if strings.EqualFold(name, key) {
			return true
		}
	}
	return false
}

// envValue returns the last value for key, the one os/exec keeps when an
// environment repeats a case-insensitive name.
func envValue(environ []string, key string) string {
	value := ""
	for _, entry := range environ {
		name, entryValue, found := strings.Cut(entry, "=")
		if found && strings.EqualFold(name, key) {
			value = entryValue
		}
	}
	return value
}
