package oauth

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
)

func TestExchangeOpenAIAPIKey(t *testing.T) {
	var gotForm url.Values
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := r.ParseForm(); err != nil {
			t.Fatalf("ParseForm() error = %v", err)
		}
		gotForm = r.PostForm
		w.Header().Set("Content-Type", "application/json")
		if err := json.NewEncoder(w).Encode(map[string]string{"access_token": "sk-codex"}); err != nil {
			t.Fatalf("Encode() error = %v", err)
		}
	}))
	defer server.Close()

	got, err := ExchangeOpenAIAPIKey(context.Background(), server.URL, "client-id", "id-token", server.Client())
	if err != nil {
		t.Fatalf("ExchangeOpenAIAPIKey() error = %v", err)
	}
	if got != "sk-codex" {
		t.Fatalf("ExchangeOpenAIAPIKey() = %q, want sk-codex", got)
	}

	wants := map[string]string{
		"grant_type":         "urn:ietf:params:oauth:grant-type:token-exchange",
		"client_id":          "client-id",
		"requested_token":    "openai-api-key",
		"subject_token":      "id-token",
		"subject_token_type": "urn:ietf:params:oauth:token-type:id_token",
	}
	for key, want := range wants {
		if got := gotForm.Get(key); got != want {
			t.Fatalf("form %s = %q, want %q", key, got, want)
		}
	}
}

// TestExchangeOpenAIAPIKeyNonSuccessRedactsBody proves a rejected exchange reports
// its status without quoting the endpoint response.
func TestExchangeOpenAIAPIKeyNonSuccessRedactsBody(t *testing.T) {
	const secret = "secret-rejected-credential"

	cases := []struct {
		name   string
		status int
		body   string
		want   string
	}{
		{
			name:   "bad request",
			status: http.StatusBadRequest,
			body:   `{"error":"invalid_grant","error_description":"` + secret + ` rejected"}`,
			want:   "exchange api key: token endpoint request failed: status 400",
		},
		{
			name:   "server error",
			status: http.StatusInternalServerError,
			body:   "<html>" + secret + "</html>",
			want:   "exchange api key: token endpoint request failed: status 500",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			server := tokenEndpointBodyServer(t, tc.status, "application/json", tc.body)

			_, err := ExchangeOpenAIAPIKey(context.Background(), server.URL, "client-id", "id-token", server.Client())
			if err == nil {
				t.Fatal("ExchangeOpenAIAPIKey() error = nil, want the rejected exchange")
			}
			if got := err.Error(); got != tc.want {
				t.Errorf("ExchangeOpenAIAPIKey() error = %q, want %q", got, tc.want)
			}
			assertTokenErrorRedacted(t, err, secret)
		})
	}
}

// TestExchangeOpenAIAPIKeyNonSuccessDoesNotReadBody proves a non-2xx response is
// reported by its status alone, so a failing body read cannot replace it.
func TestExchangeOpenAIAPIKeyNonSuccessDoesNotReadBody(t *testing.T) {
	readErr := errors.New("body read failed")
	client := &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
		return &http.Response{
			StatusCode: http.StatusBadRequest,
			Status:     "400 Bad Request",
			Body:       io.NopCloser(errorReader{err: readErr}),
		}, nil
	})}

	_, err := ExchangeOpenAIAPIKey(context.Background(), "http://example.test/token", "client-id", "id-token", client)
	const want = "exchange api key: token endpoint request failed: status 400"
	if err == nil || err.Error() != want {
		t.Fatalf("ExchangeOpenAIAPIKey() error = %v, want %q", err, want)
	}
	if errors.Is(err, readErr) {
		t.Error("ExchangeOpenAIAPIKey() error reports the body read, which the status-only path never performs")
	}
}

// TestExchangeOpenAIAPIKeyDecodeErrorRedactsBody proves a 2xx body that fails to
// decode is reported without quoting its fragments.
func TestExchangeOpenAIAPIKeyDecodeErrorRedactsBody(t *testing.T) {
	const secret = "secret-malformed-credential"
	const want = "decode api key exchange response failed"

	cases := []struct {
		name string
		body string
	}{
		{name: "truncated json", body: `{"access_token":"` + secret},
		{name: "not json", body: "access_token=" + secret},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			server := tokenEndpointBodyServer(t, http.StatusOK, "application/json", tc.body)

			_, err := ExchangeOpenAIAPIKey(context.Background(), server.URL, "client-id", "id-token", server.Client())
			if err == nil {
				t.Fatal("ExchangeOpenAIAPIKey() error = nil, want the decode failure")
			}
			if got := err.Error(); got != want {
				t.Errorf("ExchangeOpenAIAPIKey() error = %q, want %q", got, want)
			}
			assertTokenErrorRedacted(t, err, secret)
		})
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

type errorReader struct{ err error }

func (r errorReader) Read([]byte) (int, error) { return 0, r.err }

func TestExchangeOpenAIAPIKeyRequiresIDToken(t *testing.T) {
	_, err := ExchangeOpenAIAPIKey(context.Background(), "http://example.test/token", "client-id", "", nil)
	if err == nil {
		t.Fatal("ExchangeOpenAIAPIKey() error = nil, want error")
	}
}
