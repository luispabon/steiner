package acp

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	sdk "github.com/caelis-labs/acp-go-sdk"

	"github.com/luispabon/steiner/internal/config"
	"github.com/luispabon/steiner/internal/oauth"
)

func TestServeInitializeAdvertisesCodexAuthMethod(t *testing.T) {
	tests := []struct {
		name       string
		codexLogin func(context.Context) error
		wantMethod sdk.AuthMethodId
	}{
		{
			name:       "codex login configured",
			codexLogin: func(context.Context) error { return nil },
			wantMethod: codexAuthMethodID,
		},
		{
			name: "codex login unconfigured",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			client, _, _ := startPipeServer(t, ServerOptions{
				Version:    "1.0.0-test",
				CodexLogin: tt.codexLogin,
			})
			ctx, cancel := context.WithTimeout(context.Background(), testTimeout)
			defer cancel()
			resp, err := client.Initialize(ctx, sdk.InitializeRequest{
				ProtocolVersion: sdk.ProtocolVersion(sdk.WireProtocolVersion),
			})
			if err != nil {
				t.Fatalf("Initialize() error = %v", err)
			}
			if tt.wantMethod == "" {
				if len(resp.AuthMethods) != 0 {
					t.Fatalf("AuthMethods = %+v, want none advertised", resp.AuthMethods)
				}
				return
			}
			if len(resp.AuthMethods) != 1 {
				t.Fatalf("AuthMethods = %+v, want 1 method", resp.AuthMethods)
			}
			agent := resp.AuthMethods[0].Agent
			if agent == nil {
				t.Fatalf("AuthMethods[0] = %+v, want an agent method", resp.AuthMethods[0])
			}
			if agent.Id != tt.wantMethod {
				t.Errorf("auth method id = %q, want %q", agent.Id, tt.wantMethod)
			}
		})
	}
}

func initializedAuthPipe(t *testing.T, codexLogin func(context.Context) error) *sdk.ClientSideConnection {
	t.Helper()
	client, _, _ := startPipeServer(t, ServerOptions{
		Version:    "1.0.0-test",
		CodexLogin: codexLogin,
	})
	ctx, cancel := context.WithTimeout(context.Background(), testTimeout)
	defer cancel()
	if _, err := client.Initialize(ctx, sdk.InitializeRequest{
		ProtocolVersion: sdk.ProtocolVersion(sdk.WireProtocolVersion),
	}); err != nil {
		t.Fatalf("Initialize() error = %v", err)
	}
	return client
}

func TestServeAuthenticateBeforeInitialize(t *testing.T) {
	client, _, _ := startPipeServer(t, ServerOptions{
		Version:    "1.0.0-test",
		CodexLogin: func(context.Context) error { return nil },
	})
	ctx, cancel := context.WithTimeout(context.Background(), testTimeout)
	defer cancel()
	_, err := client.Authenticate(ctx, sdk.AuthenticateRequest{MethodId: codexAuthMethodID})
	requireProtocolError(t, "authenticate", err, -32600)
}

func TestServeAuthenticateCodexSignIn(t *testing.T) {
	t.Run("success runs the configured login", func(t *testing.T) {
		calls := 0
		client := initializedAuthPipe(t, func(context.Context) error {
			calls++
			return nil
		})
		ctx, cancel := context.WithTimeout(context.Background(), testTimeout)
		defer cancel()
		if _, err := client.Authenticate(ctx, sdk.AuthenticateRequest{MethodId: codexAuthMethodID}); err != nil {
			t.Fatalf("Authenticate() error = %v", err)
		}
		if calls != 1 {
			t.Errorf("login calls = %d, want 1", calls)
		}
	})

	t.Run("login failure is a redacted internal error", func(t *testing.T) {
		const secret = "supersecret-bearer-token"
		client := initializedAuthPipe(t, func(context.Context) error {
			return errors.New("browser flow failed: Bearer " + secret)
		})
		ctx, cancel := context.WithTimeout(context.Background(), testTimeout)
		defer cancel()
		_, err := client.Authenticate(ctx, sdk.AuthenticateRequest{MethodId: codexAuthMethodID})
		reqErr := requireBootstrapRPCError(t, err, -32603)
		msg := bootstrapRPCErrorMessage(t, reqErr)
		for _, want := range []string{"codex sign-in", "browser flow failed", "[redacted]"} {
			if !strings.Contains(msg, want) {
				t.Errorf("error data = %q, want %q", msg, want)
			}
		}
		if strings.Contains(msg, secret) {
			t.Errorf("error data = %q, must not leak the bearer token", msg)
		}
	})

	t.Run("unknown method is invalid params", func(t *testing.T) {
		calls := 0
		client := initializedAuthPipe(t, func(context.Context) error {
			calls++
			return nil
		})
		ctx, cancel := context.WithTimeout(context.Background(), testTimeout)
		defer cancel()
		_, err := client.Authenticate(ctx, sdk.AuthenticateRequest{MethodId: "unknown-method"})
		reqErr := requireBootstrapRPCError(t, err, -32602)
		if msg := bootstrapRPCErrorMessage(t, reqErr); !strings.Contains(msg, "unknown authentication method") {
			t.Errorf("error data = %q, want unknown authentication method", msg)
		}
		if calls != 0 {
			t.Errorf("login calls = %d, want 0", calls)
		}
	})

	t.Run("unconfigured login is invalid params", func(t *testing.T) {
		client := initializedAuthPipe(t, nil)
		ctx, cancel := context.WithTimeout(context.Background(), testTimeout)
		defer cancel()
		_, err := client.Authenticate(ctx, sdk.AuthenticateRequest{MethodId: codexAuthMethodID})
		reqErr := requireBootstrapRPCError(t, err, -32602)
		if msg := bootstrapRPCErrorMessage(t, reqErr); !strings.Contains(msg, "codex sign-in is not configured") {
			t.Errorf("error data = %q, want codex sign-in is not configured", msg)
		}
	})
}

