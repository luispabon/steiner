package provider

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"reflect"
	"testing"
	"time"

	"github.com/luispabon/steiner/internal/quota"
)

const codexQuotaTestAccountKey = "codex:acct-1"

func codexQuotaTestRead(t *testing.T, name string) []byte {
	t.Helper()
	data, err := os.ReadFile("testdata/quota/" + name)
	if err != nil {
		t.Fatalf("read fixture %s: %v", name, err)
	}
	return data
}

func codexQuotaTestTime(unix int64) time.Time {
	return time.Unix(unix, 0).UTC()
}

func TestCodexQuotaAccountKey(t *testing.T) {
	if got := CodexQuotaAccountKey("acct-1"); got != codexQuotaTestAccountKey {
		t.Errorf("CodexQuotaAccountKey(\"acct-1\") = %q, want %q", got, codexQuotaTestAccountKey)
	}
}

func TestParseCodexUsageBody(t *testing.T) {
	got, err := parseCodexUsageBody(codexQuotaTestRead(t, "codex_wham_usage.json"), codexQuotaTestAccountKey)
	if err != nil {
		t.Fatalf("parseCodexUsageBody() error = %v", err)
	}
	want := quota.Snapshot{
		AccountKey:   codexQuotaTestAccountKey,
		ProviderType: "codex",
		Plan:         "pro",
		Windows: []quota.Window{
			{Label: "5h", Duration: 5 * time.Hour, UsedPercent: 42, ResetsAt: codexQuotaTestTime(1761901200)},
			{Label: "weekly", Duration: 7 * 24 * time.Hour, UsedPercent: 84, ResetsAt: codexQuotaTestTime(1764500000)},
			{Label: "codex_other 5h", Duration: 5 * time.Hour, UsedPercent: 70, ResetsAt: codexQuotaTestTime(1761910000)},
		},
		Credits: "$9.99",
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("parseCodexUsageBody() = %+v, want %+v", got, want)
	}
}

func TestParseCodexUsageBodyNullsAndCredits(t *testing.T) {
	tests := []struct {
		name string
		body string
		want quota.Snapshot
	}{
		{
			name: "null limits and unlimited credits",
			body: `{"plan_type":"plus","rate_limit":null,"credits":{"has_credits":true,"unlimited":true,"balance":"5"},"additional_rate_limits":null}`,
			want: quota.Snapshot{AccountKey: codexQuotaTestAccountKey, ProviderType: "codex", Plan: "plus"},
		},
		{
			name: "null primary window keeps secondary",
			body: `{"plan_type":"pro","rate_limit":{"primary_window":null,"secondary_window":{"used_percent":10,"limit_window_seconds":604800,"reset_at":1764500000}},"credits":{"has_credits":false,"unlimited":false,"balance":"3"}}`,
			want: quota.Snapshot{
				AccountKey:   codexQuotaTestAccountKey,
				ProviderType: "codex",
				Plan:         "pro",
				Windows: []quota.Window{
					{Label: "weekly", Duration: 7 * 24 * time.Hour, UsedPercent: 10, ResetsAt: codexQuotaTestTime(1764500000)},
				},
			},
		},
		{
			name: "missing reset_at yields zero time",
			body: `{"plan_type":"pro","rate_limit":{"primary_window":{"used_percent":1,"limit_window_seconds":18000}}}`,
			want: quota.Snapshot{
				AccountKey:   codexQuotaTestAccountKey,
				ProviderType: "codex",
				Plan:         "pro",
				Windows: []quota.Window{
					{Label: "5h", Duration: 5 * time.Hour, UsedPercent: 1, ResetsAt: time.Time{}},
				},
			},
		},
		{
			name: "empty balance",
			body: `{"plan_type":"pro","credits":{"has_credits":true,"unlimited":false,"balance":""}}`,
			want: quota.Snapshot{AccountKey: codexQuotaTestAccountKey, ProviderType: "codex", Plan: "pro"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := parseCodexUsageBody([]byte(tt.body), codexQuotaTestAccountKey)
			if err != nil {
				t.Fatalf("parseCodexUsageBody() error = %v", err)
			}
			if !reflect.DeepEqual(got, tt.want) {
				t.Errorf("parseCodexUsageBody() = %+v, want %+v", got, tt.want)
			}
		})
	}
}

