package acp

import (
	"context"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	sdk "github.com/caelis-labs/acp-go-sdk"

	"github.com/luispabon/steiner/internal/config"
	"github.com/luispabon/steiner/internal/interactive"
	"github.com/luispabon/steiner/internal/modelcatalog"
	"github.com/luispabon/steiner/internal/provider"
	"github.com/luispabon/steiner/internal/session"
)

type recordingClient struct {
	notifCh chan sdk.SessionNotification
}

func newRecordingClient() *recordingClient {
	return &recordingClient{notifCh: make(chan sdk.SessionNotification, 16)}
}

func (c *recordingClient) RequestPermission(context.Context, sdk.RequestPermissionRequest) (sdk.RequestPermissionResponse, error) {
	return sdk.RequestPermissionResponse{}, errors.New("unexpected permission request")
}

func (c *recordingClient) SessionUpdate(_ context.Context, params sdk.SessionNotification) error {
	select {
	case c.notifCh <- params:
	default:
	}
	return nil
}

type testSessionHost struct {
	session  *interactive.Session
	closeErr error
	started  chan struct{}
	release  <-chan struct{}
	closes   atomic.Int32

	mu         sync.Mutex
	lastCtx    context.Context
	lastCtxErr error
}

func (h *testSessionHost) Session() *interactive.Session { return h.session }

func (h *testSessionHost) ModelChoices() []modelcatalog.ModelChoice { return nil }

func (h *testSessionHost) ResolveModel(string) (provider.ResolvedModel, error) {
	return provider.ResolvedModel{}, errors.New("not used")
}

func (h *testSessionHost) Close(ctx context.Context) error {
	h.closes.Add(1)
	h.mu.Lock()
	h.lastCtx = ctx
	h.mu.Unlock()
	if h.started != nil {
		select {
		case h.started <- struct{}{}:
		default:
		}
	}
	if h.release != nil {
		<-h.release
	}
	h.mu.Lock()
	h.lastCtxErr = ctx.Err()
	h.mu.Unlock()
	return h.closeErr
}

func (h *testSessionHost) recordedCloseContext() (context.Context, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.lastCtx, h.lastCtxErr
}

type countingFactory struct {
	calls atomic.Int32
}

func (f *countingFactory) Build(context.Context, SessionSpec) (SessionHost, error) {
	f.calls.Add(1)
	return nil, errors.New("unexpected host build")
}

func startLifecyclePipe(t *testing.T, opts ServerOptions, client sdk.Client) (*sdk.ClientSideConnection, *connection, context.CancelFunc, <-chan error) {
	clientConn, conn, _, cancel, serveDone := startLifecyclePipeWithInputWriter(t, opts, client)
	return clientConn, conn, cancel, serveDone
}

func startLifecyclePipeWithInputWriter(t *testing.T, opts ServerOptions, client sdk.Client) (*sdk.ClientSideConnection, *connection, io.WriteCloser, context.CancelFunc, <-chan error) {
	t.Helper()
	srv := NewServer(opts)
	connCh := make(chan *connection, 1)
	srv.onConnection = func(conn *connection) {
		connCh <- conn
	}
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	ctx, cancel := context.WithCancel(context.Background())
	serveDone := make(chan error, 1)
	go func() {
		serveDone <- srv.Serve(ctx, inR, outW)
	}()
	var conn *connection
	select {
	case conn = <-connCh:
	case <-time.After(testTimeout):
		t.Fatal("Serve did not publish connection state")
	}
	clientConn := sdk.NewClientSideConnection(client, inW, outR)
	t.Cleanup(func() {
		cancel()
		_ = clientConn.Close()
	})
	return clientConn, conn, inW, cancel, serveDone
}

func initializeLifecycleClient(t *testing.T, client *sdk.ClientSideConnection) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), testTimeout)
	defer cancel()
	if _, err := client.Initialize(ctx, sdk.InitializeRequest{
		ProtocolVersion: sdk.ProtocolVersion(sdk.WireProtocolVersion),
	}); err != nil {
		t.Fatalf("Initialize() error = %v", err)
	}
}

func protocolRequestError(t *testing.T, name string, err error, wantCode int) *sdk.RequestError {
	t.Helper()
	var reqErr *sdk.RequestError
	if !errors.As(err, &reqErr) {
		t.Fatalf("%s error = %v, want *sdk.RequestError", name, err)
	}
	if reqErr.Code != wantCode {
		t.Errorf("%s error code = %d, want %d (err = %v)", name, reqErr.Code, wantCode, err)
	}
	return reqErr
}

func requireProtocolError(t *testing.T, name string, err error, wantCode int) {
	t.Helper()
	_ = protocolRequestError(t, name, err, wantCode)
}

func requireSessionError(t *testing.T, name string, err error, wantCode int, id string) {
	t.Helper()
	reqErr := protocolRequestError(t, name, err, wantCode)
	data, ok := reqErr.Data.(map[string]any)
	if !ok {
		t.Fatalf("%s error data = %T, want map[string]any", name, reqErr.Data)
	}
	if data["sessionId"] != id {
		t.Errorf("%s error data.sessionId = %v, want %q", name, data["sessionId"], id)
	}
}

func awaitSessionNotification(t *testing.T, ch <-chan sdk.SessionNotification) sdk.SessionNotification {
	t.Helper()
	deadline := time.After(testTimeout)
	for {
		select {
		case notif := <-ch:
			if notif.Update.AvailableCommandsUpdate != nil {
				continue
			}
			return notif
		case <-deadline:
			t.Fatal("timed out waiting for session notification")
			return sdk.SessionNotification{}
		}
	}
}

