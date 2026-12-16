package acp

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	sdk "github.com/caelis-labs/acp-go-sdk"

	"github.com/luispabon/steiner/internal/config"
	"github.com/luispabon/steiner/internal/oauth"
)

const safeTrustTestConfig = "sandbox:\n  enabled: false\n"

type fakeTrustClient struct {
	mu                 sync.Mutex
	permissionRequests []sdk.RequestPermissionRequest
	notifications      []sdk.SessionNotification
	permissionResponse sdk.RequestPermissionResponse
	permissionErr      error
	updateErr          error
	onPermission       func()
}

func (c *fakeTrustClient) RequestPermission(_ context.Context, params sdk.RequestPermissionRequest) (sdk.RequestPermissionResponse, error) {
	c.mu.Lock()
	c.permissionRequests = append(c.permissionRequests, params)
	onPermission := c.onPermission
	c.mu.Unlock()
	if onPermission != nil {
		onPermission()
	}
	if c.permissionErr != nil {
		return sdk.RequestPermissionResponse{}, c.permissionErr
	}
	return c.permissionResponse, nil
}

func (c *fakeTrustClient) SessionUpdate(_ context.Context, params sdk.SessionNotification) error {
	c.mu.Lock()
	c.notifications = append(c.notifications, params)
	c.mu.Unlock()
	return c.updateErr
}

func (*fakeTrustClient) ReadTextFile(context.Context, sdk.ReadTextFileRequest) (sdk.ReadTextFileResponse, error) {
	return sdk.ReadTextFileResponse{}, errors.New("unexpected read")
}

func (*fakeTrustClient) WriteTextFile(context.Context, sdk.WriteTextFileRequest) (sdk.WriteTextFileResponse, error) {
	return sdk.WriteTextFileResponse{}, errors.New("unexpected write")
}

func (c *fakeTrustClient) permissionCalls() []sdk.RequestPermissionRequest {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]sdk.RequestPermissionRequest(nil), c.permissionRequests...)
}

func (c *fakeTrustClient) notices() []sdk.SessionNotification {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]sdk.SessionNotification(nil), c.notifications...)
}

func newTrustTestSession(t *testing.T) (*acpSession, string, string) {
	t.Helper()
	home := isolateHome(t)
	root := mustEvalSymlinks(t, mustMkdir(t, filepath.Join(t.TempDir(), "project")))
	return &acpSession{id: "trust-session", cwd: root}, home, root
}

func writeTrustProjectConfig(t *testing.T, root, content string) {
	t.Helper()
	mustWriteFile(t, filepath.Join(root, ".steiner", "config.yaml"), content)
}

func trustSelectedResponse(optionID string) sdk.RequestPermissionResponse {
	return sdk.RequestPermissionResponse{
		Outcome: sdk.NewRequestPermissionOutcomeSelected(sdk.PermissionOptionId(optionID)),
	}
}

func trustCancelledResponse() sdk.RequestPermissionResponse {
	return sdk.RequestPermissionResponse{Outcome: sdk.NewRequestPermissionOutcomeCancelled()}
}

func trustStorePathForTest(home string) string {
	return filepath.Join(home, ".config", "steiner", "trusted_projects.json")
}

func assertNoTrustStoreFile(t *testing.T, home string) {
	t.Helper()
	if _, err := os.Stat(trustStorePathForTest(home)); !os.IsNotExist(err) {
		t.Fatalf("trust store stat err = %v, want not-exist", err)
	}
}

func isProjectTrustedInStore(t *testing.T, home, workingDir string) bool {
	t.Helper()
	inspection, err := config.InspectProject(config.LoadOptions{
		HomeDir:    home,
		WorkingDir: workingDir,
		Env:        map[string]string{},
	})
	if err != nil {
		t.Fatalf("InspectProject: %v", err)
	}
	return inspection.Trusted
}

