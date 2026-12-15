package acp

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	sdk "github.com/caelis-labs/acp-go-sdk"

	"github.com/luispabon/steiner/internal/config"
	"github.com/luispabon/steiner/internal/interactive"
	"github.com/luispabon/steiner/internal/oauth"
	"github.com/luispabon/steiner/internal/output"
	"github.com/luispabon/steiner/internal/session"
)

type bootstrapTestEventSink struct{}

func (*bootstrapTestEventSink) Emit(output.Event) {}

type bootstrapScriptedFactory struct {
	mu    sync.Mutex
	specs []SessionSpec
	ctxs  []context.Context
	build func(ctx context.Context, call int, spec SessionSpec) (SessionHost, error)
}

func (f *bootstrapScriptedFactory) Build(ctx context.Context, spec SessionSpec) (SessionHost, error) {
	f.mu.Lock()
	f.specs = append(f.specs, spec)
	f.ctxs = append(f.ctxs, ctx)
	call := len(f.specs)
	build := f.build
	f.mu.Unlock()
	if build == nil {
		return nil, errors.New("unexpected session host build")
	}
	return build(ctx, call, spec)
}

func (f *bootstrapScriptedFactory) callCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.specs)
}

func (f *bootstrapScriptedFactory) specAt(i int) SessionSpec {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.specs[i]
}

func (f *bootstrapScriptedFactory) ctxAt() context.Context {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.ctxs[0]
}

type bootstrapPermissionCall struct {
	ctx context.Context
	req sdk.RequestPermissionRequest
}

type bootstrapPermissionClient struct {
	mu            sync.Mutex
	calls         []bootstrapPermissionCall
	notifications []sdk.SessionNotification
	started       chan struct{}
	handler       func(ctx context.Context, call int) (sdk.RequestPermissionResponse, error)
}

func (c *bootstrapPermissionClient) RequestPermission(ctx context.Context, req sdk.RequestPermissionRequest) (sdk.RequestPermissionResponse, error) {
	c.mu.Lock()
	c.calls = append(c.calls, bootstrapPermissionCall{ctx: ctx, req: req})
	call := len(c.calls)
	handler := c.handler
	started := c.started
	c.mu.Unlock()
	if started != nil {
		select {
		case started <- struct{}{}:
		default:
		}
	}
	if handler == nil {
		return sdk.RequestPermissionResponse{}, errors.New("unexpected permission request")
	}
	return handler(ctx, call)
}

func (c *bootstrapPermissionClient) SessionUpdate(_ context.Context, params sdk.SessionNotification) error {
	c.mu.Lock()
	c.notifications = append(c.notifications, params)
	c.mu.Unlock()
	return nil
}

func (*bootstrapPermissionClient) ReadTextFile(context.Context, sdk.ReadTextFileRequest) (sdk.ReadTextFileResponse, error) {
	return sdk.ReadTextFileResponse{}, errors.New("unexpected read")
}

func (*bootstrapPermissionClient) WriteTextFile(context.Context, sdk.WriteTextFileRequest) (sdk.WriteTextFileResponse, error) {
	return sdk.WriteTextFileResponse{}, errors.New("unexpected write")
}

func (c *bootstrapPermissionClient) permissionCallCount() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.calls)
}

func (c *bootstrapPermissionClient) noticeCount() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.notifications)
}

func newBootstrapSession(t *testing.T, id string) (*acpSession, string) {
	t.Helper()
	isolateHome(t)
	root := mustMkdir(t, filepath.Join(t.TempDir(), "project"))
	return &acpSession{id: id, cwd: mustEvalSymlinks(t, root)}, mustEvalSymlinks(t, root)
}

func newBootstrapInteractiveSession(t *testing.T) *interactive.Session {
	t.Helper()
	live, err := interactive.NewSession(interactive.Dependencies{BaseEvents: output.NoopSink{}})
	if err != nil {
		t.Fatalf("interactive.NewSession() error = %v", err)
	}
	return live
}

func liveBootstrapContext(t *testing.T) context.Context {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	return ctx
}

func newBootstrapConnection(t *testing.T, opts ServerOptions, client clientConn) *connection {
	t.Helper()
	conn := &connection{server: NewServer(opts), hostCtx: liveBootstrapContext(t), client: client}
	if _, err := conn.Initialize(context.Background(), sdk.InitializeRequest{
		ProtocolVersion: sdk.ProtocolVersion(sdk.WireProtocolVersion),
	}); err != nil {
		t.Fatalf("Initialize() error = %v", err)
	}
	return conn
}

func awaitBootstrapError(t *testing.T, ch <-chan error, name string) error {
	t.Helper()
	select {
	case err := <-ch:
		return err
	case <-time.After(testTimeout):
		t.Fatalf("timed out waiting for %s", name)
		return nil
	}
}