func testLifecycleRoot(t *testing.T) (root, rootAlias string) {
	t.Helper()
	isolateHome(t)
	base := t.TempDir()
	root = mustMkdir(t, filepath.Join(base, "project"))
	rootAlias = filepath.Join(base, "project-link")
	mustSymlink(t, root, rootAlias)
	return root, rootAlias
}

func TestLifecycleNewSessionBuildsLazyDescriptor(t *testing.T) {
	root, rootAlias := testLifecycleRoot(t)
	base := filepath.Dir(root)
	extra := mustMkdir(t, filepath.Join(base, "extra"))
	extraAlias := filepath.Join(base, "extra-link")
	mustSymlink(t, extra, extraAlias)
	canonicalRoot := mustEvalSymlinks(t, root)
	canonicalExtra := mustEvalSymlinks(t, extra)

	cfg := config.Config{Paths: config.PathsConfig{BlockedPaths: []string{filepath.Join(base, "blocked")}}}
	var call loadConfigCall
	factory := &countingFactory{}
	opts := ServerOptions{
		Factory:    factory,
		LoadConfig: stubConfigLoader(t, cfg, nil, &call),
	}
	rec := newRecordingClient()
	client, conn, _, _ := startLifecyclePipe(t, opts, rec)
	initializeLifecycleClient(t, client)

	ctx, cancel := context.WithTimeout(context.Background(), testTimeout)
	defer cancel()
	resp, err := client.NewSession(ctx, sdk.NewSessionRequest{
		Cwd:                   rootAlias,
		AdditionalDirectories: []string{extraAlias},
		McpServers: []sdk.McpServer{{Stdio: &sdk.McpServerStdio{
			Name:    "local",
			Command: "mcp-server",
			Args:    []string{"--flag"},
			Env:     []sdk.EnvVariable{{Name: "TOKEN", Value: "secret"}},
		}}},
	})
	if err != nil {
		t.Fatalf("NewSession() error = %v", err)
	}
	if resp.SessionId == "" {
		t.Fatal("NewSession() returned empty sessionId")
	}
	if factory.calls.Load() != 0 {
		t.Errorf("factory Build calls = %d, want 0", factory.calls.Load())
	}
	if call.calls != 1 {
		t.Errorf("LoadConfig calls = %d, want 1", call.calls)
	}
	if call.root != canonicalRoot || call.trust != config.ProjectTrustUntrusted {
		t.Errorf("LoadConfig call = root %q trust %v, want %q untrusted", call.root, call.trust, canonicalRoot)
	}
	desc, ok := conn.registry.lookup(string(resp.SessionId))
	if !ok {
		t.Fatalf("session %q not registered", resp.SessionId)
	}
	if desc.id != string(resp.SessionId) {
		t.Errorf("descriptor ID = %q, want %q", desc.id, resp.SessionId)
	}
	if desc.cwd != canonicalRoot {
		t.Errorf("descriptor cwd = %q, want canonical %q", desc.cwd, canonicalRoot)
	}
	if len(desc.extraRoots) != 1 || desc.extraRoots[0] != canonicalExtra {
		t.Errorf("descriptor extraRoots = %v, want [%s]", desc.extraRoots, canonicalExtra)
	}
	mcp := desc.mcpServers["local"]
	if !mcp.Enabled || mcp.Transport != "stdio" || mcp.Command != "mcp-server" || len(mcp.Args) != 1 || mcp.Args[0] != "--flag" {
		t.Errorf("descriptor MCP local = %+v, want converted stdio declaration", mcp)
	}
	if mcp.Env["TOKEN"] != "secret" {
		t.Errorf("descriptor MCP env = %v, want TOKEN", mcp.Env)
	}
	if desc.configTrust != config.ProjectTrustUntrusted {
		t.Errorf("descriptor trust = %v, want untrusted", desc.configTrust)
	}
	if desc.sessionHost() != nil {
		t.Error("descriptor has a session host after session/new, want lazy nil host")
	}

	_, err = client.NewSession(ctx, sdk.NewSessionRequest{Cwd: filepath.Join(root, "missing"), McpServers: []sdk.McpServer{}})
	requireProtocolError(t, "new session missing cwd", err, -32602)
	if factory.calls.Load() != 0 {
		t.Errorf("factory Build calls after rejected new = %d, want 0", factory.calls.Load())
	}
	if call.calls != 1 {
		t.Errorf("LoadConfig calls after rejected new = %d, want 1", call.calls)
	}
}

