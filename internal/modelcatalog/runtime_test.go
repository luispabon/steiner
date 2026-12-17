package modelcatalog

import (
	"context"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/luispabon/steiner/internal/config"
	"github.com/luispabon/steiner/internal/provider"
)

// setUserConfigHome points the user config directory at dir, which production
// reads through os.UserConfigDir: XDG_CONFIG_HOME on Unix, %AppData% on
// Windows, and $HOME/Library/Application Support on macOS, so the home
// variables move with it.
func setUserConfigHome(t *testing.T, dir string) {
	t.Helper()
	t.Setenv("XDG_CONFIG_HOME", dir)
	t.Setenv("APPDATA", dir)
	t.Setenv("HOME", dir)
	t.Setenv("USERPROFILE", dir)
}

func TestNewRuntimeService(t *testing.T) {
	t.Setenv("CATALOG_TEST_KEY", "secret")
	cfg := config.Config{
		Models: config.ModelsConfig{DiscoveryEnabled: true},
		Providers: map[string]config.ProviderConfig{
			"openai": {
				Type:      config.ProviderTypeOpenAI,
				APIKeyEnv: "CATALOG_TEST_KEY",
				Headers:   map[string]string{"X-Test": "value"},
			},
			"unknown": {Type: config.ProviderTypeGemini},
		},
	}
	service, endpoints, _ := NewRuntimeService(&cfg, &http.Client{})
	if service == nil || len(endpoints) != 1 {
		t.Fatalf("NewRuntimeService() endpoints = %#v, want one supported endpoint", endpoints)
	}
	if endpoints[0].APIKey != "secret" {
		t.Fatalf("endpoint API key = %q, want env value", endpoints[0].APIKey)
	}
	if endpoints[0].BaseURL != "https://api.openai.com/v1" {
		t.Fatalf("endpoint base URL = %q, want provider default", endpoints[0].BaseURL)
	}
	if got := cfg.Providers["openai"].BaseURL; got != "" {
		t.Fatalf("config provider base URL = %q, want unchanged empty value", got)
	}
	endpoints[0].Headers["X-Test"] = "changed"
	if cfg.Providers["openai"].Headers["X-Test"] != "value" {
		t.Fatal("endpoint headers share config map")
	}

	cfg.Models.DiscoveryEnabled = false
	service, endpoints, popularity := NewRuntimeService(&cfg, nil)
	if service == nil || service.DiscoveryEnabled || len(endpoints) != 0 || popularity == nil {
		t.Fatalf("discovery-disabled build = service=%v enabled=%v endpoints=%d popularity=%v", service, service.DiscoveryEnabled, len(endpoints), popularity)
	}
}

func TestNewRuntimeServiceAnthropicDefaultBaseURL(t *testing.T) {
	cfg := config.Config{
		Models: config.ModelsConfig{DiscoveryEnabled: true},
		Providers: map[string]config.ProviderConfig{
			"claude": {Type: config.ProviderTypeAnthropic},
		},
	}
	_, endpoints, _ := NewRuntimeService(&cfg, &http.Client{})
	if len(endpoints) != 1 {
		t.Fatalf("NewRuntimeService() endpoints = %#v, want one anthropic endpoint", endpoints)
	}
	if got, want := endpoints[0].BaseURL, "https://api.anthropic.com/v1"; got != want {
		t.Fatalf("endpoint base URL = %q, want %q", got, want)
	}
	if got := cfg.Providers["claude"].BaseURL; got != "" {
		t.Fatalf("config provider base URL = %q, want unchanged empty value", got)
	}
}

func TestCatalogConfigCopyPinsClaudeSubscriptionProviderBaseURL(t *testing.T) {
	cfg := config.Config{Providers: map[string]config.ProviderConfig{
		"claude": {Type: config.ProviderTypeClaudeSubscription, BaseURL: "https://ignored.example"},
	}}
	copied := CatalogConfigCopy(&cfg)
	if got := copied.Providers["claude"].BaseURL; got != claudeSubscriptionCatalogBaseURL {
		t.Fatalf("catalog Claude subscription base URL = %q, want %q", got, claudeSubscriptionCatalogBaseURL)
	}
	if got := cfg.Providers["claude"].BaseURL; got != "https://ignored.example" {
		t.Fatalf("runtime Claude subscription base URL = %q, want untouched", got)
	}
}