func TestEnsureHostLazyAndBuildsExactSpec(t *testing.T) {
	sess, canonicalRoot := newBootstrapSession(t, "bootstrap-spec")
	extraBase := t.TempDir()
	extraA := mustEvalSymlinks(t, mustMkdir(t, filepath.Join(extraBase, "extra-a")))
	extraB := mustEvalSymlinks(t, mustMkdir(t, filepath.Join(extraBase, "extra-b")))
	wantExtras := []string{extraA, extraB}

	originalMCP := func() map[string]config.MCPServerConfig {
		return map[string]config.MCPServerConfig{
			"local": {
				Enabled:      true,
				Transport:    "stdio",
				Command:      "mcp-server",
				Args:         []string{"--flag"},
				Env:          map[string]string{"TOKEN": "env-secret"},
				AllowedTools: []string{"read"},
				BlockedTools: []string{"bash"},
				SubAgents:    []string{"worker"},
			},
			"remote": {
				Enabled:   true,
				Transport: "http",
				URL:       "https://mcp.example.test/v1",
				Headers:   map[string]string{"Authorization": "Bearer header-secret"},
			},
		}
	}
	sess.extraRoots = slices.Clone(wantExtras)
	sess.mcpServers = originalMCP()
	sess.setTitle("Pending title")
	sess.setResumeSessionID("resume-1")

	live := newBootstrapInteractiveSession(t)
	host := &testSessionHost{session: live}
	factory := &bootstrapScriptedFactory{build: func(context.Context, int, SessionSpec) (SessionHost, error) {
		return host, nil
	}}
	opts := ServerOptions{Factory: factory, TrustProcessWide: true}
	client := &bootstrapPermissionClient{}
	sink := &bootstrapTestEventSink{}
	ctx, cancel := context.WithTimeout(context.Background(), testTimeout)
	defer cancel()

	got, err := sess.ensureHost(ctx, liveBootstrapContext(t), opts, client, sink)
	if err != nil {
		t.Fatalf("ensureHost() error = %v", err)
	}
	if got != host {
		t.Errorf("ensureHost() host = %v, want %p", got, host)
	}
	if factory.callCount() != 1 {
		t.Fatalf("factory Build calls = %d, want 1", factory.callCount())
	}
	if client.permissionCallCount() != 0 {
		t.Errorf("RequestPermission calls = %d, want 0", client.permissionCallCount())
	}
	spec := factory.specAt(0)
	if spec.ProjectRoot != canonicalRoot {
		t.Errorf("ProjectRoot = %q, want %q", spec.ProjectRoot, canonicalRoot)
	}
	if !slices.Equal(spec.ExtraRoots, wantExtras) {
		t.Errorf("ExtraRoots = %v, want %v", spec.ExtraRoots, wantExtras)
	}
	if !reflect.DeepEqual(spec.MCPServers, originalMCP()) {
		t.Errorf("MCPServers = %#v, want %#v", spec.MCPServers, originalMCP())
	}
	if spec.ConfigTrust != config.ProjectTrustTrusted {
		t.Errorf("ConfigTrust = %v, want trusted", spec.ConfigTrust)
	}
	if spec.ToolEnvOptions != nil {
		t.Errorf("ToolEnvOptions = %v, want nil", spec.ToolEnvOptions)
	}
	if spec.Events != output.EventSink(sink) {
		t.Errorf("Events = %v, want the supplied sink", spec.Events)
	}
	if spec.ThreadID != sess.id {
		t.Errorf("ThreadID = %q, want descriptor id %q", spec.ThreadID, sess.id)
	}
	if spec.ResumeSessionID != "resume-1" {
		t.Errorf("ResumeSessionID = %q, want resume-1", spec.ResumeSessionID)
	}
	if got := live.SessionTitle(); got != "Pending title" {
		t.Errorf("live session title = %q, want pending descriptor title", got)
	}
	if sess.sessionHost() != host {
		t.Errorf("descriptor sessionHost = %v, want published host", sess.sessionHost())
	}

	spec.ExtraRoots[0] = "/mutated"
	local := spec.MCPServers["local"]
	local.Args[0] = "--mutated"
	local.Env["TOKEN"] = "mutated"
	local.AllowedTools[0] = "mutated"
	local.BlockedTools[0] = "mutated"
	local.SubAgents[0] = "mutated"
	spec.MCPServers["local"] = local
	remote := spec.MCPServers["remote"]
	remote.Headers["Authorization"] = "mutated"
	spec.MCPServers["remote"] = remote
	delete(spec.MCPServers, "remote")
	if !slices.Equal(sess.extraRoots, wantExtras) {
		t.Errorf("descriptor extraRoots mutated through spec: %v", sess.extraRoots)
	}
	if !reflect.DeepEqual(sess.mcpServers, originalMCP()) {
		t.Errorf("descriptor MCP config mutated through spec: %#v", sess.mcpServers)
	}

	reused, err := sess.ensureHost(ctx, liveBootstrapContext(t), opts, client, sink)
	if err != nil {
		t.Fatalf("second ensureHost() error = %v", err)
	}
	if reused != host {
		t.Errorf("second ensureHost() host = %v, want reused %p", reused, host)
	}
	if factory.callCount() != 1 {
		t.Errorf("factory Build calls after reuse = %d, want 1", factory.callCount())
	}
}

