package main

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/luispabon/steiner/internal/tui/prefs"
	"github.com/luispabon/steiner/internal/update"
)

func TestReleaseNotesTUIConfigGateMatrix(t *testing.T) {
	now := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	tests := []struct {
		name      string
		version   string
		channel   string
		resume    bool
		setup     func(t *testing.T)
		wantFetch bool
		wantAuto  bool
	}{
		{
			name:      "stable fresh start",
			version:   "1.2.3",
			channel:   "stable",
			wantFetch: true,
			wantAuto:  true,
		},
		{
			name:      "v-prefixed stable fresh start",
			version:   "v1.2.3",
			channel:   "stable",
			wantFetch: true,
			wantAuto:  true,
		},
		{
			name:    "dev version",
			version: "dev",
			channel: "dev",
		},
		{
			name:    "dev-prefixed version",
			version: "dev-abc123",
			channel: "stable",
		},
		{
			name:    "dev channel",
			version: "1.2.3",
			channel: "dev",
		},
		{
			name:    "git-describe build off a tag",
			version: "1.2.3-4-gabc1234",
			channel: "stable",
		},
		{
			name:    "dirty build",
			version: "1.2.3-dirty",
			channel: "stable",
		},
		{
			name:    "untagged commit",
			version: "abc1234",
			channel: "stable",
		},
		{
			name:    "prerelease",
			version: "1.2.3-rc1",
			channel: "stable",
		},
		{
			name:    "build metadata",
			version: "1.2.3+build5",
			channel: "stable",
		},
		{
			name:    "two components",
			version: "1.2",
			channel: "stable",
		},
		{
			name:      "fresh start skipped while resuming",
			version:   "1.2.3",
			channel:   "stable",
			resume:    true,
			wantFetch: true,
		},
		{
			name:      "hidden preference",
			version:   "1.2.3",
			channel:   "stable",
			wantFetch: true,
			setup: func(t *testing.T) {
				t.Helper()
				if err := prefs.SetHideReleaseNotes(true); err != nil {
					t.Fatalf("SetHideReleaseNotes(true) = %v", err)
				}
			},
		},
		{
			name:      "already shown for this version",
			version:   "1.2.3",
			channel:   "stable",
			wantFetch: true,
			setup: func(t *testing.T) {
				t.Helper()
				if err := prefs.MarkReleaseNotesShown("1.2.3"); err != nil {
					t.Fatalf("MarkReleaseNotesShown() = %v", err)
				}
			},
		},
		{
			name:      "shown for an older version",
			version:   "1.2.3",
			channel:   "stable",
			wantFetch: true,
			wantAuto:  true,
			setup: func(t *testing.T) {
				t.Helper()
				if err := prefs.MarkReleaseNotesShown("1.0.0"); err != nil {
					t.Fatalf("MarkReleaseNotesShown() = %v", err)
				}
			},
		},
		{
			name:      "failure backoff pending",
			version:   "1.2.3",
			channel:   "stable",
			wantFetch: true,
			setup: func(t *testing.T) {
				t.Helper()
				if err := prefs.MarkReleaseNotesFailure("1.2.3", now); err != nil {
					t.Fatalf("MarkReleaseNotesFailure() = %v", err)
				}
			},
		},
		{
			name:      "failure backoff elapsed",
			version:   "1.2.3",
			channel:   "stable",
			wantFetch: true,
			wantAuto:  true,
			setup: func(t *testing.T) {
				t.Helper()
				if err := prefs.MarkReleaseNotesFailure("1.2.3", now.Add(-7*time.Hour)); err != nil {
					t.Fatalf("MarkReleaseNotesFailure() = %v", err)
				}
			},
		},
		{
			name:      "failure backoff recorded for another version",
			version:   "2.0.0",
			channel:   "stable",
			wantFetch: true,
			wantAuto:  true,
			setup: func(t *testing.T) {
				t.Helper()
				if err := prefs.MarkReleaseNotesFailure("1.2.3", now); err != nil {
					t.Fatalf("MarkReleaseNotesFailure() = %v", err)
				}
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Setenv("HOME", t.TempDir())
			t.Setenv("XDG_CACHE_HOME", t.TempDir())
			if tt.setup != nil {
				tt.setup(t)
			}

			fetch, auto := releaseNotesTUIConfig(tt.version, tt.channel, tt.resume, now)

			if (fetch != nil) != tt.wantFetch {
				t.Errorf("fetch configured = %v, want %v", fetch != nil, tt.wantFetch)
			}
			if auto != tt.wantAuto {
				t.Errorf("automatic display = %v, want %v", auto, tt.wantAuto)
			}
		})
	}
}

func TestDescribeReleaseNotesError(t *testing.T) {
	if err := describeReleaseNotesError(nil); err != nil {
		t.Fatalf("describeReleaseNotesError(nil) = %v, want nil", err)
	}

	limited := describeReleaseNotesError(update.ErrReleaseNotesRateLimited)
	if !errors.Is(limited, update.ErrReleaseNotesRateLimited) {
		t.Fatalf("rate limit error lost its sentinel: %v", limited)
	}
	if !strings.Contains(limited.Error(), "STEINER_GITHUB_TOKEN") {
		t.Fatalf("rate limit error = %q, want a token hint", limited)
	}

	notFound := errors.New("not found")
	if got := describeReleaseNotesError(notFound); got != notFound {
		t.Fatalf("describeReleaseNotesError(non-rate-limit) = %v, want the original error", got)
	}
}