func isolateCodexSignIn(t *testing.T) {
	t.Helper()
	home := isolateHome(t)
	t.Setenv("XDG_CONFIG_HOME", home)
	t.Setenv("APPDATA", home)
}

func writeStoredCodexSignIn(t *testing.T) {
	t.Helper()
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
}

func registrySessionCount(conn *connection) int {
	conn.registry.mu.Lock()
	defer conn.registry.mu.Unlock()
	return len(conn.registry.sessions)
}

func TestNewSessionRequiresCodexAuth(t *testing.T) {
	tests := []struct {
		name      string
		cfg       config.Config
		signedIn  bool
		wantError int
	}{
		{
			name:      "codex orchestrator signed out",
			cfg:       selectedModelAuthConfig("codex", config.ProviderTypeCodex),
			wantError: -32000,
		},
		{
			name:     "codex orchestrator signed in",
			cfg:      selectedModelAuthConfig("codex", config.ProviderTypeCodex),
			signedIn: true,
		},
		{
			name: "non-codex orchestrator",
			cfg:  selectedModelAuthConfig("openai", config.ProviderTypeOpenAI),
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			isolateCodexSignIn(t)
			if tt.signedIn {
				writeStoredCodexSignIn(t)
			}
			root := mustMkdir(t, filepath.Join(t.TempDir(), "project"))
			opts := ServerOptions{
				Factory:    &countingFactory{},
				LoadConfig: stubConfigLoader(t, tt.cfg, nil, nil),
			}
			client, conn, _, _ := startLifecyclePipe(t, opts, newRecordingClient())
			initializeLifecycleClient(t, client)

			ctx, cancel := context.WithTimeout(context.Background(), testTimeout)
			defer cancel()
			resp, err := client.NewSession(ctx, sdk.NewSessionRequest{
				Cwd:        root,
				McpServers: []sdk.McpServer{},
			})
			if tt.wantError != 0 {
				reqErr := requireBootstrapRPCError(t, err, tt.wantError)
				if reqErr.Message != "Authentication required" {
					t.Errorf("error message = %q, want Authentication required", reqErr.Message)
				}
				if msg := bootstrapRPCErrorMessage(t, reqErr); msg != "authentication required" {
					t.Errorf("error data = %q, want authentication required", msg)
				}
				if got := registrySessionCount(conn); got != 0 {
					t.Errorf("registry sessions = %d, want 0 published sessions", got)
				}
				return
			}
			if err != nil {
				t.Fatalf("NewSession() error = %v", err)
			}
			if resp.SessionId == "" {
				t.Error("SessionId = empty, want a created session")
			}
			if got := registrySessionCount(conn); got != 1 {
				t.Errorf("registry sessions = %d, want 1 published session", got)
			}
		})
	}
}