func TestParseCodexUsageBodyResetCreditCount(t *testing.T) {
	two := 2
	zero := 0
	tests := []struct {
		name string
		body string
		want *int
	}{
		{"count present", `{"rate_limit_reset_credits":{"available_count":2}}`, &two},
		{"count zero", `{"rate_limit_reset_credits":{"available_count":0}}`, &zero},
		{"block absent", `{"plan_type":"pro"}`, nil},
		{"count absent", `{"rate_limit_reset_credits":{}}`, nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := parseCodexUsageBody([]byte(tt.body), codexQuotaTestAccountKey)
			if err != nil {
				t.Fatalf("parseCodexUsageBody() error = %v", err)
			}
			switch {
			case tt.want == nil && got.ResetCreditsAvailable != nil:
				t.Errorf("ResetCreditsAvailable = %d, want nil", *got.ResetCreditsAvailable)
			case tt.want != nil && got.ResetCreditsAvailable == nil:
				t.Errorf("ResetCreditsAvailable = nil, want %d", *tt.want)
			case tt.want != nil && *got.ResetCreditsAvailable != *tt.want:
				t.Errorf("ResetCreditsAvailable = %d, want %d", *got.ResetCreditsAvailable, *tt.want)
			}
		})
	}
}

func TestParseCodexResetCreditsBody(t *testing.T) {
	fixture := codexQuotaTestRead(t, "codex_reset_credits.json")
	tie := time.Date(2099, 1, 2, 3, 4, 5, 0, time.UTC)
	tests := []struct {
		name      string
		body      string
		now       time.Time
		wantCount *int
		want      []quota.ResetCredit
	}{
		{
			name:      "normalizes a fixture with mixed entries",
			body:      string(fixture),
			now:       codexQuotaTestTime(1765000000),
			wantCount: ptrInt(3),
			want: []quota.ResetCredit{
				{ResetType: "codex_rate_limits", ExpiresAt: tie},
				{ResetType: "other_limit", ExpiresAt: tie},
				{ResetType: "codex_rate_limits", ExpiresAt: time.Date(2099, 1, 3, 0, 0, 0, 0, time.UTC)},
				{ResetType: "codex_rate_limits", ExpiresAt: time.Date(2099, 12, 12, 20, 32, 51, 524107000, time.UTC)},
			},
		},
		{
			name:      "expiry at now is expired",
			body:      string(fixture),
			now:       tie,
			wantCount: ptrInt(3),
			want: []quota.ResetCredit{
				{ResetType: "codex_rate_limits", ExpiresAt: time.Date(2099, 1, 3, 0, 0, 0, 0, time.UTC)},
				{ResetType: "codex_rate_limits", ExpiresAt: time.Date(2099, 12, 12, 20, 32, 51, 524107000, time.UTC)},
			},
		},
		{
			name: "unavailable statuses are ignored",
			body: `{"credits":[
				{"reset_type":"a","expires_at":"2099-01-01T00:00:00Z"},
				{"reset_type":"b","expires_at":"2099-01-01T00:00:00Z","status":"redeemed"},
				{"reset_type":"c","expires_at":"2099-01-01T00:00:00Z","status":""},
				{"reset_type":"d","expires_at":"2099-01-01T00:00:00Z","status":"AVAILABLE"}
			]}`,
			now: codexQuotaTestTime(1765000000),
			want: []quota.ResetCredit{
				{ResetType: "a", ExpiresAt: time.Date(2099, 1, 1, 0, 0, 0, 0, time.UTC)},
				{ResetType: "c", ExpiresAt: time.Date(2099, 1, 1, 0, 0, 0, 0, time.UTC)},
				{ResetType: "d", ExpiresAt: time.Date(2099, 1, 1, 0, 0, 0, 0, time.UTC)},
			},
		},
		{
			name:      "count without credits",
			body:      `{"available_count":2}`,
			now:       codexQuotaTestTime(1765000000),
			wantCount: ptrInt(2),
		},
		{
			name:      "only expired credits",
			body:      `{"available_count":1,"credits":[{"reset_type":"a","expires_at":"2020-01-01T00:00:00Z"}]}`,
			now:       codexQuotaTestTime(1765000000),
			wantCount: ptrInt(1),
		},
		{
			name: "empty body reports no count or credits",
			body: `{}`,
			now:  codexQuotaTestTime(1765000000),
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			count, credits, err := parseCodexResetCreditsBody([]byte(tt.body), tt.now)
			if err != nil {
				t.Fatalf("parseCodexResetCreditsBody() error = %v", err)
			}
			switch {
			case tt.wantCount == nil && count != nil:
				t.Errorf("count = %d, want nil", *count)
			case tt.wantCount != nil && count == nil:
				t.Errorf("count = nil, want %d", *tt.wantCount)
			case tt.wantCount != nil && *count != *tt.wantCount:
				t.Errorf("count = %d, want %d", *count, *tt.wantCount)
			}
			if !reflect.DeepEqual(credits, tt.want) {
				t.Errorf("credits = %+v, want %+v", credits, tt.want)
			}
		})
	}
}

