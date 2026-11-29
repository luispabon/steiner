package update

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestFetchReleaseNotes_HappyPath(t *testing.T) {
	const body = "## Fixes\n\n- escape \x1b[31mred\x1b[0m text\n\tindented\n"

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if got, want := r.URL.EscapedPath(), "/repos/owner/repo/releases/tags/v1.2.3"; got != want {
			t.Errorf("request path = %q, want %q", got, want)
		}
		if got, want := r.Header.Get("Authorization"), "Bearer token123"; got != want {
			t.Errorf("Authorization = %q, want %q", got, want)
		}
		if got, want := r.Header.Get("Accept"), "application/vnd.github+json"; got != want {
			t.Errorf("Accept = %q, want %q", got, want)
		}
		w.Header().Set("Content-Type", "application/json")
		resp := map[string]any{
			"tag_name": "v1.2.3",
			"name":     "Release \x1b]0;pwned\x07v1.2.3",
			"body":     body,
			"html_url": "https://evil.example/notes",
		}
		if err := json.NewEncoder(w).Encode(resp); err != nil {
			t.Errorf("encode response: %v", err)
		}
	}))
	defer server.Close()

	defer saveHTTPClient()()
	httpClient = newTestClient(server.URL)

	notes, err := FetchReleaseNotes(context.Background(), "owner", "repo", "1.2.3", "token123")
	if err != nil {
		t.Fatalf("FetchReleaseNotes: %v", err)
	}
	if want := "v1.2.3"; notes.TagName != want {
		t.Errorf("TagName = %q, want %q", notes.TagName, want)
	}
	if want := "Release v1.2.3"; notes.Title != want {
		t.Errorf("Title = %q, want %q", notes.Title, want)
	}
	if want := "## Fixes\n\n- escape red text\n\tindented"; notes.Body != want {
		t.Errorf("Body = %q, want %q", notes.Body, want)
	}
	if want := "https://github.com/owner/repo/releases/tag/v1.2.3"; notes.URL != want {
		t.Errorf("URL = %q, want %q", notes.URL, want)
	}
	if notes.BodyTruncated {
		t.Error("short body must not report truncation")
	}
}

func TestFetchReleaseNotes_BodyTruncationMetadata(t *testing.T) {
	// Longer than maxReleaseNotesBodyBytes before the marker is appended.
	longBody := strings.Repeat("body ", maxReleaseNotesBodyBytes/4)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if err := json.NewEncoder(w).Encode(map[string]any{
			"tag_name": "v1.2.3",
			"body":     longBody,
		}); err != nil {
			t.Errorf("encode response: %v", err)
		}
	}))
	defer server.Close()

	defer saveHTTPClient()()
	httpClient = newTestClient(server.URL)

	notes, err := FetchReleaseNotes(context.Background(), "owner", "repo", "1.2.3", "")
	if err != nil {
		t.Fatalf("FetchReleaseNotes: %v", err)
	}
	if !notes.BodyTruncated {
		t.Fatal("oversized body must report truncation")
	}
	if !strings.HasSuffix(notes.Body, BodyTruncatedSuffix) {
		t.Fatalf("body does not end with the truncation marker: %q", notes.Body[len(notes.Body)-40:])
	}
}

func TestFetchReleaseNotes_NoLatestFallback(t *testing.T) {
	var paths []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		paths = append(paths, r.URL.Path)
		if strings.Contains(r.URL.Path, "/releases/latest") {
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(release{TagName: "v9.9.9"})
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer server.Close()

	defer saveHTTPClient()()
	httpClient = newTestClient(server.URL)

	_, err := FetchReleaseNotes(context.Background(), "owner", "repo", "v1.2.3", "")
	if !errors.Is(err, ErrReleaseNotesNotFound) {
		t.Fatalf("FetchReleaseNotes error = %v, want ErrReleaseNotesNotFound", err)
	}
	if !strings.Contains(err.Error(), "404") {
		t.Errorf("error = %q, want HTTP status in message", err.Error())
	}
	if len(paths) != 1 {
		t.Fatalf("requests = %v, want exactly one request and no latest fallback", paths)
	}
	if want := "/repos/owner/repo/releases/tags/v1.2.3"; paths[0] != want {
		t.Errorf("request path = %q, want %q", paths[0], want)
	}
}

func TestFetchReleaseNotes_RateLimited(t *testing.T) {
	for _, status := range []int{http.StatusForbidden, http.StatusTooManyRequests} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(status)
			}))
			defer server.Close()

			defer saveHTTPClient()()
			httpClient = newTestClient(server.URL)

			_, err := FetchReleaseNotes(context.Background(), "owner", "repo", "v1.2.3", "")
			if !errors.Is(err, ErrReleaseNotesRateLimited) {
				t.Fatalf("FetchReleaseNotes error = %v, want ErrReleaseNotesRateLimited", err)
			}
			if errors.Is(err, ErrReleaseNotesNotFound) {
				t.Errorf("error = %v, must not match ErrReleaseNotesNotFound", err)
			}
		})
	}
}