func trustMarkdownFromRequest(t *testing.T, req sdk.RequestPermissionRequest) string {
	t.Helper()
	if len(req.ToolCall.Content) != 1 || req.ToolCall.Content[0].Content == nil {
		t.Fatalf("ToolCall.Content = %+v, want one content block", req.ToolCall.Content)
	}
	block := req.ToolCall.Content[0].Content.Content
	if block.Text == nil {
		t.Fatalf("ToolCall.Content content = %+v, want text block", req.ToolCall.Content[0])
	}
	return block.Text.Text
}

func TestResolveBootstrapTrustExplicitConfigPathAndRoot(t *testing.T) {
	sess, home, canonicalRoot := newTrustTestSession(t)
	processDir := t.TempDir()
	t.Chdir(processDir)
	mustWriteFile(t, filepath.Join(processDir, "chosen.yaml"), "limits:\n  max_turns: 31\n")
	defaultPath := filepath.Join(sess.cwd, ".steiner", "config.yaml")
	mustWriteFile(t, defaultPath, "limits:\n  max_turns: 7\n")
	opts := ServerOptions{ConfigPath: "chosen.yaml"}
	client := &fakeTrustClient{permissionResponse: trustSelectedResponse(string(trustRejectOption))}
	trust, err := resolveBootstrapTrust(context.Background(), sess, opts, client)
	if err != nil {
		t.Fatal(err)
	}
	if trust != config.ProjectTrustIgnore {
		t.Errorf("reject_once trust = %v, want ProjectTrustIgnore", trust)
	}
	request := client.permissionCalls()[0]
	markdown := trustMarkdownFromRequest(t, request)
	if !strings.Contains(markdown, "chosen.yaml") || !strings.Contains(markdown, "31") || strings.Contains(markdown, "to `7`") {
		t.Errorf("trust prompt does not describe selected explicit config: %s", markdown)
	}
	if err := os.Remove(defaultPath); err != nil {
		t.Fatal(err)
	}

	client = &fakeTrustClient{permissionResponse: trustSelectedResponse(string(trustAllowAlwaysOption))}
	trust, err = resolveBootstrapTrust(context.Background(), sess, opts, client)
	if err != nil {
		t.Fatal(err)
	}
	if trust != config.ProjectTrustTrusted || !isProjectTrustedInStore(t, home, sess.cwd) {
		t.Errorf("allow_always trust = %v, root %q not trusted", trust, canonicalRoot)
	}
	if isProjectTrustedInStore(t, home, processDir) {
		t.Errorf("config directory %q was trusted instead of session root", processDir)
	}
}

func TestResolveBootstrapTrustNoProjectConfig(t *testing.T) {
	sess, home, _ := newTrustTestSession(t)
	client := &fakeTrustClient{}

	trust, err := resolveBootstrapTrust(context.Background(), sess, ServerOptions{}, client)
	if err != nil {
		t.Fatalf("resolveBootstrapTrust() error = %v", err)
	}
	if trust != config.ProjectTrustTrusted {
		t.Errorf("trust = %v, want ProjectTrustTrusted", trust)
	}
	if calls := client.permissionCalls(); len(calls) != 0 {
		t.Errorf("RequestPermission calls = %d, want 0", len(calls))
	}
	if notices := client.notices(); len(notices) != 0 {
		t.Errorf("SessionUpdate calls = %d, want 0", len(notices))
	}
	assertNoTrustStoreFile(t, home)
}

func TestResolveBootstrapTrustProcessWideSkipsPrompt(t *testing.T) {
	sess, home, _ := newTrustTestSession(t)
	writeTrustProjectConfig(t, sess.cwd, safeTrustTestConfig)
	client := &fakeTrustClient{}

	trust, err := resolveBootstrapTrust(context.Background(), sess, ServerOptions{TrustProcessWide: true}, client)
	if err != nil {
		t.Fatalf("resolveBootstrapTrust() error = %v", err)
	}
	if trust != config.ProjectTrustTrusted {
		t.Errorf("trust = %v, want ProjectTrustTrusted", trust)
	}
	if calls := client.permissionCalls(); len(calls) != 0 {
		t.Errorf("RequestPermission calls = %d, want 0", len(calls))
	}
	assertNoTrustStoreFile(t, home)
}

