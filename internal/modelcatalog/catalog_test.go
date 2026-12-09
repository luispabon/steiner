package modelcatalog

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/luispabon/steiner/internal/config"
)

func TestServiceModelFingerprintMismatchIsMiss(t *testing.T) {
	cache := NewCache(t.TempDir())
	if err := cache.SaveAtomic("alias", CacheEnvelope{Fingerprint: CacheFingerprint{ProviderType: "openai", BaseURL: "https://one.example"}, Models: []DiscoveredModel{{ID: "model"}}}); err != nil {
		t.Fatal(err)
	}
	cfg := &config.Config{Providers: map[string]config.ProviderConfig{"alias": {Type: config.ProviderTypeOpenAI, BaseURL: "https://two.example"}}}
	service := NewService(nil, cache, nil, nil)
	if _, ok := service.Model(cfg, "alias", "model"); ok {
		t.Fatal("Model found with mismatched fingerprint")
	}
}

func TestServiceChoicesMergeRankAndCurrent(t *testing.T) {
	cache := NewCache(t.TempDir())
	if err := cache.SaveAtomic("local", CacheEnvelope{
		Fingerprint: CacheFingerprint{ProviderType: "openai", BaseURL: "https://local.example"},
		Models: []DiscoveredModel{
			{ID: "suppressed", DisplayName: "Discovered suppressed", SupportedEfforts: []string{"low"}},
			{ID: "popular", DisplayName: "Popular"},
			{ID: "raw", DisplayName: "Raw"},
		},
	}); err != nil {
		t.Fatalf("save cache: %v", err)
	}
	popularity := NewStore(filepath.Join(t.TempDir(), "popularity.json"))
	if err := popularity.Record("local", "popular"); err != nil {
		t.Fatalf("record popular: %v", err)
	}
	if err := popularity.Record("local", "popular"); err != nil {
		t.Fatalf("record popular: %v", err)
	}
	cfg := &config.Config{
		Providers: map[string]config.ProviderConfig{
			"local": {Type: config.ProviderTypeOpenAI, BaseURL: "https://local.example"},
		},
		Models: config.ModelsConfig{Definitions: map[string]config.ModelConfig{
			"alias": {
				Provider: "local",
				ID:       "suppressed",
				Advanced: config.AdvancedConfig{Reasoning: config.ReasoningConfig{SupportedEfforts: []string{}}},
			},
			"unknown": {Provider: "missing-provider", ID: "unknown-model"},
		}},
	}

	service := NewService(nil, cache, popularity, nil)
	choices := service.Choices(cfg, "local/suppressed")
	if len(choices) != 4 {
		t.Fatalf("choices: got %d, want 4: %+v", len(choices), choices)
	}
	wantRefs := []string{"local/popular", "alias", "unknown", "local/raw"}
	for i, want := range wantRefs {
		if choices[i].Ref != want {
			t.Fatalf("choice %d ref: got %q, want %q", i, choices[i].Ref, want)
		}
	}
	if choices[1].Display != "local/alias" || choices[1].SupportedEfforts == nil || len(choices[1].SupportedEfforts) != 0 {
		t.Fatalf("configured choice precedence: %+v", choices[1])
	}
	if !choices[1].Current {
		t.Fatal("alias should be current through canonical provider/model reference")
	}
	for _, choice := range choices {
		if choice.Ref == "local/suppressed" {
			t.Fatal("aliased definition did not suppress discovered twin")
		}
	}
	if choices[0].SwitchCount != 2 {
		t.Fatalf("popularity: got %d, want 2", choices[0].SwitchCount)
	}
}