func TestEnsureHostSingleFlightAndFollowerCancel(t *testing.T) {
	sess, _ := newBootstrapSession(t, "bootstrap-flight")
	host := &testSessionHost{session: newBootstrapInteractiveSession(t)}
	buildStarted := make(chan struct{}, 1)
	release := make(chan struct{})
	factory := &bootstrapScriptedFactory{build: func(ctx context.Context, _ int, _ SessionSpec) (SessionHost, error) {
		buildStarted <- struct{}{}
		<-release
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		return host, nil
	}}
	opts := ServerOptions{Factory: factory, TrustProcessWide: true}
	client := &bootstrapPermissionClient{}
	sink := &bootstrapTestEventSink{}
	ctx, cancel := context.WithTimeout(context.Background(), testTimeout)
	defer cancel()

	type result struct {
		host SessionHost
		err  error
	}
	leaderCh := make(chan result, 1)
	go func() {
		h, err := sess.ensureHost(ctx, liveBootstrapContext(t), opts, client, sink)
		leaderCh <- result{host: h, err: err}
	}()
	select {
	case <-buildStarted:
	case <-time.After(testTimeout):
		t.Fatal("factory Build did not start")
	}
	if got := factory.callCount(); got != 1 {
		t.Fatalf("factory Build calls = %d, want 1", got)
	}

	followerCancelCtx, cancelFollower := context.WithCancel(context.Background())
	defer cancelFollower()
	canceledCh := make(chan error, 1)
	go func() {
		_, err := sess.ensureHost(followerCancelCtx, liveBootstrapContext(t), opts, client, sink)
		canceledCh <- err
	}()
	sharedCh := make(chan result, 1)
	go func() {
		h, err := sess.ensureHost(ctx, liveBootstrapContext(t), opts, client, sink)
		sharedCh <- result{host: h, err: err}
	}()
	time.Sleep(20 * time.Millisecond)
	cancelFollower()
	canceledErr := awaitBootstrapError(t, canceledCh, "cancelled follower")
	if !errors.Is(canceledErr, context.Canceled) {
		t.Errorf("cancelled follower error = %v, want context.Canceled", canceledErr)
	}
	if buildCtx := factory.ctxAt(); buildCtx.Err() != nil {
		t.Fatalf("leader build context cancelled after follower cancel: %v", buildCtx.Err())
	}
	if got := factory.callCount(); got != 1 {
		t.Fatalf("factory Build calls while leader blocked = %d, want 1", got)
	}
	select {
	case res := <-sharedCh:
		t.Fatalf("shared follower returned before release: host=%v err=%v", res.host, res.err)
	case <-time.After(20 * time.Millisecond):
	}

	close(release)
	leader := <-leaderCh
	if leader.err != nil || leader.host != host {
		t.Fatalf("leader result = (%v, %v), want shared host", leader.host, leader.err)
	}
	shared := <-sharedCh
	if shared.err != nil || shared.host != host {
		t.Fatalf("shared follower result = (%v, %v), want shared host", shared.host, shared.err)
	}
	if got := factory.callCount(); got != 1 {
		t.Errorf("factory Build calls = %d, want 1", got)
	}
}

func TestEnsureHostFailedBuildRetries(t *testing.T) {
	sess, _ := newBootstrapSession(t, "bootstrap-retry")
	host := &testSessionHost{session: newBootstrapInteractiveSession(t)}
	buildStarted := make(chan struct{}, 1)
	release := make(chan struct{})
	factory := &bootstrapScriptedFactory{build: func(_ context.Context, call int, _ SessionSpec) (SessionHost, error) {
		if call == 1 {
			buildStarted <- struct{}{}
			<-release
			return nil, errors.New("factory build failed")
		}
		return host, nil
	}}
	opts := ServerOptions{Factory: factory, TrustProcessWide: true}
	client := &bootstrapPermissionClient{}
	sink := &bootstrapTestEventSink{}
	ctx, cancel := context.WithTimeout(context.Background(), testTimeout)
	defer cancel()

	firstCh := make(chan error, 1)
	go func() {
		_, err := sess.ensureHost(ctx, liveBootstrapContext(t), opts, client, sink)
		firstCh <- err
	}()
	select {
	case <-buildStarted:
	case <-time.After(testTimeout):
		t.Fatal("factory Build did not start")
	}
	secondCh := make(chan error, 1)
	go func() {
		_, err := sess.ensureHost(ctx, liveBootstrapContext(t), opts, client, sink)
		secondCh <- err
	}()
	time.Sleep(20 * time.Millisecond)
	close(release)

	for name, err := range map[string]error{
		"leader":   awaitBootstrapError(t, firstCh, "leader failure"),
		"follower": awaitBootstrapError(t, secondCh, "follower failure"),
	} {
		if err == nil {
			t.Fatalf("%s error = nil, want build failure", name)
		}
		reqErr := requireBootstrapRPCError(t, err, -32603)
		if msg := bootstrapRPCErrorMessage(t, reqErr); !strings.Contains(msg, "factory build failed") {
			t.Errorf("%s error message = %q, want build failure text", name, msg)
		}
	}
	if got := factory.callCount(); got != 1 {
		t.Fatalf("factory Build calls after failed round = %d, want 1", got)
	}

	got, err := sess.ensureHost(ctx, liveBootstrapContext(t), opts, client, sink)
	if err != nil {
		t.Fatalf("retry ensureHost() error = %v", err)
	}
	if got != host {
		t.Errorf("retry host = %v, want %p", got, host)
	}
	if got := factory.callCount(); got != 2 {
		t.Errorf("factory Build calls after retry = %d, want 2", got)
	}
	reused, err := sess.ensureHost(ctx, liveBootstrapContext(t), opts, client, sink)
	if err != nil || reused != host {
		t.Fatalf("reuse after retry = (%v, %v), want host", reused, err)
	}
	if got := factory.callCount(); got != 2 {
		t.Errorf("factory Build calls after reuse = %d, want 2", got)
	}
}

