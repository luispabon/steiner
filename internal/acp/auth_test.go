package acp

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	sdk "github.com/caelis-labs/acp-go-sdk"

	"github.com/luispabon/steiner/internal/config"
	"github.com/luispabon/steiner/internal/oauth"
	"github.com/luispabon/steiner/internal/provider"
)

func selectedModelAuthConfig(providerAlias string, providerType config.ProviderType) config.Config {
	return config.Config{
		Providers: map[string]config.ProviderConfig{providerAlias: {Type: providerType}},
		Models: config.ModelsConfig{
			Definitions: map[string]config.ModelConfig{
				"selected": {Provider: providerAlias, ID: "test-model"},
			},
			Effective: config.EffectiveModelAssignments{DefaultModel: "selected"},
		},
	}
}

func TestAuthMethods(t *testing.T) {
	t.Run("advertises codex chatgpt when login configured", func(t *testing.T) {
		methods := newAuthenticator(func(context.Context) error { return nil }).authMethods()
		if len(methods) != 1 {
			t.Fatalf("authMethods() = %+v, want 1 method", methods)
		}
		method := methods[0]
		if method.Terminal != nil || method.Agent == nil {
			t.Fatalf("authMethods()[0] = %+v, want agent method", method)
		}
		agent := method.Agent
		if agent.Id != codexAuthMethodID {
			t.Errorf("method id = %q, want %q", agent.Id, codexAuthMethodID)
		}
		if agent.Name != "Sign in with ChatGPT (Codex)" {
			t.Errorf("method name = %q, want Sign in with ChatGPT (Codex)", agent.Name)
		}
		const wantDescription = "Opens a browser to sign in to ChatGPT for the Codex provider"
		if agent.Description == nil || *agent.Description != wantDescription {
			t.Errorf("method description = %v, want %q", agent.Description, wantDescription)
		}
		if err := method.Validate(); err != nil {
			t.Errorf("method Validate() error = %v", err)
		}
	})

	t.Run("omits methods when login unconfigured", func(t *testing.T) {
		methods := newAuthenticator(nil).authMethods()
		if len(methods) != 0 {
			t.Fatalf("authMethods() = %+v, want none advertised", methods)
		}
	})
}

func TestAuthenticateCodexSignInSuccess(t *testing.T) {
	type authTestKey struct{}
	ctx := context.WithValue(context.Background(), authTestKey{}, "marker")
	var gotCtx context.Context
	calls := 0
	login := func(callCtx context.Context) error {
		calls++
		gotCtx = callCtx
		return nil
	}

	err := newAuthenticator(login).authenticate(ctx, codexAuthMethodID)
	if err != nil {
		t.Fatalf("authenticate() error = %v, want nil", err)
	}
	if calls != 1 {
		t.Errorf("login calls = %d, want 1", calls)
	}
	if gotCtx != ctx {
		t.Errorf("login context = %v, want the authenticate request context", gotCtx)
	}
}

func TestAuthenticateUnknownMethod(t *testing.T) {
	for _, methodID := range []sdk.AuthMethodId{"unknown-method", ""} {
		t.Run(fmt.Sprintf("method %q", methodID), func(t *testing.T) {
			calls := 0
			err := newAuthenticator(func(context.Context) error {
				calls++
				return nil
			}).authenticate(context.Background(), methodID)
			reqErr := requireBootstrapRPCError(t, err, -32602)
			if msg := bootstrapRPCErrorMessage(t, reqErr); !strings.Contains(msg, "unknown authentication method") {
				t.Errorf("error data = %q, want unknown authentication method", msg)
			}
			if calls != 0 {
				t.Errorf("login calls = %d, want 0", calls)
			}
		})
	}
}

func TestAuthenticateUnconfiguredLogin(t *testing.T) {
	err := newAuthenticator(nil).authenticate(context.Background(), codexAuthMethodID)
	reqErr := requireBootstrapRPCError(t, err, -32602)
	if msg := bootstrapRPCErrorMessage(t, reqErr); !strings.Contains(msg, "codex sign-in is not configured") {
		t.Errorf("error data = %q, want codex sign-in is not configured", msg)
	}
}

