package provider

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestMain(m *testing.M) {
	// A cancelled delivery drains the interrupted CLI turn; tests that exercise
	// the fallback path would each wait out the full bound, so shorten it here.
	// A test that needs its own bound sets claudeSubDrainTimeout.
	claudeSubDrainTimeout = 50 * time.Millisecond
	// A recovery attempt waits out its backoff before it runs; tests that feed a
	// recoverable failure would each pay it, so shorten it here. A test that needs
	// the schedule sets claudeSubRetryBackoff.
	claudeSubRetryBackoff = []time.Duration{0, 0}
	// The helper children re-exec this binary and exit inside
	// TestClaudeSubHelperProcess, so a temp dir and seeded cache created here
	// would never be removed.
	if os.Getenv(claudeSubHelperModeEnv) != "" {
		os.Exit(m.Run())
	}
	tmp, err := os.MkdirTemp("", "steiner-provider-test")
	if err != nil {
		fmt.Fprintf(os.Stderr, "failed to create temp dir: %v\n", err)
		os.Exit(1)
	}
	// The profile dirs are redirected for the whole process, so no test reaches
	// the real profile: os.UserHomeDir reads HOME on Unix and USERPROFILE on
	// Windows, os.UserConfigDir and os.UserCacheDir read XDG_CONFIG_HOME and
	// XDG_CACHE_HOME on Unix and APPDATA and LOCALAPPDATA on Windows, and the
	// usage-stats, quota and catalog stores read XDG_STATE_HOME. XDG_CACHE_HOME
	// also roots the models.dev cache seeded below.
	profileEnv := []struct {
		name   string
		target string
		old    string
		set    bool
	}{
		{name: "HOME", target: tmp},
		{name: "USERPROFILE", target: tmp},
		{name: "APPDATA", target: filepath.Join(tmp, "AppData", "Roaming")},
		{name: "LOCALAPPDATA", target: filepath.Join(tmp, "AppData", "Local")},
		{name: "XDG_CONFIG_HOME", target: filepath.Join(tmp, ".config")},
		{name: "XDG_STATE_HOME", target: filepath.Join(tmp, ".local", "state")},
		{name: "XDG_CACHE_HOME", target: tmp},
	}
	for i := range profileEnv {
		env := &profileEnv[i]
		env.old, env.set = os.LookupEnv(env.name)
		if err := os.Setenv(env.name, env.target); err != nil {
			fmt.Fprintf(os.Stderr, "failed to set %s: %v\n", env.name, err)
			os.Exit(1)
		}
	}
	if err := seedModelsDevCacheDir(tmp, "{}"); err != nil {
		fmt.Fprintf(os.Stderr, "failed to seed models.dev cache: %v\n", err)
		os.Exit(1)
	}

	code := m.Run()

	for _, env := range profileEnv {
		if env.set {
			err = os.Setenv(env.name, env.old)
		} else {
			err = os.Unsetenv(env.name)
		}
		if err != nil {
			fmt.Fprintf(os.Stderr, "failed to restore %s: %v\n", env.name, err)
			os.Exit(1)
		}
	}
	if err := os.RemoveAll(tmp); err != nil {
		fmt.Fprintf(os.Stderr, "failed to remove temp dir: %v\n", err)
		os.Exit(1)
	}
	os.Exit(code)
}

// TestTestMainRedirectsProfileEnv proves the suite runs against the temp
// profile rather than the developer's real one.
func TestTestMainRedirectsProfileEnv(t *testing.T) {
	home, err := os.UserHomeDir()
	if err != nil {
		t.Fatalf("UserHomeDir: %v", err)
	}
	if !strings.Contains(home, "steiner-provider-test") {
		t.Errorf("UserHomeDir = %q, want the steiner-provider-test temp profile", home)
	}
	for _, key := range []string{"USERPROFILE", "APPDATA", "LOCALAPPDATA", "XDG_CONFIG_HOME", "XDG_STATE_HOME", "XDG_CACHE_HOME"} {
		if dir := os.Getenv(key); !strings.HasPrefix(dir, home) {
			t.Errorf("%s = %q, want it under %q", key, dir, home)
		}
	}
}