func TestParseCodexResetCreditsBodyRejectsInvalidJSON(t *testing.T) {
	if _, _, err := parseCodexResetCreditsBody([]byte("{"), codexQuotaTestTime(1765000000)); err == nil {
		t.Error("parseCodexResetCreditsBody() error = nil for invalid JSON")
	}
}

func ptrInt(v int) *int { return &v }

func TestParseCodexUsageBodyRejectsInvalidJSON(t *testing.T) {
	if _, err := parseCodexUsageBody([]byte("{"), codexQuotaTestAccountKey); err == nil {
		t.Error("parseCodexUsageBody() error = nil for invalid JSON")
	}
}

func TestParseCodexQuotaHeaders(t *testing.T) {
	tests := []struct {
		name    string
		headers map[string]string
		wantOK  bool
		want    quota.Snapshot
	}{
		{
			name: "main and additional families with credits",
			headers: map[string]string{
				"x-codex-primary-used-percent":         "42",
				"x-codex-primary-window-minutes":       "300",
				"x-codex-primary-reset-at":             "1761901200",
				"x-codex-secondary-used-percent":       "84",
				"x-codex-secondary-window-minutes":     "10080",
				"x-codex-secondary-reset-at":           "1764500000",
				"x-codex-credits-has-credits":          "true",
				"x-codex-credits-unlimited":            "false",
				"x-codex-credits-balance":              "9.99",
				"x-codex-other-primary-used-percent":   "70",
				"x-codex-other-primary-window-minutes": "300",
				"x-codex-other-primary-reset-at":       "1761910000",
			},
			wantOK: true,
			want: quota.Snapshot{
				AccountKey:   codexQuotaTestAccountKey,
				ProviderType: "codex",
				Source:       quota.SourcePassive,
				Windows: []quota.Window{
					{Label: "5h", Duration: 5 * time.Hour, UsedPercent: 42, ResetsAt: codexQuotaTestTime(1761901200)},
					{Label: "weekly", Duration: 7 * 24 * time.Hour, UsedPercent: 84, ResetsAt: codexQuotaTestTime(1764500000)},
					{Label: "codex_other 5h", Duration: 5 * time.Hour, UsedPercent: 70, ResetsAt: codexQuotaTestTime(1761910000)},
				},
				Credits: "$9.99",
			},
		},
		{
			name: "unparseable primary percent skips that window",
			headers: map[string]string{
				"x-codex-primary-used-percent":     "n/a",
				"x-codex-secondary-used-percent":   "12",
				"x-codex-secondary-window-minutes": "10080",
			},
			wantOK: true,
			want: quota.Snapshot{
				AccountKey:   codexQuotaTestAccountKey,
				ProviderType: "codex",
				Source:       quota.SourcePassive,
				Windows: []quota.Window{
					{Label: "weekly", Duration: 7 * 24 * time.Hour, UsedPercent: 12, ResetsAt: time.Time{}},
				},
			},
		},
		{
			name:    "no rate-limit family",
			headers: map[string]string{"Content-Type": "application/json"},
			wantOK:  false,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			h := http.Header{}
			for name, value := range tt.headers {
				h.Set(name, value)
			}
			got, ok := parseCodexQuotaHeaders(h, codexQuotaTestAccountKey)
			if ok != tt.wantOK {
				t.Fatalf("parseCodexQuotaHeaders() ok = %v, want %v", ok, tt.wantOK)
			}
			if tt.wantOK && !reflect.DeepEqual(got, tt.want) {
				t.Errorf("parseCodexQuotaHeaders() = %+v, want %+v", got, tt.want)
			}
		})
	}
}

// codexQuotaTestRedirect sends every request to the local httptest server, so
// the fetcher's chatgpt.com URL is exercised without network access.
type codexQuotaTestRedirect struct {
	target *url.URL
}

func (rt codexQuotaTestRedirect) RoundTrip(req *http.Request) (*http.Response, error) {
	clone := req.Clone(req.Context())
	clone.URL.Scheme = rt.target.Scheme
	clone.URL.Host = rt.target.Host
	return http.DefaultTransport.RoundTrip(clone)
}

