package provider

import (
	"context"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"golang.org/x/oauth2"

	"github.com/luispabon/steiner/internal/oauth"
)

// codexProbePrefix builds a large, byte-stable system prefix from this
// repository's own source, so every turn of a live pacing probe shares an
// identical cacheable prefix comfortably above Codex's ~1024-token minimum.
func codexProbePrefix(t *testing.T) string {
	t.Helper()
	sources := []string{
		"codex_responses_stream_events.go",
		"codex_responses_stream_state.go",
		"codex_responses_stream_errors.go",
		"codex_responses_wire.go",
		"codex_responses_items.go",
		"openai_compat.go",
		"openai_wire.go",
		"anthropic_wire.go",
		"client.go",
		"retry.go",
	}
	var b strings.Builder
	b.WriteString("You are a code review assistant. Reference material follows.\n\n")
	for _, name := range sources {
		data, err := os.ReadFile(name)
		if err != nil {
			t.Fatalf("read prefix source %s: %v", name, err)
		}
		fmt.Fprintf(&b, "--- %s ---\n%s\n", name, data)
	}
	return b.String()
}

// codexTestClientConfig builds a ClientConfig from the live OAuth token for a
// live Codex probe. A token carrying an OpenAI API key sends that key to the
// public OpenAI API base URL; a ChatGPT token sends the access token to the
// ChatGPT backend URL with the account ID header. The model comes from
// STEINER_CODEX_PROBE_MODEL, defaulting to gpt-5.6-luna. Unlike the automated
// tests this resolves the operator's real stored token on purpose: the pacing
// probes are opt-in and gated by their own environment variable.
func codexTestClientConfig(t *testing.T) ClientConfig {
	t.Helper()

	tokenPath, err := oauth.DefaultTokenPath()
	if err != nil {
		t.Fatalf("resolve token path: %v", err)
	}
	store := oauth.NewTokenStore(tokenPath)
	token, err := oauth.NewAuthResolver().Resolve(context.Background(), store, &oauth2.Config{
		ClientID: oauth.CodexClientID,
		Endpoint: oauth2.Endpoint{TokenURL: oauth.CodexTokenURL},
	}, nil)
	if err != nil {
		t.Fatalf("refresh codex token: %v", err)
	}

	model := os.Getenv("STEINER_CODEX_PROBE_MODEL")
	if model == "" {
		model = "gpt-5.6-luna"
	}

	cfg := ClientConfig{
		Headers: make(map[string]string),
		Model:   model,
		Timeout: 120 * time.Second,
	}
	if apiKey := oauth.TokenOpenAIAPIKey(token); apiKey != "" {
		cfg.APIKey = apiKey
		cfg.BaseURL = "https://api.openai.com/v1"
		return cfg
	}

	accountID := oauth.TokenChatGPTAccountID(token)
	if accountID == "" {
		t.Fatalf("codex token missing ChatGPT account metadata, run 'steiner login codex' again")
	}
	cfg.APIKey = token.AccessToken
	cfg.BaseURL = "https://chatgpt.com/backend-api/codex"
	cfg.Headers["ChatGPT-Account-ID"] = accountID
	return cfg
}

// TestCodexProbePrefixesReadSourceFiles guards both opt-in prefix builders
// against source renames: they read package files by name, so a split breaks
// them only when the gated live probes run.
func TestCodexProbePrefixesReadSourceFiles(t *testing.T) {
	for name, prefix := range map[string]func(*testing.T) string{
		"codexProbePrefix":  codexProbePrefix,
		"codexPacingPrefix": codexPacingPrefix,
	} {
		if got := prefix(t); !strings.Contains(got, "Reference material follows.") {
			t.Fatalf("%s() = %q, want the reference-material preamble", name, got)
		}
	}
}
