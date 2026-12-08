package provider

import (
	"fmt"
	"os"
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
	tmp, err := os.MkdirTemp("", "steiner-provider-test")
	if err != nil {
		fmt.Fprintf(os.Stderr, "failed to create temp dir: %v\n", err)
		os.Exit(1)
	}
	old, had := os.LookupEnv("XDG_CACHE_HOME")
	if err := os.Setenv("XDG_CACHE_HOME", tmp); err != nil {
		fmt.Fprintf(os.Stderr, "failed to set XDG_CACHE_HOME: %v\n", err)
		os.Exit(1)
	}
	// The cache and home dirs are redirected for the whole process, so no test
	// reaches the real profile: os.UserConfigDir reads APPDATA on Windows and
	// os.UserHomeDir reads USERPROFILE there. Linux reads neither.
	profileEnv := []struct {
		name  string
		value string
		set   bool
	}{
		{name: "APPDATA"},
		{name: "USERPROFILE"},
	}
	for i := range profileEnv {
		value, ok := os.LookupEnv(profileEnv[i].name)
		profileEnv[i].value, profileEnv[i].set = value, ok
		if err := os.Setenv(profileEnv[i].name, tmp); err != nil {
			fmt.Fprintf(os.Stderr, "failed to set %s: %v\n", profileEnv[i].name, err)
			os.Exit(1)
		}
	}
	if err := seedModelsDevCacheDir(tmp, "{}"); err != nil {
		fmt.Fprintf(os.Stderr, "failed to seed models.dev cache: %v\n", err)
		os.Exit(1)
	}

	code := m.Run()

	if had {
		err = os.Setenv("XDG_CACHE_HOME", old)
	} else {
		err = os.Unsetenv("XDG_CACHE_HOME")
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "failed to restore XDG_CACHE_HOME: %v\n", err)
		os.Exit(1)
	}
	for _, env := range profileEnv {
		if env.set {
			err = os.Setenv(env.name, env.value)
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
