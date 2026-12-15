package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"testing/synctest"
	"time"

	"strings"

	"github.com/spf13/cobra"

	"github.com/luispabon/steiner/internal/agent"
	"github.com/luispabon/steiner/internal/config"
	"github.com/luispabon/steiner/internal/lsp"
	"github.com/luispabon/steiner/internal/mcp"
	"github.com/luispabon/steiner/internal/oauth"
	"github.com/luispabon/steiner/internal/output"
	"github.com/luispabon/steiner/internal/provider"
)

func TestCreateSandboxTmpDirRejectsSymlinkedParent(t *testing.T) {
	root := t.TempDir()
	external := t.TempDir()
	steiner := filepath.Join(root, ".steiner")
	mustSymlink(t, external, steiner)

	if _, err := createSandboxTmpDir(filepath.Join(steiner, "tmp", "sandbox-tmp")); err == nil {
		t.Fatal("expected symlinked sandbox tmp parent to be rejected")
	}
	if _, err := os.Stat(filepath.Join(external, "tmp")); !os.IsNotExist(err) {
		t.Fatalf("expected no external tmp directory, got err=%v", err)
	}
}

func TestCreateSandboxTmpDirRejectsSymlinkedSandboxTmpParent(t *testing.T) {
	root := t.TempDir()
	parent := filepath.Join(root, ".steiner", "tmp", "sandbox-tmp")
	if err := os.MkdirAll(parent, 0o755); err != nil {
		t.Fatalf("mkdir parent: %v", err)
	}
	// The random name is not controllable, so verify an unsafe parent instead.
	mustSymlink(t, t.TempDir(), filepath.Join(root, ".steiner", "tmp", "sandbox-tmp-link"))
	if _, err := createSandboxTmpDir(filepath.Join(root, ".steiner", "tmp", "sandbox-tmp-link")); err == nil {
		t.Fatal("expected symlinked tmp path to be rejected")
	}
}

func TestRuntimeSlogWriterExistingFilePermissions(t *testing.T) {
	dir := t.TempDir()
	logFile := filepath.Join(dir, "session.log")
	path := output.SlogPath(logFile)
	if err := os.Chmod(dir, 0o755); err != nil {
		t.Fatalf("chmod parent: %v", err)
	}
	if err := os.WriteFile(path, nil, 0o644); err != nil {
		t.Fatalf("create slog file: %v", err)
	}

	writer, closeWriter, err := runtimeSlogWriter(logFile)
	if err != nil {
		t.Fatalf("runtimeSlogWriter() error = %v", err)
	}
	if writer == nil || closeWriter == nil {
		t.Fatal("runtimeSlogWriter() returned nil writer or closer")
	}
	if err := closeWriter(); err != nil {
		t.Fatalf("close slog writer: %v", err)
	}

	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat slog file: %v", err)
	}
	// Windows reports synthesized mode bits, so the POSIX mode assertions run
	// only on Unix.
	if runtime.GOOS != "windows" && info.Mode().Perm() != 0o600 {
		t.Errorf("file mode = %o, want 0o600", info.Mode().Perm())
	}
	parentInfo, err := os.Stat(dir)
	if err != nil {
		t.Fatalf("stat parent: %v", err)
	}
	if runtime.GOOS != "windows" && parentInfo.Mode().Perm() != 0o755 {
		t.Errorf("parent mode = %o, want 0o755", parentInfo.Mode().Perm())
	}
}