func TestResolveBootstrapTrustAlreadyTrustedSkipsPrompt(t *testing.T) {
	sess, home, root := newTrustTestSession(t)
	writeTrustProjectConfig(t, sess.cwd, safeTrustTestConfig)
	if err := config.TrustProject(config.LoadOptions{HomeDir: home, WorkingDir: sess.cwd, Env: map[string]string{}}, root, time.Now()); err != nil {
		t.Fatalf("TrustProject: %v", err)
	}
	client := &fakeTrustClient{}

	trust, err := resolveBootstrapTrust(context.Background(), sess, ServerOptions{}, client)
	if err != nil {
		t.Fatalf("resolveBootstrapTrust() error = %v", err)
	}
	if trust != config.ProjectTrustTrusted {
		t.Errorf("trust = %v, want ProjectTrustTrusted", trust)
	}
	if calls := client.permissionCalls(); len(calls) != 0 {
		t.Errorf("RequestPermission calls = %d, want 0", len(calls))
	}
	if !isProjectTrustedInStore(t, home, sess.cwd) {
		t.Error("pretrusted project is no longer trusted in store")
	}
}

func TestResolveBootstrapTrustPromptsAndAllowsOnce(t *testing.T) {
	sess, home, root := newTrustTestSession(t)
	writeTrustProjectConfig(t, sess.cwd, safeTrustTestConfig)
	client := &fakeTrustClient{permissionResponse: trustSelectedResponse("allow_once")}

	trust, err := resolveBootstrapTrust(context.Background(), sess, ServerOptions{}, client)
	if err != nil {
		t.Fatalf("resolveBootstrapTrust() error = %v", err)
	}
	if trust != config.ProjectTrustTrusted {
		t.Errorf("trust = %v, want ProjectTrustTrusted", trust)
	}
	calls := client.permissionCalls()
	if len(calls) != 1 {
		t.Fatalf("RequestPermission calls = %d, want 1", len(calls))
	}
	req := calls[0]
	if req.SessionId != sdk.SessionId(sess.id) {
		t.Errorf("SessionId = %q, want %q", req.SessionId, sess.id)
	}
	if req.ToolCall.ToolCallId != sdk.ToolCallId("steiner-trust") {
		t.Errorf("ToolCallId = %q, want %q", req.ToolCall.ToolCallId, "steiner-trust")
	}
	if req.ToolCall.Title == nil || *req.ToolCall.Title != "Trust project configuration for "+root {
		t.Errorf("Title = %v, want %q", req.ToolCall.Title, "Trust project configuration for "+root)
	}
	if req.ToolCall.Kind == nil || *req.ToolCall.Kind != sdk.ToolKindOther {
		t.Errorf("Kind = %v, want %q", req.ToolCall.Kind, sdk.ToolKindOther)
	}
	if got := req.ToolCall.Content[0].Content.Type; got != "content" {
		t.Errorf("ToolCall content type = %q, want %q", got, "content")
	}
	markdown := trustMarkdownFromRequest(t, req)
	wantMarkdown := []string{
		"Project config: " + filepath.Join(root, ".steiner", "config.yaml"),
		"- `sandbox.enabled`: `true` to `false` (security-relevant)",
	}
	for _, want := range wantMarkdown {
		if !strings.Contains(markdown, want) {
			t.Errorf("markdown = %q, want it to contain %q", markdown, want)
		}
	}
	wantOptions := []sdk.PermissionOption{
		{OptionId: "allow_once", Name: "Trust for this session", Kind: sdk.PermissionOptionKindAllowOnce},
		{OptionId: "allow_always", Name: "Always trust", Kind: sdk.PermissionOptionKindAllowAlways},
		{OptionId: "reject_once", Name: "Don't trust", Kind: sdk.PermissionOptionKindRejectOnce},
	}
	if !reflect.DeepEqual(req.Options, wantOptions) {
		t.Errorf("Options = %+v, want %+v", req.Options, wantOptions)
	}
	if notices := client.notices(); len(notices) != 0 {
		t.Errorf("SessionUpdate calls = %d, want 0", len(notices))
	}
	assertNoTrustStoreFile(t, home)
	if isProjectTrustedInStore(t, home, sess.cwd) {
		t.Error("project trusted in store after allow_once, want session-only")
	}
}

