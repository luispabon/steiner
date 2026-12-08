package main

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

// setUserHome points HOME and USERPROFILE at dir. HOME alone does not isolate
// the profile on Windows, where os.UserHomeDir reads USERPROFILE.
func setUserHome(t *testing.T, dir string) {
	t.Helper()
	t.Setenv("HOME", dir)
	t.Setenv("USERPROFILE", dir)
}

// setUserConfigHome points the user config directory at dir, which production
// reads through os.UserConfigDir: XDG_CONFIG_HOME on Unix, %AppData% on
// Windows, and $HOME/Library/Application Support on macOS, so the home
// variables move with it.
func setUserConfigHome(t *testing.T, dir string) {
	t.Helper()
	t.Setenv("XDG_CONFIG_HOME", dir)
	t.Setenv("APPDATA", dir)
	setUserHome(t, dir)
}

// codexTokenPath returns the Codex token path production reads through
// os.UserConfigDir after setUserConfigHome. That directory differs by platform:
// macOS derives it from $HOME rather than XDG_CONFIG_HOME.
func codexTokenPath(t *testing.T) string {
	t.Helper()
	dir, err := os.UserConfigDir()
	if err != nil {
		t.Fatalf("UserConfigDir: %v", err)
	}
	return filepath.Join(dir, "steiner", "codex_auth.json")
}

// TestUserDirEnvHelpers pins that both helpers redirect the directories
// production resolves, whose platform rules differ.
func TestUserDirEnvHelpers(t *testing.T) {
	home := t.TempDir()
	setUserHome(t, home)
	if got, err := os.UserHomeDir(); err != nil || got != home {
		t.Errorf("UserHomeDir() = %q, %v; want %q, nil", got, err, home)
	}

	configHome := t.TempDir()
	setUserConfigHome(t, configHome)
	wantConfig := configHome
	if runtime.GOOS == "darwin" {
		// macOS derives the config dir from $HOME and ignores XDG_CONFIG_HOME.
		wantConfig = filepath.Join(configHome, "Library", "Application Support")
	}
	if got, err := os.UserConfigDir(); err != nil || got != wantConfig {
		t.Errorf("UserConfigDir() = %q, %v; want %q, nil", got, err, wantConfig)
	}
}