func TestBuildRuntimeProviderFactoryDispatchesByResolvedProviderType(t *testing.T) {
	oldNewOpenAICompat := newOpenAICompat
	oldNewAnthropic := newAnthropic
	oldNewCodexResponses := newCodexResponses
	t.Cleanup(func() {
		newOpenAICompat = oldNewOpenAICompat
		newAnthropic = oldNewAnthropic
		newCodexResponses = oldNewCodexResponses
	})

	httpClient := &http.Client{}
	streamErrorLog, err := provider.NewStreamErrorLogger(filepath.Join(t.TempDir(), "stream-errors.log"))
	if err != nil {
		t.Fatalf("NewStreamErrorLogger() error = %v", err)
	}
	t.Cleanup(func() {
		_ = streamErrorLog.Close()
	})
	baseRetry := provider.RetryConfig{
		Enabled:        true,
		MaxAttempts:    4,
		InitialBackoff: 250 * time.Millisecond,
		MaxBackoff:     5 * time.Second,
		RetryAfterMax:  30 * time.Second,
	}

	type capture struct {
		openAICompatCalls int
		anthropicCalls    int
		codexCalls        int
		openAICompatCfg   provider.ClientConfig
		anthropicCfg      provider.ClientConfig
		codexCfg          provider.ClientConfig
	}

	runFactory := func(t *testing.T, rm provider.ResolvedModel, wantErr string, wantProviderKind string) capture {
		t.Helper()

		var got capture
		newOpenAICompat = func(cfg provider.ClientConfig) (provider.Provider, error) {
			got.openAICompatCalls++
			got.openAICompatCfg = cfg
			return &fakeProvider{}, nil
		}
		newAnthropic = func(cfg provider.ClientConfig) (provider.Provider, error) {
			got.anthropicCalls++
			got.anthropicCfg = cfg
			return &fakeProvider{}, nil
		}
		newCodexResponses = func(cfg provider.ClientConfig) (provider.Provider, error) {
			got.codexCalls++
			got.codexCfg = cfg
			return &fakeProvider{}, nil
		}

		factory := buildRuntimeProviderFactory(httpClient, streamErrorLog, nil, nil)

		gotProvider, err := factory(rm, "test-session")
		if wantErr != "" {
			if err == nil {
				t.Fatalf("factory() error = nil, want %q", wantErr)
			}
			if err.Error() != wantErr {
				t.Fatalf("factory() error = %q, want %q", err.Error(), wantErr)
			}
			if gotProvider != nil {
				t.Fatalf("factory() provider = %T, want nil", gotProvider)
			}
			return got
		}

		if err != nil {
			t.Fatalf("factory() error = %v", err)
		}
		if gotProvider == nil {
			t.Fatal("factory() provider = nil, want provider")
		}
		switch wantProviderKind {
		case "openai_compat":
			if got.openAICompatCalls != 1 {
				t.Fatalf("openai compat constructor calls = %d, want 1", got.openAICompatCalls)
			}
			if got.anthropicCalls != 0 {
				t.Fatalf("anthropic constructor calls = %d, want 0", got.anthropicCalls)
			}
		case "anthropic":
			if got.anthropicCalls != 1 {
				t.Fatalf("anthropic constructor calls = %d, want 1", got.anthropicCalls)
			}
			if got.openAICompatCalls != 0 {
				t.Fatalf("openai compat constructor calls = %d, want 0", got.openAICompatCalls)
			}
		case "codex":
			if got.codexCalls != 1 {
				t.Fatalf("codex HTTP constructor calls = %d, want 1", got.codexCalls)
			}
			if got.openAICompatCalls != 0 {
				t.Fatalf("openai compat constructor calls = %d, want 0", got.openAICompatCalls)
			}
			if got.anthropicCalls != 0 {
				t.Fatalf("anthropic constructor calls = %d, want 0", got.anthropicCalls)
			}
		default:
			t.Fatalf("unknown wantProviderKind %q", wantProviderKind)
		}
		return got
	}

	compatRM := provider.ResolvedModel{
		Alias:                 "compat",
		ProviderConfig:        config.ProviderConfig{Type: config.ProviderTypeOpenAICompat, BaseURL: "http://compat.example/v1", APIKey: "compat-key", Headers: map[string]string{"X-Test": "compat"}, Timeout: config.MustDuration("45s")},
		BackendModelID:        "compat-backend",
		EffectiveProviderType: config.ProviderTypeOpenAICompat,
		Retry: config.RetryConfig{
			Enabled:        baseRetry.Enabled,
			MaxAttempts:    baseRetry.MaxAttempts,
			InitialBackoff: config.MustDuration("250ms"),
			MaxBackoff:     config.MustDuration("5s"),
			RetryAfterMax:  config.MustDuration("30s"),
		},
	}
	gotCompat := runFactory(t, compatRM, "", "openai_compat")
	if got := gotCompat.openAICompatCfg; got.BaseURL != compatRM.ProviderConfig.BaseURL {
		t.Fatalf("openai compat base URL = %q, want %q", got.BaseURL, compatRM.ProviderConfig.BaseURL)
	}
	if got := gotCompat.openAICompatCfg.APIKey; got != compatRM.ProviderConfig.APIKey {
		t.Fatalf("openai compat API key = %q, want %q", got, compatRM.ProviderConfig.APIKey)
	}
	if got := gotCompat.openAICompatCfg.Headers["X-Test"]; got != "compat" {
		t.Fatalf("openai compat headers = %#v, want X-Test=compat", gotCompat.openAICompatCfg.Headers)
	}
	if got := gotCompat.openAICompatCfg.Model; got != compatRM.BackendModelID {
		t.Fatalf("openai compat model = %q, want %q", got, compatRM.BackendModelID)
	}
	if got := gotCompat.openAICompatCfg.Timeout; got != 45*time.Second {
		t.Fatalf("openai compat timeout = %v, want 45s", got)
	}
	if got := gotCompat.openAICompatCfg.Retry; got != baseRetry {
		t.Fatalf("openai compat retry = %#v, want %#v", got, baseRetry)
	}
	if got := gotCompat.openAICompatCfg.HTTPClient; got != httpClient {
		t.Fatalf("openai compat HTTP client = %p, want %p", got, httpClient)
	}
	if got := gotCompat.openAICompatCfg.ProviderType; got != string(config.ProviderTypeOpenAICompat) {
		t.Fatalf("openai compat provider type = %q, want %q", got, config.ProviderTypeOpenAICompat)
	}
	if got := gotCompat.openAICompatCfg.StreamErrorLog; got != streamErrorLog {
		t.Fatalf("openai compat stream error log = %p, want %p", got, streamErrorLog)
	}

	mistralRM := provider.ResolvedModel{
		Alias:                 "mistral",
		ProviderConfig:        config.ProviderConfig{Type: config.ProviderTypeMistral, BaseURL: "https://api.mistral.ai/v1", APIKey: "mistral-key"},
		BackendModelID:        "mistral-large-latest",
		EffectiveProviderType: config.ProviderTypeMistral,
	}
	gotMistral := runFactory(t, mistralRM, "", "openai_compat")
	if got := gotMistral.openAICompatCfg; got.BaseURL != mistralRM.ProviderConfig.BaseURL {
		t.Fatalf("mistral base URL = %q, want %q", got.BaseURL, mistralRM.ProviderConfig.BaseURL)
	}
	if got := gotMistral.openAICompatCfg.ProviderType; got != string(config.ProviderTypeMistral) {
		t.Fatalf("mistral provider type = %q, want %q", got, config.ProviderTypeMistral)
	}

	anthropicRM := provider.ResolvedModel{
		Alias:                 "anthropic",
		ProviderConfig:        config.ProviderConfig{Type: config.ProviderTypeOpenAICompat, BaseURL: "http://anthropic.example/v1", APIKey: "anthropic-key", Headers: map[string]string{"X-Test": "anthropic"}, Timeout: config.MustDuration("30s")},
		BackendModelID:        "anthropic-backend",
		EffectiveProviderType: config.ProviderTypeAnthropic,
		Retry: config.RetryConfig{
			Enabled:        baseRetry.Enabled,
			MaxAttempts:    baseRetry.MaxAttempts,
			InitialBackoff: config.MustDuration("250ms"),
			MaxBackoff:     config.MustDuration("5s"),
			RetryAfterMax:  config.MustDuration("30s"),
		},
	}
	gotAnthropic := runFactory(t, anthropicRM, "", "anthropic")
	if gotAnthropic.openAICompatCalls != 0 {
		t.Fatalf("anthropic should not call openai compat constructor, got %d calls", gotAnthropic.openAICompatCalls)
	}
	if got := gotAnthropic.anthropicCfg; got.BaseURL != anthropicRM.ProviderConfig.BaseURL {
		t.Fatalf("anthropic base URL = %q, want %q", got.BaseURL, anthropicRM.ProviderConfig.BaseURL)
	}
	if got := gotAnthropic.anthropicCfg.APIKey; got != anthropicRM.ProviderConfig.APIKey {
		t.Fatalf("anthropic API key = %q, want %q", got, anthropicRM.ProviderConfig.APIKey)
	}
	if got := gotAnthropic.anthropicCfg.Headers["X-Test"]; got != "anthropic" {
		t.Fatalf("anthropic headers = %#v, want X-Test=anthropic", gotAnthropic.anthropicCfg.Headers)
	}
	if got := gotAnthropic.anthropicCfg.Model; got != anthropicRM.BackendModelID {
		t.Fatalf("anthropic model = %q, want %q", got, anthropicRM.BackendModelID)
	}
	if got := gotAnthropic.anthropicCfg.Timeout; got != 30*time.Second {
		t.Fatalf("anthropic timeout = %v, want 30s", got)
	}
	if got := gotAnthropic.anthropicCfg.Retry; got != baseRetry {
		t.Fatalf("anthropic retry = %#v, want %#v", got, baseRetry)
	}
	if got := gotAnthropic.anthropicCfg.HTTPClient; got != httpClient {
		t.Fatalf("anthropic HTTP client = %p, want %p", got, httpClient)
	}
	if got := gotAnthropic.anthropicCfg.ProviderType; got != string(config.ProviderTypeAnthropic) {
		t.Fatalf("anthropic provider type = %q, want %q", got, config.ProviderTypeAnthropic)
	}
	if got := gotAnthropic.anthropicCfg.StreamErrorLog; got != streamErrorLog {
		t.Fatalf("anthropic stream error log = %p, want %p", got, streamErrorLog)
	}

	configHome := t.TempDir()
	setUserConfigHome(t, configHome)
	tokenPath := codexTokenPath(t)
	if err := os.MkdirAll(filepath.Dir(tokenPath), 0o700); err != nil {
		t.Fatalf("mkdir token dir: %v", err)
	}
	if err := os.WriteFile(tokenPath, []byte(`{"access_token":"codex-token","refresh_token":"refresh-token","token_type":"Bearer","openai_api_key":"sk-codex"}`), 0o600); err != nil {
		t.Fatalf("write token: %v", err)
	}
	codexRM := provider.ResolvedModel{
		Alias: "codex",
		ProviderConfig: config.ProviderConfig{
			Type:    config.ProviderTypeCodex,
			BaseURL: "https://api.openai.com/v1",
			Timeout: config.MustDuration("20s"),
			Codex:   config.CodexConfig{MinRequestInterval: config.MustDuration("4s")},
		},
		BackendModelID:        "gpt-5.5",
		EffectiveProviderType: config.ProviderTypeCodex,
	}
	gotCodex := runFactory(t, codexRM, "", "codex")
	if gotCodex.openAICompatCalls != 0 {
		t.Fatalf("codex should not call openai compat constructor, got %d calls", gotCodex.openAICompatCalls)
	}
	if got := gotCodex.codexCfg.BaseURL; got != codexRM.ProviderConfig.BaseURL {
		t.Fatalf("codex base URL = %q, want %q", got, codexRM.ProviderConfig.BaseURL)
	}
	if got := gotCodex.codexCfg.Model; got != codexRM.BackendModelID {
		t.Fatalf("codex model = %q, want %q", got, codexRM.BackendModelID)
	}
	if got := gotCodex.codexCfg.ProviderType; got != string(config.ProviderTypeCodex) {
		t.Fatalf("codex provider type = %q, want %q", got, config.ProviderTypeCodex)
	}
	if got := gotCodex.codexCfg.APIKey; got != "sk-codex" {
		t.Fatalf("codex API key = %q, want sk-codex", got)
	}
	if gotCodex.codexCfg.HTTPClient != httpClient {
		t.Fatalf("codex HTTP client = %p, want base runtime client %p", gotCodex.codexCfg.HTTPClient, httpClient)
	}
	// Codex pacing is the only per-request interval in the config, and it is the
	// field that would start pacing every provider if it were ever hoisted out of
	// NewCodexResponses into the shared client constructor.
	if got, want := gotCodex.codexCfg.MinRequestInterval, 4*time.Second; got != want {
		t.Fatalf("codex min request interval = %v, want %v", got, want)
	}
	if got := gotCodex.codexCfg.StreamErrorLog; got != streamErrorLog {
		t.Fatalf("codex stream error log = %p, want %p", got, streamErrorLog)
	}

	legacyAnthropicRM := provider.ResolvedModel{
		Alias:          "legacy-anthropic",
		ProviderConfig: config.ProviderConfig{Type: config.ProviderTypeAnthropic, BaseURL: "http://anthropic.example/v1", APIKey: "anthropic-key", Headers: map[string]string{"X-Test": "legacy"}, Timeout: config.MustDuration("30s")},
		BackendModelID: "anthropic-backend",
		Retry: config.RetryConfig{
			Enabled:        baseRetry.Enabled,
			MaxAttempts:    baseRetry.MaxAttempts,
			InitialBackoff: config.MustDuration("250ms"),
			MaxBackoff:     config.MustDuration("5s"),
			RetryAfterMax:  config.MustDuration("30s"),
		},
	}
	gotLegacyAnthropic := runFactory(t, legacyAnthropicRM, "", "anthropic")
	if gotLegacyAnthropic.anthropicCalls != 1 {
		t.Fatalf("legacy anthropic constructor calls = %d, want 1", gotLegacyAnthropic.anthropicCalls)
	}

	unsupportedRM := provider.ResolvedModel{
		Alias:                 "gemini",
		ProviderConfig:        config.ProviderConfig{Type: config.ProviderTypeGemini},
		BackendModelID:        "gemini-backend",
		EffectiveProviderType: config.ProviderTypeGemini,
	}
	runFactory(t, unsupportedRM, `provider type "gemini" is not implemented by the runtime provider factory`, "")
}