func TestEnsureHostNilHostIsInternalError(t *testing.T) {
	sess, _ := newBootstrapSession(t, "bootstrap-nil-host")
	host := &testSessionHost{session: newBootstrapInteractiveSession(t)}
	factory := &bootstrapScriptedFactory{build: func(_ context.Context, call int, _ SessionSpec) (SessionHost, error) {
		if call == 1 {
			return nil, nil
		}
		return host, nil
	}}
	opts := ServerOptions{Factory: factory, TrustProcessWide: true}
	client := &bootstrapPermissionClient{}
	sink := &bootstrapTestEventSink{}
	ctx, cancel := context.WithTimeout(context.Background(), testTimeout)
	defer cancel()

	got, err := sess.ensureHost(ctx, liveBootstrapContext(t), opts, client, sink)
	if got != nil {
		t.Errorf("ensureHost() host = %v, want nil", got)
	}
	if err == nil {
		t.Fatal("ensureHost() error = nil, want internal nil-host error")
	}
	reqErr := requireBootstrapRPCError(t, err, -32603)
	if msg := bootstrapRPCErrorMessage(t, reqErr); !strings.Contains(msg, "nil host") {
		t.Errorf("error message = %q, want nil host text", msg)
	}
	if sess.sessionHost() != nil {
		t.Errorf("descriptor sessionHost = %v, want nil", sess.sessionHost())
	}

	retried, err := sess.ensureHost(ctx, liveBootstrapContext(t), opts, client, sink)
	if err != nil || retried != host {
		t.Fatalf("retry ensureHost() = (%v, %v), want host", retried, err)
	}
}

func TestEnsureHostCachesCompletedTrustAcrossBuildRetry(t *testing.T) {
	sess, _ := newBootstrapSession(t, "bootstrap-trust-cache")
	writeTrustProjectConfig(t, sess.cwd, safeTrustTestConfig)
	client := &bootstrapPermissionClient{handler: func(context.Context, int) (sdk.RequestPermissionResponse, error) {
		return trustCancelledResponse(), nil
	}}
	host := &testSessionHost{session: newBootstrapInteractiveSession(t)}
	var secondTrust config.ProjectTrust
	factory := &bootstrapScriptedFactory{build: func(_ context.Context, call int, spec SessionSpec) (SessionHost, error) {
		if call == 1 {
			return nil, fmt.Errorf("resolve provider auth: %w", oauth.ErrNoToken)
		}
		secondTrust = spec.ConfigTrust
		return host, nil
	}}
	opts := ServerOptions{Factory: factory}
	sink := &bootstrapTestEventSink{}
	ctx, cancel := context.WithTimeout(context.Background(), testTimeout)
	defer cancel()

	_, err := sess.ensureHost(ctx, liveBootstrapContext(t), opts, client, sink)
	if reqErr := requireBootstrapRPCError(t, err, -32000); reqErr.Message != "Authentication required" {
		t.Errorf("error message = %q, want Authentication required", reqErr.Message)
	}
	if got := client.permissionCallCount(); got != 1 {
		t.Fatalf("RequestPermission calls after rejection = %d, want 1", got)
	}
	if got := client.noticeCount(); got != 1 {
		t.Fatalf("notices after rejection = %d, want 1", got)
	}
	if got := factory.callCount(); got != 1 {
		t.Fatalf("factory Build calls after auth failure = %d, want 1", got)
	}

	gotHost, err := sess.ensureHost(ctx, liveBootstrapContext(t), opts, client, sink)
	if err != nil {
		t.Fatalf("retry ensureHost() error = %v", err)
	}
	if gotHost != host {
		t.Errorf("retry host = %v, want %p", gotHost, host)
	}
	if got := client.permissionCallCount(); got != 1 {
		t.Errorf("RequestPermission calls after retry = %d, want cached decision (1)", got)
	}
	if got := client.noticeCount(); got != 1 {
		t.Errorf("notices after retry = %d, want 1", got)
	}
	if secondTrust != config.ProjectTrustIgnore {
		t.Errorf("retry ConfigTrust = %v, want cached ProjectTrustIgnore", secondTrust)
	}
}

