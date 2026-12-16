package acp

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	sdk "github.com/caelis-labs/acp-go-sdk"
)

const testTimeout = 5 * time.Second

type stubClient struct{}

func (stubClient) RequestPermission(context.Context, sdk.RequestPermissionRequest) (sdk.RequestPermissionResponse, error) {
	return sdk.RequestPermissionResponse{}, errors.New("unexpected permission request")
}

func (stubClient) SessionUpdate(context.Context, sdk.SessionNotification) error {
	return errors.New("unexpected session update")
}

func startPipeServer(t *testing.T, opts ServerOptions) (*sdk.ClientSideConnection, context.CancelFunc, <-chan error) {
	t.Helper()
	srv := NewServer(opts)
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	ctx, cancel := context.WithCancel(context.Background())
	serveDone := make(chan error, 1)
	go func() {
		serveDone <- srv.Serve(ctx, inR, outW)
	}()
	client := sdk.NewClientSideConnection(stubClient{}, inW, outR)
	t.Cleanup(func() {
		cancel()
		_ = client.Close()
	})
	return client, cancel, serveDone
}

func awaitServe(t *testing.T, serveDone <-chan error) error {
	t.Helper()
	select {
	case err := <-serveDone:
		return err
	case <-time.After(testTimeout):
		t.Fatal("Server.Serve did not return")
		return nil
	}
}

func TestServeInitializeAndShutdown(t *testing.T) {
	client, _, serveDone := startPipeServer(t, ServerOptions{Version: "9.9.9-test"})

	ctx, cancel := context.WithTimeout(context.Background(), testTimeout)
	defer cancel()
	resp, err := client.Initialize(ctx, sdk.InitializeRequest{
		ProtocolVersion: sdk.ProtocolVersion(sdk.WireProtocolVersion),
		ClientInfo:      &sdk.Implementation{Name: "test-client", Version: "1.0.0"},
		ClientCapabilities: sdk.ClientCapabilities{
			Fs:        sdk.FileSystemCapabilities{ReadTextFile: true, WriteTextFile: true},
			Subagents: &sdk.SubagentCapabilities{},
			Session: &sdk.ClientSessionCapabilities{
				Compaction: &sdk.CompactionCapabilities{},
				Notices:    &sdk.NoticeCapabilities{},
			},
		},
	})
	if err != nil {
		t.Fatalf("Initialize() error = %v", err)
	}

	if resp.ProtocolVersion != sdk.ProtocolVersion(sdk.WireProtocolVersion) {
		t.Errorf("ProtocolVersion = %d, want %d", resp.ProtocolVersion, sdk.WireProtocolVersion)
	}
	if resp.AgentInfo == nil {
		t.Fatal("AgentInfo = nil, want agent metadata")
	} else {
		if resp.AgentInfo.Name != "steiner" {
			t.Errorf("AgentInfo.Name = %q, want %q", resp.AgentInfo.Name, "steiner")
		}
		if resp.AgentInfo.Title == nil || *resp.AgentInfo.Title != "Steiner" {
			t.Errorf("AgentInfo.Title = %v, want %q", resp.AgentInfo.Title, "Steiner")
		}
		if resp.AgentInfo.Version != "9.9.9-test" {
			t.Errorf("AgentInfo.Version = %q, want %q", resp.AgentInfo.Version, "9.9.9-test")
		}
	}
	if !resp.AgentCapabilities.LoadSession {
		t.Error("AgentCapabilities.LoadSession = false, want true")
	}
	prompts := resp.AgentCapabilities.PromptCapabilities
	if !prompts.Image || prompts.Audio || !prompts.EmbeddedContext {
		t.Errorf("PromptCapabilities = %+v, want image and embeddedContext only", prompts)
	}
	mcp := resp.AgentCapabilities.McpCapabilities
	if !mcp.Http || mcp.Sse {
		t.Errorf("McpCapabilities = %+v, want http only", mcp)
	}
	sessions := resp.AgentCapabilities.SessionCapabilities
	if sessions.AdditionalDirectories == nil || sessions.Close == nil || sessions.Delete == nil ||
		sessions.List == nil || sessions.Title == nil {
		t.Errorf("SessionCapabilities = %+v, want additionalDirectories, close, delete, list, and title", sessions)
	}
	if sessions.Resume != nil || sessions.SystemPrompt != nil {
		t.Errorf("SessionCapabilities = %+v, want resume and systemPrompt unadvertised", sessions)
	}
	auth := resp.AgentCapabilities.Auth
	if auth.Logout != nil || auth.Status != nil {
		t.Errorf("AgentCapabilities.Auth = %+v, want none advertised", auth)
	}
	if len(resp.AuthMethods) != 0 {
		t.Errorf("AuthMethods = %+v, want none advertised", resp.AuthMethods)
	}

	if err := client.Close(); err != nil {
		t.Fatalf("client.Close() error = %v", err)
	}
	if err := awaitServe(t, serveDone); err != nil {
		t.Errorf("Serve() error = %v, want nil after peer EOF", err)
	}
}