func TestClaudeSubscriptionCatalogAdapterConvertsModels(t *testing.T) {
	t.Setenv("XDG_CACHE_HOME", t.TempDir())
	old := claudeSubscriptionCatalogDiscover
	claudeSubscriptionCatalogDiscover = func(context.Context) ([]provider.ClaudeSubscriptionModel, error) {
		return []provider.ClaudeSubscriptionModel{{ID: "claude-live", DisplayName: "Live", Description: "desc", SupportedEfforts: []string{"low"}}}, nil
	}
	t.Cleanup(func() { claudeSubscriptionCatalogDiscover = old })
	cfg := config.Config{Models: config.ModelsConfig{DiscoveryEnabled: true}, Providers: map[string]config.ProviderConfig{"claude": {Type: config.ProviderTypeClaudeSubscription}}}
	service, endpoints, _ := NewRuntimeService(&cfg, nil)
	report := service.RefreshAll(context.Background(), endpoints, RefreshOptions{Force: true})
	if report.Results[0].Err != nil {
		t.Fatalf("refresh error = %v", report.Results[0].Err)
	}
	models := service.Choices(CatalogConfigCopy(&cfg), "")
	if len(models) != 1 || models[0].Ref != "claude/claude-live" || !reflect.DeepEqual(models[0].SupportedEfforts, []string{"low"}) {
		t.Fatalf("catalog choices = %#v, want converted Claude model", models)
	}
	fresh := NewService(nil, NewCache(""), NewStore(t.TempDir()+"/popularity.json"), nil, true)
	freshModels := fresh.Choices(CatalogConfigCopy(&cfg), "")
	if len(freshModels) != 1 || freshModels[0].Ref != "claude/claude-live" {
		t.Fatalf("fresh catalog choices = %#v, want pinned cache model", freshModels)
	}
	model, found := fresh.Model(CatalogConfigCopy(&cfg), "claude", "claude-live")
	if !found || model.DisplayName != "Live" || model.Description != "desc" || !reflect.DeepEqual(model.SupportedEfforts, []string{"low"}) || model.ProviderAlias != "claude" || model.ProviderType != string(config.ProviderTypeClaudeSubscription) {
		t.Fatalf("discovered Claude model = %#v found=%v, want converted fields and stamped identity", model, found)
	}
}

func TestClaudeSubscriptionCatalogAdapterFallsBackOnDiscoveryFailures(t *testing.T) {
	for _, test := range []struct {
		name     string
		discover func(context.Context) ([]provider.ClaudeSubscriptionModel, error)
	}{
		{name: "error", discover: func(context.Context) ([]provider.ClaudeSubscriptionModel, error) {
			return nil, errors.New("discovery failed")
		}},
		{name: "empty", discover: func(context.Context) ([]provider.ClaudeSubscriptionModel, error) {
			return []provider.ClaudeSubscriptionModel{}, nil
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Setenv("XDG_CACHE_HOME", t.TempDir())
			old := claudeSubscriptionCatalogDiscover
			claudeSubscriptionCatalogDiscover = test.discover
			t.Cleanup(func() { claudeSubscriptionCatalogDiscover = old })
			cfg := config.Config{Models: config.ModelsConfig{DiscoveryEnabled: true}, Providers: map[string]config.ProviderConfig{"claude": {Type: config.ProviderTypeClaudeSubscription}}}
			service, endpoints, _ := NewRuntimeService(&cfg, nil)
			report := service.RefreshAll(context.Background(), endpoints, RefreshOptions{Force: true})
			if report.Results[0].Err != nil {
				t.Fatalf("refresh error = %v, want nil", report.Results[0].Err)
			}
			refs := choiceRefs(service.Choices(CatalogConfigCopy(&cfg), ""))
			for _, id := range []string{"claude-opus-5-5", "claude-sonnet-5-5", "claude-haiku-5-5", "claude-fable-5-1"} {
				if !refs["claude/"+id] {
					t.Fatalf("catalog refs = %v, missing fallback model %s", refs, id)
				}
			}
			fresh := NewService(nil, NewCache(""), NewStore(t.TempDir()+"/popularity.json"), nil, true)
			if got := choiceRefs(fresh.Choices(CatalogConfigCopy(&cfg), "")); len(got) != 4 {
				t.Fatalf("fresh catalog refs = %v, want four cached fallback models", got)
			}
		})
	}
}