func TestLifecycleListFiltersAndRejectsInvalidInput(t *testing.T) {
	base := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	root, rootAlias := testLifecycleRoot(t)
	canonicalRoot := mustEvalSymlinks(t, root)
	otherRoot := mustMkdir(t, filepath.Join(t.TempDir(), "other"))
	store, err := session.NewStore(t.TempDir())
	if err != nil {
		t.Fatalf("NewStore() error = %v", err)
	}
	saveListingEntry(t, store, session.IndexEntry{ID: "a-old", ThreadID: "a-old", ProjectRoot: canonicalRoot, Title: "Old", UpdatedAt: base.Add(-time.Hour)})
	saveListingEntry(t, store, session.IndexEntry{ID: "a-new", ThreadID: "a-new", ProjectRoot: canonicalRoot, Title: "New", UpdatedAt: base})
	saveListingEntry(t, store, session.IndexEntry{ID: "other", ThreadID: "other", ProjectRoot: otherRoot, Title: "Other", UpdatedAt: base})

	client, _, _, _ := startLifecyclePipe(t, ServerOptions{Store: store}, newRecordingClient())
	initializeLifecycleClient(t, client)
	ctx, cancel := context.WithTimeout(context.Background(), testTimeout)
	defer cancel()

	resp, err := client.ListSessions(ctx, sdk.ListSessionsRequest{Cwd: sdk.Ptr(rootAlias)})
	if err != nil {
		t.Fatalf("ListSessions() error = %v", err)
	}
	assertSessionIDs(t, sessionIDs(resp), []string{"a-new", "a-old"})
	for _, info := range resp.Sessions {
		if info.Cwd != canonicalRoot {
			t.Errorf("SessionInfo.Cwd = %q, want canonical %q", info.Cwd, canonicalRoot)
		}
	}

	_, err = client.ListSessions(ctx, sdk.ListSessionsRequest{Cwd: sdk.Ptr(rootAlias), Cursor: sdk.Ptr("!!!")})
	requireProtocolError(t, "list invalid cursor", err, -32602)
	_, err = client.ListSessions(ctx, sdk.ListSessionsRequest{Cwd: sdk.Ptr(filepath.Join(root, "missing"))})
	requireProtocolError(t, "list missing cwd", err, -32602)
	_, err = client.ListSessions(ctx, sdk.ListSessionsRequest{})
	requireProtocolError(t, "list nil cwd", err, -32602)

	nilStoreClient, _, _, _ := startLifecyclePipe(t, ServerOptions{}, newRecordingClient())
	initializeLifecycleClient(t, nilStoreClient)
	_, err = nilStoreClient.ListSessions(ctx, sdk.ListSessionsRequest{Cwd: sdk.Ptr(rootAlias)})
	requireProtocolError(t, "list nil store", err, -32603)
}

func TestLifecycleDeleteRemovesPersistedAndRefusesActive(t *testing.T) {
	base := time.Date(2026, 6, 2, 12, 0, 0, 0, time.UTC)
	root, _ := testLifecycleRoot(t)
	canonicalRoot := mustEvalSymlinks(t, root)
	otherRoot := mustMkdir(t, filepath.Join(t.TempDir(), "other"))
	store, err := session.NewStore(t.TempDir())
	if err != nil {
		t.Fatalf("NewStore() error = %v", err)
	}
	saveListingEntry(t, store, session.IndexEntry{ID: "persisted-old", ThreadID: "persisted-1", ProjectRoot: canonicalRoot, Title: "Old", UpdatedAt: base.Add(-time.Hour)})
	saveListingEntry(t, store, session.IndexEntry{ID: "persisted-1", ThreadID: "persisted-1", ProjectRoot: canonicalRoot, Title: "New", UpdatedAt: base})
	saveListingEntry(t, store, session.IndexEntry{ID: "other", ThreadID: "other", ProjectRoot: otherRoot, Title: "Other", UpdatedAt: base})

	var call loadConfigCall
	opts := ServerOptions{
		Store:      store,
		LoadConfig: stubConfigLoader(t, config.Config{}, nil, &call),
	}
	client, conn, _, _ := startLifecyclePipe(t, opts, newRecordingClient())
	initializeLifecycleClient(t, client)
	ctx, cancel := context.WithTimeout(context.Background(), testTimeout)
	defer cancel()

	if _, err := client.DeleteSession(ctx, sdk.DeleteSessionRequest{SessionId: "persisted-1"}); err != nil {
		t.Fatalf("DeleteSession(persisted-1) error = %v", err)
	}
	remaining, err := store.List()
	if err != nil {
		t.Fatalf("store.List() error = %v", err)
	}
	if len(remaining) != 1 || remaining[0].ID != "other" {
		t.Errorf("remaining sessions = %+v, want only other root record", remaining)
	}
	list, err := client.ListSessions(ctx, sdk.ListSessionsRequest{Cwd: sdk.Ptr(root)})
	if err != nil {
		t.Fatalf("ListSessions() after delete error = %v", err)
	}
	if len(list.Sessions) != 0 {
		t.Errorf("ListSessions() after delete = %v, want empty", sessionIDs(list))
	}
	_, err = client.DeleteSession(ctx, sdk.DeleteSessionRequest{SessionId: "persisted-1"})
	requireSessionError(t, "delete missing", err, -32002, "persisted-1")

	newResp, err := client.NewSession(ctx, sdk.NewSessionRequest{Cwd: root, McpServers: []sdk.McpServer{}})
	if err != nil {
		t.Fatalf("NewSession() error = %v", err)
	}
	activeID := string(newResp.SessionId)
	_, err = client.DeleteSession(ctx, sdk.DeleteSessionRequest{SessionId: newResp.SessionId})
	requireSessionError(t, "delete active", err, -32600, activeID)
	if _, ok := conn.registry.lookup(activeID); !ok {
		t.Fatalf("active session %q detached by refused delete", activeID)
	}
	if _, err := client.CloseSession(ctx, sdk.CloseSessionRequest{SessionId: newResp.SessionId}); err != nil {
		t.Fatalf("CloseSession(active) error = %v", err)
	}
	if _, err := client.DeleteSession(ctx, sdk.DeleteSessionRequest{SessionId: newResp.SessionId}); err == nil {
		t.Fatal("DeleteSession(closed unpersisted) error = nil, want not found")
	} else {
		requireSessionError(t, "delete unknown after close", err, -32002, activeID)
	}
}