func TestServeRejectsRequestsBeforeInitialize(t *testing.T) {
	client, _, serveDone := startPipeServer(t, ServerOptions{Version: "9.9.9-test"})

	assertCode := func(name string, err error, want int) {
		t.Helper()
		var reqErr *sdk.RequestError
		if !errors.As(err, &reqErr) {
			t.Fatalf("%s error = %v, want *acp.RequestError", name, err)
		}
		if reqErr.Code != want {
			t.Errorf("%s error code = %d, want %d (err = %v)", name, reqErr.Code, want, err)
		}
	}

	ctx, cancel := context.WithTimeout(context.Background(), testTimeout)
	defer cancel()
	_, err := client.NewSession(ctx, sdk.NewSessionRequest{Cwd: "/tmp/project", McpServers: []sdk.McpServer{}})
	assertCode("session/new", err, -32600)

	_, err = client.LoadSession(ctx, sdk.LoadSessionRequest{SessionId: "session-1", Cwd: "/tmp/project", McpServers: []sdk.McpServer{}})
	assertCode("session/load", err, -32600)

	_, err = client.Prompt(ctx, sdk.PromptRequest{
		SessionId: "session-1",
		Prompt:    []sdk.ContentBlock{sdk.TextBlock("hello")},
	})
	assertCode("session/prompt", err, -32600)

	cwd := t.TempDir()
	_, err = client.ListSessions(ctx, sdk.ListSessionsRequest{Cwd: sdk.Ptr(cwd)})
	assertCode("session/list", err, -32600)

	_, err = client.CloseSession(ctx, sdk.CloseSessionRequest{SessionId: "session-1"})
	assertCode("session/close", err, -32600)

	_, err = client.DeleteSession(ctx, sdk.DeleteSessionRequest{SessionId: "session-1"})
	assertCode("session/delete", err, -32600)

	_, err = client.SetSessionTitle(ctx, sdk.SetSessionTitleRequest{SessionId: "session-1", Title: "renamed"})
	assertCode("session/set_title", err, -32600)

	if err := client.Close(); err != nil {
		t.Fatalf("client.Close() error = %v", err)
	}
	if err := awaitServe(t, serveDone); err != nil {
		t.Errorf("Serve() error = %v, want nil after peer EOF", err)
	}
}

func TestServeClosesSessionsDuringPanicUnwind(t *testing.T) {
	host := &testSessionHost{}
	srv := NewServer(ServerOptions{})
	srv.onConnection = func(conn *connection) {
		desc := &acpSession{id: "panic-session"}
		setTestHost(desc, host)
		if err := conn.registry.insert(desc); err != nil {
			t.Fatalf("insert session: %v", err)
		}
		panic("serve panic")
	}

	var recovered any
	func() {
		defer func() { recovered = recover() }()
		_ = srv.Serve(context.Background(), strings.NewReader(""), io.Discard)
	}()
	if recovered != "serve panic" {
		t.Fatalf("Serve panic = %v, want %q", recovered, "serve panic")
	}
	if got := host.closes.Load(); got != 1 {
		t.Errorf("host Close calls after Serve panic = %d, want 1", got)
	}
}

