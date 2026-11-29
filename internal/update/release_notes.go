package update

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Sentinel errors returned by FetchReleaseNotes so callers can handle expected
// GitHub responses without matching error strings.
var (
	// ErrReleaseNotesNotFound reports that GitHub has no release for the
	// requested version tag (HTTP 404).
	ErrReleaseNotesNotFound = errors.New("release notes not found")
	// ErrReleaseNotesRateLimited reports that GitHub refused the release notes
	// request through rate limiting or insufficient access (HTTP 403 or 429).
	ErrReleaseNotesRateLimited = errors.New("release notes request rate limited")
	// ErrReleaseNotesTagMismatch reports that GitHub returned a release without
	// a tag_name or with one that differs from the requested version, so its
	// notes do not describe that version and must not be displayed.
	ErrReleaseNotesTagMismatch = errors.New("release notes tag mismatch")
)

const (
	// maxReleaseNotesTitleBytes bounds the sanitized release title so a long
	// name cannot flood the terminal.
	maxReleaseNotesTitleBytes = 200
	// maxReleaseNotesBodyBytes bounds the sanitized release body. Notes are
	// displayed in full, so the bound keeps a hostile or huge body from
	// swamping the session.
	maxReleaseNotesBodyBytes = 16 * 1024
	// titleTruncatedSuffix replaces the cut tail of an oversized title.
	titleTruncatedSuffix = "..."
	// BodyTruncatedSuffix is appended to a body cut at its bound. It stays in
	// Body for display code that wants to strip it, while BodyTruncated reports
	// the cut without inspecting the text.
	BodyTruncatedSuffix = "\n\n[release notes truncated]"
)

// ReleaseNotes is the displayable subset of a GitHub release published for one
// exact version.
type ReleaseNotes struct {
	// TagName is the release tag, which FetchReleaseNotes verifies equals the
	// normalized requested version before returning notes.
	TagName string
	// Title is the release name with terminal escape sequences removed and
	// bounded to maxReleaseNotesTitleBytes. It falls back to TagName when the
	// release has no name.
	Title string
	// Body is the release body with terminal escape sequences removed, bounded
	// to maxReleaseNotesBodyBytes plus BodyTruncatedSuffix when it overflows.
	Body string
	// BodyTruncated reports that Body was cut at maxReleaseNotesBodyBytes. It is
	// set from the fetch, so display code does not have to infer truncation from
	// body text that may legitimately end with BodyTruncatedSuffix.
	BodyTruncated bool
	// URL is the GitHub release page built from owner, repo, and the requested
	// tag. It never comes from the API response.
	URL string
}

// FetchReleaseNotes fetches the notes of the release tagged for one exact
// version. It never falls back to the latest release: a version without a
// published release returns an error matching ErrReleaseNotesNotFound. GitHub
// rate limiting or access refusals return ErrReleaseNotesRateLimited, and a
// response whose tag_name is missing or differs from the requested tag returns
// ErrReleaseNotesTagMismatch, so notes for another release are never returned.
//
// version is normalized to a leading "v" like other update lookups, and the
// caller decides whether the version is eligible, such as by gating on the
// stable channel. If token is non-empty, it is passed as a Bearer token. The
// returned notes are sanitized for terminal display and bounded in size.
func FetchReleaseNotes(ctx context.Context, owner, repo, version, token string) (ReleaseNotes, error) {
	tag := normalizeVersionTag(version)
	if tag == "" {
		return ReleaseNotes{}, errors.New("release notes: version is empty")
	}

	apiURL := fmt.Sprintf("https://api.github.com/repos/%s/%s/releases/tags/%s",
		url.PathEscape(owner), url.PathEscape(repo), url.PathEscape(tag))
	rel, err := fetchReleaseWithStatus(ctx, apiURL, token, classifyReleaseNotesStatus)
	if err != nil {
		return ReleaseNotes{}, fmt.Errorf("fetch release notes for %s: %w", tag, err)
	}
	if rel.TagName != tag {
		return ReleaseNotes{}, fmt.Errorf("%w: requested %q, got %q", ErrReleaseNotesTagMismatch, tag, rel.TagName)
	}

	body, bodyTruncated := releaseNotesBody(rel.Body)
	notes := ReleaseNotes{
		TagName:       releaseNotesTitle(rel.TagName),
		Title:         releaseNotesTitle(rel.Name),
		Body:          body,
		BodyTruncated: bodyTruncated,
		URL:           releaseNotesURL(owner, repo, tag),
	}
	if notes.Title == "" {
		notes.Title = notes.TagName
	}
	return notes, nil
}