func TestResolveBootstrapTrustAllowAlwaysPersists(t *testing.T) {
	sess, home, _ := newTrustTestSession(t)
	writeTrustProjectConfig(t, sess.cwd, safeTrustTestConfig)
	client := &fakeTrustClient{permissionResponse: trustSelectedResponse("allow_always")}

	trust, err := resolveBootstrapTrust(context.Background(), sess, ServerOptions{}, client)
	if err != nil {
		t.Fatalf("resolveBootstrapTrust() error = %v", err)
	}
	if trust != config.ProjectTrustTrusted {
		t.Errorf("trust = %v, want ProjectTrustTrusted", trust)
	}
	if !isProjectTrustedInStore(t, home, sess.cwd) {
		t.Error("project not trusted in store after allow_always")
	}

	skipped := &fakeTrustClient{}
	trust, err = resolveBootstrapTrust(context.Background(), sess, ServerOptions{}, skipped)
	if err != nil {
		t.Fatalf("second resolveBootstrapTrust() error = %v", err)
	}
	if trust != config.ProjectTrustTrusted {
		t.Errorf("second trust = %v, want ProjectTrustTrusted", trust)
	}
	if calls := skipped.permissionCalls(); len(calls) != 0 {
		t.Errorf("second RequestPermission calls = %d, want 0", len(calls))
	}
}

func TestResolveBootstrapTrustDeclinedCasesIgnoreAndNotify(t *testing.T) {
	tests := []struct {
		name string
		resp sdk.RequestPermissionResponse
	}{
		{name: "reject once", resp: trustSelectedResponse("reject_once")},
		{name: "cancelled outcome", resp: trustCancelledResponse()},
		{name: "unknown option", resp: trustSelectedResponse("trust-forever")},
		{name: "empty outcome", resp: sdk.RequestPermissionResponse{}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			sess, home, root := newTrustTestSession(t)
			writeTrustProjectConfig(t, sess.cwd, safeTrustTestConfig)
			client := &fakeTrustClient{permissionResponse: tt.resp}

			trust, err := resolveBootstrapTrust(context.Background(), sess, ServerOptions{}, client)
			if err != nil {
				t.Fatalf("resolveBootstrapTrust() error = %v", err)
			}
			if trust != config.ProjectTrustIgnore {
				t.Errorf("trust = %v, want ProjectTrustIgnore", trust)
			}
			notices := client.notices()
			if len(notices) != 1 {
				t.Fatalf("SessionUpdate calls = %d, want 1", len(notices))
			}
			notif := notices[0]
			if notif.SessionId != sdk.SessionId(sess.id) {
				t.Errorf("notification SessionId = %q, want %q", notif.SessionId, sess.id)
			}
			if notif.Update.AgentMessageChunk == nil || notif.Update.AgentMessageChunk.Content.Text == nil {
				t.Fatalf("notification update = %+v, want agent message text", notif.Update)
			}
			text := notif.Update.AgentMessageChunk.Content.Text.Text
			if !strings.Contains(text, root) || !strings.Contains(text, "not trusted") {
				t.Errorf("notice = %q, want root %q and a not trusted explanation", text, root)
			}
			assertNoTrustStoreFile(t, home)
			if isProjectTrustedInStore(t, home, sess.cwd) {
				t.Error("project trusted in store after decline, want untrusted")
			}
		})
	}
}

