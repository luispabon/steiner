package modelcatalog

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"sync/atomic"
	"testing"
	"time"

	"github.com/luispabon/steiner/internal/config"
)

func TestServiceRefreshUsesClaudeSubscriptionDiscoveryTimeout(t *testing.T) {
	var deadlineFound bool
	var remaining time.Duration
	service := NewService(func(_ string, _ *http.Client) (Enumerator, error) {
		return testEnumerator{enumerate: func(ctx context.Context, _ Endpoint, _ EnumerationOptions) (EnumerationResult, error) {
			deadline, ok := ctx.Deadline()
			deadlineFound = ok
			remaining = time.Until(deadline)
			return EnumerationResult{Models: []DiscoveredModel{{ID: "model"}}}, nil
		}}, nil
	}, NewCache(t.TempDir()), NewStore(filepath.Join(t.TempDir(), "popularity.json")), nil)
	got := service.RefreshAll(context.Background(), []Endpoint{{Alias: "claude", Type: string(config.ProviderTypeClaudeSubscription)}}, RefreshOptions{Force: true})
	if got.Results[0].Err != nil {
		t.Fatalf("Claude subscription refresh error = %v, want nil", got.Results[0].Err)
	}
	if !deadlineFound {
		t.Fatal("enumeration context has no deadline, want the subscription discovery timeout")
	}
	if want := 6 * time.Second; remaining < want {
		t.Fatalf("remaining enumeration deadline = %s, want at least %s (above the %s default)", remaining, want, catalogEnumerationTimeout)
	}
}

func TestCatalogEnumerationTimeoutForNonClaudeProvider(t *testing.T) {
	if got := catalogEnumerationTimeoutFor(string(config.ProviderTypeOpenAI)); got != 5*time.Second {
		t.Fatalf("OpenAI catalog timeout = %s, want 5s", got)
	}
	if got := catalogEnumerationTimeoutFor(string(config.ProviderTypeClaudeSubscription)); got != 20*time.Second {
		t.Fatalf("Claude subscription catalog timeout = %s, want 20s", got)
	}
}

func TestServiceRefreshPrepareFailureUsesFreshCache(t *testing.T) {
	cache := NewCache(t.TempDir())
	endpoint := Endpoint{Alias: "codex", Type: "codex", BaseURL: "current"}
	if err := cache.SaveAtomic(endpoint.Alias, CacheEnvelope{Fingerprint: CacheFingerprint{ProviderType: endpoint.Type, BaseURL: endpoint.BaseURL}, Models: []DiscoveredModel{{ID: "cached"}}}); err != nil {
		t.Fatalf("save cache: %v", err)
	}
	prepared := false
	endpoint.Prepare = func(context.Context) (Endpoint, error) {
		prepared = true
		return endpoint, errors.New("refresh failed")
	}
	service := NewService(func(_ string, _ *http.Client) (Enumerator, error) { t.Fatal("enumerator called"); return nil, nil }, cache, NewStore(filepath.Join(t.TempDir(), "popularity.json")), nil)
	got := service.RefreshAll(context.Background(), []Endpoint{endpoint}, RefreshOptions{})
	if got.Results[0].Status != RefreshStatusFreshSkipped || got.Results[0].Err != nil || prepared {
		t.Fatalf("refresh: report=%+v prepared=%v", got, prepared)
	}
}

func TestServiceRefreshFallsThroughOnCacheStatusError(t *testing.T) {
	cachePath := t.TempDir()
	cache := NewCache(cachePath)
	if err := cache.SaveAtomic("local", CacheEnvelope{Fingerprint: CacheFingerprint{ProviderType: "openai_compat", BaseURL: "current"}, Models: []DiscoveredModel{{ID: "cached"}}}); err != nil {
		t.Fatalf("save cache: %v", err)
	}
	if err := os.RemoveAll(cachePath); err != nil {
		t.Fatalf("remove cache dir: %v", err)
	}
	if err := os.WriteFile(cachePath, []byte("not a directory"), 0o600); err != nil {
		t.Fatalf("replace cache dir: %v", err)
	}
	called := false
	service := NewService(func(_ string, _ *http.Client) (Enumerator, error) {
		return testEnumerator{enumerate: func(context.Context, Endpoint, EnumerationOptions) (EnumerationResult, error) {
			called = true
			return EnumerationResult{Models: []DiscoveredModel{{ID: "fresh"}}}, nil
		}}, nil
	}, cache, NewStore(filepath.Join(t.TempDir(), "popularity.json")), nil)
	got := service.RefreshAll(context.Background(), []Endpoint{{Alias: "local", Type: "openai_compat", BaseURL: "current"}}, RefreshOptions{})
	if !called || got.Results[0].Status == RefreshStatusFreshSkipped {
		t.Fatalf("refresh: called=%v report=%+v", called, got)
	}
}

func TestServiceRefreshPersistsOpenAICompatMaxModelLen(t *testing.T) {
	fixture, err := os.ReadFile("testdata/openai_compat_models.json")
	if err != nil {
		t.Fatalf("read fixture: %v", err)
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write(fixture)
	}))
	defer server.Close()

	cache := NewCache(t.TempDir())
	service := NewService(nil, cache, NewStore(filepath.Join(t.TempDir(), "popularity.json")), server.Client())
	endpoint := Endpoint{Alias: "radiance", Type: "openai_compat", BaseURL: server.URL}
	if got := service.RefreshAll(context.Background(), []Endpoint{endpoint}, RefreshOptions{Force: true}); got.Results[0].Status != RefreshStatusUpdated {
		t.Fatalf("refresh: %+v", got)
	}

	cfg := &config.Config{Providers: map[string]config.ProviderConfig{
		"radiance": {Type: config.ProviderTypeOpenAICompat, BaseURL: server.URL},
	}}
	model, found := service.Model(cfg, "radiance", "main")
	if !found || model.ContextLength != 200000 {
		t.Fatalf("model: found=%v context=%d, want 200000", found, model.ContextLength)
	}
	want := []string{"none", "minimal", "low", "high", "xhigh"}
	if !reflect.DeepEqual(model.SupportedEfforts, want) {
		t.Fatalf("efforts=%v, want %v", model.SupportedEfforts, want)
	}
}

func TestServiceRefreshPreparesEndpointBeforeEnumeration(t *testing.T) {
	var prepared atomic.Bool
	var sawBase string
	service := NewService(func(_ string, _ *http.Client) (Enumerator, error) {
		return testEnumerator{enumerate: func(_ context.Context, endpoint Endpoint, _ EnumerationOptions) (EnumerationResult, error) {
			sawBase = endpoint.BaseURL
			return EnumerationResult{Models: []DiscoveredModel{{ID: "model"}}}, nil
		}}, nil
	}, NewCache(t.TempDir()), NewStore(filepath.Join(t.TempDir(), "popularity.json")), nil)
	endpoint := Endpoint{Alias: "codex", Type: "codex", BaseURL: "stale", Prepare: func(context.Context) (Endpoint, error) {
		prepared.Store(true)
		return Endpoint{Alias: "codex", Type: "codex", BaseURL: "current"}, nil
	}}
	got := service.RefreshAll(context.Background(), []Endpoint{endpoint}, RefreshOptions{Force: true})
	if got.Results[0].Err != nil || !prepared.Load() || sawBase != "current" {
		t.Fatalf("refresh: report=%+v prepared=%v base=%q", got, prepared.Load(), sawBase)
	}
}