func TestServeAuthenticateRejectsConcurrentSignIn(t *testing.T) {
	started := make(chan struct{})
	release := make(chan struct{})
	var startOnce, releaseOnce sync.Once
	startSignIn := func() { startOnce.Do(func() { close(started) }) }
	releaseSignIn := func() { releaseOnce.Do(func() { close(release) }) }
	t.Cleanup(releaseSignIn)
	var calls atomic.Int32
	client := initializedAuthPipe(t, func(ctx context.Context) error {
		calls.Add(1)
		startSignIn()
		select {
		case <-release:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	})

	ctx, cancel := context.WithTimeout(context.Background(), testTimeout)
	defer cancel()
	firstDone := make(chan error, 1)
	go func() {
		_, err := client.Authenticate(ctx, sdk.AuthenticateRequest{MethodId: codexAuthMethodID})
		firstDone <- err
	}()
	select {
	case <-started:
	case <-time.After(testTimeout):
		t.Fatal("sign-in flow did not start")
	}

	secondDone := make(chan error, 1)
	go func() {
		_, err := client.Authenticate(ctx, sdk.AuthenticateRequest{MethodId: codexAuthMethodID})
		secondDone <- err
	}()
	select {
	case err := <-secondDone:
		reqErr := requireBootstrapRPCError(t, err, -32603)
		if msg := bootstrapRPCErrorMessage(t, reqErr); !strings.Contains(msg, "sign-in already in progress") {
			t.Errorf("error data = %q, want sign-in already in progress", msg)
		}
	case <-time.After(testTimeout):
		t.Fatal("concurrent authenticate did not fail fast")
	}
	if got := calls.Load(); got != 1 {
		t.Errorf("login calls = %d, want 1", got)
	}

	releaseSignIn()
	select {
	case err := <-firstDone:
		if err != nil {
			t.Fatalf("first Authenticate() error = %v", err)
		}
	case <-time.After(testTimeout):
		t.Fatal("first authenticate did not finish")
	}
	if _, err := client.Authenticate(ctx, sdk.AuthenticateRequest{MethodId: codexAuthMethodID}); err != nil {
		t.Fatalf("Authenticate() after completion error = %v", err)
	}
	if got := calls.Load(); got != 2 {
		t.Errorf("login calls = %d, want 2", got)
	}
}

// codexSignInError mirrors the CLI-message error the Codex provider factory
// returns while wrapping oauth.ErrNoToken.
type codexSignInError struct{ cause error }

func (codexSignInError) Error() string {
	return "codex provider requires authentication — run 'steiner login codex' first"
}

func (e codexSignInError) Unwrap() error { return e.cause }

type codexSignInErrorFactory struct{ err error }

func (f codexSignInErrorFactory) Build(context.Context, SessionSpec) (SessionHost, error) {
	return nil, f.err
}

func TestFirstPromptSignedOutCodexReturnsAuthRequired(t *testing.T) {
	isolateCodexSignIn(t)
	writeStoredCodexSignIn(t)
	root := mustMkdir(t, filepath.Join(t.TempDir(), "project"))
	tokenPath, err := oauth.DefaultTokenPath()
	if err != nil {
		t.Fatalf("DefaultTokenPath() error = %v", err)
	}
	factory := codexSignInErrorFactory{err: codexSignInError{
		cause: fmt.Errorf("resolve codex auth: %w", oauth.ErrNoToken),
	}}
	opts := ServerOptions{
		Factory:    factory,
		LoadConfig: stubConfigLoader(t, selectedModelAuthConfig("codex", config.ProviderTypeCodex), nil, nil),
	}
	client, conn, _, _ := startLifecyclePipe(t, opts, newRecordingClient())
	initializeLifecycleClient(t, client)

	ctx, cancel := context.WithTimeout(context.Background(), testTimeout)
	defer cancel()
	newResp, err := client.NewSession(ctx, sdk.NewSessionRequest{
		Cwd:        root,
		McpServers: []sdk.McpServer{},
	})
	if err != nil {
		t.Fatalf("NewSession() error = %v", err)
	}
	if got := registrySessionCount(conn); got != 1 {
		t.Fatalf("registry sessions = %d, want 1 published session", got)
	}
	// The sign-in disappears between session/new and the first prompt.
	if err := os.Remove(tokenPath); err != nil {
		t.Fatalf("Remove token file: %v", err)
	}

	_, err = client.Prompt(ctx, sdk.PromptRequest{
		SessionId: newResp.SessionId,
		Prompt:    []sdk.ContentBlock{sdk.TextBlock("hello")},
	})
	reqErr := requireBootstrapRPCError(t, err, -32000)
	if reqErr.Message != "Authentication required" {
		t.Errorf("error message = %q, want Authentication required", reqErr.Message)
	}
	if msg := bootstrapRPCErrorMessage(t, reqErr); msg != "authentication required" {
		t.Errorf("error data = %q, want authentication required", msg)
	}
}