// classifyReleaseNotesStatus maps the GitHub statuses a caller handles manually
// to sentinel errors, keeping the status code in the message.
func classifyReleaseNotesStatus(status int) error {
	switch status {
	case http.StatusNotFound:
		return fmt.Errorf("%w: GitHub API returned %d", ErrReleaseNotesNotFound, status)
	case http.StatusForbidden, http.StatusTooManyRequests:
		return fmt.Errorf("%w: GitHub API returned %d", ErrReleaseNotesRateLimited, status)
	default:
		return nil
	}
}

// releaseNotesURL builds the trusted release page URL for an exact tag.
func releaseNotesURL(owner, repo, tag string) string {
	return fmt.Sprintf("https://github.com/%s/%s/releases/tag/%s",
		url.PathEscape(owner), url.PathEscape(repo), url.PathEscape(tag))
}

// releaseNotesTitle sanitizes a single-line release field for display.
func releaseNotesTitle(s string) string {
	s = strings.TrimSpace(sanitizeTerminalText(s, false))
	return truncateUTF8(s, maxReleaseNotesTitleBytes, titleTruncatedSuffix)
}

// releaseNotesBody sanitizes a multi-line release body for display and reports
// whether it exceeded the body bound.
func releaseNotesBody(s string) (string, bool) {
	s = strings.TrimSpace(sanitizeTerminalText(s, true))
	if len(s) <= maxReleaseNotesBodyBytes {
		return s, false
	}
	return truncateUTF8(s, maxReleaseNotesBodyBytes, BodyTruncatedSuffix), true
}

// sanitizeTerminalText removes terminal escape sequences and control
// characters from s. Newlines and tabs survive when keepLayout is true;
// otherwise they collapse to spaces. Format characters, which carry
// zero-width and bidirectional overrides, are removed in both modes.
func sanitizeTerminalText(s string, keepLayout bool) string {
	var b strings.Builder
	b.Grow(len(s))
	runes := []rune(s)
	for i := 0; i < len(runes); i++ {
		r := runes[i]
		if r == '\x1b' {
			i = skipEscapeSequence(runes, i)
			continue
		}
		if r == '\n' || r == '\t' {
			if keepLayout {
				b.WriteRune(r)
			} else {
				b.WriteByte(' ')
			}
			continue
		}
		if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) {
			continue
		}
		b.WriteRune(r)
	}
	return b.String()
}

// skipEscapeSequence returns the index of the last rune of the escape sequence
// starting with the ESC at runes[start].
func skipEscapeSequence(runes []rune, start int) int {
	i := start + 1
	if i >= len(runes) {
		return start
	}
	switch runes[i] {
	case '[': // CSI: parameters followed by a final byte in 0x40-0x7e.
		i++
		for i < len(runes) && (runes[i] < 0x40 || runes[i] > 0x7e) {
			i++
		}
		return i
	case ']', 'P', 'X', '^', '_': // String sequences end at BEL or ST (ESC \\)
		i++
		for i < len(runes) {
			if runes[i] == '\a' {
				return i
			}
			if runes[i] == '\x1b' && i+1 < len(runes) && runes[i+1] == '\\' {
				return i + 1
			}
			i++
		}
		return len(runes) - 1
	default: // Two-rune escape such as ESC M.
		return i
	}
}

// truncateUTF8 cuts s to at most maxBytes bytes without splitting a rune and
// appends suffix when it cut anything.
func truncateUTF8(s string, maxBytes int, suffix string) string {
	if len(s) <= maxBytes {
		return s
	}
	cut := maxBytes
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut] + suffix
}