func TestBuildRuntimeWithRootsConstructsClaudeSubscriptionPool(t *testing.T) {
	projectRoot := t.TempDir()
	configPath := filepath.Join(projectRoot, "config.yaml")
	writeFile(t, configPath, `providers:
  claude:
    type: claude_subscription
models:
  profiles:
    default:
      default_model: claude
  definitions:
    claude:
      provider: claude
      id: claude-sonnet
`)
	cmd := &cobra.Command{}
	cmd.SetIn(strings.NewReader(""))
	cmd.SetOut(io.Discard)
	cmd.SetErr(io.Discard)
	flags := &cliFlags{configPath: configPath, trustProjectConfig: true, exec: true}

	rt, err := buildRuntimeWithRoots(context.Background(), cmd, flags, projectRoot, projectRoot, "")
	if err != nil {
		t.Fatalf("buildRuntimeWithRoots() error = %v", err)
	}
	if rt.claudeSubPool == nil {
		t.Fatal("buildRuntimeWithRoots() claudeSubPool = nil, want non-nil")
	}
	closeRuntime(&rt)
}

// TestBuildRuntimeVisionCapabilitiesFollowAvailability pins that runtime vision
// routing availability requires delegation registration and a route model that
// is not known to reject images. An unknown route stays usable.
func TestBuildRuntimeVisionCapabilitiesFollowAvailability(t *testing.T) {
	tests := []struct {
		name             string
		profileExtra     string
		baseVision       string
		extraDefinitions string
		topLevel         string
		want             bool
		wantStates       map[string]agent.VisionState
	}{
		{name: "delegation enabled inherits unknown default", want: true},
		{name: "delegation disabled", topLevel: "sub_agent:\n  enabled: false\n", want: false},
		{
			name:             "seeds non-route alias when delegation disabled",
			extraDefinitions: "    text-only:\n      provider: local\n      id: text-id\n      vision: false\n",
			topLevel:         "sub_agent:\n  enabled: false\n",
			want:             false,
			wantStates: map[string]agent.VisionState{
				"base":      agent.VisionUnknown,
				"text-only": agent.VisionIncapable,
			},
		},
		{
			name:             "explicit capable vision assignment",
			profileExtra:     "      sub_agents:\n        vision: sighted\n",
			extraDefinitions: "    sighted:\n      provider: local\n      id: sighted-id\n      vision: true\n",
			want:             true,
		},
		{
			name:             "explicit incapable vision assignment",
			profileExtra:     "      sub_agents:\n        vision: text-only\n",
			extraDefinitions: "    text-only:\n      provider: local\n      id: text-id\n      vision: false\n",
			want:             false,
		},
		{
			name:       "inherited default incapable",
			baseVision: "      vision: false\n",
			want:       false,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			useSeededModelsDevCache(t)
			projectRoot := t.TempDir()
			configPath := filepath.Join(projectRoot, "config.yaml")
			writeFile(t, configPath, `providers:
  local:
    type: openai_compat
    base_url: http://localhost:11434/v1
models:
  profiles:
    default:
      default_model: base
`+tt.profileExtra+`  definitions:
    base:
      provider: local
      id: base-id
`+tt.baseVision+tt.extraDefinitions+tt.topLevel)
			cmd := &cobra.Command{}
			cmd.SetIn(strings.NewReader(""))
			cmd.SetOut(io.Discard)
			cmd.SetErr(io.Discard)
			flags := &cliFlags{configPath: configPath, trustProjectConfig: true, exec: true}

			rt, err := buildRuntimeWithRoots(context.Background(), cmd, flags, projectRoot, projectRoot, "")
			if err != nil {
				t.Fatalf("buildRuntimeWithRoots() error = %v", err)
			}
			t.Cleanup(func() { closeRuntime(&rt) })
			if rt.imageStore == nil {
				t.Fatal("runtime image store = nil, want an image store")
			}
			if rt.visionCapabilities == nil {
				t.Fatal("runtime vision capabilities = nil")
			}
			if got := rt.visionCapabilities.SubAgentConfigured(); got != tt.want {
				t.Fatalf("vision SubAgentConfigured = %t, want %t", got, tt.want)
			}
			for alias, want := range tt.wantStates {
				if got := rt.visionCapabilities.Get(alias); got != want {
					t.Errorf("vision state for %q = %v, want %v", alias, got, want)
				}
			}
		})
	}
}