func TestFetchReleaseNotes_OtherStatus(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer server.Close()

	defer saveHTTPClient()()
	httpClient = newTestClient(server.URL)

	_, err := FetchReleaseNotes(context.Background(), "owner", "repo", "v1.2.3", "")
	if err == nil {
		t.Fatal("FetchReleaseNotes: expected error, got nil")
	}
	if errors.Is(err, ErrReleaseNotesNotFound) || errors.Is(err, ErrReleaseNotesRateLimited) {
		t.Errorf("error = %v, must not match a release notes sentinel", err)
	}
	if !strings.Contains(err.Error(), "GitHub API returned 500") {
		t.Errorf("error = %q, want GitHub API 500", err.Error())
	}
}

func TestFetchReleaseNotes_EmptyVersion(t *testing.T) {
	requests := 0
	server := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		requests++
	}))
	defer server.Close()

	defer saveHTTPClient()()
	httpClient = newTestClient(server.URL)

	if _, err := FetchReleaseNotes(context.Background(), "owner", "repo", "", ""); err == nil {
		t.Fatal("FetchReleaseNotes: expected error for empty version, got nil")
	}
	if requests != 0 {
		t.Errorf("requests = %d, want 0", requests)
	}
}

func TestFetchReleaseNotes_EscapesTag(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if got, want := r.URL.EscapedPath(), "/repos/owner/repo/releases/tags/v1.0.0%2Frc%201"; got != want {
			t.Errorf("request path = %q, want %q", got, want)
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(release{TagName: "v1.0.0/rc 1"})
	}))
	defer server.Close()

	defer saveHTTPClient()()
	httpClient = newTestClient(server.URL)

	notes, err := FetchReleaseNotes(context.Background(), "owner", "repo", "1.0.0/rc 1", "")
	if err != nil {
		t.Fatalf("FetchReleaseNotes: %v", err)
	}
	if want := "https://github.com/owner/repo/releases/tag/v1.0.0%2Frc%201"; notes.URL != want {
		t.Errorf("URL = %q, want %q", notes.URL, want)
	}
}

func TestFetchReleaseNotes_TagNameMismatch(t *testing.T) {
	tests := []struct {
		name    string
		tagName string
	}{
		{"different tag", "v9.9.9"},
		{"missing tag", ""},
		{"case differs", "V1.2.3"},
		{"tag with escape sequence", "v1.2.3\x1b[31m"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				_ = json.NewEncoder(w).Encode(release{TagName: tt.tagName, Name: "Wrong release", Body: "wrong notes"})
			}))
			defer server.Close()

			defer saveHTTPClient()()
			httpClient = newTestClient(server.URL)

			notes, err := FetchReleaseNotes(context.Background(), "owner", "repo", "1.2.3", "")
			if !errors.Is(err, ErrReleaseNotesTagMismatch) {
				t.Fatalf("FetchReleaseNotes error = %v, want ErrReleaseNotesTagMismatch", err)
			}
			if strings.ContainsRune(err.Error(), '\x1b') {
				t.Errorf("error = %q, must not contain a raw escape byte", err.Error())
			}
			if notes != (ReleaseNotes{}) {
				t.Errorf("notes = %+v, want zero value so mismatched notes are never displayed", notes)
			}
		})
	}
}

func TestFetchReleaseNotes_EmptyTitleFallsBackToTag(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(release{TagName: "v1.2.3"})
	}))
	defer server.Close()

	defer saveHTTPClient()()
	httpClient = newTestClient(server.URL)

	notes, err := FetchReleaseNotes(context.Background(), "owner", "repo", "1.2.3", "")
	if err != nil {
		t.Fatalf("FetchReleaseNotes: %v", err)
	}
	if want := "v1.2.3"; notes.Title != want {
		t.Errorf("Title = %q, want %q", notes.Title, want)
	}
}

func TestFetchReleaseNotes_OversizedResponse(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(make([]byte, maxReleaseJSONBytes+1))
	}))
	defer server.Close()

	defer saveHTTPClient()()
	httpClient = newTestClient(server.URL)

	_, err := FetchReleaseNotes(context.Background(), "owner", "repo", "v1.2.3", "")
	if err == nil {
		t.Fatal("FetchReleaseNotes: expected error for oversized body, got nil")
	}
	if !strings.Contains(err.Error(), "exceeded maximum size") {
		t.Errorf("error = %q, want size limit error", err.Error())
	}
}