func codexQuotaTestClient(t *testing.T, serverURL string) *http.Client {
	t.Helper()
	target, err := url.Parse(serverURL)
	if err != nil {
		t.Fatalf("parse server URL: %v", err)
	}
	return &http.Client{Transport: codexQuotaTestRedirect{target: target}}
}

// codexQuotaTestFailDetail sends every request to the test server except the
// reset-credits request, which fails at the transport layer.
type codexQuotaTestFailDetail struct {
	target *url.URL
}

func (rt codexQuotaTestFailDetail) RoundTrip(req *http.Request) (*http.Response, error) {
	if req.URL.Path == "/backend-api/wham/rate-limit-reset-credits" {
		return nil, errors.New("reset credits unavailable")
	}
	clone := req.Clone(req.Context())
	clone.URL.Scheme = rt.target.Scheme
	clone.URL.Host = rt.target.Host
	return http.DefaultTransport.RoundTrip(clone)
}

func codexQuotaTestFailDetailClient(t *testing.T, serverURL string) *http.Client {
	t.Helper()
	target, err := url.Parse(serverURL)
	if err != nil {
		t.Fatalf("parse server URL: %v", err)
	}
	return &http.Client{Transport: codexQuotaTestFailDetail{target: target}}
}

func TestCodexQuotaFetcherFetch(t *testing.T) {
	body := codexQuotaTestRead(t, "codex_wham_usage.json")
	codexQuotaTestWriteToken(t, codexQuotaTestTokenPath(t), `{"access_token":"tok-1","token_type":"Bearer","expiry":"2099-01-01T00:00:00Z","account_id":"acct-1"}`)

	seen := make(chan *http.Request, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/backend-api/wham/rate-limit-reset-credits" {
			_, _ = w.Write([]byte(`{}`))
			return
		}
		seen <- r.Clone(r.Context())
		_, _ = w.Write(body)
	}))
	defer server.Close()

	fetcher := NewCodexQuotaFetcher(codexQuotaTestClient(t, server.URL))
	snap, err := fetcher.Fetch(context.Background(), quota.FetchOptions{})
	if err != nil {
		t.Fatalf("Fetch() error = %v", err)
	}

	req := <-seen
	if req.Method != http.MethodGet {
		t.Errorf("method = %q, want GET", req.Method)
	}
	if req.URL.Path != "/backend-api/wham/usage" {
		t.Errorf("path = %q, want /backend-api/wham/usage", req.URL.Path)
	}
	if got := req.Header.Get("Authorization"); got != "Bearer tok-1" {
		t.Errorf("Authorization = %q, want Bearer tok-1", got)
	}
	if got := req.Header.Get("ChatGPT-Account-Id"); got != "acct-1" {
		t.Errorf("ChatGPT-Account-Id = %q, want acct-1", got)
	}
	if got := req.Header.Get("User-Agent"); got != "codex-cli" {
		t.Errorf("User-Agent = %q, want codex-cli", got)
	}

	if snap.AccountKey != codexQuotaTestAccountKey || snap.Source != quota.SourceFetch {
		t.Errorf("AccountKey, Source = %q, %q; want %q, %q", snap.AccountKey, snap.Source, codexQuotaTestAccountKey, quota.SourceFetch)
	}
	if len(snap.Windows) != 3 || snap.Credits != "$9.99" {
		t.Errorf("Windows = %d, Credits = %q; want 3 windows and $9.99", len(snap.Windows), snap.Credits)
	}
}

