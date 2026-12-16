package tui

import (
	"fmt"
	"os"

	"github.com/luispabon/steiner/internal/tui/theme"
)

// resolveAccentPreset resolves an accent preset name to its hex color value.
// If preset is "random", it returns a random preset from AccentPresets.
// Otherwise, it returns the hex value for the named preset, or "" if not found.
// randIntn is used for random selection and allows deterministic testing.
func resolveAccentPreset(preset string, randIntn func(int) int) string {
	if preset == "random" {
		// Collect all preset keys in sorted order for deterministic randomness
		keys := sortedKeys(theme.AccentPresets)

		if len(keys) == 0 {
			return ""
		}
		idx := randIntn(len(keys))
		return theme.AccentPresets[keys[idx]]
	}
	return theme.AccentPresets[preset]
}

func setEnabledSkills(enabled map[string]bool, names []string) {
	for name := range enabled {
		enabled[name] = false
	}
	for _, name := range names {
		if _, ok := enabled[name]; ok {
			enabled[name] = true
		}
	}
}

func (m *Model) setEnabledSkills(names []string) {
	if m.enabledSkills == nil {
		m.enabledSkills = make(map[string]bool, len(m.skillNames))
		for _, name := range m.skillNames {
			m.enabledSkills[name] = false
		}
	}
	setEnabledSkills(m.enabledSkills, names)
}

func resolveTheme(name string) theme.Theme {
	if name == "" {
		return theme.Default()
	}
	t, err := theme.Get(name)
	if err != nil {
		fmt.Fprintf(os.Stderr, "theme not found: %s, using default\n", name)
		return theme.Default()
	}
	if t == nil {
		return theme.Default()
	}
	return t
}
