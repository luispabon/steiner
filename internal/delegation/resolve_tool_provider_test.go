package delegation

import (
	"errors"
	"strings"
	"testing"

	"github.com/luispabon/steiner/internal/provider"
)

func TestResolveToolProvider(t *testing.T) {
	boom := errors.New("boom")
	model := compactionFallbackTestModel("adv", "advisor-model")
	const sessionID = "parent-session"
	tests := []struct {
		name      string
		factory   func(provider.ResolvedModel, string) (provider.Provider, error)
		wantErr   string
		wantIdent error
		wantBuilt bool
	}{
		{
			name: "factory error is returned",
			factory: func(provider.ResolvedModel, string) (provider.Provider, error) {
				return nil, boom
			},
			wantIdent: boom,
		},
		{
			name: "nil provider without error is rejected",
			factory: func(provider.ResolvedModel, string) (provider.Provider, error) {
				return nil, nil
			},
			wantErr: "builder returned nil provider",
		},
		{
			name: "success passes model and session id",
			factory: func(got provider.ResolvedModel, gotSessionID string) (provider.Provider, error) {
				if got.ProviderAlias != model.ProviderAlias || got.BackendModelID != model.BackendModelID {
					t.Errorf("factory model = %+v, want %+v", got, model)
				}
				if gotSessionID != sessionID {
					t.Errorf("factory session id = %q, want %q", gotSessionID, sessionID)
				}
				return &compactionFallbackTestProvider{build: 1}, nil
			},
			wantBuilt: true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			prov, err := resolveToolProvider(nil, provider.ResolvedModel{}, model, tt.factory, sessionID)
			if tt.wantIdent != nil {
				//nolint:errorlint // exact identity proves the factory error is returned unchanged
				if err != tt.wantIdent {
					t.Fatalf("resolveToolProvider error = %v, want the factory error unchanged", err)
				}
				return
			}
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("resolveToolProvider error = %v, want containing %q", err, tt.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("resolveToolProvider: %v", err)
			}
			if tt.wantBuilt && prov == nil {
				t.Fatal("resolveToolProvider provider = nil, want built provider")
			}
		})
	}
}

// TestAdvisorRuntimeWrapsBuildError checks the advisor call site keeps the
// eager-build wrapping and the %w chain for both factory errors and a nil
// provider.
func TestAdvisorRuntimeWrapsBuildError(t *testing.T) {
	boom := errors.New("boom")
	tests := []struct {
		name    string
		factory func(provider.ResolvedModel, string) (provider.Provider, error)
		wantErr string
		wantIs  error
	}{
		{
			name: "factory error",
			factory: func(provider.ResolvedModel, string) (provider.Provider, error) {
				return nil, boom
			},
			wantIs: boom,
		},
		{
			name: "nil provider without error",
			factory: func(provider.ResolvedModel, string) (provider.Provider, error) {
				return nil, nil
			},
			wantErr: "builder returned nil provider",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := advisorTestConfig()
			_, err := newAdvisorRuntime(DelegateDeps{
				Config:          cfg,
				ResolveModel:    resolveModelFunc(cfg),
				ProviderFactory: tt.factory,
			})
			if err == nil {
				t.Fatal("newAdvisorRuntime error = nil, want error")
			}
			wantPrefix := `build advisor provider for "advisor"`
			if !strings.Contains(err.Error(), wantPrefix) {
				t.Errorf("newAdvisorRuntime error = %q, want containing %q", err, wantPrefix)
			}
			if tt.wantErr != "" && !strings.Contains(err.Error(), tt.wantErr) {
				t.Errorf("newAdvisorRuntime error = %q, want containing %q", err, tt.wantErr)
			}
			if tt.wantIs != nil && !errors.Is(err, tt.wantIs) {
				t.Errorf("newAdvisorRuntime error = %v, want wrapping %v", err, tt.wantIs)
			}
		})
	}
}
