package main

import (
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/luispabon/steiner/internal/config"
	"github.com/luispabon/steiner/internal/provider"
)

// TestCodexProviderBindsAccountHeaderCaseInsensitively pins that a ChatGPT
// sign-in replaces every case variant of the account header, so a configured
// "chatgpt-account-id" cannot be sent next to the injected header under map
// iteration order, and that an API-key sign-in leaves configured headers alone.
func TestCodexProviderBindsAccountHeaderCaseInsensitively(t *testing.T) {
	const (
		chatGPTToken = `{"access_token":"codex-token","refresh_token":"refresh-token","token_type":"Bearer","account_id":"acct-123"}`
		apiKeyToken  = `{"access_token":"codex-token","refresh_token":"refresh-token","token_type":"Bearer","openai_api_key":"sk-codex","account_id":"acct-123"}`
	)

	tests := []struct {
		name       string
		token      string
		headers    map[string]string
		wantHeader string
		wantCount  int
	}{
		{
			name:       "ChatGPT sign-in replaces mixed-case variants",
			token:      chatGPTToken,
			headers:    map[string]string{"chatgpt-account-id": "acct-user-one", "CHATGPT-ACCOUNT-ID": "acct-user-two", "X-Other": "kept"},
			wantHeader: "acct-123",
			wantCount:  1,
		},
		{
			name:       "ChatGPT sign-in replaces a lower-case header",
			token:      chatGPTToken,
			headers:    map[string]string{"chatgpt-account-id": "acct-user-one"},
			wantHeader: "acct-123",
			wantCount:  1,
		},
		{
			name:       "API-key sign-in keeps the configured header",
			token:      apiKeyToken,
			headers:    map[string]string{"chatgpt-account-id": "acct-user-one"},
			wantHeader: "acct-user-one",
			wantCount:  1,
		},
		{
			name:  "API-key sign-in sends no account header",
			token: apiKeyToken,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			configHome := t.TempDir()
			t.Setenv("XDG_CONFIG_HOME", configHome)
			tokenPath := filepath.Join(configHome, "steiner", "codex_auth.json")
			if err := os.MkdirAll(filepath.Dir(tokenPath), 0o700); err != nil {
				t.Fatalf("mkdir token dir: %v", err)
			}
			if err := os.WriteFile(tokenPath, []byte(tt.token), 0o600); err != nil {
				t.Fatalf("write token: %v", err)
			}

			oldHTTP := newCodexResponses
			t.Cleanup(func() { newCodexResponses = oldHTTP })
			var httpCfg provider.ClientConfig
			newCodexResponses = func(cfg provider.ClientConfig) (provider.Provider, error) {
				httpCfg = cfg
				return &fakeProvider{}, nil
			}

			factory := buildRuntimeProviderFactory(&http.Client{}, nil, nil, nil)
			rm := provider.ResolvedModel{
				Alias: "codex",
				ProviderConfig: config.ProviderConfig{
					Type:    config.ProviderTypeCodex,
					BaseURL: "https://api.openai.com/v1",
					Headers: tt.headers,
				},
				BackendModelID:        "codex-default",
				EffectiveProviderType: config.ProviderTypeCodex,
			}
			if _, err := factory(rm, "test-session"); err != nil {
				t.Fatalf("factory() error = %v", err)
			}

			got := httpCfg
			count, value := 0, ""
			for key, headerValue := range got.Headers {
				if strings.EqualFold(key, "ChatGPT-Account-ID") {
					count++
					value = headerValue
				}
			}
			if count != tt.wantCount {
				t.Errorf("account header variants = %d (%v), want %d", count, got.Headers, tt.wantCount)
			}
			if value != tt.wantHeader {
				t.Errorf("account header = %q, want %q", value, tt.wantHeader)
			}
			if _, ok := tt.headers["X-Other"]; ok && got.Headers["X-Other"] != "kept" {
				t.Errorf("X-Other = %q, want the configured header preserved", got.Headers["X-Other"])
			}
		})
	}
}