func TestLifecycleNilStoreAndUnavailableDependencies(t *testing.T) {
	root, _ := testLifecycleRoot(t)
	client, _, _, _ := startLifecyclePipe(t, ServerOptions{}, newRecordingClient())
	initializeLifecycleClient(t, client)
	ctx, cancel := context.WithTimeout(context.Background(), testTimeout)
	defer cancel()

	_, err := client.ListSessions(ctx, sdk.ListSessionsRequest{Cwd: sdk.Ptr(root)})
	requireProtocolError(t, "list nil store", err, -32603)
	_, err = client.DeleteSession(ctx, sdk.DeleteSessionRequest{SessionId: "session-1"})
	requireProtocolError(t, "delete nil store", err, -32603)
	_, err = client.NewSession(ctx, sdk.NewSessionRequest{Cwd: root, McpServers: []sdk.McpServer{}})
	requireProtocolError(t, "new missing config loader", err, -32603)

	srv := NewServer(ServerOptions{})
	conn := &connection{server: srv}
	if _, err := conn.Initialize(context.Background(), sdk.InitializeRequest{
		ProtocolVersion: sdk.ProtocolVersion(sdk.WireProtocolVersion),
	}); err != nil {
		t.Fatalf("Initialize() error = %v", err)
	}
	if err := conn.registry.insert(&acpSession{id: "no-client"}); err != nil {
		t.Fatalf("insert() error = %v", err)
	}
	_, err = conn.SetSessionTitle(context.Background(), sdk.SetSessionTitleRequest{SessionId: "no-client", Title: "title"})
	requireProtocolError(t, "set_title without client", err, -32603)
}

func TestLifecycleCloseHostAndConcurrentClose(t *testing.T) {
	root, _ := testLifecycleRoot(t)
	store, err := session.NewStore(t.TempDir())
	if err != nil {
		t.Fatalf("NewStore() error = %v", err)
	}
	var call loadConfigCall
	opts := ServerOptions{Store: store, LoadConfig: stubConfigLoader(t, config.Config{}, nil, &call)}
	client, conn, _, _ := startLifecyclePipe(t, opts, newRecordingClient())
	initializeLifecycleClient(t, client)
	ctx, cancel := context.WithTimeout(context.Background(), testTimeout)
	defer cancel()

	newResp, err := client.NewSession(ctx, sdk.NewSessionRequest{Cwd: root, McpServers: []sdk.McpServer{}})
	if err != nil {
		t.Fatalf("NewSession() error = %v", err)
	}
	id := string(newResp.SessionId)
	desc, ok := conn.registry.lookup(id)
	if !ok {
		t.Fatalf("session %q not registered", id)
	}
	release := make(chan struct{})
	var releaseOnce sync.Once
	releaseHost := func() { releaseOnce.Do(func() { close(release) }) }
	defer releaseHost()
	host := &testSessionHost{started: make(chan struct{}, 1), release: release}
	setTestHost(desc, host)

	close1Done := make(chan error, 1)
	go func() {
		_, err := client.CloseSession(ctx, sdk.CloseSessionRequest{SessionId: sdk.SessionId(id)})
		close1Done <- err
	}()
	select {
	case <-host.started:
	case <-time.After(testTimeout):
		t.Fatal("host Close did not start")
	}
	_, err = client.DeleteSession(ctx, sdk.DeleteSessionRequest{SessionId: sdk.SessionId(id)})
	requireSessionError(t, "delete closing", err, -32600, id)

	close2Done := make(chan error, 1)
	go func() {
		_, err := client.CloseSession(ctx, sdk.CloseSessionRequest{SessionId: sdk.SessionId(id)})
		close2Done <- err
	}()
	time.Sleep(20 * time.Millisecond)
	releaseHost()
	if err := <-close1Done; err != nil {
		t.Errorf("first CloseSession() error = %v", err)
	}
	if err := <-close2Done; err != nil {
		requireSessionError(t, "concurrent close after detach", err, -32002, id)
	}
	if got := host.closes.Load(); got != 1 {
		t.Errorf("host Close calls = %d, want 1", got)
	}
	if _, ok := conn.registry.lookup(id); ok {
		t.Errorf("session %q still registered after close", id)
	}
	_, err = client.CloseSession(ctx, sdk.CloseSessionRequest{SessionId: sdk.SessionId(id)})
	requireSessionError(t, "close unknown", err, -32002, id)
}

func TestLifecycleCloseFailureKeepsDescriptor(t *testing.T) {
	root, _ := testLifecycleRoot(t)
	var call loadConfigCall
	opts := ServerOptions{LoadConfig: stubConfigLoader(t, config.Config{}, nil, &call)}
	client, conn, _, _ := startLifecyclePipe(t, opts, newRecordingClient())
	initializeLifecycleClient(t, client)
	ctx, cancel := context.WithTimeout(context.Background(), testTimeout)
	defer cancel()

	newResp, err := client.NewSession(ctx, sdk.NewSessionRequest{Cwd: root, McpServers: []sdk.McpServer{}})
	if err != nil {
		t.Fatalf("NewSession() error = %v", err)
	}
	id := string(newResp.SessionId)
	desc, ok := conn.registry.lookup(id)
	if !ok {
		t.Fatalf("session %q not registered", id)
	}
	host := &testSessionHost{closeErr: errors.New("close failed")}
	setTestHost(desc, host)
	_, err = client.CloseSession(ctx, sdk.CloseSessionRequest{SessionId: sdk.SessionId(id)})
	requireProtocolError(t, "close host error", err, -32603)
	if _, ok := conn.registry.lookup(id); !ok {
		t.Fatalf("session %q detached despite close failure", id)
	}
	host.closeErr = nil
	if _, err := client.CloseSession(ctx, sdk.CloseSessionRequest{SessionId: sdk.SessionId(id)}); err != nil {
		t.Fatalf("retry CloseSession() error = %v", err)
	}
	if got := host.closes.Load(); got != 2 {
		t.Errorf("host Close calls = %d, want 2", got)
	}
}