func TestAuthenticateLoginFailure(t *testing.T) {
	tests := []struct {
		name    string
		message string
		secrets []string
	}{
		{
			name:    "bearer token",
			message: "browser flow failed: Bearer supersecret-bearer-token",
			secrets: []string{"supersecret-bearer-token"},
		},
		{
			name:    "bare jwt",
			message: "browser flow failed for eyJhbGciOiJIUzI1NiIsInR5cCI6IkpXVCJ9.eyJzdWIiOiIxMjM0NTY3ODkwIiwibmFtZSI6IkpvaG4gRG9lIn0.SflKxwRJSMeKKF2QT4fwpMeJf36POk6yJV_adQssw5c",
			secrets: []string{
				"eyJhbGciOiJIUzI1NiIsInR5cCI6IkpXVCJ9",
				"SflKxwRJSMeKKF2QT4fwpMeJf36POk6yJV_adQssw5c",
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := newAuthenticator(func(context.Context) error {
				return errors.New(tt.message)
			}).authenticate(context.Background(), codexAuthMethodID)
			reqErr := requireBootstrapRPCError(t, err, -32603)
			msg := bootstrapRPCErrorMessage(t, reqErr)
			for _, want := range []string{"codex sign-in", "browser flow failed", "[redacted]"} {
				if !strings.Contains(msg, want) {
					t.Errorf("error data = %q, want %q", msg, want)
				}
			}
			for _, secret := range tt.secrets {
				if strings.Contains(msg, secret) {
					t.Errorf("error data = %q, must not leak %q", msg, secret)
				}
			}
		})
	}
}

func TestAuthenticateLoginCancellationPassesThrough(t *testing.T) {
	tests := []struct {
		name  string
		cause error
		ctx   func(*testing.T) context.Context
	}{
		{
			name:  "request canceled",
			cause: context.Canceled,
			ctx: func(*testing.T) context.Context {
				ctx, cancel := context.WithCancel(context.Background())
				cancel()
				return ctx
			},
		},
		{
			name:  "request deadline exceeded",
			cause: context.DeadlineExceeded,
			ctx: func(t *testing.T) context.Context {
				ctx, cancel := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
				t.Cleanup(cancel)
				return ctx
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := newAuthenticator(func(context.Context) error {
				return fmt.Errorf("run auth flow: %w", tt.cause)
			}).authenticate(tt.ctx(t), codexAuthMethodID)
			if !errors.Is(err, tt.cause) {
				t.Fatalf("authenticate() error = %v, want %v", err, tt.cause)
			}
			var reqErr *sdk.RequestError
			if errors.As(err, &reqErr) {
				t.Errorf("authenticate() error = %v, want raw cancellation", reqErr)
			}
		})
	}
}

func TestAuthenticateLoginTimeoutIsInternalError(t *testing.T) {
	for _, cause := range []error{context.Canceled, context.DeadlineExceeded} {
		t.Run(cause.Error(), func(t *testing.T) {
			err := newAuthenticator(func(context.Context) error {
				return fmt.Errorf("run auth flow: Bearer supersecret-bearer-token: %w", cause)
			}).authenticate(context.Background(), codexAuthMethodID)
			reqErr := requireBootstrapRPCError(t, err, -32603)
			msg := bootstrapRPCErrorMessage(t, reqErr)
			for _, want := range []string{"codex sign-in", "run auth flow", cause.Error(), "[redacted]"} {
				if !strings.Contains(msg, want) {
					t.Errorf("error data = %q, want %q", msg, want)
				}
			}
			if strings.Contains(msg, "supersecret-bearer-token") {
				t.Errorf("error data = %q, must not leak the bearer token", msg)
			}
		})
	}
}