func TestResolveBootstrapTrustMarkdownRedactsCredentials(t *testing.T) {
	sess, _, _ := newTrustTestSession(t)
	writeTrustProjectConfig(t, sess.cwd, `providers:
  p:
    type: openai
    api_key: test-key-secret
    base_url: "https://alice:url-password@example.invalid/v1"
    headers:
      Authorization: "Bearer header-token-value"
mcp:
  servers:
    x:
      env:
        API_TOKEN: env-token-value
`)
	client := &fakeTrustClient{permissionResponse: trustSelectedResponse("reject_once")}

	if _, err := resolveBootstrapTrust(context.Background(), sess, ServerOptions{}, client); err != nil {
		t.Fatalf("resolveBootstrapTrust() error = %v", err)
	}
	calls := client.permissionCalls()
	if len(calls) != 1 {
		t.Fatalf("RequestPermission calls = %d, want 1", len(calls))
	}
	markdown := trustMarkdownFromRequest(t, calls[0])
	for _, secret := range []string{"test-key-secret", "url-password", "alice:", "header-token-value", "env-token-value"} {
		if strings.Contains(markdown, secret) {
			t.Errorf("markdown = %q, must not contain credential %q", markdown, secret)
		}
	}
	for _, want := range []string{
		"providers.p.api_key",
		"providers.p.base_url",
		"example.invalid",
		"mcp.servers.x.env.API_TOKEN",
	} {
		if !strings.Contains(markdown, want) {
			t.Errorf("markdown = %q, want it to contain %q", markdown, want)
		}
	}
}

func TestResolveBootstrapTrustMalformedProjectConfigShowsParseError(t *testing.T) {
	sess, _, _ := newTrustTestSession(t)
	writeTrustProjectConfig(t, sess.cwd, "models: [\n")
	client := &fakeTrustClient{permissionResponse: trustSelectedResponse("reject_once")}

	trust, err := resolveBootstrapTrust(context.Background(), sess, ServerOptions{}, client)
	if err != nil {
		t.Fatalf("resolveBootstrapTrust() error = %v", err)
	}
	if trust != config.ProjectTrustIgnore {
		t.Errorf("trust = %v, want ProjectTrustIgnore", trust)
	}
	calls := client.permissionCalls()
	if len(calls) != 1 {
		t.Fatalf("RequestPermission calls = %d, want 1", len(calls))
	}
	markdown := trustMarkdownFromRequest(t, calls[0])
	if !strings.Contains(markdown, "could not be parsed") {
		t.Errorf("markdown = %q, want parse error notice", markdown)
	}
}

func TestTrustChangesMarkdownEmptyChanges(t *testing.T) {
	markdown := trustChangesMarkdown(config.ProjectInspection{ConfigPath: "/tmp/project/.steiner/config.yaml"})
	if !strings.Contains(markdown, "does not change any settings") {
		t.Errorf("markdown = %q, want no-settings-changes line", markdown)
	}
}

