package delegation

import (
	"context"
	"sync/atomic"
	"testing"

	"github.com/luispabon/steiner/internal/provider"
)

// signInMismatchProvider returns a Codex WebSocket provider whose build-time
// identity no longer matches the stored sign-in, so its first call fails before
// any dial.
func signInMismatchProvider(t *testing.T) provider.Provider {
	t.Helper()
	signIn := provider.CodexSignInIdentity{AccountID: "acct-123"}
	p, err := provider.NewCodexResponsesWS(provider.ClientConfig{
		BaseURL:     "http://127.0.0.1:1",
		APIKey:      "static-bearer",
		Model:       "test-model",
		Headers:     map[string]string{"ChatGPT-Account-ID": "acct-123"},
		CodexSignIn: &signIn,
		DialBearerResolver: func(context.Context) (provider.CodexAuth, error) {
			return provider.CodexAuth{AccessToken: "token-other-account", AccountID: "acct-999"}, nil
		},
	})
	if err != nil {
		t.Fatalf("NewCodexResponsesWS: %v", err)
	}
	return p
}

// TestCompactionFallbackTargetRebuildsAfterSignInChange proves a memoized
// compaction target reports a sign-in mismatch on the failed call, then rebuilds
// through the factory and succeeds on the next call without rebuilding again.
func TestCompactionFallbackTargetRebuildsAfterSignInChange(t *testing.T) {
	var resolves, builds atomic.Int32
	model := compactionFallbackTestModel("fb", "fb-model")
	factory := func(provider.ResolvedModel, string) (provider.Provider, error) {
		if builds.Add(1) == 1 {
			return signInMismatchProvider(t), nil
		}
		return &compactionFallbackTestProvider{build: 2}, nil
	}
	fb := NewCompactionFallback(compactionFallbackTestParams(compactionFallbackTestRef, compactionFallbackTestResolver(compactionFallbackTestRef, model, &resolves), factory))
	ctx := context.Background()

	target, err := fb.Resolve(ctx)
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	if _, err := target.Provider.ChatCompletion(ctx, provider.ChatRequest{}); !provider.IsCodexSignInChanged(err) {
		t.Fatalf("first ChatCompletion error = %v, want a sign-in change", err)
	}

	target, err = fb.Resolve(ctx)
	if err != nil {
		t.Fatalf("second Resolve: %v", err)
	}
	if _, err := target.Provider.ChatCompletion(ctx, provider.ChatRequest{}); err != nil {
		t.Fatalf("ChatCompletion after rebuild: %v", err)
	}
	if _, err := fb.Resolve(ctx); err != nil {
		t.Fatalf("third Resolve: %v", err)
	}
	if got := builds.Load(); got != 2 {
		t.Errorf("builds = %d, want 2 (one rebuild after the mismatch, then memoized)", got)
	}
}

// TestAdvisorProviderRebuildsAfterSignInChange proves the advisor provider from
// resolveToolProvider rebuilds through the factory after a sign-in mismatch.
func TestAdvisorProviderRebuildsAfterSignInChange(t *testing.T) {
	var builds atomic.Int32
	advisor := compactionFallbackTestModel("adv", "advisor-model")
	factory := func(provider.ResolvedModel, string) (provider.Provider, error) {
		if builds.Add(1) == 1 {
			return signInMismatchProvider(t), nil
		}
		return &compactionFallbackTestProvider{build: 2}, nil
	}
	prov, err := resolveToolProvider(nil, provider.ResolvedModel{}, advisor, factory, "parent-session")
	if err != nil {
		t.Fatalf("resolveToolProvider: %v", err)
	}
	ctx := context.Background()

	if _, err := prov.ChatCompletion(ctx, provider.ChatRequest{}); !provider.IsCodexSignInChanged(err) {
		t.Fatalf("first ChatCompletion error = %v, want a sign-in change", err)
	}
	if _, err := prov.ChatCompletion(ctx, provider.ChatRequest{}); err != nil {
		t.Fatalf("ChatCompletion after rebuild: %v", err)
	}
	if got := builds.Load(); got != 2 {
		t.Errorf("builds = %d, want 2", got)
	}
}