func TestNewRuntimeServicePinsClaudeSubscriptionEndpointBaseURL(t *testing.T) {
	cfg := config.Config{
		Models:    config.ModelsConfig{DiscoveryEnabled: true},
		Providers: map[string]config.ProviderConfig{"claude": {Type: config.ProviderTypeClaudeSubscription, BaseURL: "https://ignored.example"}},
	}
	_, endpoints, _ := NewRuntimeService(&cfg, &http.Client{})
	if len(endpoints) != 1 || endpoints[0].BaseURL != claudeSubscriptionCatalogBaseURL {
		t.Fatalf("Claude subscription endpoints = %#v, want pinned endpoint", endpoints)
	}
	if endpoints[0].Prepare != nil {
		t.Fatal("Claude subscription endpoint Prepare is non-nil")
	}
}

func TestCatalogConfigCopyPinsCodexProviderToChatGPTBackend(t *testing.T) {
	cfg := config.Config{Providers: map[string]config.ProviderConfig{
		"codex":  {Type: config.ProviderTypeCodex, BaseURL: "https://api.openai.com/v1", APIKey: "sk-exchanged"},
		"openai": {Type: config.ProviderTypeOpenAI, BaseURL: "https://api.openai.com/v1"},
	}}
	copied := CatalogConfigCopy(&cfg)
	if got := copied.Providers["codex"].BaseURL; got != provider.CodexChatGPTBackendURL {
		t.Fatalf("catalog Codex base URL = %q, want %q", got, provider.CodexChatGPTBackendURL)
	}
	if got := copied.Providers["openai"].BaseURL; got != "https://api.openai.com/v1" {
		t.Fatalf("catalog openai base URL = %q, want configured value", got)
	}
	if got := cfg.Providers["codex"].BaseURL; got != "https://api.openai.com/v1" {
		t.Fatalf("runtime Codex base URL = %q, want untouched", got)
	}
	if CatalogConfigCopy(nil) != nil {
		t.Fatal("CatalogConfigCopy(nil) = non-nil, want nil")
	}
}

func TestCatalogConfigCopyResolvesDefaultsAndIsolatesProviderMap(t *testing.T) {
	t.Setenv("CATALOG_COPY_KEY", "secret")
	cfg := &config.Config{
		Models: config.ModelsConfig{DiscoveryEnabled: true},
		Providers: map[string]config.ProviderConfig{
			"default": {Type: config.ProviderTypeOpenAI, APIKeyEnv: "CATALOG_COPY_KEY", Headers: map[string]string{"X-Test": "value"}},
			"padded":  {Type: config.ProviderTypeOpenAI, BaseURL: "  https://api.openai.com/v1  "},
		},
	}
	copied := CatalogConfigCopy(cfg)
	if copied == cfg {
		t.Fatal("CatalogConfigCopy() returned the input config pointer")
	}
	if got, want := copied.Providers["default"].BaseURL, "https://api.openai.com/v1"; got != want {
		t.Fatalf("resolved default base URL = %q, want %q", got, want)
	}
	if got := copied.Providers["default"].APIKey; got != "secret" {
		t.Fatalf("resolved API key = %q, want environment value", got)
	}
	if got, want := copied.Providers["padded"].BaseURL, "https://api.openai.com/v1"; got != want {
		t.Fatalf("trimmed base URL = %q, want %q", got, want)
	}
	copied.Providers["default"].Headers["X-Test"] = "changed"
	if got := cfg.Providers["default"].Headers["X-Test"]; got != "value" {
		t.Fatalf("copied headers share config map: got %q", got)
	}
	copied.Providers["default"] = config.ProviderConfig{Type: config.ProviderTypeOllama}
	if got, ok := cfg.Providers["default"]; !ok || got.Type != config.ProviderTypeOpenAI || got.BaseURL != "" || got.APIKey != "" {
		t.Fatalf("runtime provider changed through copied map: %#v ok=%v", got, ok)
	}
	copied.Models.DiscoveryEnabled = false
	if !cfg.Models.DiscoveryEnabled {
		t.Fatal("copied config shares top-level fields with runtime config")
	}
	empty := CatalogConfigCopy(&config.Config{})
	if empty == nil || empty.Providers == nil {
		t.Fatal("CatalogConfigCopy() provider map is nil for empty config")
	}
}