func TestEnsureHostDoesNotCacheFailedOrCancelledTrust(t *testing.T) {
	t.Run("infrastructure failure", func(t *testing.T) {
		sess, _ := newBootstrapSession(t, "bootstrap-trust-infra")
		writeTrustProjectConfig(t, sess.cwd, safeTrustTestConfig)
		client := &bootstrapPermissionClient{handler: func(_ context.Context, call int) (sdk.RequestPermissionResponse, error) {
			if call == 1 {
				return sdk.RequestPermissionResponse{}, errors.New("client disconnected")
			}
			return trustSelectedResponse("allow_once"), nil
		}}
		host := &testSessionHost{session: newBootstrapInteractiveSession(t)}
		var finalTrust config.ProjectTrust
		factory := &bootstrapScriptedFactory{build: func(_ context.Context, _ int, spec SessionSpec) (SessionHost, error) {
			finalTrust = spec.ConfigTrust
			return host, nil
		}}
		opts := ServerOptions{Factory: factory}
		sink := &bootstrapTestEventSink{}
		ctx, cancel := context.WithTimeout(context.Background(), testTimeout)
		defer cancel()

		_, err := sess.ensureHost(ctx, liveBootstrapContext(t), opts, client, sink)
		if err == nil {
			t.Fatal("ensureHost() error = nil, want trust client error")
		}
		if factory.callCount() != 0 {
			t.Errorf("factory Build calls after trust failure = %d, want 0", factory.callCount())
		}
		if got := client.permissionCallCount(); got != 1 {
			t.Fatalf("RequestPermission calls after failure = %d, want 1", got)
		}
		gotHost, err := sess.ensureHost(ctx, liveBootstrapContext(t), opts, client, sink)
		if err != nil || gotHost != host {
			t.Fatalf("retry ensureHost() = (%v, %v), want host", gotHost, err)
		}
		if got := client.permissionCallCount(); got != 2 {
			t.Errorf("RequestPermission calls after retry = %d, want 2 (not cached)", got)
		}
		if finalTrust != config.ProjectTrustTrusted {
			t.Errorf("ConfigTrust = %v, want trusted", finalTrust)
		}
	})

	t.Run("cancelled call", func(t *testing.T) {
		sess, _ := newBootstrapSession(t, "bootstrap-trust-cancel")
		writeTrustProjectConfig(t, sess.cwd, safeTrustTestConfig)
		started := make(chan struct{}, 1)
		client := &bootstrapPermissionClient{
			started: started,
			handler: func(ctx context.Context, call int) (sdk.RequestPermissionResponse, error) {
				if call == 1 {
					<-ctx.Done()
					return sdk.RequestPermissionResponse{}, ctx.Err()
				}
				return trustSelectedResponse("allow_once"), nil
			},
		}
		host := &testSessionHost{session: newBootstrapInteractiveSession(t)}
		factory := &bootstrapScriptedFactory{build: func(context.Context, int, SessionSpec) (SessionHost, error) {
			return host, nil
		}}
		opts := ServerOptions{Factory: factory}
		sink := &bootstrapTestEventSink{}
		callCtx, cancelCall := context.WithCancel(context.Background())
		defer cancelCall()
		errCh := make(chan error, 1)
		go func() {
			_, err := sess.ensureHost(callCtx, liveBootstrapContext(t), opts, client, sink)
			errCh <- err
		}()
		select {
		case <-started:
		case <-time.After(testTimeout):
			t.Fatal("RequestPermission did not start")
		}
		cancelCall()
		err := awaitBootstrapError(t, errCh, "cancelled trust call")
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("ensureHost() error = %v, want context.Canceled", err)
		}
		if factory.callCount() != 0 {
			t.Errorf("factory Build calls after cancelled trust = %d, want 0", factory.callCount())
		}

		retryCtx, cancelRetry := context.WithTimeout(context.Background(), testTimeout)
		defer cancelRetry()
		gotHost, err := sess.ensureHost(retryCtx, liveBootstrapContext(t), opts, client, sink)
		if err != nil || gotHost != host {
			t.Fatalf("retry ensureHost() = (%v, %v), want host", gotHost, err)
		}
		if got := client.permissionCallCount(); got != 2 {
			t.Errorf("RequestPermission calls after retry = %d, want 2 (not cached)", got)
		}
	})
}

func TestEnsureHostRejectsCancelledAndClosingDescriptors(t *testing.T) {
	t.Run("cancelled context", func(t *testing.T) {
		sess, _ := newBootstrapSession(t, "bootstrap-cancelled")
		factory := &bootstrapScriptedFactory{}
		opts := ServerOptions{Factory: factory, TrustProcessWide: true}
		client := &bootstrapPermissionClient{}
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		_, err := sess.ensureHost(ctx, liveBootstrapContext(t), opts, client, &bootstrapTestEventSink{})
		if !errors.Is(err, context.Canceled) {
			t.Errorf("ensureHost() error = %v, want context.Canceled", err)
		}
		if factory.callCount() != 0 {
			t.Errorf("factory Build calls = %d, want 0", factory.callCount())
		}
		if client.permissionCallCount() != 0 {
			t.Errorf("RequestPermission calls = %d, want 0", client.permissionCallCount())
		}
	})

	t.Run("closed descriptor", func(t *testing.T) {
		sess, _ := newBootstrapSession(t, "bootstrap-closed")
		factory := &bootstrapScriptedFactory{}
		opts := ServerOptions{Factory: factory, TrustProcessWide: true}
		conn := newBootstrapConnection(t, opts, &bootstrapPermissionClient{})
		if err := conn.registry.insert(sess); err != nil {
			t.Fatalf("insert() error = %v", err)
		}
		if _, err := conn.CloseSession(context.Background(), sdk.CloseSessionRequest{SessionId: sdk.SessionId(sess.id)}); err != nil {
			t.Fatalf("CloseSession() error = %v", err)
		}
		_, err := sess.ensureHost(context.Background(), liveBootstrapContext(t), opts, &bootstrapPermissionClient{}, &bootstrapTestEventSink{})
		if !errors.Is(err, errSessionClosing) {
			t.Errorf("ensureHost() error = %v, want errSessionClosing", err)
		}
		if factory.callCount() != 0 {
			t.Errorf("factory Build calls = %d, want 0", factory.callCount())
		}
	})
}