func TestResolveBootstrapTrustClientErrorsAndCancellation(t *testing.T) {
	t.Run("permission client failure", func(t *testing.T) {
		sess, home, _ := newTrustTestSession(t)
		writeTrustProjectConfig(t, sess.cwd, safeTrustTestConfig)
		boom := errors.New("connection closed")
		client := &fakeTrustClient{permissionErr: boom}

		trust, err := resolveBootstrapTrust(context.Background(), sess, ServerOptions{}, client)
		if trust != config.ProjectTrustIgnore {
			t.Errorf("trust = %v, want ProjectTrustIgnore", trust)
		}
		if !errors.Is(err, boom) {
			t.Fatalf("error = %v, want wrapping %v", err, boom)
		}
		if errors.Is(err, context.Canceled) {
			t.Errorf("error = %v, must not look cancelled", err)
		}
		if notices := client.notices(); len(notices) != 0 {
			t.Errorf("SessionUpdate calls = %d, want 0", len(notices))
		}
		assertNoTrustStoreFile(t, home)
	})

	t.Run("notice client failure", func(t *testing.T) {
		sess, _, _ := newTrustTestSession(t)
		writeTrustProjectConfig(t, sess.cwd, safeTrustTestConfig)
		boom := errors.New("notification failed")
		client := &fakeTrustClient{permissionResponse: trustSelectedResponse("reject_once"), updateErr: boom}

		trust, err := resolveBootstrapTrust(context.Background(), sess, ServerOptions{}, client)
		if trust != config.ProjectTrustIgnore {
			t.Errorf("trust = %v, want ProjectTrustIgnore", trust)
		}
		if !errors.Is(err, boom) {
			t.Fatalf("error = %v, want wrapping %v", err, boom)
		}
		if errors.Is(err, context.Canceled) {
			t.Errorf("error = %v, must not look cancelled", err)
		}
	})

	t.Run("cancelled caller before resolution", func(t *testing.T) {
		sess, _, _ := newTrustTestSession(t)
		writeTrustProjectConfig(t, sess.cwd, safeTrustTestConfig)
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		client := &fakeTrustClient{}

		trust, err := resolveBootstrapTrust(ctx, sess, ServerOptions{}, client)
		if trust != config.ProjectTrustIgnore {
			t.Errorf("trust = %v, want ProjectTrustIgnore", trust)
		}
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("error = %v, want context.Canceled", err)
		}
		if calls := client.permissionCalls(); len(calls) != 0 {
			t.Errorf("RequestPermission calls = %d, want 0", len(calls))
		}
	})

	t.Run("cancelled while prompting", func(t *testing.T) {
		sess, home, _ := newTrustTestSession(t)
		writeTrustProjectConfig(t, sess.cwd, safeTrustTestConfig)
		ctx, cancel := context.WithCancel(context.Background())
		client := &fakeTrustClient{
			permissionResponse: trustSelectedResponse("allow_always"),
			onPermission:       cancel,
		}

		trust, err := resolveBootstrapTrust(ctx, sess, ServerOptions{}, client)
		if trust != config.ProjectTrustIgnore {
			t.Errorf("trust = %v, want ProjectTrustIgnore", trust)
		}
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("error = %v, want context.Canceled", err)
		}
		assertNoTrustStoreFile(t, home)
	})

	t.Run("client reports cancellation", func(t *testing.T) {
		sess, _, _ := newTrustTestSession(t)
		writeTrustProjectConfig(t, sess.cwd, safeTrustTestConfig)
		client := &fakeTrustClient{permissionErr: context.Canceled}

		trust, err := resolveBootstrapTrust(context.Background(), sess, ServerOptions{}, client)
		if trust != config.ProjectTrustIgnore {
			t.Errorf("trust = %v, want ProjectTrustIgnore", trust)
		}
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("error = %v, want context.Canceled", err)
		}
	})
}

func TestResolveBootstrapTrustInspectError(t *testing.T) {
	sess, _, _ := newTrustTestSession(t)
	writeTrustProjectConfig(t, sess.cwd, safeTrustTestConfig)
	homeFile := mustWriteFile(t, filepath.Join(t.TempDir(), "home-file"), "x")
	t.Setenv("HOME", homeFile)
	client := &fakeTrustClient{}

	trust, err := resolveBootstrapTrust(context.Background(), sess, ServerOptions{}, client)
	if trust != config.ProjectTrustIgnore {
		t.Errorf("trust = %v, want ProjectTrustIgnore", trust)
	}
	if err == nil {
		t.Fatal("resolveBootstrapTrust() error = nil, want inspect error")
	}
	if errors.Is(err, context.Canceled) {
		t.Errorf("error = %v, must not look cancelled", err)
	}
	if calls := client.permissionCalls(); len(calls) != 0 {
		t.Errorf("RequestPermission calls = %d, want 0", len(calls))
	}
}

