// Package prefs persists TUI preferences.
package prefs

import (
	"fmt"
	"os"
	"path/filepath"

	"gopkg.in/yaml.v3"

	"github.com/luispabon/steiner/internal/fsatomic"
	"github.com/luispabon/steiner/internal/tui/theme"
)

// Prefs stores persisted TUI preferences.
type Prefs struct {
	Accent           string `yaml:"accent"`
	ShowThinking     bool   `yaml:"show_thinking"`
	HideReleaseNotes bool   `yaml:"hide_release_notes"`
	SidebarPosition  string `yaml:"sidebar_position"`
	SidebarBG        string `yaml:"sidebar_bg"`
	ContentBG        string `yaml:"content_bg"`
}

// DefaultPrefs returns the default TUI preferences.
func DefaultPrefs() Prefs {
	return Prefs{
		Accent:          "amber",
		ShowThinking:    true,
		SidebarPosition: "left",
	}
}

var userHomeDir = os.UserHomeDir

func configDir() (string, error) {
	home, err := userHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, ".config", "steiner"), nil
}

func configPath() (string, error) {
	dir, err := configDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "prefs.yaml"), nil
}

// Load reads prefs from ~/.config/steiner/prefs.yaml. Empty sidebar_bg or
// content_bg values resolve to the default palette colours, and the resolved
// background colours are returned in canonical lowercase hex. Validation covers
// only the background colours; accent and sidebar_position are not validated.
// A missing file returns DefaultPrefs() with no error; any other error returns
// DefaultPrefs() and the error.
func Load() (Prefs, error) {
	p := DefaultPrefs()
	path, err := configPath()
	if err != nil {
		return p, err
	}
	data, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return p, nil
	}
	if err != nil {
		return p, err
	}
	if err := yaml.Unmarshal(data, &p); err != nil {
		return DefaultPrefs(), err
	}
	palette, err := theme.ResolvePalette(p.SidebarBG, p.ContentBG)
	if err != nil {
		return DefaultPrefs(), fmt.Errorf("validate TUI preferences: %w", err)
	}
	p.SidebarBG, p.ContentBG = palette.SidebarBG, palette.ContentBG
	return p, nil
}

// update applies fn to the stored prefs. The read-modify-write runs under the
// prefs file's cross-process lock so concurrent setters do not lose updates.
func update(fn func(*Prefs)) error {
	path, err := configPath()
	if err != nil {
		return err
	}
	return withFileLock(path, func() error {
		p, err := Load()
		if err != nil {
			return err
		}
		fn(&p)
		return Save(p)
	})
}

// SetAccent updates the persisted accent preference.
func SetAccent(accent string) error {
	return update(func(p *Prefs) {
		p.Accent = accent
	})
}

// SetShowThinking updates the persisted thinking visibility preference.
func SetShowThinking(showThinking bool) error {
	return update(func(p *Prefs) {
		p.ShowThinking = showThinking
	})
}

// SetHideReleaseNotes updates the persisted release-notes preference. The zero
// value displays release notes, so an absent field means display is enabled.
func SetHideReleaseNotes(hide bool) error {
	return update(func(p *Prefs) {
		p.HideReleaseNotes = hide
	})
}

// Save writes prefs to ~/.config/steiner/prefs.yaml atomically and creates the
// config dir if absent. The write goes through fsatomic.WriteFile, so a
// concurrent Load sees either the old or the new file and a Windows rename that
// hits a transient sharing conflict is retried. The parent directory is fsynced
// afterwards, which fsatomic leaves to the caller.
func Save(p Prefs) error {
	if _, err := theme.ResolvePalette(p.SidebarBG, p.ContentBG); err != nil {
		return fmt.Errorf("validate TUI preferences: %w", err)
	}
	dir, err := configDir()
	if err != nil {
		return err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	path := filepath.Join(dir, "prefs.yaml")
	data, err := yaml.Marshal(p)
	if err != nil {
		return err
	}
	if err := fsatomic.WriteFile(path, data, 0o600); err != nil {
		return fmt.Errorf("write prefs %q: %w", path, err)
	}
	return syncDir(dir)
}
