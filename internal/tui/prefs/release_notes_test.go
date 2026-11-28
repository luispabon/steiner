package prefs

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/luispabon/steiner/internal/filelock"
)

// setCacheHome points prefs and the release-notes state at temp dirs.
func setCacheHome(t *testing.T) (homeDir, cacheDir string) {
	t.Helper()
	homeDir = t.TempDir()
	cacheDir = t.TempDir()
	t.Setenv("HOME", homeDir)
	t.Setenv("XDG_CACHE_HOME", cacheDir)
	return homeDir, cacheDir
}

func TestLoadDefaultsHideReleaseNotesToFalse(t *testing.T) {
	homeDir, _ := setCacheHome(t)
	cfgDir := filepath.Join(homeDir, ".config", "steiner")
	if err := os.MkdirAll(cfgDir, 0o700); err != nil {
		t.Fatal(err)
	}
	// A prefs file written before the release-notes preference existed.
	if err := os.WriteFile(filepath.Join(cfgDir, "prefs.yaml"), []byte("accent: mint\nshow_thinking: false\nsidebar_position: right\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	p, err := Load()
	if err != nil {
		t.Fatalf("Load() = _, %v", err)
	}
	if p.HideReleaseNotes {
		t.Fatal("Load() enabled HideReleaseNotes for a prefs file without the field")
	}
	if p.Accent != "mint" || p.ShowThinking || p.SidebarPosition != "right" {
		t.Fatalf("Load() lost existing prefs: %#v", p)
	}
}

func TestSetHideReleaseNotesPreservesOtherPrefs(t *testing.T) {
	setCacheHome(t)
	initial := Prefs{
		Accent:          "mint",
		ShowThinking:    true,
		SidebarPosition: "right",
		SidebarBG:       "#112233",
		ContentBG:       "#445566",
	}
	if err := Save(initial); err != nil {
		t.Fatalf("Save() = %v", err)
	}

	for _, hide := range []bool{true, false} {
		if err := SetHideReleaseNotes(hide); err != nil {
			t.Fatalf("SetHideReleaseNotes(%v) = %v", hide, err)
		}
		got, err := Load()
		if err != nil {
			t.Fatalf("Load() = _, %v", err)
		}
		want := initial
		want.HideReleaseNotes = hide
		if got != want {
			t.Fatalf("after SetHideReleaseNotes(%v), Load() = %#v, want %#v", hide, got, want)
		}
	}
}

func TestConcurrentPrefSettersKeepEveryUpdate(t *testing.T) {
	setCacheHome(t)
	if err := Save(DefaultPrefs()); err != nil {
		t.Fatalf("Save() = %v", err)
	}

	var wg sync.WaitGroup
	errs := make(chan error, 3)
	wg.Add(3)
	go func() {
		defer wg.Done()
		errs <- SetAccent("mint")
	}()
	go func() {
		defer wg.Done()
		errs <- SetShowThinking(false)
	}()
	go func() {
		defer wg.Done()
		errs <- SetHideReleaseNotes(true)
	}()
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatalf("concurrent setter = %v", err)
		}
	}

	got, err := Load()
	if err != nil {
		t.Fatalf("Load() = _, %v", err)
	}
	if got.Accent != "mint" || got.ShowThinking || !got.HideReleaseNotes {
		t.Fatalf("lost concurrent pref update: %#v", got)
	}
}

func TestReleaseNotesStatePath(t *testing.T) {
	homeDir, cacheDir := setCacheHome(t)
	got, err := releaseNotesStatePath()
	if err != nil {
		t.Fatalf("releaseNotesStatePath() = _, %v", err)
	}
	if want := filepath.Join(cacheDir, "steiner", "release-notes.json"); got != want {
		t.Fatalf("releaseNotesStatePath() = %q, want %q", got, want)
	}

	// An empty XDG_CACHE_HOME falls back to the ~/.cache convention.
	t.Setenv("XDG_CACHE_HOME", "")
	got, err = releaseNotesStatePath()
	if err != nil {
		t.Fatalf("releaseNotesStatePath() = _, %v", err)
	}
	if want := filepath.Join(homeDir, ".cache", "steiner", "release-notes.json"); got != want {
		t.Fatalf("releaseNotesStatePath() without XDG = %q, want %q", got, want)
	}
}

func TestLoadReleaseNotesStateMissingIsEmpty(t *testing.T) {
	setCacheHome(t)
	state, err := LoadReleaseNotesState()
	if err != nil {
		t.Fatalf("LoadReleaseNotesState() = _, %v", err)
	}
	if state != (ReleaseNotesState{}) {
		t.Fatalf("LoadReleaseNotesState() = %#v, want empty state", state)
	}
	if !state.ShouldAttempt("1.0.0", time.Now()) {
		t.Fatal("empty state suppressed the first automatic attempt")
	}
}