func TestSanitizeTerminalText(t *testing.T) {
	tests := []struct {
		name string
		in   string
		want string
	}{
		{"plain text", "plain text", "plain text"},
		{"ansi colour", "a\x1b[31mred\x1b[0mz", "aredz"},
		{"ansi cursor", "\x1b[2Aup", "up"},
		{"osc title bel", "\x1b]0;pwned\x07text", "text"},
		{"osc hyperlink", "\x1b]8;;https://evil.example\x1b\\link\x1b]8;;\x1b\\", "link"},
		{"dcs payload", "\x1bPpayload\x1b\\kept", "kept"},
		{"unterminated osc", "a\x1b]0;never ends", "a"},
		{"two rune escape", "a\x1bMb", "ab"},
		{"trailing escape", "a\x1b", "a"},
		{"bell", "a\x07b", "ab"},
		{"carriage return", "a\r\nb", "a\nb"},
		{"delete", "a\x7fb", "ab"},
		{"c1 control", "a\u009bb", "ab"},
		{"bidi override", "a\u202eb", "ab"},
		{"zero width joiner", "a\u200db", "ab"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := sanitizeTerminalText(tt.in, true); got != tt.want {
				t.Errorf("sanitizeTerminalText(%q, true) = %q, want %q", tt.in, got, tt.want)
			}
		})
	}
}

func TestSanitizeTerminalText_Layout(t *testing.T) {
	const in = "a\nb\tc"
	if got, want := sanitizeTerminalText(in, true), "a\nb\tc"; got != want {
		t.Errorf("keepLayout = %q, want %q", got, want)
	}
	if got, want := sanitizeTerminalText(in, false), "a b c"; got != want {
		t.Errorf("single line = %q, want %q", got, want)
	}
}

func TestReleaseNotesBody_Truncated(t *testing.T) {
	long := strings.Repeat("\u00e9", maxReleaseNotesBodyBytes)
	got, truncated := releaseNotesBody(long)

	if !truncated {
		t.Fatal("body cut at the bound must report truncation")
	}
	if !strings.HasSuffix(got, BodyTruncatedSuffix) {
		t.Fatalf("body does not end with truncation suffix")
	}
	trimmed := strings.TrimSuffix(got, BodyTruncatedSuffix)
	if len(trimmed) > maxReleaseNotesBodyBytes {
		t.Errorf("len(body) = %d, want at most %d", len(trimmed), maxReleaseNotesBodyBytes)
	}
	if len(got) != maxReleaseNotesBodyBytes+len(BodyTruncatedSuffix) {
		t.Errorf("len(body with suffix) = %d, want %d", len(got), maxReleaseNotesBodyBytes+len(BodyTruncatedSuffix))
	}
	if !utf8.ValidString(got) {
		t.Errorf("truncated body is not valid UTF-8")
	}
	if got != strings.Repeat("\u00e9", maxReleaseNotesBodyBytes/2)+BodyTruncatedSuffix {
		t.Errorf("truncated body cut at the wrong boundary")
	}
}

func TestReleaseNotes_TitleTruncated(t *testing.T) {
	long := strings.Repeat("a", maxReleaseNotesTitleBytes+64)
	got := releaseNotesTitle(long)
	if want := strings.Repeat("a", maxReleaseNotesTitleBytes) + titleTruncatedSuffix; got != want {
		t.Errorf("len(title) = %d, want truncated title of len %d", len(got), len(want))
	}
}

func TestReleaseNotes_ShortFieldsUnchanged(t *testing.T) {
	body, truncated := releaseNotesBody("short\nnote\n")
	if truncated {
		t.Error("short body must not report truncation")
	}
	if want := "short\nnote"; body != want {
		t.Errorf("body = %q, want %q", body, want)
	}
	if got, want := releaseNotesTitle(" single line "), "single line"; got != want {
		t.Errorf("title = %q, want %q", got, want)
	}
}

// TestReleaseNotesBody_LiteralSuffixNotTruncated pins that truncation is
// reported only by the size check: a body that legitimately ends with the
// marker text is not treated as cut.
func TestReleaseNotesBody_LiteralSuffixNotTruncated(t *testing.T) {
	const body = "Notes.\n" + BodyTruncatedSuffix
	got, truncated := releaseNotesBody(body)
	if truncated {
		t.Fatal("a body ending in the marker text must not report truncation")
	}
	if got != body {
		t.Fatalf("body = %q, want the literal body unchanged", got)
	}
}
