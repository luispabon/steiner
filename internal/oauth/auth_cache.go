package oauth

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"sync"
	"time"

	"golang.org/x/oauth2"
)

const (
	// codexRefreshTimeout bounds one detached token refresh, including its wait
	// for the cross-process token lock. It is deliberately independent of caller
	// contexts: one caller giving up must not abort a refresh that other callers
	// are waiting for.
	codexRefreshTimeout = 30 * time.Second

	// stableReadAttempts bounds the stat/load/stat attempts of one stable read
	// before it reports errTokenFileUnstable.
	stableReadAttempts = 3

	// refreshRounds bounds the read/refresh/save rounds of one flight, so a file
	// that other writers keep replacing cannot spin.
	refreshRounds = 3

	// resolveRounds bounds the stat/flight rounds of one Resolve, so a caller
	// that keeps observing a different file version than the shared flight
	// cannot spin.
	resolveRounds = 3
)

// errTokenFileUnstable reports a token file that kept changing on every attempt
// to read or refresh it consistently.
var errTokenFileUnstable = errors.New("token file changed while resolving")

// errRefreshedTokenInvalid reports a refresh that returned a token which is
// already expired or carries no access token, so retrying cannot help.
var errRefreshedTokenInvalid = errors.New("refreshed token is not valid")

// AuthResolver caches OAuth tokens per token-store path for the life of the
// process and shares one refresh between concurrent callers. A cached token is
// reused only while the token file keeps the same identity, size, and
// modification time, so a rewrite or deletion is picked up on the next call.
//
// A cached token is always paired with the stamp of one stable read: the file is
// statted before and after the load and the read restarts when the stamps
// differ. No stamp is ever taken straight after a write, so a concurrent
// replacement cannot pair an old token with a newer file version.
//
// A refresh runs detached from caller contexts, under a fixed 30-second
// deadline. The HTTP client of the caller that starts the flight serves the
// refresh; callers that join the flight do not change it.
//
// A token without expiry is treated as valid and is never refreshed, matching
// oauth2.Token.Valid; it is served as stored.
//
// A refreshed token that cannot be saved is kept in memory and served by later
// calls. A later call retries the save without refreshing, at most
// saveRetryAttempts times with a growing pause; while the retained token is
// valid a failed retry does not fail the call, and a busy token lock skips the
// try after a short wait. The retry contacts the token endpoint only when the
// version it resolves needs a refresh: a replacement written before the save,
// or the retained token itself once it is close to expiry. The next refresh
// also starts from the retained token and retries the save.
type AuthResolver struct {
	mu      sync.Mutex
	entries map[string]*authEntry
	// refreshTimeout overrides codexRefreshTimeout when positive.
	refreshTimeout time.Duration
	// newTokenFile overrides the file access used for a store; tests set it.
	newTokenFile func(*TokenStore) tokenFile
	// lockAcquire overrides the cross-process token lock; tests set it.
	lockAcquire func(context.Context, string) (func(), error)
	// now overrides the clock used for save-retry scheduling; tests set it.
	now func() time.Time
	// onFlightJoin runs when a caller joins an in-flight flight, before it
	// waits; tests use it to know a waiter arrived.
	onFlightJoin func()
}

// NewAuthResolver returns an empty AuthResolver.
func NewAuthResolver() *AuthResolver {
	return &AuthResolver{entries: make(map[string]*authEntry)}
}

// authEntry holds the cache and the in-flight refresh for one token path. The
// store is shared so loads and saves on the same path serialize on its mutex.
type authEntry struct {
	store *TokenStore

	mu        sync.Mutex
	token     *oauth2.Token
	stamp     fileStamp
	valid     bool
	persisted bool
	// saveAttempts counts the failed saves of the cached token, and saveAfter
	// is the earliest time of the next save-only retry.
	saveAttempts int
	saveAfter    time.Time
	flight       *authFlight
}