func TestLifecyclePromptAfterFailedCloseReturnsError(t *testing.T) {
	root, _ := testLifecycleRoot(t)
	var call loadConfigCall
	opts := ServerOptions{LoadConfig: stubConfigLoader(t, config.Config{}, nil, &call)}
	client, conn, _, _ := startLifecyclePipe(t, opts, newRecordingClient())
	initializeLifecycleClient(t, client)
	ctx, cancel := context.WithTimeout(context.Background(), testTimeout)
	defer cancel()

	newResp, err := client.NewSession(ctx, sdk.NewSessionRequest{Cwd: root, McpServers: []sdk.McpServer{}})
	if err != nil {
		t.Fatalf("NewSession() error = %v", err)
	}
	id := string(newResp.SessionId)
	desc, ok := conn.registry.lookup(id)
	if !ok {
		t.Fatalf("session %q not registered", id)
	}
	host := &testSessionHost{}
	setTestHost(desc, host)
	// The first prompt publishes the session protocol. The host has no
	// interactive session, so that prompt itself fails harmlessly.
	_, _ = client.Prompt(ctx, sdk.PromptRequest{SessionId: newResp.SessionId, Prompt: []sdk.ContentBlock{sdk.TextBlock("warm")}})
	if desc.protocolSnapshot() == nil {
		t.Fatal("warm prompt did not publish a session protocol")
	}

	host.closeErr = errors.New("close failed")
	_, err = client.CloseSession(ctx, sdk.CloseSessionRequest{SessionId: sdk.SessionId(id)})
	requireProtocolError(t, "close host error", err, -32603)

	for _, tc := range []struct{ name, text string }{
		{name: "normal prompt", text: "hello"},
		{name: "control command", text: "/stop"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := client.Prompt(ctx, sdk.PromptRequest{SessionId: sdk.SessionId(id), Prompt: []sdk.ContentBlock{sdk.TextBlock(tc.text)}})
			reqErr := protocolRequestError(t, tc.name+" after failed close", err, -32603)
			data, _ := reqErr.Data.(map[string]any)
			message, _ := data["error"].(string)
			if !strings.Contains(message, "failed to close") || !strings.Contains(message, "close the session again") {
				t.Errorf("%s after failed close error data = %q, want close failure guidance", tc.name, message)
			}
		})
	}

	host.closeErr = nil
	if _, err := client.CloseSession(ctx, sdk.CloseSessionRequest{SessionId: sdk.SessionId(id)}); err != nil {
		t.Fatalf("retry CloseSession() error = %v", err)
	}
	if _, ok := conn.registry.lookup(id); ok {
		t.Fatalf("session %q still registered after retried close", id)
	}
	if got := host.closes.Load(); got != 2 {
		t.Errorf("host Close calls = %d, want 2", got)
	}
}

func TestLifecycleDescriptorConcurrentCloseWait(t *testing.T) {
	desc := &acpSession{id: "session"}
	host := &testSessionHost{}
	setTestHost(desc, host)
	firstHost, firstBuild, firstCancel, call, leader := desc.beginClose()
	if !leader || firstHost != host || firstBuild != nil || firstCancel != nil {
		t.Fatalf("first beginClose = (%v, %v, %v, %v), want host, no build, no cancel, and leader", firstHost, firstBuild, firstCancel, leader)
	}
	secondHost, secondBuild, secondCancel, secondCall, secondLeader := desc.beginClose()
	if secondLeader || secondHost != nil || secondBuild != nil || secondCancel != nil || secondCall != call {
		t.Fatalf("second beginClose = (%v, %v, %v, %v, %v), want nil host, nil build, nil cancel, and same call", secondHost, secondBuild, secondCancel, secondCall, secondLeader)
	}
	desc.finishClose(call, nil)
	if secondCall.err != nil {
		t.Errorf("second close error = %v, want nil", secondCall.err)
	}
	if _, _, _, lateCall, lateLeader := desc.beginClose(); lateLeader || lateCall != call {
		t.Fatalf("late beginClose = (%v, %v), want completed call", lateCall, lateLeader)
	}

	failed := &acpSession{id: "failed"}
	_, _, _, failedCall, leader := failed.beginClose()
	if !leader {
		t.Fatal("failed session first beginClose was not leader")
	}
	boom := errors.New("boom")
	failed.finishClose(failedCall, boom)
	if !errors.Is(failedCall.err, boom) {
		t.Errorf("failed close error = %v, want %v", failedCall.err, boom)
	}
	if _, _, _, retryCall, retryLeader := failed.beginClose(); !retryLeader || retryCall == failedCall {
		t.Fatal("failed close did not release reservation for retry")
	}
}