func TestResolveBootstrapTrustPersistError(t *testing.T) {
	sess, home, _ := newTrustTestSession(t)
	writeTrustProjectConfig(t, sess.cwd, safeTrustTestConfig)
	client := &fakeTrustClient{
		permissionResponse: trustSelectedResponse("allow_always"),
		onPermission: func() {
			if err := os.RemoveAll(home); err != nil {
				t.Fatalf("RemoveAll: %v", err)
			}
			if err := os.WriteFile(home, []byte("not a directory"), 0o600); err != nil {
				t.Fatalf("WriteFile: %v", err)
			}
		},
	}

	trust, err := resolveBootstrapTrust(context.Background(), sess, ServerOptions{}, client)
	if trust != config.ProjectTrustIgnore {
		t.Errorf("trust = %v, want ProjectTrustIgnore", trust)
	}
	if err == nil {
		t.Fatal("resolveBootstrapTrust() error = nil, want TrustProject error")
	}
	if !strings.Contains(err.Error(), "trust project") {
		t.Errorf("error = %v, want trust project context", err)
	}
	if errors.Is(err, context.Canceled) {
		t.Errorf("error = %v, must not look cancelled", err)
	}
	if notices := client.notices(); len(notices) != 0 {
		t.Errorf("SessionUpdate calls = %d, want 0", len(notices))
	}
}

func TestBootstrapRPCError(t *testing.T) {
	if err := bootstrapRPCError(nil); err != nil {
		t.Fatalf("bootstrapRPCError(nil) = %v, want nil", err)
	}

	t.Run("wrapped no token", func(t *testing.T) {
		err := bootstrapRPCError(fmt.Errorf("resolve codex auth: %w", oauth.ErrNoToken))
		reqErr := requireBootstrapRPCError(t, err, -32000)
		if reqErr.Message != "Authentication required" {
			t.Errorf("Message = %q, want %q", reqErr.Message, "Authentication required")
		}
	})

	t.Run("provider configuration names preserved", func(t *testing.T) {
		source := errors.New(`invalid config: providers["anthropic"] must set api_key or api_key_env; models.default.provider "anthropic" is not defined in providers`)
		err := bootstrapRPCError(source)
		reqErr := requireBootstrapRPCError(t, err, -32603)
		message := bootstrapRPCErrorMessage(t, reqErr)
		for _, want := range []string{`providers["anthropic"]`, "api_key_env", "models.default.provider", "not defined in providers"} {
			if !strings.Contains(message, want) {
				t.Errorf("error message = %q, want it to contain %q", message, want)
			}
		}
	})

	t.Run("credentials redacted", func(t *testing.T) {
		source := errors.New(`parse base URL "https://alice:sk-supersecret123@example.invalid/v1": Authorization: Bearer abcdefghijklmnop`)
		err := bootstrapRPCError(source)
		reqErr := requireBootstrapRPCError(t, err, -32603)
		message := bootstrapRPCErrorMessage(t, reqErr)
		for _, secret := range []string{"sk-supersecret123", "alice:", "abcdefghijklmnop"} {
			if strings.Contains(message, secret) {
				t.Errorf("error message = %q, must not contain credential %q", message, secret)
			}
		}
		for _, want := range []string{"example.invalid", "[redacted]"} {
			if !strings.Contains(message, want) {
				t.Errorf("error message = %q, want it to contain %q", message, want)
			}
		}
	})

	t.Run("cancellation passes through", func(t *testing.T) {
		source := fmt.Errorf("request project trust permission: %w", context.Canceled)
		got := bootstrapRPCError(source)
		if !errors.Is(got, context.Canceled) {
			t.Fatalf("bootstrapRPCError() = %v, want context.Canceled", got)
		}
		var reqErr *sdk.RequestError
		if errors.As(got, &reqErr) {
			t.Errorf("bootstrapRPCError() = %v, want raw cancellation error", got)
		}
	})
}

func TestTrustChangesMarkdownMasksCredentialBefore(t *testing.T) {
	inspection := config.ProjectInspection{
		ProjectRoot: "/project",
		ConfigPath:  "/project/.steiner/config.yaml",
		Changes: []config.FieldChange{
			{Path: "providers.p.api_key", Before: "old-api-key", After: "${NEW_KEY}", Security: true},
			{Path: "providers.p.env.TOKEN", Before: "(unset)", After: "new-token", Security: true},
			{Path: "sandbox.enabled", Before: "true", After: "false", Security: true},
		},
	}
	markdown := trustChangesMarkdown(inspection)
	for _, secret := range []string{"old-api-key", "new-token"} {
		if strings.Contains(markdown, secret) {
			t.Errorf("trust markdown = %q, must not contain credential %q", markdown, secret)
		}
	}
	for _, want := range []string{
		"- `providers.p.api_key`: `(set)` to `(set)` (security-relevant)",
		"- `providers.p.env.TOKEN`: `(unset)` to `(set)` (security-relevant)",
		"- `sandbox.enabled`: `true` to `false` (security-relevant)",
	} {
		if !strings.Contains(markdown, want) {
			t.Errorf("trust markdown = %q, want it to contain %q", markdown, want)
		}
	}
}

