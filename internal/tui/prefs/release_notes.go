package prefs

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/luispabon/steiner/internal/filelock"
	"github.com/luispabon/steiner/internal/fsatomic"
)

// ReleaseNotesRetryBackoff is how long automatic release-notes display stays
// suppressed after a failed attempt, including a 404 for a missing release.
const ReleaseNotesRetryBackoff = 6 * time.Hour

// ReleaseNotesState records which release's notes were displayed and, after a
// failure, the earliest time to retry that version. It lives beside the
// update-check cache so clearing the cache re-arms release notes.
type ReleaseNotesState struct {
	Version      string    `json:"version,omitempty"`
	RetryAfter   time.Time `json:"retry_after,omitzero"`
	RetryVersion string    `json:"retry_version,omitempty"`
}

// ShouldAttempt reports whether an automatic attempt may run for
// currentVersion at now: the notes for that version were not displayed yet and
// any failure backoff for that same version has elapsed.
//
// A state file written before failures were scoped to a version has a
// RetryAfter but no RetryVersion. That deadline suppresses every version until
// it expires, matching the behaviour it was written with.
func (s ReleaseNotesState) ShouldAttempt(currentVersion string, now time.Time) bool {
	if s.Version == currentVersion {
		return false
	}
	if !now.Before(s.RetryAfter) {
		return true
	}
	return s.RetryVersion != "" && s.RetryVersion != currentVersion
}

// releaseNotesStatePath returns the release-notes state file in the same
// per-user cache directory as the update-check cache.
func releaseNotesStatePath() (string, error) {
	base := os.Getenv("XDG_CACHE_HOME")
	if base == "" {
		home, err := userHomeDir()
		if err != nil {
			return "", err
		}
		base = filepath.Join(home, ".cache")
	}
	return filepath.Join(base, "steiner", "release-notes.json"), nil
}

// acquireLock takes a store's stable sibling lock file. Tests replace it to
// exercise lock failures.
var acquireLock = filelock.Acquire

// withFileLock runs fn while holding path's sibling lock file so concurrent
// processes serialize their whole read-modify-write.
//
// The parent directory is created first because the lock file lives beside the
// store. A platform or filesystem without advisory locking reports an
// unsupported Lock, which still runs fn unlocked: this package has no warning
// sink, and stderr is unavailable while the TUI owns the terminal.
func withFileLock(path string, fn func() error) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return fmt.Errorf("create dir for %q: %w", path, err)
	}
	lock, err := acquireLock(context.Background(), path+".lock")
	if err != nil {
		return fmt.Errorf("lock %q: %w", path, err)
	}
	err = fn()
	// A release failure must not mask the callback's own error.
	if releaseErr := lock.Release(); releaseErr != nil && err == nil {
		return fmt.Errorf("unlock %q: %w", path, releaseErr)
	}
	return err
}

// loadReleaseNotesState reads the state at path. A missing or corrupt file is
// treated as an empty state so a bad cache cannot block release notes; the next
// write replaces it.
func loadReleaseNotesState(path string) ReleaseNotesState {
	data, err := os.ReadFile(path)
	if err != nil {
		return ReleaseNotesState{}
	}
	var state ReleaseNotesState
	if err := json.Unmarshal(data, &state); err != nil {
		return ReleaseNotesState{}
	}
	return state
}

// LoadReleaseNotesState reads the persisted release-notes state. A missing or
// corrupt state file yields an empty state, so callers treat it as "nothing
// shown and no backoff" rather than failing.
func LoadReleaseNotesState() (ReleaseNotesState, error) {
	path, err := releaseNotesStatePath()
	if err != nil {
		return ReleaseNotesState{}, err
	}
	return loadReleaseNotesState(path), nil
}

// MarkReleaseNotesShown records version as displayed and clears any failure
// backoff. Call it only after the notes are on screen, so a crash before
// display retries on the next launch.
func MarkReleaseNotesShown(version string) error {
	return updateReleaseNotesState(func(s *ReleaseNotesState) {
		s.Version = version
		s.RetryAfter = time.Time{}
		s.RetryVersion = ""
	})
}

// MarkReleaseNotesFailure suppresses automatic release-notes attempts for
// version for ReleaseNotesRetryBackoff from now, leaving the displayed version
// untouched. Notes for a different version are unaffected. Any failed check,
// including a 404 for a missing release, belongs here.
func MarkReleaseNotesFailure(version string, now time.Time) error {
	return updateReleaseNotesState(func(s *ReleaseNotesState) {
		s.RetryAfter = now.Add(ReleaseNotesRetryBackoff)
		s.RetryVersion = version
	})
}

func updateReleaseNotesState(fn func(*ReleaseNotesState)) error {
	path, err := releaseNotesStatePath()
	if err != nil {
		return err
	}
	return withFileLock(path, func() error {
		state := loadReleaseNotesState(path)
		fn(&state)
		data, err := json.Marshal(state)
		if err != nil {
			return fmt.Errorf("marshal release notes state: %w", err)
		}
		if err := fsatomic.WriteFile(path, data, 0o600); err != nil {
			return fmt.Errorf("write release notes state %q: %w", path, err)
		}
		return nil
	})
}