func TestCloseDuringPendingTrustCancelsBootstrap(t *testing.T) {
	sess, _ := newBootstrapSession(t, "close-pending-trust")
	writeTrustProjectConfig(t, sess.cwd, safeTrustTestConfig)
	started := make(chan struct{}, 1)
	client := &bootstrapPermissionClient{
		started: started,
		handler: func(ctx context.Context, _ int) (sdk.RequestPermissionResponse, error) {
			<-ctx.Done()
			return sdk.RequestPermissionResponse{}, ctx.Err()
		},
	}
	factory := &bootstrapScriptedFactory{build: func(context.Context, int, SessionSpec) (SessionHost, error) {
		t.Error("factory Build called after close cancelled pending trust")
		return nil, errors.New("unexpected build")
	}}
	opts := ServerOptions{Factory: factory}
	conn := newBootstrapConnection(t, opts, client)
	if err := conn.registry.insert(sess); err != nil {
		t.Fatalf("insert() error = %v", err)
	}
	ensureCh := make(chan error, 1)
	go func() {
		_, err := sess.ensureHost(context.Background(), liveBootstrapContext(t), conn.server.opts, client, &bootstrapTestEventSink{})
		ensureCh <- err
	}()
	select {
	case <-started:
	case <-time.After(testTimeout):
		t.Fatal("RequestPermission did not start")
	}

	closeCh := make(chan error, 1)
	go func() {
		_, err := conn.CloseSession(context.Background(), sdk.CloseSessionRequest{SessionId: sdk.SessionId(sess.id)})
		closeCh <- err
	}()
	err := awaitBootstrapError(t, ensureCh, "pending trust bootstrap")
	if !errors.Is(err, errSessionClosing) {
		t.Errorf("ensureHost() error = %v, want errSessionClosing", err)
	}
	if err := awaitBootstrapError(t, closeCh, "CloseSession"); err != nil {
		t.Errorf("CloseSession() error = %v", err)
	}
	if factory.callCount() != 0 {
		t.Errorf("factory Build calls = %d, want 0", factory.callCount())
	}
	if _, ok := conn.registry.lookup(sess.id); ok {
		t.Errorf("session %q still registered after close", sess.id)
	}
	if sess.sessionHost() != nil {
		t.Errorf("descriptor sessionHost = %v, want nil", sess.sessionHost())
	}
	sess.mu.Lock()
	build := sess.build
	sess.mu.Unlock()
	if build != nil {
		t.Errorf("descriptor in-flight build = %v, want cleared", build)
	}
}

func TestCloseDuringBuildRetiresPartialHost(t *testing.T) {
	sess, _ := newBootstrapSession(t, "close-during-build")
	buildStarted := make(chan context.Context, 1)
	buildRelease := make(chan struct{})
	var releaseBuildOnce sync.Once
	releaseBuild := func() { releaseBuildOnce.Do(func() { close(buildRelease) }) }
	defer releaseBuild()

	hostStarted := make(chan struct{}, 1)
	hostRelease := make(chan struct{})
	var releaseHostOnce sync.Once
	releaseHost := func() { releaseHostOnce.Do(func() { close(hostRelease) }) }
	defer releaseHost()
	host := &testSessionHost{session: newBootstrapInteractiveSession(t), started: hostStarted, release: hostRelease}
	factory := &bootstrapScriptedFactory{build: func(ctx context.Context, _ int, _ SessionSpec) (SessionHost, error) {
		buildStarted <- ctx
		<-buildRelease
		return host, nil
	}}
	opts := ServerOptions{Factory: factory, TrustProcessWide: true}
	client := &bootstrapPermissionClient{}
	conn := newBootstrapConnection(t, opts, client)
	if err := conn.registry.insert(sess); err != nil {
		t.Fatalf("insert() error = %v", err)
	}

	ensureCh := make(chan error, 1)
	go func() {
		_, err := sess.ensureHost(context.Background(), liveBootstrapContext(t), conn.server.opts, client, &bootstrapTestEventSink{})
		ensureCh <- err
	}()
	var buildCtx context.Context
	select {
	case buildCtx = <-buildStarted:
	case <-time.After(testTimeout):
		t.Fatal("factory Build did not start")
	}

	closeCh := make(chan error, 1)
	go func() {
		_, err := conn.CloseSession(context.Background(), sdk.CloseSessionRequest{SessionId: sdk.SessionId(sess.id)})
		closeCh <- err
	}()
	select {
	case <-buildCtx.Done():
	case <-time.After(testTimeout):
		t.Fatal("close did not cancel the in-flight build context")
	}
	select {
	case err := <-closeCh:
		t.Fatalf("CloseSession returned before builder retired: %v", err)
	case <-time.After(20 * time.Millisecond):
	}
	if _, ok := conn.registry.lookup(sess.id); !ok {
		t.Fatal("descriptor detached while builder was still running")
	}

	releaseBuild()
	select {
	case <-hostStarted:
	case <-time.After(testTimeout):
		t.Fatal("partial host Close did not start")
	}
	select {
	case err := <-closeCh:
		t.Fatalf("CloseSession returned before partial host retired: %v", err)
	case <-time.After(20 * time.Millisecond):
	}
	if _, ok := conn.registry.lookup(sess.id); !ok {
		t.Fatal("descriptor detached while partial host was still closing")
	}
	if sess.sessionHost() != nil {
		t.Errorf("partial host published on descriptor: %v", sess.sessionHost())
	}

	releaseHost()
	if err := awaitBootstrapError(t, closeCh, "CloseSession"); err != nil {
		t.Errorf("CloseSession() error = %v", err)
	}
	if err := awaitBootstrapError(t, ensureCh, "bootstrap"); !errors.Is(err, errSessionClosing) {
		t.Errorf("ensureHost() error = %v, want errSessionClosing", err)
	}
	if got := factory.callCount(); got != 1 {
		t.Errorf("factory Build calls = %d, want 1", got)
	}
	if got := host.closes.Load(); got != 1 {
		t.Errorf("partial host Close calls = %d, want 1", got)
	}
	if _, ok := conn.registry.lookup(sess.id); ok {
		t.Errorf("session %q still registered after close", sess.id)
	}
	if sess.sessionHost() != nil {
		t.Errorf("descriptor sessionHost = %v, want nil", sess.sessionHost())
	}
	sess.mu.Lock()
	build := sess.build
	sess.mu.Unlock()
	if build != nil {
		t.Errorf("descriptor in-flight build = %v, want cleared", build)
	}
}

