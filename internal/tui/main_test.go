package tui

import (
	"fmt"
	"os"
	"testing"

	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/colorprofile"

	"github.com/luispabon/steiner/internal/tui/theme"
)

// testStyles builds a *theme.Styles for tests, matching the pointer-shared
// representation used by Model and its sub-components in production code.
func testStyles(accentHex string) *theme.Styles {
	s := theme.BuildStyles(accentHex)
	return &s
}

// savedEnvVar records an environment variable TestMain redirects, so it can be
// restored to its original value or unset again.
type savedEnvVar struct {
	key   string
	value string
	set   bool
}

func TestMain(m *testing.M) {
	lipgloss.Writer.Profile = colorprofile.ASCII

	tmp, err := os.MkdirTemp("", "steiner-tui-test")
	if err != nil {
		fmt.Fprintf(os.Stderr, "failed to create temp dir for tui tests: %v\n", err)
		os.Exit(1)
	}
	// os.UserHomeDir reads HOME on Unix and USERPROFILE on Windows, while the
	// prefs, usage-stats, update and metadata stores prefer the XDG variables and
	// (on Windows) os.UserConfigDir/os.UserCacheDir read APPDATA and
	// LOCALAPPDATA. Redirect all of them so no test reaches the real profile.
	envKeys := []string{"HOME", "USERPROFILE", "XDG_STATE_HOME", "XDG_CACHE_HOME", "APPDATA", "LOCALAPPDATA"}
	savedEnv := make([]savedEnvVar, 0, len(envKeys))
	for _, key := range envKeys {
		value, set := os.LookupEnv(key)
		savedEnv = append(savedEnv, savedEnvVar{key: key, value: value, set: set})
		if err := os.Setenv(key, tmp); err != nil {
			fmt.Fprintf(os.Stderr, "failed to set %s for tui tests: %v\n", key, err)
			os.Exit(1)
		}
	}
	// Models built without an explicit WorkingDir fall back to getWorkingDir
	// and run git against it. The package dir sits inside the steiner checkout,
	// so every such model would shell out to git several times and observe the
	// developer's branch and dirty state. A non-repo dir keeps them hermetic;
	// tests that exercise git build their own repo and pass it as WorkingDir.
	getWorkingDir = func() (string, error) { return tmp, nil }
	// The package renders the same blocks thousands of times; serve keyed renders from a memo.
	markdownMemo = testMarkdownMemo.render
	code := m.Run()
	for _, saved := range savedEnv {
		var err error
		if saved.set {
			err = os.Setenv(saved.key, saved.value)
		} else {
			err = os.Unsetenv(saved.key)
		}
		if err != nil {
			fmt.Fprintf(os.Stderr, "failed to restore %s for tui tests: %v\n", saved.key, err)
			os.Exit(1)
		}
	}
	if err := os.RemoveAll(tmp); err != nil {
		fmt.Fprintf(os.Stderr, "failed to remove temp dir for tui tests: %v\n", err)
		os.Exit(1)
	}
	os.Exit(code)
}
