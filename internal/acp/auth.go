package acp

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync/atomic"

	sdk "github.com/caelis-labs/acp-go-sdk"

	"github.com/luispabon/steiner/internal/config"
	"github.com/luispabon/steiner/internal/interactive"
	"github.com/luispabon/steiner/internal/oauth"
	"github.com/luispabon/steiner/internal/provider"
)

// codexAuthMethodID identifies the Codex ChatGPT browser sign-in method
// advertised at initialize and accepted by authenticate.
const codexAuthMethodID sdk.AuthMethodId = "codex-chatgpt"

// authenticator serves the ACP authenticate request and the initialize auth
// method list. codexLogin runs the Codex browser sign-in flow; nil advertises
// no auth methods and rejects authenticate for the Codex method.
type authenticator struct {
	codexLogin func(ctx context.Context) error
	inProgress atomic.Bool
}

// newAuthenticator builds an authenticator around the server's Codex login
// runner. The runner is supplied by the composition root; one authenticator is
// shared per Server so concurrent authenticate calls see the same flow.
func newAuthenticator(codexLogin func(ctx context.Context) error) *authenticator {
	return &authenticator{codexLogin: codexLogin}
}

// authMethods returns the initialize auth method list. The Codex ChatGPT
// method is advertised only when a login runner is configured.
func (a *authenticator) authMethods() []sdk.AuthMethod {
	if a.codexLogin == nil {
		return []sdk.AuthMethod{}
	}
	return []sdk.AuthMethod{{
		Agent: &sdk.AuthMethodAgent{
			Id:          codexAuthMethodID,
			Name:        "Sign in with ChatGPT (Codex)",
			Description: sdk.Ptr("Opens a browser to sign in to ChatGPT for the Codex provider"),
		},
	}}
}

// authenticate runs the named authentication method. An unknown method or one
// without a configured runner is invalid params (-32602), and a second sign-in
// while one is running is an internal error (-32603). A runner cancellation
// error passes through only when the request context is cancelled; every other
// runner failure, including the browser-flow timeout, is an internal error
// (-32603) with credential shapes redacted.
func (a *authenticator) authenticate(ctx context.Context, methodID sdk.AuthMethodId) error {
	if methodID != codexAuthMethodID {
		return invalidParamsError(fmt.Sprintf("unknown authentication method %q", methodID))
	}
	if a.codexLogin == nil {
		return invalidParamsError("codex sign-in is not configured")
	}
	if !a.inProgress.CompareAndSwap(false, true) {
		return dependencyError("codex sign-in already in progress")
	}
	defer a.inProgress.Store(false)
	if err := a.codexLogin(ctx); err != nil {
		if ctx.Err() != nil && (errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded)) {
			return err
		}
		return dependencyError(fmt.Sprintf("codex sign-in: %s", redactCredentials(err.Error())))
	}
	return nil
}

// requireAuth reports whether session/new must reject with -32000
// Authentication required because the pre-config orchestrator provider is
// Codex and the stored sign-in is absent.
func requireAuth(cfg config.Config) error {
	return codexAuthRequired(cfg, provider.LoadCodexIdentity)
}

// codexAuthRequired is requireAuth with an injected identity loader.
func codexAuthRequired(cfg config.Config, load func() (provider.CodexIdentity, error)) error {
	providerCfg, ok := orchestratorProviderConfig(cfg)
	if !ok || providerCfg.Type != config.ProviderTypeCodex {
		return nil
	}
	identity, err := load()
	if err != nil {
		return bootstrapRPCError(fmt.Errorf("load codex sign-in: %w", err))
	}
	if identity.SignedIn {
		return nil
	}
	return bootstrapRPCError(oauth.ErrNoToken)
}

// orchestratorProviderConfig returns the configured provider of the pre-config
// orchestrator model, falling back to the effective profile default.
func orchestratorProviderConfig(cfg config.Config) (config.ProviderConfig, bool) {
	model := interactive.SelectedModelConfig(cfg)
	if strings.TrimSpace(model.Provider) == "" {
		return config.ProviderConfig{}, false
	}
	providerCfg, ok := cfg.Providers[model.Provider]
	return providerCfg, ok
}