// authFlight is one detached refresh, or one save-only retry of a retained
// token. stamp is the file version its first caller observed. Its fields are
// written before done is closed, so waiters read them only after receiving from
// done.
type authFlight struct {
	done  chan struct{}
	stamp fileStamp
	token *oauth2.Token
	err   error
}

// Resolve returns a token for store, loading it from disk when the file changed
// since the last call and refreshing it when it is expired or within
// proactiveRefreshWindow of expiring. A token without expiry is valid, matching
// oauth2.Token.Valid, so it is never refreshed.
//
// httpClient, when non-nil, serves the refresh started by this call. A caller
// that joins a refresh already in flight uses the client of the caller that
// started it. ctx cancels only this caller's wait for the flight; the flight
// itself runs to completion for the other callers.
//
// A call whose cached token a refresh could not save retries that save once the
// pause between retries ends, without contacting the token endpoint unless the
// version it resolves needs a refresh: a replacement written before the save, or
// the retained token itself once it is close to expiry.
func (r *AuthResolver) Resolve(ctx context.Context, store *TokenStore, conf *oauth2.Config, httpClient *http.Client) (*oauth2.Token, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	entry := r.entry(store.path)
	file := r.tokenFileFor(store)

	for round := 0; round < resolveRounds; round++ {
		stamp, err := file.stat()
		if err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				entry.invalidate()
				return nil, ErrNoToken
			}
			// A transient stat failure says nothing about the file, so the cache is
			// kept: dropping it here would discard an unpersisted refresh whose
			// rotated refresh token is the only usable credential.
			return nil, fmt.Errorf("stat token file: %w", err)
		}
		if token, ok := entry.cached(stamp, r.clock()); ok {
			return token, nil
		}
		token, matched, err := r.waitForFlight(ctx, entry, file, conf, httpClient, stamp)
		if err != nil {
			// A flight that started from another version of the file says nothing
			// about the version observed here, so resolve again rather than report
			// its error. A cancelled caller does not retry and gets its own
			// cancellation back.
			if matched || ctx.Err() != nil {
				return nil, err
			}
			continue
		}
		if matched {
			return token, nil
		}
		// The flight started from another version of the file, so its token can
		// predate the version observed here. Resolve again so the observed version
		// wins instead of being served the older token.
	}
	return nil, errTokenFileUnstable
}

// entry returns the shared cache entry for path, creating it when needed.
func (r *AuthResolver) entry(path string) *authEntry {
	r.mu.Lock()
	defer r.mu.Unlock()

	entry := r.entries[path]
	if entry == nil {
		entry = &authEntry{store: NewTokenStore(path)}
		r.entries[path] = entry
	}
	return entry
}

// cached returns the cached token when stamp still describes the file version
// it was loaded from and the token does not need a refresh. A retained token
// whose save retry is due is left to the flight, so concurrent callers share
// one retry; between retries it is served from memory.
func (e *authEntry) cached(stamp fileStamp, now time.Time) (*oauth2.Token, bool) {
	e.mu.Lock()
	defer e.mu.Unlock()

	if e.flight != nil || !e.valid || !e.stamp.equal(stamp) {
		return nil, false
	}
	if tokenNeedsRefresh(e.token, now) {
		return nil, false
	}
	if e.saveRetryDueLocked(now) {
		return nil, false
	}
	return cloneToken(e.token), true
}

// invalidate drops the cached token after the file disappeared or could not be
// inspected.
func (e *authEntry) invalidate() {
	e.mu.Lock()
	defer e.mu.Unlock()

	e.clearLocked()
}

// clearLocked drops the cached token and its save-retry schedule.
func (e *authEntry) clearLocked() {
	e.token = nil
	e.stamp = fileStamp{}
	e.valid = false
	e.persisted = false
	e.saveAttempts = 0
	e.saveAfter = time.Time{}
}

// setLocked publishes token as the credential cached for stamp. A persisted
// token ends the save-retry schedule.
func (e *authEntry) setLocked(token *oauth2.Token, stamp fileStamp, persisted bool) {
	e.token = cloneToken(token)
	e.stamp = stamp
	e.valid = true
	e.persisted = persisted
	e.saveAttempts = 0
	e.saveAfter = time.Time{}
}

