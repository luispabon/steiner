package tui

import (
	"errors"
	"strings"
	"testing"

	"github.com/luispabon/steiner/internal/tui/theme"
)

func TestResolveThemeDefaults(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"", "steiner"} {
		got, err := resolveTheme(name)
		if err != nil {
			t.Errorf("resolveTheme(%q) error = %v, want nil", name, err)
		}
		if got == nil {
			t.Errorf("resolveTheme(%q) returned nil theme", name)
		}
	}
}

func TestResolveThemeUnknownNameFallsBackToSteiner(t *testing.T) {
	t.Parallel()
	// theme.Get's registry contract resolves an unknown name to the steiner
	// theme; resolveTheme preserves that fallback instead of reporting an error.
	got, err := resolveTheme("does-not-exist")
	if err != nil {
		t.Fatalf("resolveTheme() error = %v, want nil fallback", err)
	}
	want, err := theme.Get("steiner")
	if err != nil {
		t.Fatalf("theme.Get(%q) error = %v", "steiner", err)
	}
	if got != want {
		t.Errorf("resolveTheme(unknown) = %v, want steiner theme %v", got, want)
	}
}

func TestResolveThemeReportsLookupError(t *testing.T) {
	sentinel := errors.New("theme registry unavailable")
	old := themeLookup
	t.Cleanup(func() { themeLookup = old })
	themeLookup = func(string) (theme.Theme, error) { return nil, sentinel }

	got, err := resolveTheme("solarized")
	if !errors.Is(err, sentinel) {
		t.Fatalf("resolveTheme() error = %v, want wrapping %v", err, sentinel)
	}
	if !strings.Contains(err.Error(), "solarized") {
		t.Errorf("resolveTheme() error = %q, want theme name", err.Error())
	}
	if got != nil {
		t.Errorf("resolveTheme() theme = %v, want nil on error", got)
	}
}

func TestNewAppReportsThemeLookupError(t *testing.T) {
	sentinel := errors.New("theme registry unavailable")
	old := themeLookup
	t.Cleanup(func() { themeLookup = old })
	themeLookup = func(string) (theme.Theme, error) { return nil, sentinel }

	_, err := NewApp(Config{Theme: "solarized"})
	if !errors.Is(err, sentinel) {
		t.Fatalf("NewApp() error = %v, want wrapping %v", err, sentinel)
	}
}

func TestNewModelFallsBackAndRecordsThemeError(t *testing.T) {
	sentinel := errors.New("theme registry unavailable")
	old := themeLookup
	t.Cleanup(func() { themeLookup = old })
	themeLookup = func(string) (theme.Theme, error) { return nil, sentinel }

	m := newModel(Config{Theme: "solarized"}, nil)
	if m.activeTheme == nil {
		t.Fatal("activeTheme = nil, want default fallback")
	}
	if len(m.devLog.entries) != 1 {
		t.Fatalf("dev log entries = %d, want 1", len(m.devLog.entries))
	}
	entry := m.devLog.entries[0]
	if entry.Severity != devLogWarning || entry.Source != "config" {
		t.Errorf("dev log entry = (%v, %q), want (%v, config)", entry.Severity, entry.Source, devLogWarning)
	}
	if !strings.Contains(entry.Message, sentinel.Error()) {
		t.Errorf("dev log message = %q, want containing %q", entry.Message, sentinel.Error())
	}
}
