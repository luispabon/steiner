package oauth

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/oauth2"
)

const refreshedTokenBody = `{"access_token":"refreshed-token","refresh_token":"refresh_token","expires_in":3600}`

// retryTestConf pins the auth style. Auto-detect resends the request with the
// other style after any error, so one refresh attempt would count two requests.
func retryTestConf(tokenURL string) *oauth2.Config {
	conf := testTokenConf(tokenURL)
	conf.Endpoint.AuthStyle = oauth2.AuthStyleInParams
	return conf
}

// scriptedRefreshServer answers token requests with statuses in order, then with
// a refreshed token. Every request is counted.
func scriptedRefreshServer(t *testing.T, statuses ...int) (*httptest.Server, *atomic.Int32) {
	t.Helper()
	count := &atomic.Int32{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		n := int(count.Add(1))
		w.Header().Set("Content-Type", "application/json")
		if n <= len(statuses) {
			w.WriteHeader(statuses[n-1])
			return
		}
		_, _ = io.WriteString(w, refreshedTokenBody)
	}))
	t.Cleanup(server.Close)
	return server, count
}

// awaitSignal fails the test instead of hanging when a signal does not arrive.
func awaitSignal(t *testing.T, ch <-chan struct{}, what string) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(5 * time.Second):
		t.Fatalf("timed out waiting for %s", what)
	}
}

// TestAuthResolverRefreshRetriesServerErrorOnce proves a 5xx answer from the token
// endpoint is retried once, and that the outcome of the retry is what the caller
// sees. A 4xx answer is not retried.
func TestAuthResolverRefreshRetriesServerErrorOnce(t *testing.T) {
	cases := []struct {
		name      string
		statuses  []int
		wantCalls int32
		wantErr   string
	}{
		{name: "503 then success", statuses: []int{503}, wantCalls: 2},
		{name: "503 twice", statuses: []int{503, 503}, wantCalls: 2, wantErr: "refresh token: token endpoint request failed: status 503"},
		{name: "400 rejected", statuses: []int{400}, wantCalls: 1, wantErr: "refresh token: token endpoint request failed: status 400"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			server, calls := scriptedRefreshServer(t, tc.statuses...)
			store := NewTokenStore(filepath.Join(t.TempDir(), "token.json"))
			saveRefreshDueTestToken(t, store)

			token, err := NewAuthResolver().Resolve(context.Background(), store, retryTestConf(server.URL), nil)
			if tc.wantErr == "" {
				if err != nil {
					t.Fatalf("Resolve() error = %v", err)
				}
				if token.AccessToken != "refreshed-token" {
					t.Errorf("AccessToken = %q, want refreshed-token", token.AccessToken)
				}
			} else if err == nil || err.Error() != tc.wantErr {
				t.Errorf("Resolve() error = %v, want %q", err, tc.wantErr)
			}
			if got := calls.Load(); got != tc.wantCalls {
				t.Errorf("token endpoint calls = %d, want %d", got, tc.wantCalls)
			}
		})
	}
}

// TestAuthResolverRefreshDoesNotRetryUnstatusedFailure proves a transport error
// without a status, and a cancelled or timed-out request, reach the token endpoint
// exactly once. A 5xx answer that arrives after the deadline is not retried either.
func TestAuthResolverRefreshDoesNotRetryUnstatusedFailure(t *testing.T) {
	cases := []struct {
		name    string
		trans   roundTripFunc
		wantErr string
	}{
		{
			name: "transport error",
			trans: func(*http.Request) (*http.Response, error) {
				return nil, errors.New("connection reset")
			},
			wantErr: "refresh token: token endpoint request failed",
		},
		{
			name: "request deadline",
			trans: func(req *http.Request) (*http.Response, error) {
				<-req.Context().Done()
				return nil, req.Context().Err()
			},
			wantErr: "refresh token: token request timed out",
		},
		{
			name: "5xx after deadline",
			trans: func(req *http.Request) (*http.Response, error) {
				<-req.Context().Done()
				return &http.Response{
					StatusCode: http.StatusServiceUnavailable,
					Header:     http.Header{},
					Body:       io.NopCloser(strings.NewReader("")),
				}, nil
			},
			wantErr: "refresh token: token request timed out",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var calls atomic.Int32
			client := &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
				calls.Add(1)
				return tc.trans(req)
			})}
			store := NewTokenStore(filepath.Join(t.TempDir(), "token.json"))
			saveRefreshDueTestToken(t, store)

			resolver := NewAuthResolver()
			resolver.refreshTimeout = 20 * time.Millisecond
			_, err := resolver.Resolve(context.Background(), store, retryTestConf("http://token.invalid/oauth/token"), client)
			if err == nil || err.Error() != tc.wantErr {
				t.Errorf("Resolve() error = %v, want %q", err, tc.wantErr)
			}
			if got := calls.Load(); got != 1 {
				t.Errorf("token endpoint calls = %d, want 1", got)
			}
		})
	}
}

