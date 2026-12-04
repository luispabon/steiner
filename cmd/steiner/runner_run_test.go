package main

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/luispabon/steiner/internal/config"
	"github.com/luispabon/steiner/internal/prompt"
	"github.com/luispabon/steiner/internal/provider"
)

func setupCodexAuthFixture(t *testing.T) {
	t.Helper()
	configHome := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", configHome)
	tokenPath := filepath.Join(configHome, "steiner", "codex_auth.json")
	if err := os.MkdirAll(filepath.Dir(tokenPath), 0o700); err != nil {
		t.Fatalf("mkdir token dir: %v", err)
	}
	if err := os.WriteFile(tokenPath, []byte(`{"access_token":"codex-token","refresh_token":"refresh-token","token_type":"Bearer","account_id":"acct-123"}`), 0o600); err != nil {
		t.Fatalf("write token: %v", err)
	}
}

func codexResolvedModel(alias string) provider.ResolvedModel {
	return provider.ResolvedModel{
		Alias:                 alias,
		ProviderConfig:        config.ProviderConfig{Type: config.ProviderTypeCodex},
		BackendModelID:        "codex-default",
		EffectiveProviderType: config.ProviderTypeCodex,
	}
}

func newCodexRunner(t *testing.T) cliRunner {
	t.Helper()
	return cliRunner{
		runtime: cliRuntime{
			providerFactory: buildRuntimeProviderFactory(nil, nil, nil, nil),
		},
	}
}

func TestRuntimeProviderBuildsFreshCodexProviderPerCall(t *testing.T) {
	setupCodexAuthFixture(t)
	oldHTTP := newCodexResponses
	t.Cleanup(func() { newCodexResponses = oldHTTP })
	httpCallCount := 0
	newCodexResponses = func(cfg provider.ClientConfig) (provider.Provider, error) {
		httpCallCount++
		return &fakeProvider{}, nil
	}

	r := newCodexRunner(t)
	rm := codexResolvedModel("codex")

	for i := 0; i < 3; i++ {
		if _, err := r.runtimeProvider(rm); err != nil {
			t.Fatalf("runtimeProvider() error = %v", err)
		}
	}
	if httpCallCount != 3 {
		t.Fatalf("HTTP constructor calls = %d, want 3 (a fresh provider per call)", httpCallCount)
	}
}

func TestPromptAssemblyIncludesSessionDate(t *testing.T) {
	fixture, _ := time.Parse("2006-01-02", "2024-01-15")
	sessionDate := prompt.NewSessionDate(fixture)

	r := cliRunner{
		runtime: cliRuntime{
			homeDir:        "/home/user",
			projectRoot:    "/home/user/project",
			skillBundledFS: nil,
			cfg: config.Config{
				ProjectContext: config.ProjectContextConfig{MaxBytes: 1000},
				SubAgent:       config.SubAgentConfig{Enabled: false},
				Advisor:        config.AdvisorConfig{Enabled: false},
				LSP:            config.LSPConfig{Enabled: false},
			},
		},
		sessionDateFn: func() prompt.SessionDate { return sessionDate },
	}

	assembly := r.promptAssembly(nil, nil, prompt.ModelTokenBudget{}, config.ModelPrompts{})
	if assembly.SessionDate != sessionDate {
		t.Fatalf("SessionDate = %v, want %v", assembly.SessionDate, sessionDate)
	}
}