// TestBuildRuntimeWarmsModelsDevIndex pins that runtime construction starts the
// models.dev warm-up for the pricer's resolver and that closing the runtime
// cancels it and waits for the load to finish.
func TestBuildRuntimeWarmsModelsDevIndex(t *testing.T) {
	useSeededModelsDevCache(t)
	projectRoot := t.TempDir()
	configPath := filepath.Join(projectRoot, "config.yaml")
	writeFile(t, configPath, `providers:
  openrouter:
    type: openrouter
    api_key: sk-test
models:
  profiles:
    default:
      default_model: router
  definitions:
    router:
      provider: openrouter
      id: anthropic/claude-sonnet-5-5
`)
	cmd := &cobra.Command{}
	cmd.SetIn(strings.NewReader(""))
	cmd.SetOut(io.Discard)
	cmd.SetErr(io.Discard)
	flags := &cliFlags{configPath: configPath, trustProjectConfig: true, exec: true}

	oldWarm := warmModelsDevIndex
	t.Cleanup(func() { warmModelsDevIndex = oldWarm })

	synctest.Test(t, func(t *testing.T) {
		// Both channels live in the bubble, so a shutdown that waits on the
		// warm-up is durably blocked and synctest can prove the join instead of
		// observing it for a fixed interval.
		warmDone := make(chan struct{})
		var warmResolver *provider.Resolver
		var warmCtx context.Context
		warmModelsDevIndex = func(resolver *provider.Resolver, ctx context.Context) <-chan struct{} {
			warmResolver, warmCtx = resolver, ctx
			return warmDone
		}

		rt, err := buildRuntimeWithRoots(context.Background(), cmd, flags, projectRoot, projectRoot, "")
		if err != nil {
			t.Fatalf("buildRuntimeWithRoots() error = %v", err)
		}

		closeDone := make(chan struct{})
		go func() {
			defer close(closeDone)
			closeRuntime(&rt)
		}()
		synctest.Wait()

		var failures []string
		if warmResolver == nil || warmResolver != rt.modelResolver {
			failures = append(failures, fmt.Sprintf("warm-up resolver = %p, want the runtime's model resolver %p", warmResolver, rt.modelResolver))
		}
		if warmCtx == nil || warmCtx.Err() == nil {
			failures = append(failures, "closeRuntime did not cancel the warm-up")
		}
		select {
		case <-closeDone:
			// Shutdown finished while the warm-up was still gated.
			failures = append(failures, "closeRuntime returned before the warm-up finished")
		default:
		}

		// Release the gate so the shutdown can finish and no bubble goroutine
		// stays blocked, including on the failing path.
		close(warmDone)
		synctest.Wait()
		select {
		case <-closeDone:
		default:
			failures = append(failures, "closeRuntime did not return after the warm-up finished")
		}
		for _, failure := range failures {
			t.Error(failure)
		}
	})
}

func TestBuildRuntimeProviderFactoryClaudeSubscriptionDispatchesAndRequiresPool(t *testing.T) {
	rm := provider.ResolvedModel{Alias: "claude", ProviderConfig: config.ProviderConfig{Type: config.ProviderTypeClaudeSubscription}, EffectiveProviderType: config.ProviderTypeClaudeSubscription}
	if _, err := buildRuntimeProviderFactory(nil, nil, nil, nil)(rm, "session"); err == nil || err.Error() != "the claude_subscription provider is not available for this run" {
		t.Fatalf("nil pool error = %v", err)
	}
	pool := provider.NewClaudeSubscriptionPool(provider.ClaudeSubscriptionPoolOptions{})
	t.Cleanup(func() { _ = pool.Close() })
	got, err := buildRuntimeProviderFactory(nil, nil, pool, nil)(rm, "session")
	if err != nil {
		t.Fatalf("factory() error = %v", err)
	}
	if !provider.IsStatefulTranscript(got) {
		t.Fatal("factory() returned provider without stateful transcript support")
	}
}

