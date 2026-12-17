package tui

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"testing"

	"github.com/luispabon/steiner/internal/tui/prefs"
	"github.com/luispabon/steiner/internal/tui/theme"
)

type capturedSlogRecord struct {
	level   slog.Level
	message string
	attrs   map[string]string
}

type recordingSlogHandler struct {
	mu      sync.Mutex
	records []capturedSlogRecord
}

func (h *recordingSlogHandler) Enabled(context.Context, slog.Level) bool { return true }

func (h *recordingSlogHandler) Handle(_ context.Context, r slog.Record) error {
	rec := capturedSlogRecord{
		level:   r.Level,
		message: r.Message,
		attrs:   make(map[string]string),
	}
	r.Attrs(func(a slog.Attr) bool {
		rec.attrs[a.Key] = a.Value.String()
		return true
	})
	h.mu.Lock()
	h.records = append(h.records, rec)
	h.mu.Unlock()
	return nil
}

func (h *recordingSlogHandler) WithAttrs([]slog.Attr) slog.Handler { return h }
func (h *recordingSlogHandler) WithGroup(string) slog.Handler      { return h }

func (h *recordingSlogHandler) find(message string) (capturedSlogRecord, bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, rec := range h.records {
		if rec.message == message {
			return rec, true
		}
	}
	return capturedSlogRecord{}, false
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
	logs := captureSlog(t)
	sentinel := errors.New("prefs unreadable")

	styles := dialogStylesWith(func() (prefs.Prefs, error) {
		return prefs.Prefs{}, sentinel
	})

	if styles.Palette != theme.DefaultPalette() {
		t.Errorf("Palette = %+v, want default %+v", styles.Palette, theme.DefaultPalette())
	}
	rec, ok := logs.find("dialog preferences unavailable, using defaults")
	if !ok {
		t.Fatal("missing warning record for prefs load failure")
	}
	if rec.level != slog.LevelWarn {
		t.Errorf("record level = %v, want %v", rec.level, slog.LevelWarn)
	}
	if !strings.Contains(rec.attrs["error"], sentinel.Error()) {
		t.Errorf("record error attr = %q, want containing %q", rec.attrs["error"], sentinel.Error())
	}
}

func TestDialogStylesFallsBackWhenPaletteResolveFails(t *testing.T) {
	logs := captureSlog(t)

	styles := dialogStylesWith(func() (prefs.Prefs, error) {
		p := prefs.DefaultPrefs()
		p.SidebarBG = "not-a-color"
		return p, nil
	})

	if styles.Palette != theme.DefaultPalette() {
		t.Errorf("Palette = %+v, want default %+v", styles.Palette, theme.DefaultPalette())
	}
	rec, ok := logs.find("dialog palette unavailable, using defaults")
	if !ok {
		t.Fatal("missing warning record for palette resolve failure")
	}
	if rec.level != slog.LevelWarn {
		t.Errorf("record level = %v, want %v", rec.level, slog.LevelWarn)
	}
	if !strings.Contains(rec.attrs["error"], "invalid sidebar background") {
		t.Errorf("record error attr = %q, want palette validation error", rec.attrs["error"])
	}
}
