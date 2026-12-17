package tui

import (
	"fmt"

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

// themeLookup resolves a registered theme by name. It is a test seam;
// production code uses theme.Get.
var themeLookup = theme.Get

// resolveTheme resolves name from the theme registry. An empty name or a
// missing default returns theme.Default(). An unknown name intentionally falls
// back to the steiner theme through theme.Get's registry contract. A lookup
// error is returned so the caller can report it instead of the TUI writing to
// os.Stderr.
func resolveTheme(name string) (theme.Theme, error) {
	if name == "" {
		return theme.Default(), nil
	}
	t, err := themeLookup(name)
	if err != nil {
		return nil, fmt.Errorf("resolve theme %q: %w", name, err)
	}
	if t == nil {
		return theme.Default(), nil
	}
	return t, nil
}