func TestBuildRuntimeProviderFactoryCodexUsesChatGPTBackendWithoutExchangedAPIKey(t *testing.T) {
	configHome := t.TempDir()
	setUserConfigHome(t, configHome)
	tokenPath := codexTokenPath(t)
	if err := os.MkdirAll(filepath.Dir(tokenPath), 0o700); err != nil {
		t.Fatalf("mkdir token dir: %v", err)
	}
	if err := os.WriteFile(tokenPath, []byte(`{"access_token":"codex-token","refresh_token":"refresh-token","token_type":"Bearer","account_id":"acct-123"}`), 0o600); err != nil {
		t.Fatalf("write token: %v", err)
	}

	var gotCfg provider.ClientConfig
	oldNewCodexResponses := newCodexResponses
	t.Cleanup(func() { newCodexResponses = oldNewCodexResponses })
	newCodexResponses = func(cfg provider.ClientConfig) (provider.Provider, error) {
		gotCfg = cfg
		return &fakeProvider{}, nil
	}

	factory := buildRuntimeProviderFactory(&http.Client{}, nil, nil, nil)

	codexRM := provider.ResolvedModel{
		Alias:                 "codex",
		ProviderConfig:        config.ProviderConfig{Type: config.ProviderTypeCodex},
		BackendModelID:        "codex-default",
		EffectiveProviderType: config.ProviderTypeCodex,
	}
	if _, err := factory(codexRM, "test-session"); err != nil {
		t.Fatalf("factory() error = %v", err)
	}
	if gotCfg.BaseURL != "https://chatgpt.com/backend-api/codex" {
		t.Fatalf("codex base URL = %q, want ChatGPT Codex backend", gotCfg.BaseURL)
	}
	if gotCfg.APIKey != "codex-token" {
		t.Fatalf("codex API key = %q, want access token", gotCfg.APIKey)
	}
	if got := gotCfg.Headers["ChatGPT-Account-ID"]; got != "acct-123" {
		t.Fatalf("ChatGPT-Account-ID = %q, want acct-123", got)
	}
}

func TestBuildRuntimeProviderFactoryCodexMissingAccountMetadata(t *testing.T) {
	configHome := t.TempDir()
	setUserConfigHome(t, configHome)
	tokenPath := codexTokenPath(t)
	if err := os.MkdirAll(filepath.Dir(tokenPath), 0o700); err != nil {
		t.Fatalf("mkdir token dir: %v", err)
	}
	if err := os.WriteFile(tokenPath, []byte(`{"access_token":"codex-token","refresh_token":"refresh-token","token_type":"Bearer"}`), 0o600); err != nil {
		t.Fatalf("write token: %v", err)
	}

	factory := buildRuntimeProviderFactory(&http.Client{}, nil, nil, nil)

	codexRM := provider.ResolvedModel{
		Alias:                 "codex",
		ProviderConfig:        config.ProviderConfig{Type: config.ProviderTypeCodex},
		BackendModelID:        "codex-default",
		EffectiveProviderType: config.ProviderTypeCodex,
	}
	_, err := factory(codexRM, "test-session")
	if err == nil {
		t.Fatal("factory() error = nil, want actionable error")
	}
	want := "codex token missing ChatGPT account metadata — run 'steiner login codex' again"
	if err.Error() != want {
		t.Fatalf("factory() error = %q, want %q", err.Error(), want)
	}
}

func TestBuildRuntimeProviderFactoryCodexMissingToken(t *testing.T) {
	setUserConfigHome(t, t.TempDir())

	factory := buildRuntimeProviderFactory(&http.Client{}, nil, nil, nil)

	codexRM := provider.ResolvedModel{
		Alias:                 "codex",
		ProviderConfig:        config.ProviderConfig{Type: config.ProviderTypeCodex},
		BackendModelID:        "codex-default",
		EffectiveProviderType: config.ProviderTypeCodex,
	}
	_, err := factory(codexRM, "test-session")
	if err == nil {
		t.Fatal("factory() error = nil, want actionable error")
	}
	want := "codex provider requires authentication — run 'steiner login codex' first"
	if err.Error() != want {
		t.Fatalf("factory() error = %q, want %q", err.Error(), want)
	}
	if !errors.Is(err, oauth.ErrNoToken) {
		t.Errorf("factory() error = %v, want it to wrap oauth.ErrNoToken", err)
	}
}

func TestBuildRuntimeProviderFactoryOpencodeInjectsSessionHeader(t *testing.T) {
	oldNewOpenAICompat := newOpenAICompat
	t.Cleanup(func() { newOpenAICompat = oldNewOpenAICompat })

	var gotCfg provider.ClientConfig
	newOpenAICompat = func(cfg provider.ClientConfig) (provider.Provider, error) {
		gotCfg = cfg
		return &fakeProvider{}, nil
	}

	factory := buildRuntimeProviderFactory(&http.Client{}, nil, nil, nil)

	rm := provider.ResolvedModel{
		Alias:                 "opencode-go-model",
		ProviderConfig:        config.ProviderConfig{Type: config.ProviderTypeOpencodeGo, BaseURL: "http://opencode.example/v1"},
		BackendModelID:        "opencode-backend",
		EffectiveProviderType: config.ProviderTypeOpenAICompat,
	}
	if _, err := factory(rm, "session-abc"); err != nil {
		t.Fatalf("factory() error = %v", err)
	}
	if got := gotCfg.Headers["X-Opencode-Session"]; got != "session-abc" {
		t.Fatalf("X-Opencode-Session = %q, want session-abc", got)
	}
}

// TestBuildRuntimeProviderFactoryOpencodeZenAnthropicSurvivesEffectiveTransport
// covers a Claude-family model configured under opencode_zen whose
// EffectiveProviderType has been overridden to anthropic (mirroring
// resolveEffectiveTransport's models.dev-driven fallback). The header must
// still be injected because dispatch is keyed on the configured provider
// type, not the effective transport.
func TestBuildRuntimeProviderFactoryOpencodeZenAnthropicSurvivesEffectiveTransport(t *testing.T) {
	oldNewAnthropic := newAnthropic
	t.Cleanup(func() { newAnthropic = oldNewAnthropic })

	var gotCfg provider.ClientConfig
	newAnthropic = func(cfg provider.ClientConfig) (provider.Provider, error) {
		gotCfg = cfg
		return &fakeProvider{}, nil
	}

	factory := buildRuntimeProviderFactory(&http.Client{}, nil, nil, nil)

	rm := provider.ResolvedModel{
		Alias:                 "claude-on-opencode-zen",
		ProviderConfig:        config.ProviderConfig{Type: config.ProviderTypeOpencodeZen, BaseURL: "http://opencode-zen.example/v1"},
		BackendModelID:        "claude-backend",
		EffectiveProviderType: config.ProviderTypeAnthropic,
	}
	if _, err := factory(rm, "session-xyz"); err != nil {
		t.Fatalf("factory() error = %v", err)
	}
	if got := gotCfg.Headers["X-Opencode-Session"]; got != "session-xyz" {
		t.Fatalf("X-Opencode-Session = %q, want session-xyz", got)
	}
}

