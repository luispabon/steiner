package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"time"

	"github.com/luispabon/steiner/internal/tui/prefs"
	"github.com/luispabon/steiner/internal/update"
)

// releaseNotesFetchTimeout bounds one release-notes request so a slow or
// stalled GitHub connection cannot hold a fetch open for the whole session.
const releaseNotesFetchTimeout = 5 * time.Second

// releaseNotesTUIConfig returns the TUI's release-notes fetcher and whether to
// show the notes automatically at startup. Dev builds and the dev channel have
// no exact release to display, so they get no fetcher and /release-notes
// reports the notes as unavailable. The fetcher is independent of
// update_check and serves both the manual command and the automatic display.
//
// Automatic display needs a fresh stable start: not --resume, no
// hide_release_notes preference, and a release-notes state that has neither
// shown this version already nor recorded a recent failure.
func releaseNotesTUIConfig(ver, releaseChannel string, resume bool, now time.Time) (func() (update.ReleaseNotes, error), bool) {
	if isDevBuild(ver) || releaseChannel != "stable" {
		return nil, false
	}
	fetch := func() (update.ReleaseNotes, error) {
		ctx, cancel := context.WithTimeout(context.Background(), releaseNotesFetchTimeout)
		defer cancel()
		notes, err := update.FetchReleaseNotes(ctx, "luispabon", "steiner", ver, os.Getenv("STEINER_GITHUB_TOKEN"))
		return notes, describeReleaseNotesError(err)
	}
	if resume {
		return fetch, false
	}
	p, err := prefs.Load()
	if err != nil || p.HideReleaseNotes {
		return fetch, false
	}
	state, err := prefs.LoadReleaseNotesState()
	if err != nil {
		return fetch, false
	}
	return fetch, state.ShouldAttempt(ver, now)
}

// describeReleaseNotesError adds the token hint to a rate-limited response.
// The manual command shows this text; automatic failures stay silent.
func describeReleaseNotesError(err error) error {
	if err == nil || !errors.Is(err, update.ErrReleaseNotesRateLimited) {
		return err
	}
	return fmt.Errorf("%w; set STEINER_GITHUB_TOKEN to avoid GitHub's anonymous rate limit", err)
}