func TestServeCleansUpHostsOnEOFAndShutdown(t *testing.T) {
	tests := []struct {
		name     string
		shutdown bool
	}{
		{name: "peer EOF"},
		{name: "context shutdown", shutdown: true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			root, _ := testLifecycleRoot(t)
			var call loadConfigCall
			opts := ServerOptions{LoadConfig: stubConfigLoader(t, config.Config{}, nil, &call)}
			client, conn, inputWriter, cancel, serveDone := startLifecyclePipeWithInputWriter(t, opts, newRecordingClient())
			initializeLifecycleClient(t, client)
			ctx, reqCancel := context.WithTimeout(context.Background(), testTimeout)
			defer reqCancel()

			newResp, err := client.NewSession(ctx, sdk.NewSessionRequest{Cwd: root, McpServers: []sdk.McpServer{}})
			if err != nil {
				t.Fatalf("NewSession() error = %v", err)
			}
			id := string(newResp.SessionId)
			desc, ok := conn.registry.lookup(id)
			if !ok {
				t.Fatalf("session %q not registered", id)
			}
			host := &testSessionHost{}
			setTestHost(desc, host)

			if tc.shutdown {
				cancel()
			} else if err := inputWriter.Close(); err != nil {
				t.Fatalf("input pipe Close() error = %v", err)
			}
			err = awaitServe(t, serveDone)
			if !tc.shutdown {
				if err := client.Close(); err != nil {
					t.Errorf("client.Close() error = %v", err)
				}
			}
			if tc.shutdown {
				if !errors.Is(err, context.Canceled) {
					t.Errorf("Serve() error = %v, want context.Canceled", err)
				}
			} else if err != nil {
				t.Errorf("Serve() error = %v, want nil", err)
			}
			if got := host.closes.Load(); got != 1 {
				t.Errorf("host Close calls = %d, want 1", got)
			}
			closeCtx, closeCtxErr := host.recordedCloseContext()
			if closeCtx == nil {
				t.Fatal("host Close context = nil")
			}
			if closeCtxErr != nil {
				t.Errorf("host Close context err = %v, want detached", closeCtxErr)
			}
			if _, ok := closeCtx.Deadline(); !ok {
				t.Error("host Close context has no deadline, want bounded cleanup")
			}
			if _, ok := conn.registry.lookup(id); ok {
				t.Errorf("session %q still registered after Serve cleanup", id)
			}
		})
	}
}

