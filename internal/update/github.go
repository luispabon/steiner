package update

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
)

// httpClient is the HTTP client used for all HTTP requests in this package.
// It is set to http.DefaultClient by default and can be replaced in tests.
var httpClient = http.DefaultClient

const (
	// maxReleaseJSONBytes limits the size of GitHub release JSON responses to protect
	// against unbounded memory consumption from malicious or streaming responses.
	// Release JSON is typically a few KB; this 5 MB limit accommodates even large
	// releases with many assets.
	maxReleaseJSONBytes = 5 * 1024 * 1024
)

// asset represents a downloadable release asset from a GitHub release.
type asset struct {
	Name        string `json:"name"`
	DownloadURL string `json:"browser_download_url"`
}

// release represents a GitHub release.
type release struct {
	TagName string  `json:"tag_name"`
	Name    string  `json:"name"`
	Body    string  `json:"body"`
	Assets  []asset `json:"assets"`
}

// fetchLatestRelease fetches the latest non-draft, non-prerelease release from
// the given GitHub repository. If token is non-empty, it is passed as a Bearer
// token in the Authorization header.
func fetchLatestRelease(ctx context.Context, owner, repo, token string) (*release, error) {
	url := fmt.Sprintf("https://api.github.com/repos/%s/%s/releases/latest", owner, repo)
	return fetchRelease(ctx, url, token)
}

// fetchReleaseByTag fetches a GitHub release by its tag name. If token is
// non-empty, it is passed as a Bearer token in the Authorization header.
func fetchReleaseByTag(ctx context.Context, owner, repo, tag, token string) (*release, error) {
	url := fmt.Sprintf("https://api.github.com/repos/%s/%s/releases/tags/%s", owner, repo, tag)
	return fetchRelease(ctx, url, token)
}

// statusErrorFunc classifies a non-200 HTTP status into the error to report. It
// returns nil when the caller wants the generic status error.
type statusErrorFunc func(statusCode int) error

// fetchRelease performs a GET request to the given GitHub API URL and returns
// the parsed release. If token is non-empty, it is passed as a Bearer token.
// The request ends when the caller's context ends, after releaseFetchTimeout,
// or after networkIdleTimeout without progress.
func fetchRelease(ctx context.Context, url, token string) (*release, error) {
	return fetchReleaseWithStatus(ctx, url, token, nil)
}

// fetchReleaseWithStatus is fetchRelease with an optional classifier for
// non-200 statuses. When classify returns a non-nil error, that error is
// returned instead of the generic status error.
func fetchReleaseWithStatus(ctx context.Context, url, token string, classify statusErrorFunc) (*release, error) {
	ctx, cancel := context.WithTimeout(ctx, releaseFetchTimeout)
	defer cancel()

	ctx, watchdog := newIdleWatchdog(ctx, networkIdleTimeout)
	defer watchdog.stop()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, fmt.Errorf("create request: %w", err)
	}

	req.Header.Set("Accept", "application/vnd.github+json")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}

	resp, err := httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("fetch release: %w", requestCause(ctx, err))
	}
	watchdog.reset()
	defer resp.Body.Close() //nolint:errcheck

	if resp.StatusCode != http.StatusOK {
		if classify != nil {
			if err := classify(resp.StatusCode); err != nil {
				return nil, err
			}
		}
		return nil, fmt.Errorf("GitHub API returned %d", resp.StatusCode)
	}

	body, err := io.ReadAll(io.LimitReader(&progressReader{r: resp.Body, watchdog: watchdog}, maxReleaseJSONBytes+1))
	if err != nil {
		return nil, fmt.Errorf("read response: %w", requestCause(ctx, err))
	}

	if len(body) > maxReleaseJSONBytes {
		return nil, fmt.Errorf("release JSON exceeded maximum size of %d bytes", maxReleaseJSONBytes)
	}

	var rel release
	if err := json.Unmarshal(body, &rel); err != nil {
		return nil, fmt.Errorf("decode release: %w", err)
	}

	return &rel, nil
}