func TestServiceChoicesAliasNameSuppressesDiscoveredRow(t *testing.T) {
	cache := NewCache(t.TempDir())
	if err := cache.SaveAtomic("local", CacheEnvelope{
		Fingerprint: CacheFingerprint{ProviderType: "openai", BaseURL: "https://local.example"},
		Models:      []DiscoveredModel{{ID: "raw"}, {ID: "canonical-id"}, {ID: "keep"}},
	}); err != nil {
		t.Fatalf("save local cache: %v", err)
	}
	if err := cache.SaveAtomic("other", CacheEnvelope{
		Fingerprint: CacheFingerprint{ProviderType: "openai", BaseURL: "https://other.example"},
		Models:      []DiscoveredModel{{ID: "raw"}},
	}); err != nil {
		t.Fatalf("save other cache: %v", err)
	}
	cfg := &config.Config{
		Providers: map[string]config.ProviderConfig{
			"local": {Type: config.ProviderTypeOpenAI, BaseURL: "https://local.example"},
			"other": {Type: config.ProviderTypeOpenAI, BaseURL: "https://other.example"},
		},
		Models: config.ModelsConfig{Definitions: map[string]config.ModelConfig{
			"raw":       {Provider: "local", ID: "backend-x"},
			"canonical": {Provider: "local", ID: "canonical-id"},
		}},
	}

	service := NewService(nil, cache, NewStore(filepath.Join(t.TempDir(), "popularity.json")), nil)
	choices := service.Choices(cfg, "")
	got := make(map[string]bool, len(choices))
	for _, choice := range choices {
		got[choice.Ref] = true
	}
	for _, ref := range []string{"raw", "canonical", "local/keep", "other/raw"} {
		if !got[ref] {
			t.Errorf("missing choice %q in %+v", ref, choices)
		}
	}
	for _, ref := range []string{"local/raw", "local/canonical-id"} {
		if got[ref] {
			t.Errorf("discovered choice %q not suppressed in %+v", ref, choices)
		}
	}
	if len(choices) != 4 {
		t.Errorf("choices: got %d, want 4: %+v", len(choices), choices)
	}
	for _, tt := range []struct {
		activeRef   string
		wantCurrent string
	}{
		{activeRef: "local/raw", wantCurrent: "raw"},
		{activeRef: "local/backend-x", wantCurrent: "raw"},
		{activeRef: "local/canonical-id", wantCurrent: "canonical"},
		{activeRef: "other/raw", wantCurrent: "other/raw"},
		{activeRef: "local/keep", wantCurrent: "local/keep"},
	} {
		var current []string
		for _, choice := range service.Choices(cfg, tt.activeRef) {
			if choice.Current {
				current = append(current, choice.Ref)
			}
		}
		if len(current) != 1 || current[0] != tt.wantCurrent {
			t.Errorf("active %q current rows: got %v, want [%s]", tt.activeRef, current, tt.wantCurrent)
		}
	}
}

func TestServiceChoicesAliasCurrentRequiresExactRawReference(t *testing.T) {
	cache := NewCache(t.TempDir())
	if err := cache.SaveAtomic("local", CacheEnvelope{
		Fingerprint: CacheFingerprint{ProviderType: "openai", BaseURL: "https://local.example"},
		Models:      []DiscoveredModel{{ID: "raw"}, {ID: "backend-x"}},
	}); err != nil {
		t.Fatalf("save local cache: %v", err)
	}
	cfg := &config.Config{
		Providers: map[string]config.ProviderConfig{
			"local": {Type: config.ProviderTypeOpenAI, BaseURL: "https://local.example"},
		},
		Models: config.ModelsConfig{Definitions: map[string]config.ModelConfig{
			// raw shadows discovered local/raw by name but targets backend-x.
			"raw": {Provider: "local", ID: "backend-x"},
			// x targets the backend whose ID is raw, so it parses to the same backend as local/raw.
			"x": {Provider: "local", ID: "raw"},
			// A definition named local/raw means the reference is an alias, not the raw form.
			"local/raw": {Provider: "local", ID: "other-backend"},
		}},
	}

	service := NewService(nil, cache, NewStore(filepath.Join(t.TempDir(), "popularity.json")), nil)
	for _, tt := range []struct {
		activeRef   string
		wantCurrent []string
	}{
		{activeRef: "x", wantCurrent: []string{"x"}},
		{activeRef: "raw", wantCurrent: []string{"raw"}},
		{activeRef: "local/raw", wantCurrent: []string{"local/raw"}},
	} {
		var current []string
		for _, choice := range service.Choices(cfg, tt.activeRef) {
			if choice.Current {
				current = append(current, choice.Ref)
			}
		}
		if strings.Join(current, ",") != strings.Join(tt.wantCurrent, ",") {
			t.Errorf("active %q current rows: got %v, want %v", tt.activeRef, current, tt.wantCurrent)
		}
	}
}