func TestCodexAuthRequired(t *testing.T) {
	codexCfg := selectedModelAuthConfig("codex", config.ProviderTypeCodex)
	openAICfg := selectedModelAuthConfig("openai", config.ProviderTypeOpenAI)
	directRefCfg := config.Config{
		Providers: map[string]config.ProviderConfig{"codex": {Type: config.ProviderTypeCodex}},
		Models: config.ModelsConfig{
			Effective: config.EffectiveModelAssignments{DefaultModel: "codex/gpt-5-codex"},
		},
	}
	bothModels := map[string]config.ModelConfig{
		"codex-model":  {Provider: "codex", ID: "gpt-5-codex"},
		"openai-model": {Provider: "openai", ID: "gpt-5"},
	}
	bothProviders := map[string]config.ProviderConfig{
		"codex":  {Type: config.ProviderTypeCodex},
		"openai": {Type: config.ProviderTypeOpenAI},
	}
	activeCodexCfg := config.Config{
		Providers: bothProviders,
		Models: config.ModelsConfig{
			Definitions: bothModels,
			Effective:   config.EffectiveModelAssignments{DefaultModel: "openai-model", ActiveOrchestratorModel: "codex-model"},
		},
	}
	activeOpenAICfg := config.Config{
		Providers: bothProviders,
		Models: config.ModelsConfig{
			Definitions: bothModels,
			Effective:   config.EffectiveModelAssignments{DefaultModel: "codex-model", ActiveOrchestratorModel: "openai-model"},
		},
	}

	tests := []struct {
		name             string
		cfg              config.Config
		identity         provider.CodexIdentity
		loadErr          error
		wantCode         int
		wantMessage      string
		wantDataContains []string
		wantDataAbsent   []string
		wantLoaderCalls  int
	}{
		{
			name:             "codex signed out",
			cfg:              codexCfg,
			wantCode:         -32000,
			wantMessage:      "Authentication required",
			wantDataContains: []string{"authentication required"},
			wantLoaderCalls:  1,
		},
		{
			name:            "codex signed in",
			cfg:             codexCfg,
			identity:        provider.CodexIdentity{AccountID: "acct-1", SignedIn: true},
			wantLoaderCalls: 1,
		},
		{
			name:            "codex direct provider model reference signed out",
			cfg:             directRefCfg,
			wantCode:        -32000,
			wantMessage:     "Authentication required",
			wantLoaderCalls: 1,
		},
		{
			name:            "active orchestrator override selects codex",
			cfg:             activeCodexCfg,
			wantCode:        -32000,
			wantMessage:     "Authentication required",
			wantLoaderCalls: 1,
		},
		{
			name:            "active orchestrator override selects non-codex",
			cfg:             activeOpenAICfg,
			wantLoaderCalls: 0,
		},
		{
			name:            "non-codex provider",
			cfg:             openAICfg,
			wantLoaderCalls: 0,
		},
		{
			name:            "no selected model",
			cfg:             config.Config{},
			wantLoaderCalls: 0,
		},
		{
			name:             "identity loader failure",
			cfg:              codexCfg,
			loadErr:          errors.New("read sign-in: Bearer supersecret-bearer-token"),
			wantCode:         -32603,
			wantDataContains: []string{"load codex sign-in", "read sign-in", "[redacted]"},
			wantDataAbsent:   []string{"supersecret-bearer-token"},
			wantLoaderCalls:  1,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			calls := 0
			err := codexAuthRequired(tt.cfg, func() (provider.CodexIdentity, error) {
				calls++
				return tt.identity, tt.loadErr
			})
			if calls != tt.wantLoaderCalls {
				t.Errorf("loader calls = %d, want %d", calls, tt.wantLoaderCalls)
			}
			if tt.wantCode == 0 {
				if err != nil {
					t.Fatalf("codexAuthRequired() error = %v, want nil", err)
				}
				return
			}
			reqErr := requireBootstrapRPCError(t, err, tt.wantCode)
			if tt.wantMessage != "" && reqErr.Message != tt.wantMessage {
				t.Errorf("error message = %q, want %q", reqErr.Message, tt.wantMessage)
			}
			msg := bootstrapRPCErrorMessage(t, reqErr)
			for _, want := range tt.wantDataContains {
				if !strings.Contains(msg, want) {
					t.Errorf("error data = %q, want %q", msg, want)
				}
			}
			for _, absent := range tt.wantDataAbsent {
				if strings.Contains(msg, absent) {
					t.Errorf("error data = %q, must not contain %q", msg, absent)
				}
			}
		})
	}
}

func TestRequireAuthUsesStoredCodexSignIn(t *testing.T) {
	cfg := selectedModelAuthConfig("codex", config.ProviderTypeCodex)
	isolateConfigDir := func(t *testing.T) {
		t.Helper()
		home := isolateHome(t)
		t.Setenv("XDG_CONFIG_HOME", home)
		t.Setenv("APPDATA", home)
	}

	t.Run("signed out", func(t *testing.T) {
		isolateConfigDir(t)
		err := requireAuth(cfg)
		reqErr := requireBootstrapRPCError(t, err, -32000)
		if reqErr.Message != "Authentication required" {
			t.Errorf("error message = %q, want Authentication required", reqErr.Message)
		}
		if msg := bootstrapRPCErrorMessage(t, reqErr); msg != "authentication required" {
			t.Errorf("error data = %q, want authentication required", msg)
		}
	})

	t.Run("signed in", func(t *testing.T) {
		isolateConfigDir(t)
		path, err := oauth.DefaultTokenPath()
		if err != nil {
			t.Fatalf("DefaultTokenPath() error = %v", err)
		}
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatalf("MkdirAll() error = %v", err)
		}
		body := `{"access_token":"access-1","token_type":"Bearer","expiry":"2099-01-01T00:00:00Z","account_id":"acct-1"}`
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatalf("WriteFile() error = %v", err)
		}
		if err := requireAuth(cfg); err != nil {
			t.Fatalf("requireAuth() error = %v, want nil", err)
		}
	})
}