func TestLifecycleLateNewSessionRejectedAfterCloseAll(t *testing.T) {
	root, _ := testLifecycleRoot(t)
	var call loadConfigCall
	opts := ServerOptions{LoadConfig: stubConfigLoader(t, config.Config{}, nil, &call)}
	conn := &connection{server: NewServer(opts), hostCtx: context.Background()}
	if _, err := conn.Initialize(context.Background(), sdk.InitializeRequest{
		ProtocolVersion: sdk.ProtocolVersion(sdk.WireProtocolVersion),
	}); err != nil {
		t.Fatalf("Initialize() error = %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), testTimeout)
	defer cancel()

	created, err := conn.NewSession(ctx, sdk.NewSessionRequest{Cwd: root, McpServers: []sdk.McpServer{}})
	if err != nil {
		t.Fatalf("NewSession() error = %v", err)
	}
	id := string(created.SessionId)
	desc, ok := conn.registry.lookup(id)
	if !ok {
		t.Fatalf("session %q not registered", id)
	}
	host := &testSessionHost{}
	setTestHost(desc, host)

	conn.closeAll(ctx)
	if got := host.closes.Load(); got != 1 {
		t.Errorf("drained host Close calls = %d, want 1", got)
	}
	if _, ok := conn.registry.lookup(id); ok {
		t.Errorf("session %q still registered after closeAll", id)
	}

	late, err := conn.NewSession(ctx, sdk.NewSessionRequest{Cwd: root, McpServers: []sdk.McpServer{}})
	if err == nil {
		t.Fatalf("late NewSession() after closeAll succeeded with session %q, want closing error", late.SessionId)
	}
	if late.SessionId != "" {
		t.Errorf("late NewSession() session id = %q, want empty", late.SessionId)
	}
	reqErr := protocolRequestError(t, "late new session", err, -32603)
	data, ok := reqErr.Data.(map[string]any)
	if !ok {
		t.Fatalf("late NewSession() error data = %T, want map[string]any", reqErr.Data)
	}
	message, _ := data["error"].(string)
	if !strings.Contains(message, errSessionClosing.Error()) {
		t.Errorf("late NewSession() error data = %q, want session closing", message)
	}
	if got := conn.registry.drain(); got != nil {
		t.Errorf("registry drain after late NewSession() = %v, want empty", got)
	}
}

func TestLifecycleSetTitleDescriptorAndNotification(t *testing.T) {
	root, _ := testLifecycleRoot(t)
	var call loadConfigCall
	opts := ServerOptions{LoadConfig: stubConfigLoader(t, config.Config{}, nil, &call)}
	rec := newRecordingClient()
	client, conn, _, _ := startLifecyclePipe(t, opts, rec)
	initializeLifecycleClient(t, client)
	ctx, cancel := context.WithTimeout(context.Background(), testTimeout)
	defer cancel()

	newResp, err := client.NewSession(ctx, sdk.NewSessionRequest{Cwd: root, McpServers: []sdk.McpServer{}})
	if err != nil {
		t.Fatalf("NewSession() error = %v", err)
	}
	id := string(newResp.SessionId)
	desc, ok := conn.registry.lookup(id)
	if !ok {
		t.Fatalf("session %q not registered", id)
	}
	resp, err := client.SetSessionTitle(ctx, sdk.SetSessionTitleRequest{SessionId: newResp.SessionId, Title: "  Hello\n  world  "})
	if err != nil {
		t.Fatalf("SetSessionTitle() error = %v", err)
	}
	if resp.Title != "Hello world" {
		t.Errorf("SetSessionTitle() title = %q, want %q", resp.Title, "Hello world")
	}
	if got := desc.titleValue(); got != "Hello world" {
		t.Errorf("descriptor title = %q, want %q", got, "Hello world")
	}
	notif := awaitSessionNotification(t, rec.notifCh)
	if string(notif.SessionId) != id {
		t.Errorf("session update id = %q, want %q", notif.SessionId, id)
	}
	if notif.Update.SessionInfoUpdate == nil {
		t.Fatalf("session update = %+v, want session info update", notif.Update)
	}
	if title := notif.Update.SessionInfoUpdate.Title; title == nil || *title != "Hello world" {
		t.Errorf("session info update title = %v, want %q", title, "Hello world")
	}

	_, err = client.SetSessionTitle(ctx, sdk.SetSessionTitleRequest{SessionId: newResp.SessionId, Title: " \n\t "})
	requireProtocolError(t, "set_title blank", err, -32602)
	if got := desc.titleValue(); got != "Hello world" {
		t.Errorf("descriptor title after blank set_title = %q, want unchanged", got)
	}
	select {
	case extra := <-rec.notifCh:
		if extra.Update.AvailableCommandsUpdate == nil {
			t.Errorf("unexpected notification after blank set_title: %+v", extra)
		}
	default:
	}

	_, err = client.SetSessionTitle(ctx, sdk.SetSessionTitleRequest{SessionId: "missing", Title: "valid"})
	requireSessionError(t, "set_title unknown", err, -32002, "missing")
}

func TestLifecycleSetTitleUpdateUsesSinkWhenProtocolExists(t *testing.T) {
	direct := &fakeUpdateClient{}
	queued := &fakeUpdateClient{}
	conn := &connection{client: direct}
	conn.caps.Store(&clientCapabilities{})
	sess := &acpSession{id: "title-session"}
	if err := conn.registry.insert(sess); err != nil {
		t.Fatalf("registry.insert() error = %v", err)
	}
	sink := newTestUpdateSink(t, updateSinkOptions{client: queued, sessionID: "title-session"})
	sess.proto = &sessionProtocol{
		sessionID: "title-session",
		own:       newPromptOwnership(promptOwnershipConfig{}),
		sink:      sink,
	}
	ctx, cancel := context.WithTimeout(context.Background(), testTimeout)
	defer cancel()

	resp, err := conn.SetSessionTitle(ctx, sdk.SetSessionTitleRequest{SessionId: "title-session", Title: "Queued title"})
	if err != nil {
		t.Fatalf("SetSessionTitle() error = %v", err)
	}
	if resp.Title != "Queued title" {
		t.Errorf("SetSessionTitle() title = %q, want %q", resp.Title, "Queued title")
	}
	flushUpdateSink(t, sink)
	if got := direct.recorded(); len(got) != 0 {
		t.Errorf("direct client updates = %+v, want none when the protocol sink exists", got)
	}
	notifications := queued.recorded()
	if len(notifications) != 1 {
		t.Fatalf("sink client updates = %+v, want one session_info_update", notifications)
	}
	if notifications[0].SessionId != "title-session" {
		t.Errorf("sink update session = %q, want title-session", notifications[0].SessionId)
	}
	info := notifications[0].Update.SessionInfoUpdate
	if info == nil || info.Title == nil || *info.Title != "Queued title" {
		t.Errorf("sink update = %+v, want session_info_update title %q", notifications[0].Update, "Queued title")
	}
}

func TestLifecycleSetTitleLoadedSessionPersists(t *testing.T) {
	root, _ := testLifecycleRoot(t)
	store, err := session.NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	record := session.Session{ID: "loaded-title", ThreadID: "thread", ProjectRoot: root, Title: "old", UpdatedAt: time.Now().Add(-time.Minute)}
	if err := store.Save(record); err != nil {
		t.Fatal(err)
	}
	var call loadConfigCall
	opts := ServerOptions{Store: store, LoadConfig: stubConfigLoader(t, config.Config{}, nil, &call)}
	rec := newRecordingClient()
	client, conn, _, _ := startLifecyclePipe(t, opts, rec)
	initializeLifecycleClient(t, client)
	ctx, cancel := context.WithTimeout(context.Background(), testTimeout)
	defer cancel()
	desc, err := newSessionDescriptor(opts, "loaded-title", root, nil, []sdk.McpServer{})
	if err != nil {
		t.Fatal(err)
	}
	desc.setResumeSessionID(record.ID)
	if err := conn.registry.insert(desc); err != nil {
		t.Fatal(err)
	}
	resp, err := client.SetSessionTitle(ctx, sdk.SetSessionTitleRequest{SessionId: "loaded-title", Title: " Renamed\n session "})
	if err != nil {
		t.Fatalf("SetSessionTitle() error = %v", err)
	}
	if resp.Title != "Renamed session" {
		t.Errorf("response title = %q, want Renamed session", resp.Title)
	}
	got, err := store.Load(record.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Title != resp.Title {
		t.Errorf("persisted title = %q, response title = %q", got.Title, resp.Title)
	}
	if got.ThreadID != record.ThreadID || got.ProjectRoot != record.ProjectRoot {
		t.Errorf("title update changed preserved fields: %+v", got)
	}
	if desc.titleValue() != resp.Title {
		t.Errorf("descriptor title = %q, want %q", desc.titleValue(), resp.Title)
	}
}

func TestLifecycleSetTitleBuiltSessionPersists(t *testing.T) {
	root, _ := testLifecycleRoot(t)
	store, err := session.NewStore(t.TempDir())
	if err != nil {
		t.Fatalf("NewStore() error = %v", err)
	}
	live, err := interactive.NewSession(interactive.Dependencies{
		SessionStore: store,
		WorkDir:      root,
		Config: config.Config{Models: config.ModelsConfig{
			Effective:   config.EffectiveModelAssignments{DefaultModel: "test"},
			Definitions: map[string]config.ModelConfig{"test": {ID: "test-model"}},
		}},
	})
	if err != nil {
		t.Fatalf("interactive.NewSession() error = %v", err)
	}
	t.Cleanup(func() { live.Close(context.Background()) })

	var call loadConfigCall
	opts := ServerOptions{Store: store, LoadConfig: stubConfigLoader(t, config.Config{}, nil, &call)}
	rec := newRecordingClient()
	client, conn, _, _ := startLifecyclePipe(t, opts, rec)
	initializeLifecycleClient(t, client)
	ctx, cancel := context.WithTimeout(context.Background(), testTimeout)
	defer cancel()

	newResp, err := client.NewSession(ctx, sdk.NewSessionRequest{Cwd: root, McpServers: []sdk.McpServer{}})
	if err != nil {
		t.Fatalf("NewSession() error = %v", err)
	}
	id := string(newResp.SessionId)
	desc, ok := conn.registry.lookup(id)
	if !ok {
		t.Fatalf("session %q not registered", id)
	}
	setTestHost(desc, &testSessionHost{session: live})

	resp, err := client.SetSessionTitle(ctx, sdk.SetSessionTitleRequest{SessionId: newResp.SessionId, Title: "  Renamed\nSession  "})
	if err != nil {
		t.Fatalf("SetSessionTitle() error = %v", err)
	}
	if resp.Title != "Renamed Session" {
		t.Errorf("SetSessionTitle() title = %q, want %q", resp.Title, "Renamed Session")
	}
	if got := desc.titleValue(); got != "Renamed Session" {
		t.Errorf("descriptor title = %q, want %q", got, "Renamed Session")
	}
	if got := live.SessionTitle(); got != "Renamed Session" {
		t.Errorf("live session title = %q, want %q", got, "Renamed Session")
	}
	saved, err := store.Load(live.SessionID())
	if err != nil {
		t.Fatalf("store.Load() error = %v", err)
	}
	if saved.Title != "Renamed Session" {
		t.Errorf("persisted title = %q, want %q", saved.Title, "Renamed Session")
	}
	notif := awaitSessionNotification(t, rec.notifCh)
	if notif.Update.SessionInfoUpdate == nil || notif.Update.SessionInfoUpdate.Title == nil ||
		*notif.Update.SessionInfoUpdate.Title != "Renamed Session" {
		t.Errorf("session info update = %+v, want title %q", notif.Update, "Renamed Session")
	}
}

func TestSessionRegistryDeleteReservation(t *testing.T) {
	var reg sessionRegistry
	if err := reg.reserveDelete("session-1"); err != nil {
		t.Fatalf("reserveDelete() error = %v", err)
	}
	if err := reg.reserveDelete("session-1"); !errors.Is(err, errSessionDeleting) {
		t.Fatalf("second reserveDelete() error = %v, want errSessionDeleting", err)
	}
	if err := reg.insert(registrySession("session-1")); !errors.Is(err, errSessionDeleting) {
		t.Fatalf("insert during delete reservation error = %v, want errSessionDeleting", err)
	}
	reg.releaseDelete("session-1")
	reg.releaseDelete("session-1")
	active := registrySession("session-1")
	if err := reg.insert(active); err != nil {
		t.Fatalf("insert after release error = %v", err)
	}
	if err := reg.reserveDelete("session-1"); !errors.Is(err, errSessionActive) {
		t.Fatalf("reserveDelete(active) error = %v, want errSessionActive", err)
	}
	if got, ok := reg.lookup("session-1"); !ok || got != active {
		t.Fatalf("active session after refused delete = (%v, %v), want original", got, ok)
	}
}

func TestSessionRegistryDeleteReservationRacesInsert(t *testing.T) {
	for i := 0; i < 100; i++ {
		var reg sessionRegistry
		id := fmt.Sprintf("session-%d", i)
		start := make(chan struct{})
		var (
			wg        sync.WaitGroup
			deleteErr error
			insertErr error
		)
		wg.Add(2)
		go func() {
			defer wg.Done()
			<-start
			deleteErr = reg.reserveDelete(id)
		}()
		go func() {
			defer wg.Done()
			<-start
			insertErr = reg.insert(registrySession(id))
		}()
		close(start)
		wg.Wait()
		switch {
		case deleteErr == nil:
			if !errors.Is(insertErr, errSessionDeleting) {
				t.Fatalf("iteration %d: delete won, insert error = %v, want errSessionDeleting", i, insertErr)
			}
			reg.releaseDelete(id)
		case insertErr == nil:
			if !errors.Is(deleteErr, errSessionActive) {
				t.Fatalf("iteration %d: insert won, delete error = %v, want errSessionActive", i, deleteErr)
			}
		default:
			t.Fatalf("iteration %d: both failed, delete=%v insert=%v", i, deleteErr, insertErr)
		}
	}
}