func TestCodexQuotaFetcherResetCreditsDetail(t *testing.T) {
	codexQuotaTestWriteToken(t, codexQuotaTestTokenPath(t), `{"access_token":"tok-1","token_type":"Bearer","expiry":"2099-01-01T00:00:00Z","account_id":"acct-1"}`)

	fixture := codexQuotaTestRead(t, "codex_reset_credits.json")
	tests := []struct {
		name        string
		status      int
		body        string
		failDetail  bool
		wantCount   int
		wantCredits int
	}{
		{
			name:        "detail count overrides wham count",
			status:      http.StatusOK,
			body:        string(fixture),
			wantCount:   3,
			wantCredits: 4,
		},
		{
			name:        "detail without count keeps wham count",
			status:      http.StatusOK,
			body:        `{"credits":[{"reset_type":"codex_rate_limits","expires_at":"2099-01-01T00:00:00Z"}]}`,
			wantCount:   1,
			wantCredits: 1,
		},
		{
			name:      "detail count without credits",
			status:    http.StatusOK,
			body:      `{"available_count":2}`,
			wantCount: 2,
		},
		{
			name:      "detail with only expired credits",
			status:    http.StatusOK,
			body:      `{"available_count":2,"credits":[{"reset_type":"codex_rate_limits","expires_at":"2020-01-01T00:00:00Z"}]}`,
			wantCount: 2,
		},
		{
			name:      "detail server error keeps wham count",
			status:    http.StatusInternalServerError,
			wantCount: 1,
		},
		{
			name:      "detail decode error keeps wham count",
			status:    http.StatusOK,
			body:      "{",
			wantCount: 1,
		},
		{
			name:       "detail transport error keeps wham count",
			failDetail: true,
			wantCount:  1,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var detail *http.Request
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/backend-api/wham/usage":
					_, _ = w.Write([]byte(`{"plan_type":"pro","rate_limit":{"primary_window":{"used_percent":42,"limit_window_seconds":18000,"reset_at":1761901200}},"rate_limit_reset_credits":{"available_count":1}}`))
				case "/backend-api/wham/rate-limit-reset-credits":
					detail = r.Clone(r.Context())
					w.WriteHeader(tt.status)
					_, _ = w.Write([]byte(tt.body))
				default:
					w.WriteHeader(http.StatusNotFound)
				}
			}))
			defer server.Close()

			client := codexQuotaTestClient(t, server.URL)
			if tt.failDetail {
				client = codexQuotaTestFailDetailClient(t, server.URL)
			}
			snap, err := NewCodexQuotaFetcher(client).Fetch(context.Background(), quota.FetchOptions{})
			if err != nil {
				t.Fatalf("Fetch() error = %v", err)
			}
			if !tt.failDetail {
				if detail == nil {
					t.Fatal("no reset-credits request")
				}
				if detail.URL.Path != "/backend-api/wham/rate-limit-reset-credits" {
					t.Errorf("detail path = %q", detail.URL.Path)
				}
				if got := detail.Header.Get("Authorization"); got != "Bearer tok-1" {
					t.Errorf("detail Authorization = %q, want Bearer tok-1", got)
				}
				if got := detail.Header.Get("ChatGPT-Account-Id"); got != "acct-1" {
					t.Errorf("detail ChatGPT-Account-Id = %q, want acct-1", got)
				}
			}
			if snap.ResetCreditsAvailable == nil || *snap.ResetCreditsAvailable != tt.wantCount {
				t.Errorf("ResetCreditsAvailable = %v, want %d", snap.ResetCreditsAvailable, tt.wantCount)
			}
			if len(snap.ResetCredits) != tt.wantCredits {
				t.Errorf("ResetCredits = %+v, want %d credits", snap.ResetCredits, tt.wantCredits)
			}
			if snap.Plan != "pro" || len(snap.Windows) != 1 {
				t.Errorf("usage data lost: plan %q, windows %d", snap.Plan, len(snap.Windows))
			}
		})
	}
}

func TestCodexQuotaFetcherResetCreditsTimeout(t *testing.T) {
	codexQuotaTestWriteToken(t, codexQuotaTestTokenPath(t), `{"access_token":"tok-1","token_type":"Bearer","expiry":"2099-01-01T00:00:00Z","account_id":"acct-1"}`)

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/backend-api/wham/rate-limit-reset-credits" {
			<-r.Context().Done()
			return
		}
		_, _ = w.Write([]byte(`{"plan_type":"pro","rate_limit_reset_credits":{"available_count":1}}`))
	}))
	defer server.Close()

	fetcher := &codexQuotaFetcher{
		httpClient:          codexQuotaTestClient(t, server.URL),
		resetCreditsTimeout: 50 * time.Millisecond,
	}
	start := time.Now()
	snap, err := fetcher.Fetch(context.Background(), quota.FetchOptions{})
	elapsed := time.Since(start)
	if err != nil {
		t.Fatalf("Fetch() error = %v", err)
	}
	if snap.ResetCreditsAvailable == nil || *snap.ResetCreditsAvailable != 1 {
		t.Errorf("ResetCreditsAvailable = %v, want the wham count 1", snap.ResetCreditsAvailable)
	}
	if snap.ResetCredits != nil {
		t.Errorf("ResetCredits = %+v, want none after a timeout", snap.ResetCredits)
	}
	if elapsed >= 2*time.Second {
		t.Errorf("Fetch() took %v, want the overridden detail timeout to end it quickly", elapsed)
	}
}