func TestMarkReleaseNotesShown(t *testing.T) {
	_, cacheDir := setCacheHome(t)
	if err := MarkReleaseNotesShown("1.2.3"); err != nil {
		t.Fatalf("MarkReleaseNotesShown() = %v", err)
	}

	state, err := LoadReleaseNotesState()
	if err != nil {
		t.Fatalf("LoadReleaseNotesState() = _, %v", err)
	}
	if state.Version != "1.2.3" || !state.RetryAfter.IsZero() {
		t.Fatalf("state = %#v, want version 1.2.3 and no retry", state)
	}
	if state.ShouldAttempt("1.2.3", time.Now()) {
		t.Fatal("shown version was offered again")
	}
	if !state.ShouldAttempt("1.3.0", time.Now()) {
		t.Fatal("a newer version was suppressed by the shown version")
	}

	path := filepath.Join(cacheDir, "steiner", "release-notes.json")
	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat state file: %v", err)
	}
	if mode := info.Mode().Perm(); mode != 0o600 {
		t.Errorf("state file perms: got %o, want 0o600", mode)
	}
	dirInfo, err := os.Stat(filepath.Dir(path))
	if err != nil {
		t.Fatalf("stat cache dir: %v", err)
	}
	if mode := dirInfo.Mode().Perm(); mode != 0o700 {
		t.Errorf("cache dir perms: got %o, want 0o700", mode)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read state file: %v", err)
	}
	var decoded ReleaseNotesState
	if err := json.Unmarshal(data, &decoded); err != nil {
		t.Fatalf("state file is not JSON: %v", err)
	}
	if decoded.Version != "1.2.3" {
		t.Errorf("state file version = %q, want 1.2.3", decoded.Version)
	}
}

func TestMarkReleaseNotesFailureBackoff(t *testing.T) {
	setCacheHome(t)
	now := time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)
	if err := MarkReleaseNotesFailure(now); err != nil {
		t.Fatalf("MarkReleaseNotesFailure() = %v", err)
	}

	state, err := LoadReleaseNotesState()
	if err != nil {
		t.Fatalf("LoadReleaseNotesState() = _, %v", err)
	}
	if want := now.Add(6 * time.Hour); !state.RetryAfter.Equal(want) {
		t.Fatalf("RetryAfter = %v, want %v", state.RetryAfter, want)
	}

	tests := []struct {
		name string
		at   time.Time
		want bool
	}{
		{name: "immediately after failure", at: now, want: false},
		{name: "one second before backoff ends", at: now.Add(6*time.Hour - time.Second), want: false},
		{name: "end of backoff", at: now.Add(6 * time.Hour), want: true},
		{name: "after backoff", at: now.Add(24 * time.Hour), want: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := state.ShouldAttempt("1.0.0", tt.at); got != tt.want {
				t.Fatalf("ShouldAttempt(%v) = %v, want %v", tt.at, got, tt.want)
			}
		})
	}
}

func TestMarkReleaseNotesFailurePreservesShownVersion(t *testing.T) {
	setCacheHome(t)
	if err := MarkReleaseNotesShown("1.0.0"); err != nil {
		t.Fatalf("MarkReleaseNotesShown() = %v", err)
	}
	now := time.Now()
	if err := MarkReleaseNotesFailure(now); err != nil {
		t.Fatalf("MarkReleaseNotesFailure() = %v", err)
	}

	state, err := LoadReleaseNotesState()
	if err != nil {
		t.Fatalf("LoadReleaseNotesState() = _, %v", err)
	}
	if state.Version != "1.0.0" {
		t.Fatalf("Version = %q, want 1.0.0", state.Version)
	}
	if state.ShouldAttempt("1.1.0", now) {
		t.Fatal("failure backoff did not suppress a different version")
	}
}

func TestMarkReleaseNotesShownClearsBackoff(t *testing.T) {
	setCacheHome(t)
	if err := MarkReleaseNotesFailure(time.Now()); err != nil {
		t.Fatalf("MarkReleaseNotesFailure() = %v", err)
	}
	if err := MarkReleaseNotesShown("2.0.0"); err != nil {
		t.Fatalf("MarkReleaseNotesShown() = %v", err)
	}

	state, err := LoadReleaseNotesState()
	if err != nil {
		t.Fatalf("LoadReleaseNotesState() = _, %v", err)
	}
	if !state.RetryAfter.IsZero() {
		t.Fatalf("RetryAfter = %v after a successful display, want zero", state.RetryAfter)
	}
}

func TestCorruptReleaseNotesStateIsIgnored(t *testing.T) {
	_, cacheDir := setCacheHome(t)
	dir := filepath.Join(cacheDir, "steiner")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "release-notes.json"), []byte("not json"), 0o600); err != nil {
		t.Fatal(err)
	}

	state, err := LoadReleaseNotesState()
	if err != nil {
		t.Fatalf("LoadReleaseNotesState() = _, %v", err)
	}
	if state != (ReleaseNotesState{}) {
		t.Fatalf("LoadReleaseNotesState() = %#v, want empty state", state)
	}
	if err := MarkReleaseNotesShown("1.0.0"); err != nil {
		t.Fatalf("MarkReleaseNotesShown() over corrupt state = %v", err)
	}
	state, err = LoadReleaseNotesState()
	if err != nil {
		t.Fatalf("LoadReleaseNotesState() = _, %v", err)
	}
	if state.Version != "1.0.0" {
		t.Fatalf("Version = %q after recovery, want 1.0.0", state.Version)
	}
}

func TestReleaseNotesStateLockFailure(t *testing.T) {
	setCacheHome(t)
	oldAcquire := acquireLock
	t.Cleanup(func() { acquireLock = oldAcquire })
	acquireLock = func(context.Context, string) (*filelock.Lock, error) {
		return nil, errors.New("mock lock error")
	}

	if err := MarkReleaseNotesShown("1.0.0"); err == nil {
		t.Fatal("MarkReleaseNotesShown() ignored a lock failure")
	}
	if err := MarkReleaseNotesFailure(time.Now()); err == nil {
		t.Fatal("MarkReleaseNotesFailure() ignored a lock failure")
	}
}