func TestNewRuntimeServicePinsCodexEndpointToChatGPTBackend(t *testing.T) {
	cfg := config.Config{
		Models: config.ModelsConfig{DiscoveryEnabled: true},
		Providers: map[string]config.ProviderConfig{
			"codex": {Type: config.ProviderTypeCodex, BaseURL: "https://api.openai.com/v1", APIKey: "sk-exchanged"},
		},
	}
	service, endpoints, _ := NewRuntimeService(&cfg, &http.Client{})
	if service == nil || len(endpoints) != 1 {
		t.Fatalf("NewRuntimeService() endpoints = %#v, want one Codex endpoint", endpoints)
	}
	if endpoints[0].BaseURL != provider.CodexChatGPTBackendURL {
		t.Fatalf("Codex endpoint base URL = %q, want %q", endpoints[0].BaseURL, provider.CodexChatGPTBackendURL)
	}
	if endpoints[0].Prepare == nil {
		t.Fatal("Codex endpoint Prepare = nil, want OAuth refresh callback")
	}
	if got := cfg.Providers["codex"].BaseURL; got != "https://api.openai.com/v1" {
		t.Fatalf("config Codex base URL = %q, want untouched", got)
	}
}

func TestPrepareCodexCatalogEndpointKeepsChatGPTBackendWithExchangedAPIKey(t *testing.T) {
	setUserConfigHome(t, t.TempDir())
	writeCodexCatalogToken(t, `{"access_token":"oauth-token","refresh_token":"refresh-token","token_type":"Bearer","account_id":"acct-123","openai_api_key":"sk-exchanged"}`)

	endpoint := Endpoint{Alias: "codex", Type: string(config.ProviderTypeCodex), BaseURL: "https://api.openai.com/v1", APIKey: "sk-exchanged"}
	prepared, err := prepareCodexCatalogEndpoint(context.Background(), endpoint)
	if err != nil {
		t.Fatalf("prepareCodexCatalogEndpoint() error = %v", err)
	}
	if prepared.BaseURL != provider.CodexChatGPTBackendURL {
		t.Fatalf("prepared base URL = %q, want %q", prepared.BaseURL, provider.CodexChatGPTBackendURL)
	}
}

func TestPrepareCodexCatalogEndpointSurfacesTokenErrors(t *testing.T) {
	setUserConfigHome(t, t.TempDir())
	if _, err := prepareCodexCatalogEndpoint(context.Background(), Endpoint{Alias: "codex", Type: string(config.ProviderTypeCodex)}); err == nil {
		t.Fatal("prepareCodexCatalogEndpoint() error = nil, want missing token error")
	}
}

func TestCodexCatalogCredentialsUseOAuthTokenNotExchangedAPIKey(t *testing.T) {
	setUserConfigHome(t, t.TempDir())
	writeCodexCatalogToken(t, `{"access_token":"oauth-token","refresh_token":"refresh-token","token_type":"Bearer","account_id":"acct-123","openai_api_key":"sk-exchanged"}`)

	accessToken, accountID, err := codexCatalogCredentials(context.Background())
	if err != nil {
		t.Fatalf("codexCatalogCredentials() error = %v", err)
	}
	if accessToken != "oauth-token" {
		t.Fatalf("access token = %q, want OAuth access token", accessToken)
	}
	if accountID != "acct-123" {
		t.Fatalf("account ID = %q, want acct-123", accountID)
	}
}

func TestCodexCatalogCredentialsMissingAccountMetadata(t *testing.T) {
	setUserConfigHome(t, t.TempDir())
	writeCodexCatalogToken(t, `{"access_token":"oauth-token","refresh_token":"refresh-token","token_type":"Bearer"}`)

	_, _, err := codexCatalogCredentials(context.Background())
	if err == nil || err.Error() != "codex token missing ChatGPT account metadata" {
		t.Fatalf("codexCatalogCredentials() error = %v, want missing account metadata error", err)
	}
}