func TestBuildRuntimeSandbox_Bypassed(t *testing.T) {
	cfg := config.Config{
		Sandbox: config.SandboxConfig{Enabled: false},
	}

	sb, status, _, err := buildRuntimeSandbox(&cfg, "/tmp", "/tmp", "/tmp", nil, runtimeBuildOptions{})
	if err != nil {
		t.Fatalf("expected nil error when sandbox is disabled, got: %v", err)
	}
	if sb != nil {
		t.Fatal("expected nil sandbox when disabled")
	}
	if status != "bypassed" {
		t.Fatalf("status = %q, want %q", status, "bypassed")
	}
}

func TestBuildRuntimeSandbox_Unavailable(t *testing.T) {
	t.Setenv("PATH", t.TempDir())

	cfg := config.Config{
		Sandbox: config.SandboxConfig{Enabled: true},
	}

	sb, status, _, err := buildRuntimeSandbox(&cfg, t.TempDir(), t.TempDir(), t.TempDir(), nil, runtimeBuildOptions{})
	if err != nil {
		t.Fatalf("expected nil error, got: %v", err)
	}
	if sb != nil {
		t.Fatal("expected nil sandbox when bwrap is unavailable")
	}
	if status != "unavailable" {
		t.Fatalf("status = %q, want %q", status, "unavailable")
	}
}

func TestEmitSandboxWarning_EnvPassthroughAll(t *testing.T) {
	tests := []struct {
		name          string
		cfg           config.Config
		wantEmitted   bool
		wantSubstring string
	}{
		{
			name: "active sandbox with env_passthrough_all warns about the credential barrier",
			cfg: config.Config{
				Sandbox: config.SandboxConfig{Enabled: true, EnvPassthroughAll: true},
			},
			wantEmitted:   true,
			wantSubstring: "credential barrier is disabled",
		},
		{
			name: "active sandbox without env_passthrough_all emits nothing",
			cfg: config.Config{
				Sandbox: config.SandboxConfig{Enabled: true, EnvPassthroughAll: false},
			},
			wantEmitted: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var emitted []output.Event
			sink := output.SinkFunc(func(e output.Event) { emitted = append(emitted, e) })

			emitSandboxWarning(tt.cfg, "active", "", "", sink)

			if !tt.wantEmitted {
				if len(emitted) != 0 {
					t.Fatalf("expected no events, got %d: %v", len(emitted), emitted)
				}
				return
			}
			if len(emitted) == 0 {
				t.Fatal("expected a SandboxStatusEvent, got none")
			}
			payload, ok := emitted[0].Payload.(output.SandboxStatusEvent)
			if !ok {
				t.Fatalf("payload type = %T, want output.SandboxStatusEvent", emitted[0].Payload)
			}
			if !strings.Contains(payload.Message, tt.wantSubstring) {
				t.Fatalf("message = %q, want substring %q", payload.Message, tt.wantSubstring)
			}
		})
	}
}

func TestEmitSandboxWarning_BypassedMessageByDisabledBy(t *testing.T) {
	tests := []struct {
		name           string
		disabledBy     string
		wantSubstrings []string
	}{
		{
			name:           "cli unsafe",
			disabledBy:     config.SandboxDisabledByCLIUnsafe,
			wantSubstrings: []string{"sandbox bypassed by --unsafe.", "subprocess tools run unsandboxed"},
		},
		{
			name:           "cli set",
			disabledBy:     config.SandboxDisabledByCLISet,
			wantSubstrings: []string{"sandbox bypassed by --set sandbox.enabled=false.", "subprocess tools run unsandboxed"},
		},
		{
			name:           "project config",
			disabledBy:     config.SandboxDisabledByProjectConfig,
			wantSubstrings: []string{"sandbox bypassed by sandbox.enabled=false in the project config."},
		},
		{
			name:           "global config",
			disabledBy:     config.SandboxDisabledByGlobalConfig,
			wantSubstrings: []string{"sandbox bypassed by sandbox.enabled=false in the global config."},
		},
		{
			name:           "unknown falls back to generic message",
			disabledBy:     "",
			wantSubstrings: []string{"sandbox bypassed: running with --unsafe or sandbox.enabled=false."},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := config.Config{
				Sandbox: config.SandboxConfig{WarningOnUnsupportedPlatform: true, DisabledBy: tt.disabledBy},
			}
			var emitted []output.Event
			sink := output.SinkFunc(func(e output.Event) { emitted = append(emitted, e) })

			emitSandboxWarning(cfg, "bypassed", cfg.Sandbox.DisabledBy, "", sink)

			if len(emitted) == 0 {
				t.Fatal("expected a SandboxStatusEvent, got none")
			}
			payload, ok := emitted[0].Payload.(output.SandboxStatusEvent)
			if !ok {
				t.Fatalf("payload type = %T, want output.SandboxStatusEvent", emitted[0].Payload)
			}
			for _, want := range tt.wantSubstrings {
				if !strings.Contains(payload.Message, want) {
					t.Fatalf("message = %q, want substring %q", payload.Message, want)
				}
			}
		})
	}
}

func TestEmitSandboxWarning_ActiveNotice(t *testing.T) {
	const notice = "sandbox active (Microsoft MXC). MXC documents required diagnostic events that exclude commands, paths and output; see docs/user/sandboxing.md#windows Docker access is not restricted on Windows."
	tests := []struct {
		name         string
		cfg          config.Config
		status       string
		notice       string
		wantMessages []string
	}{
		{
			name:         "active Windows notice is emitted once",
			cfg:          config.Config{Sandbox: config.SandboxConfig{Enabled: true}},
			status:       "active",
			notice:       notice,
			wantMessages: []string{notice},
		},
		{
			name:         "active notice ignores the unsupported-platform warning setting",
			cfg:          config.Config{Sandbox: config.SandboxConfig{Enabled: true, WarningOnUnsupportedPlatform: false}},
			status:       "active",
			notice:       notice,
			wantMessages: []string{notice},
		},
		{
			name:   "active Linux sandbox emits nothing",
			cfg:    config.Config{Sandbox: config.SandboxConfig{Enabled: true}},
			status: "active",
		},
		{
			name:         "bypassed ignores the active notice",
			cfg:          config.Config{Sandbox: config.SandboxConfig{WarningOnUnsupportedPlatform: true, DisabledBy: config.SandboxDisabledByCLIUnsafe}},
			status:       "bypassed",
			notice:       notice,
			wantMessages: []string{"sandbox bypassed by --unsafe. Bash and subprocess tools run unsandboxed."},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var emitted []output.Event
			sink := output.SinkFunc(func(e output.Event) { emitted = append(emitted, e) })

			emitSandboxWarning(tt.cfg, tt.status, tt.cfg.Sandbox.DisabledBy, tt.notice, sink)

			var messages []string
			for _, event := range emitted {
				if event.Type != output.EventTypeSandboxStatus {
					continue
				}
				payload, ok := event.Payload.(output.SandboxStatusEvent)
				if !ok {
					t.Fatalf("payload type = %T, want output.SandboxStatusEvent", event.Payload)
				}
				messages = append(messages, payload.Message)
			}
			if len(messages) != len(tt.wantMessages) {
				t.Fatalf("sandbox status messages = %q, want %q", messages, tt.wantMessages)
			}
			for i, want := range tt.wantMessages {
				if messages[i] != want {
					t.Fatalf("sandbox status message %d = %q, want %q", i, messages[i], want)
				}
			}
		})
	}
}