func TestServiceChoicesDiscoveryDisabledDoesNotReadCache(t *testing.T) {
	cacheDir := filepath.Join(t.TempDir(), "cache")
	service := NewService(nil, NewCache(cacheDir), NewStore(filepath.Join(t.TempDir(), "popularity.json")), nil, false)
	cfg := &config.Config{Models: config.ModelsConfig{Definitions: map[string]config.ModelConfig{
		"configured": {Provider: "unknown", ID: "model"},
	}}}
	choices := service.Choices(cfg, "configured")
	if len(choices) != 1 || choices[0].Ref != "configured" || !choices[0].Current {
		t.Fatalf("disabled choices: %+v", choices)
	}
	if _, err := os.Stat(cacheDir); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("disabled choices touched cache: %v", err)
	}
}

func TestServiceRefreshForceAndStaleOnly(t *testing.T) {
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		requests.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"data":[{"id":"model"}]}`))
	}))
	defer server.Close()

	cache := NewCache(t.TempDir())
	now := time.Date(2026, time.January, 1, 0, 0, 0, 0, time.UTC)
	cache.now = func() time.Time { return now }
	service := NewService(nil, cache, NewStore(filepath.Join(t.TempDir(), "popularity.json")), server.Client())
	endpoint := Endpoint{Alias: "local", Type: "openai_compat", BaseURL: server.URL}

	report := service.RefreshAll(context.Background(), []Endpoint{endpoint}, RefreshOptions{Force: true})
	if report.Results[0].Status != RefreshStatusUpdated || requests.Load() != 1 {
		t.Fatalf("force refresh: report=%+v requests=%d", report, requests.Load())
	}
	report = service.RefreshAll(context.Background(), []Endpoint{endpoint}, RefreshOptions{})
	if report.Results[0].Status != RefreshStatusFreshSkipped || requests.Load() != 1 {
		t.Fatalf("fresh refresh: report=%+v requests=%d", report, requests.Load())
	}
	now = now.Add(CacheTTL)
	report = service.RefreshAll(context.Background(), []Endpoint{endpoint}, RefreshOptions{})
	if report.Results[0].Status != RefreshStatusUpdated || requests.Load() != 2 {
		t.Fatalf("stale refresh: report=%+v requests=%d", report, requests.Load())
	}
}

type testEnumerator struct {
	enumerate func(context.Context, Endpoint, EnumerationOptions) (EnumerationResult, error)
}

func (e testEnumerator) Enumerate(ctx context.Context, endpoint Endpoint, opts EnumerationOptions) (EnumerationResult, error) {
	return e.enumerate(ctx, endpoint, opts)
}

func TestServiceRefreshCodexNotModifiedExtendsFreshness(t *testing.T) {
	var sawETag atomic.Bool
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("If-None-Match") == "etag-1" {
			sawETag.Store(true)
			w.Header().Set("ETag", "etag-1")
			w.WriteHeader(http.StatusNotModified)
			return
		}
		w.Header().Set("ETag", "etag-1")
		_, _ = w.Write([]byte(`{"models":[{"slug":"codex-model","visibility":"list"}]}`))
	}))
	defer server.Close()

	cache := NewCache(t.TempDir())
	now := time.Date(2026, time.January, 1, 0, 0, 0, 0, time.UTC)
	cache.now = func() time.Time { return now }
	dispatcher := func(_ string, client *http.Client) (Enumerator, error) {
		return NewCodexEnumerator(client, "test", func(context.Context) (string, string, error) {
			return "token", "account", nil
		}), nil
	}
	service := NewService(dispatcher, cache, NewStore(filepath.Join(t.TempDir(), "popularity.json")), server.Client())
	endpoint := Endpoint{Alias: "codex", Type: "codex", BaseURL: server.URL}
	if got := service.RefreshAll(context.Background(), []Endpoint{endpoint}, RefreshOptions{Force: true}); got.Results[0].Status != RefreshStatusUpdated {
		t.Fatalf("initial refresh: %+v", got)
	}
	now = now.Add(CacheTTL)
	if got := service.RefreshAll(context.Background(), []Endpoint{endpoint}, RefreshOptions{}); got.Results[0].Status != RefreshStatusUpdated {
		t.Fatalf("not modified refresh: %+v", got)
	}
	if !sawETag.Load() || !cache.IsFresh("codex", "codex", server.URL) {
		t.Fatalf("etag was not passed or freshness was not extended")
	}
}

func TestServiceModelInMemoryRefreshPrecedence(t *testing.T) {
	cache := NewCache(t.TempDir())
	if err := cache.SaveAtomic("local", CacheEnvelope{
		Fingerprint: CacheFingerprint{ProviderType: "openai", BaseURL: "https://local.example"},
		Models: []DiscoveredModel{
			{ID: "gpt-4", MaxOutputTokens: 1000},
		},
	}); err != nil {
		t.Fatalf("save cache: %v", err)
	}
	popularity := NewStore(filepath.Join(t.TempDir(), "popularity.json"))
	cfg := &config.Config{
		Providers: map[string]config.ProviderConfig{
			"local": {Type: config.ProviderTypeOpenAI, BaseURL: "https://local.example"},
		},
	}
	service := NewService(nil, cache, popularity, nil)

	model, found := service.Model(cfg, "local", "gpt-4")
	if !found || model.MaxOutputTokens != 1000 {
		t.Fatalf("from disk cache: found=%v model=%+v", found, model)
	}

	service.setDiscovered("local", []DiscoveredModel{
		{ID: "gpt-4", MaxOutputTokens: 4096},
	})
	model, found = service.Model(cfg, "local", "gpt-4")
	if !found || model.MaxOutputTokens != 4096 {
		t.Fatalf("from in-memory: found=%v model=%+v", found, model)
	}
}

func TestServiceModelStaleCache(t *testing.T) {
	cache := NewCache(t.TempDir())
	now := time.Date(2026, time.January, 1, 0, 0, 0, 0, time.UTC)
	cache.now = func() time.Time { return now }
	if err := cache.SaveAtomic("local", CacheEnvelope{
		Fingerprint: CacheFingerprint{ProviderType: "openai", BaseURL: "https://local.example"},
		Models: []DiscoveredModel{
			{ID: "gpt-4", ContextLength: 128000, MaxOutputTokens: 2000},
		},
	}); err != nil {
		t.Fatalf("save cache: %v", err)
	}

	now = now.Add(CacheTTL)
	cfg := &config.Config{
		Providers: map[string]config.ProviderConfig{
			"local": {Type: config.ProviderTypeOpenAI, BaseURL: "https://local.example"},
		},
	}
	service := NewService(nil, cache, NewStore(filepath.Join(t.TempDir(), "popularity.json")), nil)

	model, found := service.Model(cfg, "local", "gpt-4")
	if !found || model.MaxOutputTokens != 2000 {
		t.Fatalf("stale cache: found=%v model=%+v", found, model)
	}
}

func TestServiceModelIgnoresCacheForAbsentProvider(t *testing.T) {
	cache := NewCache(t.TempDir())
	if err := cache.SaveAtomic("removed", CacheEnvelope{
		Fingerprint: CacheFingerprint{ProviderType: "openai", BaseURL: "https://removed.example"},
		Models:      []DiscoveredModel{{ID: "gpt-4"}},
	}); err != nil {
		t.Fatalf("save cache: %v", err)
	}
	cfg := &config.Config{
		Providers: map[string]config.ProviderConfig{
			"local": {Type: config.ProviderTypeOpenAI, BaseURL: "https://local.example"},
		},
	}
	service := NewService(nil, cache, NewStore(filepath.Join(t.TempDir(), "popularity.json")), nil)

	if model, found := service.Model(cfg, "removed", "gpt-4"); found {
		t.Fatalf("Model() found %+v for a provider absent from config", model)
	}
}

func TestServiceModelNotFound(t *testing.T) {
	cache := NewCache(t.TempDir())
	if err := cache.SaveAtomic("local", CacheEnvelope{
		Fingerprint: CacheFingerprint{ProviderType: "openai", BaseURL: "https://local.example"},
		Models: []DiscoveredModel{
			{ID: "gpt-4", MaxOutputTokens: 4096},
		},
	}); err != nil {
		t.Fatalf("save cache: %v", err)
	}
	cfg := &config.Config{
		Providers: map[string]config.ProviderConfig{
			"local": {Type: config.ProviderTypeOpenAI, BaseURL: "https://local.example"},
		},
	}
	service := NewService(nil, cache, NewStore(filepath.Join(t.TempDir(), "popularity.json")), nil)

	model, found := service.Model(cfg, "local", "missing-model")
	if found {
		t.Fatalf("missing model: found=%v model=%+v", found, model)
	}
}

func TestServiceModelDiscoveryDisabled(t *testing.T) {
	cache := NewCache(t.TempDir())
	if err := cache.SaveAtomic("local", CacheEnvelope{
		Fingerprint: CacheFingerprint{ProviderType: "openai", BaseURL: "https://local.example"},
		Models: []DiscoveredModel{
			{ID: "gpt-4", MaxOutputTokens: 4096},
		},
	}); err != nil {
		t.Fatalf("save cache: %v", err)
	}
	cfg := &config.Config{
		Providers: map[string]config.ProviderConfig{
			"local": {Type: config.ProviderTypeOpenAI, BaseURL: "https://local.example"},
		},
	}
	service := NewService(nil, cache, NewStore(filepath.Join(t.TempDir(), "popularity.json")), nil, false)

	model, found := service.Model(cfg, "local", "gpt-4")
	if found {
		t.Fatalf("discovery disabled: found=%v model=%+v", found, model)
	}
}

func TestServiceRefreshReportsFailuresAndBoundsConcurrency(t *testing.T) {
	var current atomic.Int32
	var maximum atomic.Int32
	var calls atomic.Int32
	enumerator := testEnumerator{enumerate: func(_ context.Context, endpoint Endpoint, _ EnumerationOptions) (EnumerationResult, error) {
		calls.Add(1)
		active := current.Add(1)
		for {
			old := maximum.Load()
			if active <= old || maximum.CompareAndSwap(old, active) {
				break
			}
		}
		defer current.Add(-1)
		time.Sleep(10 * time.Millisecond)
		if endpoint.Alias == "failed" {
			return EnumerationResult{}, errors.New("provider unavailable")
		}
		return EnumerationResult{Models: []DiscoveredModel{{ID: endpoint.Alias}}}, nil
	}}
	dispatcher := func(string, *http.Client) (Enumerator, error) { return enumerator, nil }
	service := NewService(dispatcher, NewCache(t.TempDir()), NewStore(filepath.Join(t.TempDir(), "popularity.json")), nil)
	endpoints := make([]Endpoint, 10)
	for i := range endpoints {
		endpoints[i] = Endpoint{Alias: "provider-" + string(rune('a'+i)), Type: "test", BaseURL: "https://example.test"}
	}
	endpoints[3].Alias = "failed"
	var callbackMu sync.Mutex
	callbacks := make(map[string]error)
	report := service.RefreshAll(context.Background(), endpoints, RefreshOptions{OnResult: func(alias string, err error) {
		callbackMu.Lock()
		callbacks[alias] = err
		callbackMu.Unlock()
	}})
	if calls.Load() != int32(len(endpoints)) || maximum.Load() > 4 {
		t.Fatalf("refresh bound: calls=%d maximum=%d", calls.Load(), maximum.Load())
	}
	if report.Results[3].Status != RefreshStatusFailed || report.Results[3].Err == nil {
		t.Fatalf("failed provider report: %+v", report.Results[3])
	}
	if len(callbacks) != len(endpoints) {
		t.Fatalf("callbacks: got %d, want %d", len(callbacks), len(endpoints))
	}

	for alias, err := range callbacks {
		if alias == "failed" {
			if err == nil {
				t.Errorf("failed provider %q should have an error, got nil", alias)
			}
		} else {
			if err != nil {
				t.Errorf("successful provider %q should have nil error, got %v", alias, err)
			}
		}
	}
}