// TestAuthResolverRefreshRetryIsSharedByConcurrentCallers proves callers that join
// one flight share its single retry instead of each contacting the endpoint.
func TestAuthResolverRefreshRetryIsSharedByConcurrentCallers(t *testing.T) {
	store := NewTokenStore(filepath.Join(t.TempDir(), "token.json"))
	saveRefreshDueTestToken(t, store)

	server, calls := scriptedRefreshServer(t, 503)
	resolver := NewAuthResolver()
	conf := retryTestConf(server.URL)

	const callers = 8
	var wg sync.WaitGroup
	errs := make([]error, callers)
	tokens := make([]*oauth2.Token, callers)
	for i := 0; i < callers; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			tokens[i], errs[i] = resolver.Resolve(context.Background(), store, conf, nil)
		}(i)
	}
	wg.Wait()

	for i := 0; i < callers; i++ {
		if errs[i] != nil {
			t.Errorf("Resolve() error = %v", errs[i])
			continue
		}
		if tokens[i].AccessToken != "refreshed-token" {
			t.Errorf("AccessToken = %q, want refreshed-token", tokens[i].AccessToken)
		}
	}
	if got := calls.Load(); got > 2 {
		t.Errorf("token endpoint calls = %d, want at most 2", got)
	}
}

// TestAuthResolverCancelledWaiterReturnsBeforeRetry proves a waiter that gives up
// returns while the shared retry is still pending, and that the retry completes
// for the caller that started the flight.
func TestAuthResolverCancelledWaiterReturnsBeforeRetry(t *testing.T) {
	store := NewTokenStore(filepath.Join(t.TempDir(), "token.json"))
	saveRefreshDueTestToken(t, store)

	// The retry blocks until the test releases it, so the waiter gives up while
	// the flight is still running. Cleanup releases it too, so the server can close.
	retrying := make(chan struct{})
	release := make(chan struct{})
	unblock := sync.OnceFunc(func() { close(release) })
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if calls.Add(1) == 1 {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		close(retrying)
		<-release
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, refreshedTokenBody)
	}))
	t.Cleanup(server.Close)
	t.Cleanup(unblock)

	resolver := NewAuthResolver()
	joined := make(chan struct{})
	resolver.onFlightJoin = func() { close(joined) }
	conf := retryTestConf(server.URL)

	flightErr := make(chan error, 1)
	go func() {
		_, err := resolver.Resolve(context.Background(), store, conf, nil)
		flightErr <- err
	}()
	awaitSignal(t, retrying, "the retry to reach the token endpoint")

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	waiterErr := make(chan error, 1)
	go func() {
		_, err := resolver.Resolve(ctx, store, conf, nil)
		waiterErr <- err
	}()
	awaitSignal(t, joined, "the waiter to join the flight")
	cancel()

	select {
	case err := <-waiterErr:
		if !errors.Is(err, context.Canceled) {
			t.Errorf("waiter Resolve() error = %v, want context.Canceled", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("cancelled waiter did not return while the retry was pending")
	}

	unblock()
	select {
	case err := <-flightErr:
		if err != nil {
			t.Errorf("flight Resolve() error = %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("flight did not complete after the retry was released")
	}
	if got := calls.Load(); got != 2 {
		t.Errorf("token endpoint calls = %d, want 2", got)
	}
}