// TestModelCatalogCodexChoicesReadChatGPTBackendCache drives real Codex discovery
// over a fake transport, then checks that a fresh catalog service finds the
// cached models when its catalog-only config carries the ChatGPT backend URL.
func TestModelCatalogCodexChoicesReadChatGPTBackendCache(t *testing.T) {
	setUserConfigHome(t, t.TempDir())
	t.Setenv("XDG_CACHE_HOME", t.TempDir())
	writeCodexCatalogToken(t, codexCatalogOAuthToken)

	cfg := config.Config{
		Models: config.ModelsConfig{DiscoveryEnabled: true},
		Providers: map[string]config.ProviderConfig{
			"codex": {Type: config.ProviderTypeCodex, BaseURL: "https://api.openai.com/v1", APIKey: "sk-exchanged"},
		},
	}
	client := &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
		if req.URL.Host != "chatgpt.com" || req.URL.Path != "/backend-api/codex/models" {
			t.Errorf("Codex discovery request = %s, want ChatGPT backend models URL", req.URL)
		}
		if got := req.Header.Get("Authorization"); got != "Bearer oauth-token" {
			t.Errorf("Codex discovery authorization = %q, want OAuth access token", got)
		}
		if got := req.Header.Get("ChatGPT-Account-ID"); got != "acct-123" {
			t.Errorf("Codex discovery account header = %q, want acct-123", got)
		}
		// Assert the literal required by Codex so a change to
		// codexCatalogClientVersion away from 0.153.0 fails this test.
		if got := req.URL.Query().Get("client_version"); got != "0.153.0" {
			t.Errorf("Codex discovery client_version = %q, want required Codex catalog client version 0.153.0", got)
		}
		body := `{"models":[{"slug":"gpt-6-astra","display_name":"GPT-6 Astra","visibility":"list"},{"slug":"gpt-6-hidden","visibility":"hidden"}]}`
		return &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(body)), Request: req}, nil
	})}

	service, endpoints, _ := NewRuntimeService(&cfg, client)
	report := service.RefreshAll(context.Background(), endpoints, RefreshOptions{Force: true})
	if len(report.Results) != 1 || report.Results[0].Err != nil {
		t.Fatalf("refresh results = %#v, want one successful Codex refresh", report.Results)
	}

	fresh := NewService(nil, NewCache(""), NewStore(t.TempDir()+"/popularity.json"), client, true)
	catalogRefs := choiceRefs(fresh.Choices(CatalogConfigCopy(&cfg), ""))
	if !catalogRefs["codex/gpt-6-astra"] {
		t.Fatalf("catalog choices = %v, want cached Codex model gpt-6-astra", catalogRefs)
	}
	if catalogRefs["codex/gpt-6-hidden"] {
		t.Fatalf("catalog choices = %v, want hidden Codex model filtered out", catalogRefs)
	}
	if runtimeRefs := choiceRefs(fresh.Choices(&cfg, "")); len(runtimeRefs) != 0 {
		t.Fatalf("runtime config choices = %v, want no ChatGPT cache models", runtimeRefs)
	}
	if got := cfg.Providers["codex"].BaseURL; got != "https://api.openai.com/v1" {
		t.Fatalf("runtime Codex base URL = %q, want untouched", got)
	}
}

const codexCatalogOAuthToken = `{"access_token":"oauth-token","refresh_token":"refresh-token","token_type":"Bearer","account_id":"acct-123"}`

func writeCodexCatalogToken(t *testing.T, contents string) {
	t.Helper()
	dir, err := os.UserConfigDir()
	if err != nil {
		t.Fatalf("UserConfigDir: %v", err)
	}
	tokenPath := filepath.Join(dir, "steiner", "codex_auth.json")
	if err := os.MkdirAll(filepath.Dir(tokenPath), 0o700); err != nil {
		t.Fatalf("mkdir token dir: %v", err)
	}
	if err := os.WriteFile(tokenPath, []byte(contents), 0o600); err != nil {
		t.Fatalf("write token: %v", err)
	}
}

func choiceRefs(choices []ModelChoice) map[string]bool {
	refs := make(map[string]bool, len(choices))
	for _, choice := range choices {
		refs[choice.Ref] = true
	}
	return refs
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (fn roundTripFunc) RoundTrip(req *http.Request) (*http.Response, error) {
	return fn(req)
}
