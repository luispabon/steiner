package oauth

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"net/http"

	"golang.org/x/oauth2"
)

// loadOrRefresh returns a token, the stamp of the file version it belongs to,
// whether that version is on disk, and any error.
//
// The first round uses retained when the file still holds the version retained
// was refreshed from; a file written since then wins. Every stamp comes from a
// stable read, including after a save: the next round re-reads the file, so a
// replacement that lands after the save is adopted when it holds a valid token
// or refreshed again. A token that is merely inside the proactive window still
// ends the round after a save, so a short-lived token costs one refresh. The
// round count is bounded so a file that keeps changing cannot spin.
func (r *AuthResolver) loadOrRefresh(store *TokenStore, file tokenFile, conf *oauth2.Config, httpClient *http.Client, retained *oauth2.Token, retainedStamp fileStamp) (*oauth2.Token, fileStamp, bool, error) {
	ctx, cancel := context.WithTimeout(context.Background(), r.timeout())
	defer cancel()

	unlock, err := r.acquireLock(ctx, store.path)
	if err != nil {
		return nil, fileStamp{}, false, err
	}
	defer unlock()

	saved := false
	for round := 0; round < refreshRounds; round++ {
		token, stamp, persisted, err := currentToken(file, retained, retainedStamp)
		retained = nil
		if err != nil {
			return nil, fileStamp{}, false, err
		}

		now := r.clock()
		if saved && tokenValid(token, now) {
			return token, stamp, persisted, nil
		}
		if !saved && !tokenNeedsRefresh(token, now) {
			return token, stamp, persisted, nil
		}

		refreshed, refreshedStamp, didSave, err := r.refreshAndSave(ctx, store, file, conf, httpClient, token, stamp)
		if err != nil {
			return refreshed, refreshedStamp, false, err
		}
		saved = didSave
	}
	return nil, fileStamp{}, false, errTokenFileUnstable
}

// refreshAndSave exchanges token's refresh token for a fresh one and saves it.
// The bool reports whether the save completed, not whether the token is
// caller-visible on disk.
func (r *AuthResolver) refreshAndSave(ctx context.Context, store *TokenStore, file tokenFile, conf *oauth2.Config, httpClient *http.Client, token *oauth2.Token, stamp fileStamp) (*oauth2.Token, fileStamp, bool, error) {
	refreshed, err := refreshToken(ctx, conf, httpClient, token)
	if err != nil {
		return nil, fileStamp{}, false, err
	}
	if !tokenValid(refreshed, r.clock()) {
		// Another round cannot help an already-expired answer. The token is kept
		// like an unsaved one, because its rotated refresh token is the only
		// credential this process has left.
		return refreshed, stamp, false, errRefreshedTokenInvalid
	}

	// The save is skipped when the file is gone, but a removal racing the write
	// can still be overwritten: writers that do not take the token lock are
	// not excluded.
	// Any other stat failure also skips the save and keeps the refreshed token
	// in memory, since returning nil would leave the process presenting the
	// refresh token the endpoint has just invalidated.
	if _, err := file.stat(); err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, fileStamp{}, false, ErrNoToken
		}
		return refreshed, stamp, false, statError(err)
	}
	if err := store.Save(refreshed); err != nil {
		return refreshed, stamp, false, fmt.Errorf("save refreshed token: %w", err)
	}
	return refreshed, stamp, true, nil
}

// currentToken returns the credential to use: retained while the file still
// holds the version it came from, otherwise a stable read of the file.
func currentToken(file tokenFile, retained *oauth2.Token, retainedStamp fileStamp) (*oauth2.Token, fileStamp, bool, error) {
	if retained != nil {
		stamp, err := file.stat()
		if err != nil {
			return nil, fileStamp{}, false, statError(err)
		}
		if stamp.equal(retainedStamp) {
			return retained, retainedStamp, false, nil
		}
	}
	token, stamp, err := readStable(file)
	if err != nil {
		return nil, fileStamp{}, false, err
	}
	return token, stamp, true, nil
}

// readStable loads the token with the stamp of the file version it came from. It
// restarts when the file changes between the stat, the load, and the next stat,
// so the returned pair always describes one version. A file that disappears
// while it is read reports ErrNoToken.
func readStable(file tokenFile) (*oauth2.Token, fileStamp, error) {
	for attempt := 0; attempt < stableReadAttempts; attempt++ {
		before, err := file.stat()
		if err != nil {
			return nil, fileStamp{}, statError(err)
		}
		token, err := file.load()
		if err != nil {
			return nil, fileStamp{}, tokenFileError(err)
		}
		after, err := file.stat()
		if err != nil {
			return nil, fileStamp{}, statError(err)
		}
		if before.equal(after) {
			return token, after, nil
		}
	}
	return nil, fileStamp{}, errTokenFileUnstable
}

// refreshToken exchanges token's refresh token for a new token and keeps stored
// metadata the response omits. A 5xx answer is retried once under ctx; the retry
// is classified on the raw error, before redaction drops the status. A failed
// token request reports a category, and its status when known, so no response
// body reaches the error.
func refreshToken(ctx context.Context, conf *oauth2.Config, httpClient *http.Client, token *oauth2.Token) (*oauth2.Token, error) {
	inner := conf.TokenSource(withHTTPClient(ctx, httpClient), token)
	source := oauth2.ReuseTokenSourceWithExpiry(token, inner, proactiveRefreshWindow)
	refreshed, err := source.Token()
	if isTokenEndpointServerError(err) && ctx.Err() == nil {
		// The reuse source does not cache a failed token, so this calls the endpoint again.
		refreshed, err = source.Token()
	}
	if err != nil {
		return nil, fmt.Errorf("refresh token: %w", redactTokenEndpointError(ctx, err))
	}
	return preserveTokenMetadata(refreshed, token), nil
}
