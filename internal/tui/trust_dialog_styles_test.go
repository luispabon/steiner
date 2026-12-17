package tui

import (
	"context"
	"errors"
	"log/slog"
	"reflect"
	"strings"
	"sync"
	"testing"

	"github.com/luispabon/steiner/internal/tui/prefs"
	"github.com/luispabon/steiner/internal/tui/theme"
)

type dialogStyleWarning struct {
	message string
	err     error
}

func recordDialogWarnings(warnings *[]dialogStyleWarning) func(string, error) {
	return func(message string, err error) {
		*warnings = append(*warnings, dialogStyleWarning{message: message, err: err})
	}
}

type recordingSlogHandler struct {
	mu      sync.Mutex
	records []slog.Record
}

func (h *recordingSlogHandler) Enabled(context.Context, slog.Level) bool { return true }

func (h *recordingSlogHandler) Handle(_ context.Context, r slog.Record) error {
	h.mu.Lock()
	h.records = append(h.records, r)
	h.mu.Unlock()
	return nil
}

func (h *recordingSlogHandler) WithAttrs([]slog.Attr) slog.Handler { return h }
func (h *recordingSlogHandler) WithGroup(string) slog.Handler      { return h }

func (h *recordingSlogHandler) count() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return len(h.records)
}

func captureSlog(t *testing.T) *recordingSlogHandler {
	t.Helper()
	h := &recordingSlogHandler{}
	previous := slog.Default()
	slog.SetDefault(slog.New(h))
	t.Cleanup(func() { slog.SetDefault(previous) })
	return h
}

func TestDialogStylesFallsBackWhenPrefsLoadFails(t *testing.T) {
	sentinel := errors.New("prefs unreadable")
	var warnings []dialogStyleWarning

	styles := dialogStylesWith(func() (prefs.Prefs, error) {
		return prefs.Prefs{}, sentinel
	}, recordDialogWarnings(&warnings))

	want := theme.BuildStyles(theme.AccentPresets["amber"], theme.DefaultPalette())
	if !reflect.DeepEqual(styles, want) {
		t.Errorf("styles = %+v, want default fallback %+v", styles, want)
	}
	if len(warnings) != 1 {
		t.Fatalf("warnings = %+v, want one warning", warnings)
	}
	if warnings[0].message != "dialog preferences unavailable, using defaults" {
		t.Errorf("warning message = %q, want prefs fallback message", warnings[0].message)
	}
	if !errors.Is(warnings[0].err, sentinel) {
		t.Errorf("warning err = %v, want wrapping %v", warnings[0].err, sentinel)
	}
}

func TestDialogStylesFallsBackWhenPaletteResolveFails(t *testing.T) {
	var warnings []dialogStyleWarning

	styles := dialogStylesWith(func() (prefs.Prefs, error) {
		p := prefs.DefaultPrefs()
		p.SidebarBG = "not-a-color"
		return p, nil
	}, recordDialogWarnings(&warnings))

	want := theme.BuildStyles(theme.AccentPresets["amber"], theme.DefaultPalette())
	if !reflect.DeepEqual(styles, want) {
		t.Errorf("styles = %+v, want default fallback %+v", styles, want)
	}
	if len(warnings) != 1 {
		t.Fatalf("warnings = %+v, want one warning", warnings)
	}
	if warnings[0].message != "dialog palette unavailable, using defaults" {
		t.Errorf("warning message = %q, want palette fallback message", warnings[0].message)
	}
	if warnings[0].err == nil || !strings.Contains(warnings[0].err.Error(), "invalid sidebar background") {
		t.Errorf("warning err = %v, want palette validation error", warnings[0].err)
	}
}

func TestDialogStylesSuccessReportsNoWarnings(t *testing.T) {
	var warnings []dialogStyleWarning

	styles := dialogStylesWith(func() (prefs.Prefs, error) {
		return prefs.DefaultPrefs(), nil
	}, recordDialogWarnings(&warnings))

	want := theme.BuildStyles(theme.AccentPresets["amber"], theme.DefaultPalette())
	if !reflect.DeepEqual(styles, want) {
		t.Errorf("styles = %+v, want %+v", styles, want)
	}
	if len(warnings) != 0 {
		t.Errorf("warnings = %+v, want none on success", warnings)
	}
}

func TestDialogStylesFallbackNeverLogs(t *testing.T) {
	logs := captureSlog(t)
	sentinel := errors.New("prefs unreadable")
	cases := []struct {
		name string
		load func() (prefs.Prefs, error)
	}{
		{"prefs", func() (prefs.Prefs, error) { return prefs.Prefs{}, sentinel }},
		{"palette", func() (prefs.Prefs, error) {
			p := prefs.DefaultPrefs()
			p.SidebarBG = "not-a-color"
			return p, nil
		}},
	}
	want := theme.BuildStyles(theme.AccentPresets["amber"], theme.DefaultPalette())
	for _, tc := range cases {
		styles := dialogStylesWith(tc.load, nil)
		if !reflect.DeepEqual(styles, want) {
			t.Errorf("%s: styles = %+v, want default fallback %+v", tc.name, styles, want)
		}
	}
	if got := logs.count(); got != 0 {
		t.Errorf("slog records = %d, want 0", got)
	}
}

func TestDialogModelsRouteStyleWarningsThroughCallback(t *testing.T) {
	old := dialogPrefsLoad
	t.Cleanup(func() { dialogPrefsLoad = old })
	sentinel := errors.New("prefs unreadable")
	dialogPrefsLoad = func() (prefs.Prefs, error) { return prefs.Prefs{}, sentinel }

	var trustWarnings, noticeWarnings []dialogStyleWarning
	newTrustDialogModel(testInspection(), recordDialogWarnings(&trustWarnings))
	newNoticeDialogModel("Notice", "something happened", recordDialogWarnings(&noticeWarnings))

	for name, warnings := range map[string][]dialogStyleWarning{"trust": trustWarnings, "notice": noticeWarnings} {
		if len(warnings) != 1 {
			t.Errorf("%s model warnings = %+v, want one warning", name, warnings)
			continue
		}
		if warnings[0].message != "dialog preferences unavailable, using defaults" {
			t.Errorf("%s model warning message = %q", name, warnings[0].message)
		}
		if !errors.Is(warnings[0].err, sentinel) {
			t.Errorf("%s model warning err = %v, want wrapping %v", name, warnings[0].err, sentinel)
		}
	}
}