func TestEnsureHostTitleRacePersistsIdleLoadedRename(t *testing.T) {
	root := raceSingleRoot(t)
	store, err := session.NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	record := session.Session{ID: "resume-title", ThreadID: "title-race", ProjectRoot: root, Title: "Stored title"}
	if err := store.Save(record); err != nil {
		t.Fatal(err)
	}
	sess, err := newSessionDescriptor(ServerOptions{Store: store, LoadConfig: stubConfigLoader(t, config.Config{}, nil, nil)}, "title-race", root, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	sess.setResumeSessionID(record.ID)
	live := newBootstrapInteractiveSession(t)
	host := &testSessionHost{session: live}
	started, release := make(chan struct{}), make(chan struct{})
	factory := &bootstrapScriptedFactory{build: func(context.Context, int, SessionSpec) (SessionHost, error) {
		close(started)
		<-release
		return host, nil
	}}
	client := &bootstrapPermissionClient{}
	conn := newBootstrapConnection(t, ServerOptions{Factory: factory, Store: store, TrustProcessWide: true}, client)
	if err := conn.registry.insert(sess); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), testTimeout)
	defer cancel()
	ensureDone := make(chan error, 1)
	go func() {
		_, err := sess.ensureHost(ctx, liveBootstrapContext(t), conn.server.opts, client, &bootstrapTestEventSink{})
		ensureDone <- err
	}()
	select {
	case <-started:
	case <-time.After(testTimeout):
		t.Fatal("factory Build did not start")
	}
	if err := store.SetTitle(record.ID, "Renamed during build"); err != nil {
		t.Fatal(err)
	}
	sess.setTitle("Renamed during build")
	close(release)
	if err := awaitBootstrapError(t, ensureDone, "ensureHost"); err != nil {
		t.Fatal(err)
	}
	persisted, err := store.Load(record.ID)
	if err != nil || persisted.Title != "Renamed during build" || live.SessionTitle() != "Renamed during build" {
		t.Errorf("final titles: persisted=%q live=%q err=%v", persisted.Title, live.SessionTitle(), err)
	}
}

func TestEnsureHostAppliesPendingTitleWithoutOverridingNewerRename(t *testing.T) {
	sess, _ := newBootstrapSession(t, "title-session")
	live := newBootstrapInteractiveSession(t)
	host := &testSessionHost{session: live}
	buildStarted := make(chan struct{}, 1)
	buildRelease := make(chan struct{})
	factory := &bootstrapScriptedFactory{build: func(context.Context, int, SessionSpec) (SessionHost, error) {
		buildStarted <- struct{}{}
		<-buildRelease
		return host, nil
	}}
	client := &bootstrapPermissionClient{}
	opts := ServerOptions{Factory: factory, TrustProcessWide: true}
	conn := newBootstrapConnection(t, opts, client)
	if err := conn.registry.insert(sess); err != nil {
		t.Fatalf("insert() error = %v", err)
	}
	sess.setTitle("Old title")
	ctx, cancel := context.WithTimeout(context.Background(), testTimeout)
	defer cancel()

	ensureCh := make(chan error, 1)
	go func() {
		_, err := sess.ensureHost(ctx, liveBootstrapContext(t), conn.server.opts, client, &bootstrapTestEventSink{})
		ensureCh <- err
	}()
	select {
	case <-buildStarted:
	case <-time.After(testTimeout):
		t.Fatal("factory Build did not start")
	}
	if _, err := conn.SetSessionTitle(ctx, sdk.SetSessionTitleRequest{SessionId: sdk.SessionId(sess.id), Title: "New title"}); err != nil {
		t.Fatalf("SetSessionTitle() during build error = %v", err)
	}
	close(buildRelease)
	if err := awaitBootstrapError(t, ensureCh, "ensureHost"); err != nil {
		t.Fatalf("ensureHost() error = %v", err)
	}
	if got := live.SessionTitle(); got != "New title" {
		t.Errorf("live session title = %q, want newer descriptor title", got)
	}
	if _, err := conn.SetSessionTitle(ctx, sdk.SetSessionTitleRequest{SessionId: sdk.SessionId(sess.id), Title: "Newest title"}); err != nil {
		t.Fatalf("SetSessionTitle() after build error = %v", err)
	}
	if got := live.SessionTitle(); got != "Newest title" {
		t.Errorf("live session title after later rename = %q, want Newest title", got)
	}
}