func TestServeReturnsContextCauseOnCancel(t *testing.T) {
	client, cancel, serveDone := startPipeServer(t, ServerOptions{Version: "9.9.9-test"})

	ctx, initCancel := context.WithTimeout(context.Background(), testTimeout)
	defer initCancel()
	if _, err := client.Initialize(ctx, sdk.InitializeRequest{
		ProtocolVersion: sdk.ProtocolVersion(sdk.WireProtocolVersion),
	}); err != nil {
		t.Fatalf("Initialize() error = %v", err)
	}

	cancel()
	if err := awaitServe(t, serveDone); !errors.Is(err, context.Canceled) {
		t.Errorf("Serve() error = %v, want context.Canceled", err)
	}
}

func TestInitializeStoresClientCapabilities(t *testing.T) {
	tests := []struct {
		name string
		caps sdk.ClientCapabilities
		want clientCapabilities
	}{
		{
			name: "none",
			caps: sdk.ClientCapabilities{},
		},
		{
			name: "all",
			caps: sdk.ClientCapabilities{
				Fs:        sdk.FileSystemCapabilities{ReadTextFile: true, WriteTextFile: true},
				Subagents: &sdk.SubagentCapabilities{},
				Session: &sdk.ClientSessionCapabilities{
					Compaction: &sdk.CompactionCapabilities{},
					Notices:    &sdk.NoticeCapabilities{},
				},
			},
			want: clientCapabilities{
				readTextFile:  true,
				writeTextFile: true,
				subagents:     true,
				compaction:    true,
				notices:       true,
			},
		},
		{
			name: "read only",
			caps: sdk.ClientCapabilities{Fs: sdk.FileSystemCapabilities{ReadTextFile: true}},
			want: clientCapabilities{readTextFile: true},
		},
		{
			name: "compaction only",
			caps: sdk.ClientCapabilities{Session: &sdk.ClientSessionCapabilities{Compaction: &sdk.CompactionCapabilities{}}},
			want: clientCapabilities{compaction: true},
		},
		{
			name: "notices only",
			caps: sdk.ClientCapabilities{Session: &sdk.ClientSessionCapabilities{Notices: &sdk.NoticeCapabilities{}}},
			want: clientCapabilities{notices: true},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var logs bytes.Buffer
			srv := NewServer(ServerOptions{
				Version: "9.9.9-test",
				Logger:  slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug})),
			})
			conn := &connection{server: srv}
			if _, ok := conn.capabilities(); ok {
				t.Fatal("capabilities reported before initialize")
			}
			if _, err := conn.Initialize(context.Background(), sdk.InitializeRequest{
				ProtocolVersion:    sdk.ProtocolVersion(sdk.WireProtocolVersion),
				ClientCapabilities: tc.caps,
			}); err != nil {
				t.Fatalf("Initialize() error = %v", err)
			}
			got, ok := conn.capabilities()
			if !ok {
				t.Fatal("capabilities not stored by initialize")
			}
			if got != tc.want {
				t.Errorf("stored capabilities = %+v, want %+v", got, tc.want)
			}
			if !strings.Contains(logs.String(), "acp client initialized") {
				t.Errorf("initialize did not log through injected logger; logs = %q", logs.String())
			}
		})
	}
}

func TestInitializeCapabilitiesRaceSafe(t *testing.T) {
	srv := NewServer(ServerOptions{Version: "9.9.9-test"})
	conn := &connection{server: srv}

	var wg sync.WaitGroup
	errCh := make(chan error, 8)
	for range 8 {
		wg.Add(2)
		go func() {
			defer wg.Done()
			_, _ = conn.capabilities()
		}()
		go func() {
			defer wg.Done()
			_, err := conn.Initialize(context.Background(), sdk.InitializeRequest{
				ProtocolVersion:    sdk.ProtocolVersion(sdk.WireProtocolVersion),
				ClientCapabilities: sdk.ClientCapabilities{Fs: sdk.FileSystemCapabilities{ReadTextFile: true}},
			})
			if err != nil {
				errCh <- err
			}
		}()
	}
	wg.Wait()
	close(errCh)
	for err := range errCh {
		t.Errorf("Initialize() error = %v", err)
	}

	caps, ok := conn.capabilities()
	if !ok || !caps.readTextFile {
		t.Errorf("capabilities = %+v, ok = %v; want stored read capability", caps, ok)
	}
}