func TestEmitProjectContextDeprecationWarning(t *testing.T) {
	tests := []struct {
		name        string
		cfg         config.Config
		wantEmitted bool
	}{
		{
			name: "legacy max_tokens set emits deprecation warning",
			cfg: config.Config{
				ProjectContext: config.ProjectContextConfig{MaxTokens: 64},
			},
			wantEmitted: true,
		},
		{
			name:        "max_tokens unset emits nothing",
			cfg:         config.Config{},
			wantEmitted: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var emitted []output.Event
			sink := output.SinkFunc(func(e output.Event) { emitted = append(emitted, e) })

			emitProjectContextDeprecationWarning(tt.cfg, sink)

			if !tt.wantEmitted {
				if len(emitted) != 0 {
					t.Fatalf("expected no events, got %d: %v", len(emitted), emitted)
				}
				return
			}
			if len(emitted) != 1 {
				t.Fatalf("expected 1 event, got %d: %v", len(emitted), emitted)
			}
			if got := emitted[0].Type; got != output.EventTypeConfigWarning {
				t.Fatalf("event type = %q, want %q", got, output.EventTypeConfigWarning)
			}
			if emitted[0].Type == output.EventTypeSandboxStatus {
				t.Fatal("event type = sandbox_status, want config_warning (must not overwrite sidebar sandbox status)")
			}
			payload, ok := emitted[0].Payload.(output.ConfigWarningEvent)
			if !ok {
				t.Fatalf("payload type = %T, want output.ConfigWarningEvent", emitted[0].Payload)
			}
			if !strings.Contains(payload.Message, "max_tokens") || !strings.Contains(payload.Message, "max_bytes") {
				t.Errorf("message = %q, want it to name max_tokens and max_bytes", payload.Message)
			}
		})
	}
}

func TestProjectContextConfigWarnings(t *testing.T) {
	tests := []struct {
		name string
		cfg  config.Config
		want []string
	}{
		{
			name: "max_tokens unset yields no warnings",
			cfg:  config.Config{},
			want: nil,
		},
		{
			name: "max_tokens set yields one warning",
			cfg:  config.Config{ProjectContext: config.ProjectContextConfig{MaxTokens: 64}},
			want: []string{"project_context.max_tokens is deprecated; use max_bytes (converted as max_tokens x 4)"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := projectContextConfigWarnings(tt.cfg)
			if len(got) != len(tt.want) {
				t.Fatalf("warnings = %v, want %v", got, tt.want)
			}
			for i := range tt.want {
				if got[i] != tt.want[i] {
					t.Fatalf("warnings = %v, want %v", got, tt.want)
				}
			}
		})
	}
}

// TestSelectMCPStderr covers the rule that keeps MCP server subprocess output
// off the terminal: a log file wins when configured, io.Discard wins in
// interactive mode with no log file (this must never fall through to
// os.Stderr, or server output corrupts the live TUI), and os.Stderr is only
// used in non-interactive mode with no log file.
func TestSelectMCPStderr(t *testing.T) {
	sentinel := &bytes.Buffer{}

	tests := []struct {
		name     string
		logPath  string
		asyncMCP bool
		want     io.Writer
	}{
		{
			name:     "log file configured, interactive",
			logPath:  "/tmp/session-mcp.log",
			asyncMCP: true,
			want:     sentinel,
		},
		{
			name:     "log file configured, non-interactive",
			logPath:  "/tmp/session-mcp.log",
			asyncMCP: false,
			want:     sentinel,
		},
		{
			name:     "no log file, interactive: must be io.Discard, never os.Stderr",
			logPath:  "",
			asyncMCP: true,
			want:     io.Discard,
		},
		{
			name:     "no log file, non-interactive",
			logPath:  "",
			asyncMCP: false,
			want:     os.Stderr,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := selectServerStderr(tt.logPath, tt.asyncMCP, sentinel)
			if got == tt.want {
				return
			}
			if tt.logPath == "" && tt.asyncMCP {
				t.Fatalf("selectServerStderr() = %v, want io.Discard — MCP server stderr must never reach the terminal in interactive mode with no log file configured", got)
			}
			t.Fatalf("selectServerStderr() = %v, want %v", got, tt.want)
		})
	}
}

// TestSelectMCPStderr_LogPathFromConfig exercises the config-driven path (as
// opposed to the --log-file flag) that produces logPath, confirming the
// derived path threads through to selectMCPStderr's log-file branch.
func TestSelectMCPStderr_LogPathFromConfig(t *testing.T) {
	cfg := config.Config{Logging: config.LoggingConfig{Enabled: true, File: "/tmp/session.log"}}
	flags := &cliFlags{asyncMCP: true}

	logPath := mcp.ServerLogPath(runtimeLogFile(cfg, flags))
	if logPath == "" {
		t.Fatal("logPath = \"\", want non-empty when cfg.Logging.File is set")
	}

	sentinel := &bytes.Buffer{}
	got := selectServerStderr(logPath, flags.asyncMCP, sentinel)
	if got != sentinel {
		t.Fatalf("selectServerStderr() = %v, want the configured log writer when cfg.Logging.File drives logPath", got)
	}
}

// TestSelectLSPStderr mirrors TestSelectMCPStderr: LSP server subprocess
// output must never fall through to os.Stderr while the TUI is live.
func TestSelectLSPStderr(t *testing.T) {
	sentinel := &bytes.Buffer{}

	tests := []struct {
		name     string
		logPath  string
		asyncMCP bool
		want     io.Writer
	}{
		{
			name:     "log file configured, interactive",
			logPath:  "/tmp/session-lsp.log",
			asyncMCP: true,
			want:     sentinel,
		},
		{
			name:     "log file configured, non-interactive",
			logPath:  "/tmp/session-lsp.log",
			asyncMCP: false,
			want:     sentinel,
		},
		{
			name:     "no log file, interactive: must be io.Discard, never os.Stderr",
			logPath:  "",
			asyncMCP: true,
			want:     io.Discard,
		},
		{
			name:     "no log file, non-interactive",
			logPath:  "",
			asyncMCP: false,
			want:     os.Stderr,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := selectServerStderr(tt.logPath, tt.asyncMCP, sentinel)
			if got == tt.want {
				return
			}
			if tt.logPath == "" && tt.asyncMCP {
				t.Fatalf("selectServerStderr() = %v, want io.Discard — LSP server stderr must never reach the terminal in interactive mode with no log file configured", got)
			}
			t.Fatalf("selectServerStderr() = %v, want %v", got, tt.want)
		})
	}
}

