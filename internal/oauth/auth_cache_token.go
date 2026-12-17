package oauth

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"os"
	"time"

	"golang.org/x/oauth2"
)

// tokenFile is the token file access a stable read needs. TokenStore backs it in
// production.
type tokenFile interface {
	stat() (fileStamp, error)
	load() (*oauth2.Token, error)
}

// storeTokenFile adapts a TokenStore to tokenFile.
type storeTokenFile struct {
	store *TokenStore
}

func (f storeTokenFile) stat() (fileStamp, error) { return statTokenFile(f.store.path) }

func (f storeTokenFile) load() (*oauth2.Token, error) { return f.store.Load() }

// tokenFileFor returns the file access for store.
func (r *AuthResolver) tokenFileFor(store *TokenStore) tokenFile {
	if r.newTokenFile != nil {
		return r.newTokenFile(store)
	}
	return storeTokenFile{store: store}
}

// fileStamp identifies one version of the token file. exists reports whether the
// stamp came from a successful stat.
type fileStamp struct {
	modTime time.Time
	size    int64
	inode   uint64
	exists  bool
}

// statTokenFile captures the current version stamp of path.
func statTokenFile(path string) (fileStamp, error) {
	info, err := os.Stat(path)
	if err != nil {
		return fileStamp{}, err
	}
	return fileStamp{
		modTime: info.ModTime(),
		size:    info.Size(),
		inode:   fileInode(info),
		exists:  true,
	}, nil
}

// equal reports whether both stamps describe the same file version. The inode
// catches atomic replacements that keep size and modification time; platforms
// that expose no inode fall back to those two fields.
func (s fileStamp) equal(other fileStamp) bool {
	if !s.exists || !other.exists {
		return false
	}
	return s.inode == other.inode && s.size == other.size && s.modTime.Equal(other.modTime)
}

// statError maps a missing token file to ErrNoToken and wraps other stat
// failures.
func statError(err error) error {
	if errors.Is(err, fs.ErrNotExist) {
		return ErrNoToken
	}
	return fmt.Errorf("stat token file: %w", err)
}

// tokenFileError maps a load of a missing token file to ErrNoToken.
func tokenFileError(err error) error {
	if errors.Is(err, fs.ErrNotExist) {
		return ErrNoToken
	}
	return err
}

// tokenValid reports whether token can be used: it has an access token and is
// not expired. A token without expiry is valid, matching oauth2.Token.Valid.
func tokenValid(token *oauth2.Token, now time.Time) bool {
	if token == nil || token.AccessToken == "" {
		return false
	}
	if token.Expiry.IsZero() {
		return true
	}
	return token.Expiry.Round(0).After(now)
}

// tokenNeedsRefresh reports whether token is unusable or inside the proactive
// refresh window. A token without expiry never needs a refresh.
func tokenNeedsRefresh(token *oauth2.Token, now time.Time) bool {
	if !tokenValid(token, now) {
		return true
	}
	if token.Expiry.IsZero() {
		return false
	}
	return !token.Expiry.Round(0).Add(-proactiveRefreshWindow).After(now)
}

// withHTTPClient returns ctx carrying client for the token endpoint request. A
// nil client leaves the default transport in place.
func withHTTPClient(ctx context.Context, client *http.Client) context.Context {
	if client == nil {
		return ctx
	}
	return context.WithValue(ctx, oauth2.HTTPClient, client)
}