// waitForFlight joins the in-flight work for entry, starting it when none is
// running: a save-only retry of the retained token when one is due at stamp,
// and a refresh otherwise. matched reports that the flight started from stamp,
// so its result, including an error, describes the version the caller observed;
// a flight started from another version leaves the caller to resolve again.
func (r *AuthResolver) waitForFlight(ctx context.Context, entry *authEntry, file tokenFile, conf *oauth2.Config, httpClient *http.Client, stamp fileStamp) (*oauth2.Token, bool, error) {
	entry.mu.Lock()
	flight := entry.flight
	if flight == nil {
		flight = &authFlight{done: make(chan struct{}), stamp: stamp}
		entry.flight = flight
		retryToken, retryStamp, retry := entry.pendingSaveLocked(r.clock(), stamp)
		entry.mu.Unlock()
		if retry {
			go r.saveRetained(entry, flight, file, conf, httpClient, retryToken, retryStamp)
		} else {
			go r.refresh(entry, flight, file, conf, httpClient)
		}
	} else {
		entry.mu.Unlock()
		if r.onFlightJoin != nil {
			r.onFlightJoin()
		}
	}

	select {
	case <-flight.done:
	case <-ctx.Done():
		// A refresh that completed as the caller gave up is still a result: report
		// it instead of the cancellation.
		select {
		case <-flight.done:
		default:
			return nil, false, ctx.Err()
		}
	}
	if flight.err != nil {
		return nil, flight.stamp.equal(stamp), flight.err
	}
	return cloneToken(flight.token), flight.stamp.equal(stamp), nil
}

// refresh publishes the result of one detached load and refresh to the entry's
// waiters. A token is cached whenever it comes with a stable stamp, including
// the token of a refresh that could not be saved: the refresh token was rotated
// server-side, so that token is the only usable credential left for this
// process even though the save error is still reported to the caller. An unsaved
// token is marked unpersisted, so a later call retries the save without
// refreshing and the next refresh starts from the rotated token instead of the
// older one on disk.
func (r *AuthResolver) refresh(entry *authEntry, flight *authFlight, file tokenFile, conf *oauth2.Config, httpClient *http.Client) {
	defer close(flight.done)

	retained, retainedStamp := entry.retained()
	token, stamp, persisted, err := r.loadOrRefresh(entry.store, file, conf, httpClient, retained, retainedStamp)

	entry.mu.Lock()
	switch {
	case token != nil && stamp.exists:
		entry.setLocked(token, stamp, persisted)
		if !persisted {
			entry.awaitSaveRetryLocked(r.clock())
		}
	case errors.Is(err, ErrNoToken):
		entry.clearLocked()
	}
	entry.flight = nil
	entry.mu.Unlock()

	flight.token, flight.err = token, err
}

// retained returns the cached token that a previous refresh could not persist,
// so the next refresh uses its rotated refresh token rather than the older one
// still on disk.
func (e *authEntry) retained() (*oauth2.Token, fileStamp) {
	e.mu.Lock()
	defer e.mu.Unlock()

	if !e.valid || e.persisted || e.token == nil {
		return nil, fileStamp{}
	}
	return cloneToken(e.token), e.stamp
}

// acquireLock takes the cross-process token lock, unless a test replaced it to
// exercise in-process single-flight on its own.
func (r *AuthResolver) acquireLock(ctx context.Context, path string) (func(), error) {
	if r.lockAcquire != nil {
		return r.lockAcquire(ctx, path)
	}
	return acquireTokenLock(ctx, path)
}

// timeout returns the shared refresh deadline.
func (r *AuthResolver) timeout() time.Duration {
	if r.refreshTimeout > 0 {
		return r.refreshTimeout
	}
	return codexRefreshTimeout
}

// clock returns the time used for save-retry scheduling.
func (r *AuthResolver) clock() time.Time {
	if r.now != nil {
		return r.now()
	}
	return time.Now()
}
