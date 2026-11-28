package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"regexp"
	"time"

	"github.com/luispabon/steiner/internal/tui/prefs"
	"github.com/luispabon/steiner/internal/update"
)

// releaseNotesFetchTimeout bounds one release-notes request so a slow or
// stalled GitHub connection cannot hold a fetch open for the whole session.
const releaseNotesFetchTimeout = 5 * time.Second

// releaseVersionPattern matches a clean, stable release version: three numeric
// components with an optional leading "v". Local builds are excluded by
// construction. `make` derives the version from git describe, so a build off a
// tag carries a "-<commits>-g<sha>" suffix, a dirty tree a "-dirty" suffix,
// prereleases a "-rc" style suffix, and a tree with no tags a bare commit SHA.
var releaseVersionPattern = regexp.MustCompile(`^[vV]?\d+\.\d+\.\d+$`)

// isReleaseVersion reports whether v names one exact published release, so its
// GitHub release notes can be fetched. Dev, git-describe, dirty and prerelease
// builds are not releases: nothing is fetched or displayed for them.
func isReleaseVersion(v string) bool {
	return releaseVersionPattern.MatchString(v)
}

// releaseNotesTUIConfig returns the TUI's release-notes fetcher and whether to
// show the notes automatically at startup. Builds that are not an exact stable
// release get no fetcher, so they never touch the network and /release-notes
// reports the notes as unavailable. The fetcher is independent of
// update_check and serves both the manual command and the automatic display.
//
// Automatic display needs a fresh release start: not --resume, no
// hide_release_notes preference, and a release-notes state that has neither
// shown this version already nor recorded a recent failure.
func releaseNotesTUIConfig(ver, releaseChannel string, resume bool, now time.Time) (func() (update.ReleaseNotes, error), bool) {
	if !isReleaseVersion(ver) || releaseChannel != "stable" {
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