func TestCloseAllCancelsInFlightBootstrap(t *testing.T) {
	sess, _ := newBootstrapSession(t, "close-all-build")
	buildStarted := make(chan context.Context, 1)
	buildRelease := make(chan struct{})
	var releaseOnce sync.Once
	release := func() { releaseOnce.Do(func() { close(buildRelease) }) }
	defer release()
	host := &testSessionHost{session: newBootstrapInteractiveSession(t)}
	factory := &bootstrapScriptedFactory{build: func(ctx context.Context, _ int, _ SessionSpec) (SessionHost, error) {
		buildStarted <- ctx
		<-buildRelease
		return host, nil
	}}
	opts := ServerOptions{Factory: factory, TrustProcessWide: true}
	client := &bootstrapPermissionClient{}
	conn := newBootstrapConnection(t, opts, client)
	if err := conn.registry.insert(sess); err != nil {
		t.Fatalf("insert() error = %v", err)
	}

	ensureCh := make(chan error, 1)
	go func() {
		_, err := sess.ensureHost(context.Background(), liveBootstrapContext(t), conn.server.opts, client, &bootstrapTestEventSink{})
		ensureCh <- err
	}()
	var buildCtx context.Context
	select {
	case buildCtx = <-buildStarted:
	case <-time.After(testTimeout):
		t.Fatal("factory Build did not start")
	}
	closeAllDone := make(chan struct{})
	go func() {
		conn.closeAll(context.Background())
		close(closeAllDone)
	}()
	select {
	case <-buildCtx.Done():
	case <-time.After(testTimeout):
		t.Fatal("closeAll did not cancel the in-flight build context")
	}
	select {
	case <-closeAllDone:
		t.Fatal("closeAll returned before builder retired")
	case <-time.After(20 * time.Millisecond):
	}
	release()
	select {
	case <-closeAllDone:
	case <-time.After(testTimeout):
		t.Fatal("closeAll did not finish after builder retired")
	}
	if err := awaitBootstrapError(t, ensureCh, "bootstrap"); !errors.Is(err, errSessionClosing) {
		t.Errorf("ensureHost() error = %v, want errSessionClosing", err)
	}
	if got := host.closes.Load(); got != 1 {
		t.Errorf("partial host Close calls = %d, want 1", got)
	}
	if sess.sessionHost() != nil {
		t.Errorf("descriptor sessionHost = %v, want nil", sess.sessionHost())
	}
}

func TestEnsureHostNilClientWithoutPromptOrWithTrustPrompt(t *testing.T) {
	t.Run("no project config", func(t *testing.T) {
		sess, _ := newBootstrapSession(t, "nil-client-no-config")
		host := &testSessionHost{session: newBootstrapInteractiveSession(t)}
		var gotTrust config.ProjectTrust
		factory := &bootstrapScriptedFactory{build: func(_ context.Context, _ int, spec SessionSpec) (SessionHost, error) {
			gotTrust = spec.ConfigTrust
			return host, nil
		}}
		ctx, cancel := context.WithTimeout(context.Background(), testTimeout)
		defer cancel()
		got, err := sess.ensureHost(ctx, liveBootstrapContext(t), ServerOptions{Factory: factory}, nil, &bootstrapTestEventSink{})
		if err != nil || got != host {
			t.Fatalf("ensureHost() = (%v, %v), want host", got, err)
		}
		if gotTrust != config.ProjectTrustTrusted {
			t.Errorf("ConfigTrust = %v, want trusted without project config", gotTrust)
		}
	})

	t.Run("trust prompt required", func(t *testing.T) {
		sess, _ := newBootstrapSession(t, "nil-client-prompt")
		writeTrustProjectConfig(t, sess.cwd, safeTrustTestConfig)
		factory := &bootstrapScriptedFactory{}
		ctx, cancel := context.WithTimeout(context.Background(), testTimeout)
		defer cancel()
		_, err := sess.ensureHost(ctx, liveBootstrapContext(t), ServerOptions{Factory: factory}, nil, &bootstrapTestEventSink{})
		if err == nil {
			t.Fatal("ensureHost() error = nil, want unavailable client error")
		}
		if factory.callCount() != 0 {
			t.Errorf("factory Build calls = %d, want 0", factory.callCount())
		}
	})
}