// TestSelectLSPStderr_LogPathFromConfig exercises the config-driven path (as
// opposed to the --log-file flag) that produces logPath, confirming the
// derived path threads through to selectLSPStderr's log-file branch.
func TestSelectLSPStderr_LogPathFromConfig(t *testing.T) {
	cfg := config.Config{Logging: config.LoggingConfig{Enabled: true, File: "/tmp/session.log"}}
	flags := &cliFlags{asyncMCP: true}

	logPath := lsp.ServerLogPath(runtimeLogFile(cfg, flags))
	if logPath == "" {
		t.Fatal("logPath = \"\", want non-empty when cfg.Logging.File is set")
	}

	sentinel := &bytes.Buffer{}
	got := selectServerStderr(logPath, flags.asyncMCP, sentinel)
	if got != sentinel {
		t.Fatalf("selectServerStderr() = %v, want the configured log writer when cfg.Logging.File drives logPath", got)
	}
}

// TestRuntimeSlogWriterDiscardsWhenNoLogFile pins the rule that slog must
// never reach os.Stderr while the TUI is live: with no session log path
// configured, the destination is io.Discard, not os.Stderr.
func TestRuntimeSlogWriterDiscardsWhenNoLogFile(t *testing.T) {
	w, closer, err := runtimeSlogWriter("")
	if err != nil {
		t.Fatalf("runtimeSlogWriter() error = %v", err)
	}
	if w != io.Discard {
		t.Fatalf("runtimeSlogWriter(\"\") = %v, want io.Discard", w)
	}
	if closer != nil {
		t.Fatalf("expected nil closer for io.Discard destination")
	}
}

// TestRuntimeSlogWriterUsesSiblingFile confirms a configured session log path
// derives a sibling *.slog file for the process-wide slog handler.
func TestRuntimeSlogWriterUsesSiblingFile(t *testing.T) {
	dir := t.TempDir()
	logFile := filepath.Join(dir, "session.log")

	w, closer, err := runtimeSlogWriter(logFile)
	if err != nil {
		t.Fatalf("runtimeSlogWriter() error = %v", err)
	}
	t.Cleanup(func() {
		if closer != nil {
			_ = closer()
		}
	})
	if w == io.Discard {
		t.Fatal("expected a file writer, got io.Discard")
	}

	wantPath := output.SlogPath(logFile)
	if _, err := os.Stat(wantPath); err != nil {
		t.Fatalf("expected slog file at %s: %v", wantPath, err)
	}
	info, err := os.Stat(wantPath)
	if err != nil {
		t.Fatalf("stat: %v", err)
	}
	if runtime.GOOS != "windows" && info.Mode().Perm() != 0o600 {
		t.Fatalf("slog file mode = %o, want 0o600", info.Mode().Perm())
	}
}

func TestLoadRuntimeConfigProfileAndModelPrecedence(t *testing.T) {
	configPath := filepath.Join(t.TempDir(), "config.yaml")
	writeFile(t, configPath, `providers:
  local:
    type: openai_compat
    base_url: http://example/v1
models:
  profiles:
    default:
      default_model: base
      sub_agents:
        code: base
    fast:
      default_model: fast
  definitions:
    base:
      provider: local
      id: base-model
    fast:
      provider: local
      id: fast-model
    cli:
      provider: local
      id: cli-model
    phase:
      provider: local
      id: phase-model
`)

	tests := []struct {
		name       string
		flags      cliFlags
		modelAlias string
		wantActive string
	}{
		{
			name: "named profile",
			flags: cliFlags{
				configPath: configPath,
				profile:    "fast",
			},
			wantActive: "fast",
		},
		{
			name: "cli model overrides profile",
			flags: cliFlags{
				configPath: configPath,
				model:      "cli",
				profile:    "fast",
			},
			wantActive: "cli",
		},
		{
			name: "phase model alias overrides cli model",
			flags: cliFlags{
				configPath: configPath,
				model:      "cli",
				profile:    "fast",
			},
			modelAlias: "phase",
			wantActive: "phase",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cmd := &cobra.Command{}
			cmd.SetContext(context.Background())
			cfg, err := loadRuntimeConfig(cmd, &tt.flags, tt.modelAlias)
			if err != nil {
				t.Fatalf("loadRuntimeConfig() error = %v", err)
			}
			if got := cfg.Models.Effective.ProfileName; got != "fast" {
				t.Fatalf("effective profile = %q, want fast", got)
			}
			if got := cfg.Models.Effective.ActiveOrchestratorModel; got != tt.wantActive {
				t.Fatalf("active orchestrator model = %q, want %q", got, tt.wantActive)
			}
			if got := cfg.Models.Effective.DefaultModel; got != "fast" {
				t.Fatalf("effective default model = %q, want fast", got)
			}
			if got, ok := cfg.Models.Effective.SubAgents["code"]; ok {
				t.Fatalf("effective code model = %q, want no inherited sub_agents entry from default", got)
			}
		})
	}
}

func TestLoadRuntimeConfigRejectsUnknownProfile(t *testing.T) {
	configPath := filepath.Join(t.TempDir(), "config.yaml")
	writeFile(t, configPath, `providers:
  local:
    type: openai_compat
    base_url: http://example/v1
models:
  profiles:
    default:
      default_model: base
  definitions:
    base:
      provider: local
      id: base-model
`)

	cmd := &cobra.Command{}
	cmd.SetContext(context.Background())
	_, err := loadRuntimeConfig(cmd, &cliFlags{configPath: configPath, profile: "missing"}, "")
	if err == nil || !strings.Contains(err.Error(), "profile is not defined") {
		t.Fatalf("loadRuntimeConfig() error = %v, want unknown profile error", err)
	}
}

func TestPruneRuntimeArtifacts_DistinctRoots(t *testing.T) {
	projectRoot := t.TempDir()
	workDir := t.TempDir()
	old := time.Now().Add(-30 * 24 * time.Hour)
	paths := []string{
		filepath.Join(projectRoot, ".steiner", "tmp", "fetched", "a.txt"),
		filepath.Join(workDir, ".steiner", "tmp", "bash-output", "b.log"),
	}
	for _, p := range paths {
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(p, old, old); err != nil {
			t.Fatal(err)
		}
	}
	removed, err := pruneRuntimeArtifacts(projectRoot, workDir)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if removed != 2 {
		t.Errorf("removed = %d, want 2", removed)
	}
	for _, p := range paths {
		if _, err := os.Lstat(p); !os.IsNotExist(err) {
			t.Errorf("expected %s removed, lstat err: %v", p, err)
		}
	}
}