func TestCodexQuotaFetcherErrors(t *testing.T) {
	tests := []struct {
		name     string
		token    string
		status   int
		wantErr  string
		wantHits int
	}{
		{
			name:     "non-2xx status",
			token:    `{"access_token":"tok-1","token_type":"Bearer","expiry":"2099-01-01T00:00:00Z","account_id":"acct-1"}`,
			status:   http.StatusServiceUnavailable,
			wantErr:  "wham/usage: 503",
			wantHits: 1,
		},
		{
			name:    "missing account metadata makes no request",
			token:   `{"access_token":"tok-1","token_type":"Bearer","expiry":"2099-01-01T00:00:00Z"}`,
			status:  http.StatusOK,
			wantErr: "codex token missing ChatGPT account metadata",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			codexQuotaTestWriteToken(t, codexQuotaTestTokenPath(t), tt.token)
			hits := make(chan struct{}, 1)
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				hits <- struct{}{}
				w.WriteHeader(tt.status)
			}))
			defer server.Close()

			_, err := NewCodexQuotaFetcher(codexQuotaTestClient(t, server.URL)).Fetch(context.Background(), quota.FetchOptions{})
			if err == nil || err.Error() != tt.wantErr {
				t.Errorf("Fetch() error = %v, want %q", err, tt.wantErr)
			}
			if got := len(hits); got != tt.wantHits {
				t.Errorf("requests = %d, want %d", got, tt.wantHits)
			}
		})
	}
}

func TestCodexQuotaObservesHTTPResponseHeaders(t *testing.T) {
	tests := []struct {
		name      string
		status    int
		headers   map[string]string
		wantErr   bool
		wantCount int
	}{
		{
			name:      "successful response with account header",
			status:    http.StatusOK,
			headers:   map[string]string{"ChatGPT-Account-ID": "acct-1"},
			wantCount: 1,
		},
		{
			name:      "no account header",
			status:    http.StatusOK,
			wantCount: 0,
		},
		{
			name:      "failed response is not observed",
			status:    http.StatusInternalServerError,
			headers:   map[string]string{"ChatGPT-Account-ID": "acct-1"},
			wantErr:   true,
			wantCount: 0,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("X-Codex-Primary-Used-Percent", "42")
				w.Header().Set("X-Codex-Primary-Window-Minutes", "300")
				w.Header().Set("X-Codex-Primary-Reset-At", "1761901200")
				w.WriteHeader(tt.status)
			}))
			defer server.Close()

			var got []quota.Snapshot
			c, err := NewCodexResponses(ClientConfig{
				BaseURL:       server.URL,
				Model:         "codex-test",
				Headers:       tt.headers,
				HTTPClient:    server.Client(),
				QuotaObserver: func(snap quota.Snapshot) { got = append(got, snap) },
			})
			if err != nil {
				t.Fatalf("NewCodexResponses() error = %v", err)
			}

			resp, err := c.executeRequest(context.Background(), ChatRequest{Model: "codex-test"}, []byte(`{}`), false)
			if resp != nil {
				_ = resp.Body.Close()
			}
			if (err != nil) != tt.wantErr {
				t.Fatalf("executeRequest() error = %v, wantErr %v", err, tt.wantErr)
			}
			if len(got) != tt.wantCount {
				t.Fatalf("observed %d snapshots, want %d", len(got), tt.wantCount)
			}
			if tt.wantCount == 1 && (got[0].AccountKey != codexQuotaTestAccountKey || len(got[0].Windows) != 1 || got[0].Windows[0].UsedPercent != 42) {
				t.Errorf("observed snapshot = %+v, want account %q and one 42%% window", got[0], codexQuotaTestAccountKey)
			}
		})
	}
}

func TestCodexQuotaNilObserverIsNoop(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("X-Codex-Primary-Used-Percent", "42")
	}))
	defer server.Close()

	c, err := NewCodexResponses(ClientConfig{
		BaseURL:    server.URL,
		Model:      "codex-test",
		Headers:    map[string]string{"ChatGPT-Account-ID": "acct-1"},
		HTTPClient: server.Client(),
	})
	if err != nil {
		t.Fatalf("NewCodexResponses() error = %v", err)
	}
	resp, err := c.executeRequest(context.Background(), ChatRequest{Model: "codex-test"}, []byte(`{}`), false)
	if err != nil {
		t.Fatalf("executeRequest() error = %v", err)
	}
	_ = resp.Body.Close()
}