func TestTrustRequestRedactsURLQueryInChanges(t *testing.T) {
	inspection := config.ProjectInspection{
		ProjectRoot: "/project",
		ConfigPath:  "/project/.steiner/config.yaml",
		Changes:     []config.FieldChange{{Path: "providers.example.base_url", Before: "(unset)", After: "https://host/x?token=secret"}},
	}
	markdown := trustChangesMarkdown(inspection)
	if strings.Contains(markdown, "secret") {
		t.Fatalf("trust markdown leaked query value: %s", markdown)
	}
	if !strings.Contains(markdown, "https://host/x?[redacted]") {
		t.Errorf("trust markdown = %q, want redacted URL", markdown)
	}
	if got := redactCredentials("config parse error at https://host/x?key=secret"); strings.Contains(got, "secret") {
		t.Errorf("redacted parse error = %q, contains query value", got)
	}
}

func TestRedactCredentialsJWT(t *testing.T) {
	const jwt = "eyJhbGciOiJIUzI1NiIsInR5cCI6IkpXVCJ9.eyJzdWIiOiIxMjM0NTY3ODkwIiwibmFtZSI6IkpvaG4gRG9lIn0.SflKxwRJSMeKKF2QT4fwpMeJf36POk6yJV_adQssw5c"
	tests := []struct {
		name string
		in   string
		want string
	}{
		{
			name: "config path with invalid value passes through",
			in:   "providers.openai_compat.base_url: invalid",
			want: "providers.openai_compat.base_url: invalid",
		},
		{
			name: "config path required message passes through",
			in:   "models.profiles.work_profile.default_model is required",
			want: "models.profiles.work_profile.default_model is required",
		},
		{
			name: "three-segment dotted name without eyJ passes through",
			in:   "abcdefgh.ijklmnop.qrstuvwx",
			want: "abcdefgh.ijklmnop.qrstuvwx",
		},
		{
			name: "URL query and fragment are redacted",
			in:   "https://u:p@h/x?token=abc&k=v#frag",
			want: "https://[redacted]@h/x?[redacted]",
		},
		{
			name: "markdown query remains fenced",
			in:   "`https://h/x?token=abc`",
			want: "`https://h/x?[redacted]`",
		},
		{
			name: "plain dotted path passes through",
			in:   "providers.example.endpoint",
			want: "providers.example.endpoint",
		},
		{
			name: "realistic jwt is redacted",
			in:   "browser flow failed for " + jwt,
			want: "browser flow failed for [redacted]",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := redactCredentials(tt.in); got != tt.want {
				t.Errorf("redactCredentials(%q) = %q, want %q", tt.in, got, tt.want)
			}
		})
	}
}

func requireBootstrapRPCError(t *testing.T, err error, wantCode int) *sdk.RequestError {
	t.Helper()
	var reqErr *sdk.RequestError
	if !errors.As(err, &reqErr) {
		t.Fatalf("error = %v, want *sdk.RequestError", err)
	}
	if reqErr.Code != wantCode {
		t.Errorf("error code = %d, want %d (err = %v)", reqErr.Code, wantCode, err)
	}
	return reqErr
}

func bootstrapRPCErrorMessage(t *testing.T, reqErr *sdk.RequestError) string {
	t.Helper()
	data, ok := reqErr.Data.(map[string]any)
	if !ok {
		t.Fatalf("error data = %T, want map[string]any", reqErr.Data)
	}
	message, ok := data["error"].(string)
	if !ok {
		t.Fatalf("error data.error = %v, want string", data["error"])
	}
	return message
}
