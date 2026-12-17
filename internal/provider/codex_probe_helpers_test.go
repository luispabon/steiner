package provider

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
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
	sources := codexProbeSources()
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

// codexProbeSources lists the package files the idle probe embeds in its
// cacheable prefix. TestCodexProbePrefixesReadSourceFiles pins the stream and
// responses groups so a split file missing from this list fails the test.
func codexProbeSources() []string {
	return []string{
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
// against source renames and stream splits: they read package files by name,
// so a missing file only breaks the gated live probes.
func TestCodexProbePrefixesReadSourceFiles(t *testing.T) {
	probe := codexProbeSources()
	pacing := codexPacingSources()
	prefixes := map[string]struct {
		prefix  string
		sources []string
	}{
		"codexProbePrefix":  {codexProbePrefix(t), probe},
		"codexPacingPrefix": {codexPacingPrefix(t), pacing},
	}
	for name, got := range prefixes {
		if !strings.Contains(got.prefix, "Reference material follows.") {
			t.Fatalf("%s() = %q, want the reference-material preamble", name, got.prefix)
		}
		for _, source := range got.sources {
			if !strings.Contains(got.prefix, fmt.Sprintf("--- %s ---", source)) {
				t.Errorf("%s() did not embed source %s", name, source)
			}
		}
	}

	// Every non-test codex_responses_stream_*.go file belongs in both prefixes,
	// so a stream split that adds a file fails here instead of dropping it.
	for _, source := range codexTestSourceFiles(t, "codex_responses_stream_*.go") {
		if !slices.Contains(probe, source) {
			t.Errorf("codexProbeSources() omits %s", source)
		}
		if !slices.Contains(pacing, source) {
			t.Errorf("codexPacingSources() omits %s", source)
		}
	}

	// The idle probe keeps every non-test codex_responses_*.go file as review
	// reference, and the smaller pacing prefix stays a subset of the probe.
	for _, source := range codexTestSourceFiles(t, "codex_responses_*.go") {
		if !slices.Contains(probe, source) {
			t.Errorf("codexProbeSources() omits responses reference file %s", source)
		}
	}
	for _, source := range pacing {
		if !slices.Contains(probe, source) {
			t.Errorf("codexPacingSources() lists %s, which codexProbeSources() omits", source)
		}
	}
}

func codexTestSourceFiles(t *testing.T, pattern string) []string {
	t.Helper()
	matches, err := filepath.Glob(pattern)
	if err != nil {
		t.Fatalf("glob %s: %v", pattern, err)
	}
	var files []string
	for _, name := range matches {
		if !strings.HasSuffix(name, "_test.go") {
			files = append(files, name)
		}
	}
	if len(files) == 0 {
		t.Fatalf("glob %s matched no non-test Go files", pattern)
	}
	return files
}
