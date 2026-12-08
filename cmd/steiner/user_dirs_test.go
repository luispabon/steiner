package main

import (
	"os"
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
// Windows.
func setUserConfigHome(t *testing.T, dir string) {
	t.Helper()
	t.Setenv("XDG_CONFIG_HOME", dir)
	t.Setenv("APPDATA", dir)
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
	if got, err := os.UserConfigDir(); err != nil || got != configHome {
		t.Errorf("UserConfigDir() = %q, %v; want %q, nil", got, err, configHome)
	}
}
