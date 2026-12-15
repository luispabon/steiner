package acp

import (
	"context"
	"errors"
	"io"
	"sync"
	"testing"
	"time"

	sdk "github.com/caelis-labs/acp-go-sdk"
)

type bootstrapLifetimeResult struct {
	host SessionHost
	err  error
}

func awaitBootstrapResult(t *testing.T, ch <-chan bootstrapLifetimeResult, name string) bootstrapLifetimeResult {
	t.Helper()
	select {
	case res := <-ch:
		return res
	case <-time.After(testTimeout):
		t.Fatalf("timed out waiting for %s", name)
		return bootstrapLifetimeResult{}
	}
}

func awaitBootstrapSignal(t *testing.T, ch <-chan struct{}, name string) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(testTimeout):
		t.Fatalf("timed out waiting for %s", name)
	}
}

func awaitBootstrapCall(t *testing.T, ch <-chan int, want int) {
	t.Helper()
	select {
	case got := <-ch:
		if got != want {
			t.Fatalf("trust call = %d, want %d", got, want)
		}
	case <-time.After(testTimeout):
		t.Fatalf("timed out waiting for trust call %d", want)
	}
}

// bootstrapDoneSignalContext signals its signalled channel the first time Done
// is called, so a follower test can wait until ensureHost is selecting on the
// in-flight build instead of guessing with a sleep.
type bootstrapDoneSignalContext struct {
	done      chan struct{}
	signalled chan struct{}
	signal    sync.Once
	cancelOne sync.Once
}

func newBootstrapDoneSignalContext(t *testing.T) *bootstrapDoneSignalContext {
	t.Helper()
	ctx := &bootstrapDoneSignalContext{
		done:      make(chan struct{}),
		signalled: make(chan struct{}),
	}
	t.Cleanup(ctx.cancel)
	return ctx
}

func (c *bootstrapDoneSignalContext) Deadline() (time.Time, bool) { return time.Time{}, false }

func (c *bootstrapDoneSignalContext) Done() <-chan struct{} {
	c.signal.Do(func() { close(c.signalled) })
	return c.done
}

func (c *bootstrapDoneSignalContext) Err() error {
	select {
	case <-c.done:
		return context.Canceled
	default:
		return nil
	}
}

func (c *bootstrapDoneSignalContext) Value(any) any { return nil }

func (c *bootstrapDoneSignalContext) cancel() {
	c.cancelOne.Do(func() { close(c.done) })
}

func TestEnsureHostRequestCancelKeepsHostLifetime(t *testing.T) {
	sess, _ := newBootstrapSession(t, "bootstrap-host-lifetime")
	host := &testSessionHost{session: newBootstrapInteractiveSession(t)}
	factory := &bootstrapScriptedFactory{build: func(context.Context, int, SessionSpec) (SessionHost, error) {
		return host, nil
	}}
	opts := ServerOptions{Factory: factory, TrustProcessWide: true}
	client := &bootstrapPermissionClient{}
	hostCtx := liveBootstrapContext(t)
	reqCtx, cancelReq := context.WithCancel(context.Background())
	defer cancelReq()

	got, err := sess.ensureHost(reqCtx, hostCtx, opts, client, &bootstrapTestEventSink{})
	if err != nil || got != host {
		t.Fatalf("ensureHost() = (%v, %v), want host", got, err)
	}
	factoryCtx := factory.ctxAt()
	if factoryCtx.Err() != nil {
		t.Fatalf("factory ctx canceled on successful ensureHost return: %v", factoryCtx.Err())
	}

	cancelReq()
	if factoryCtx.Err() != nil {
		t.Fatalf("request cancel killed session host context: %v", factoryCtx.Err())
	}
	if got := host.closes.Load(); got != 0 {
		t.Fatalf("host Close calls after request cancel = %d, want 0", got)
	}

	conn := newBootstrapConnection(t, opts, client)
	if err := conn.registry.insert(sess); err != nil {
		t.Fatalf("insert() error = %v", err)
	}
	if _, err := conn.CloseSession(context.Background(), sdk.CloseSessionRequest{SessionId: sdk.SessionId(sess.id)}); err != nil {
		t.Fatalf("CloseSession() error = %v", err)
	}
	if got := host.closes.Load(); got != 1 {
		t.Errorf("host Close calls after CloseSession = %d, want 1", got)
	}
	if factoryCtx.Err() == nil {
		t.Fatal("session host context still live after close, want canceled")
	}
}

func TestEnsureHostFollowerRetriesCancelledInitiatorTrust(t *testing.T) {
	sess, _ := newBootstrapSession(t, "bootstrap-trust-follower-retry")
	writeTrustProjectConfig(t, sess.cwd, safeTrustTestConfig)
	trustCalls := make(chan int, 2)
	client := &bootstrapPermissionClient{handler: func(ctx context.Context, call int) (sdk.RequestPermissionResponse, error) {
		trustCalls <- call
		if call == 1 {
			<-ctx.Done()
			return sdk.RequestPermissionResponse{}, ctx.Err()
		}
		return trustSelectedResponse("allow_once"), nil
	}}
	host := &testSessionHost{session: newBootstrapInteractiveSession(t)}
	factory := &bootstrapScriptedFactory{build: func(context.Context, int, SessionSpec) (SessionHost, error) {
		return host, nil
	}}
	opts := ServerOptions{Factory: factory}
	hostCtx := liveBootstrapContext(t)
	leaderCtx, cancelLeader := context.WithCancel(context.Background())
	defer cancelLeader()

	leaderCh := make(chan error, 1)
	go func() {
		_, err := sess.ensureHost(leaderCtx, hostCtx, opts, client, &bootstrapTestEventSink{})
		leaderCh <- err
	}()
	awaitBootstrapCall(t, trustCalls, 1)

	followerCtx := newBootstrapDoneSignalContext(t)
	followerCh := make(chan bootstrapLifetimeResult, 1)
	go func() {
		h, err := sess.ensureHost(followerCtx, hostCtx, opts, client, &bootstrapTestEventSink{})
		followerCh <- bootstrapLifetimeResult{host: h, err: err}
	}()
	awaitBootstrapSignal(t, followerCtx.signalled, "follower waiting on build")

	cancelLeader()
	if err := awaitBootstrapError(t, leaderCh, "cancelled leader trust"); !errors.Is(err, context.Canceled) {
		t.Errorf("leader error = %v, want context.Canceled", err)
	}
	awaitBootstrapCall(t, trustCalls, 2)
	follower := awaitBootstrapResult(t, followerCh, "follower bootstrap")
	if follower.err != nil || follower.host != host {
		t.Fatalf("follower ensureHost() = (%v, %v), want shared host", follower.host, follower.err)
	}
	if got := factory.callCount(); got != 1 {
		t.Errorf("factory Build calls = %d, want 1", got)
	}
	if got := client.permissionCallCount(); got != 2 {
		t.Errorf("RequestPermission calls = %d, want 2", got)
	}
}

type bootstrapRequestValueKey struct{}

func TestEnsureHostCancelNotificationCancelsOnlyActiveTrust(t *testing.T) {
	sess, _ := newBootstrapSession(t, "bootstrap-cancel-trust")
	writeTrustProjectConfig(t, sess.cwd, safeTrustTestConfig)
	trustCalls := make(chan int, 2)
	trustValues := make(chan any, 2)
	client := &bootstrapPermissionClient{handler: func(ctx context.Context, call int) (sdk.RequestPermissionResponse, error) {
		trustCalls <- call
		trustValues <- ctx.Value(bootstrapRequestValueKey{})
		if call == 1 {
			<-ctx.Done()
			return sdk.RequestPermissionResponse{}, ctx.Err()
		}
		return trustSelectedResponse("allow_once"), nil
	}}
	host := &testSessionHost{session: newBootstrapInteractiveSession(t)}
	factory := &bootstrapScriptedFactory{build: func(context.Context, int, SessionSpec) (SessionHost, error) {
		return host, nil
	}}
	opts := ServerOptions{Factory: factory}
	conn := newBootstrapConnection(t, opts, client)
	if err := conn.registry.insert(sess); err != nil {
		t.Fatalf("insert() error = %v", err)
	}
	leaderCtx := context.WithValue(context.Background(), bootstrapRequestValueKey{}, "request-value")

	leaderCh := make(chan error, 1)
	go func() {
		_, err := sess.ensureHost(leaderCtx, conn.hostCtx, opts, client, &bootstrapTestEventSink{})
		leaderCh <- err
	}()
	awaitBootstrapCall(t, trustCalls, 1)
	select {
	case got := <-trustValues:
		if got != "request-value" {
			t.Errorf("trust context value = %v, want request-value", got)
		}
	case <-time.After(testTimeout):
		t.Fatal("timed out waiting for trust request value")
	}

	followerCtx := newBootstrapDoneSignalContext(t)
	followerCh := make(chan bootstrapLifetimeResult, 1)
	go func() {
		h, err := sess.ensureHost(followerCtx, conn.hostCtx, opts, client, &bootstrapTestEventSink{})
		followerCh <- bootstrapLifetimeResult{host: h, err: err}
	}()
	awaitBootstrapSignal(t, followerCtx.signalled, "follower waiting on build")

	if err := conn.Cancel(context.Background(), sdk.CancelNotification{SessionId: sdk.SessionId(sess.id)}); err != nil {
		t.Fatalf("Cancel() error = %v", err)
	}
	if err := awaitBootstrapError(t, leaderCh, "canceled trust leader"); !errors.Is(err, context.Canceled) {
		t.Errorf("leader error = %v, want context.Canceled", err)
	}
	awaitBootstrapCall(t, trustCalls, 2)
	follower := awaitBootstrapResult(t, followerCh, "follower bootstrap")
	if follower.err != nil || follower.host != host {
		t.Fatalf("follower ensureHost() = (%v, %v), want shared host", follower.host, follower.err)
	}
	if got := client.permissionCallCount(); got != 2 {
		t.Errorf("RequestPermission calls = %d, want 2", got)
	}
	if got := factory.callCount(); got != 1 {
		t.Errorf("factory Build calls = %d, want 1", got)
	}

	factoryCtx := factory.ctxAt()
	if err := conn.Cancel(context.Background(), sdk.CancelNotification{SessionId: sdk.SessionId(sess.id)}); err != nil {
		t.Fatalf("Cancel() after publish error = %v", err)
	}
	if factoryCtx.Err() != nil {
		t.Fatalf("Cancel() killed published host context: %v", factoryCtx.Err())
	}
	if got := host.closes.Load(); got != 0 {
		t.Fatalf("host Close calls after Cancel = %d, want 0", got)
	}
	if _, err := conn.CloseSession(context.Background(), sdk.CloseSessionRequest{SessionId: sdk.SessionId(sess.id)}); err != nil {
		t.Fatalf("CloseSession() error = %v", err)
	}
	if factoryCtx.Err() == nil {
		t.Fatal("published host context still live after CloseSession, want canceled")
	}
}

func TestEnsureHostRequestCancelDuringBuildPublishesForReuse(t *testing.T) {
	sess, _ := newBootstrapSession(t, "bootstrap-cancel-during-build")
	host := &testSessionHost{session: newBootstrapInteractiveSession(t)}
	buildStarted := make(chan struct{}, 1)
	releaseBuild := make(chan struct{})
	factory := &bootstrapScriptedFactory{build: func(_ context.Context, _ int, _ SessionSpec) (SessionHost, error) {
		buildStarted <- struct{}{}
		<-releaseBuild
		return host, nil
	}}
	opts := ServerOptions{Factory: factory, TrustProcessWide: true}
	client := &bootstrapPermissionClient{}
	hostCtx := liveBootstrapContext(t)
	reqCtx, cancelReq := context.WithCancel(context.Background())
	defer cancelReq()

	leaderCh := make(chan error, 1)
	go func() {
		_, err := sess.ensureHost(reqCtx, hostCtx, opts, client, &bootstrapTestEventSink{})
		leaderCh <- err
	}()
	awaitBootstrapSignal(t, buildStarted, "factory Build start")
	factoryCtx := factory.ctxAt()
	cancelReq()
	if err := awaitBootstrapError(t, leaderCh, "canceled build leader"); !errors.Is(err, context.Canceled) {
		t.Errorf("leader error = %v, want context.Canceled", err)
	}
	if factoryCtx.Err() != nil {
		t.Fatalf("request cancel killed in-flight build context: %v", factoryCtx.Err())
	}

	close(releaseBuild)
	nextCtx := liveBootstrapContext(t)
	got, err := sess.ensureHost(nextCtx, hostCtx, opts, client, &bootstrapTestEventSink{})
	if err != nil || got != host {
		t.Fatalf("next ensureHost() = (%v, %v), want published host", got, err)
	}
	if got := factory.callCount(); got != 1 {
		t.Errorf("factory Build calls = %d, want 1", got)
	}
	if got := host.closes.Load(); got != 0 {
		t.Errorf("host Close calls = %d, want 0", got)
	}
}

func TestEnsureHostFollowerDoesNotRetryDenialOrFactoryFailure(t *testing.T) {
	t.Run("factory failure", func(t *testing.T) {
		sess, _ := newBootstrapSession(t, "bootstrap-factory-failure")
		buildStarted := make(chan struct{}, 1)
		releaseBuild := make(chan struct{})
		factory := &bootstrapScriptedFactory{build: func(context.Context, int, SessionSpec) (SessionHost, error) {
			buildStarted <- struct{}{}
			<-releaseBuild
			return nil, errors.New("factory failed")
		}}
		opts := ServerOptions{Factory: factory, TrustProcessWide: true}
		client := &bootstrapPermissionClient{}
		hostCtx := liveBootstrapContext(t)
		leaderCtx := liveBootstrapContext(t)
		leaderCh := make(chan error, 1)
		go func() {
			_, err := sess.ensureHost(leaderCtx, hostCtx, opts, client, &bootstrapTestEventSink{})
			leaderCh <- err
		}()
		awaitBootstrapSignal(t, buildStarted, "factory Build start")

		followerCtx := newBootstrapDoneSignalContext(t)
		followerCh := make(chan error, 1)
		go func() {
			_, err := sess.ensureHost(followerCtx, hostCtx, opts, client, &bootstrapTestEventSink{})
			followerCh <- err
		}()
		awaitBootstrapSignal(t, followerCtx.signalled, "follower waiting on build")
		close(releaseBuild)
		if err := awaitBootstrapError(t, leaderCh, "leader factory failure"); err == nil {
			t.Fatal("leader error = nil, want factory failure")
		}
		if err := awaitBootstrapError(t, followerCh, "follower factory failure"); err == nil {
			t.Fatal("follower error = nil, want factory failure")
		}
		if got := factory.callCount(); got != 1 {
			t.Errorf("factory Build calls = %d, want 1 (no follower retry)", got)
		}
	})

	t.Run("trust denial", func(t *testing.T) {
		sess, _ := newBootstrapSession(t, "bootstrap-denial-failure")
		writeTrustProjectConfig(t, sess.cwd, safeTrustTestConfig)
		client := &bootstrapPermissionClient{handler: func(context.Context, int) (sdk.RequestPermissionResponse, error) {
			return trustCancelledResponse(), nil
		}}
		buildStarted := make(chan struct{}, 1)
		releaseBuild := make(chan struct{})
		factory := &bootstrapScriptedFactory{build: func(context.Context, int, SessionSpec) (SessionHost, error) {
			buildStarted <- struct{}{}
			<-releaseBuild
			return nil, errors.New("factory failed")
		}}
		opts := ServerOptions{Factory: factory}
		hostCtx := liveBootstrapContext(t)
		leaderCtx := liveBootstrapContext(t)
		leaderCh := make(chan error, 1)
		go func() {
			_, err := sess.ensureHost(leaderCtx, hostCtx, opts, client, &bootstrapTestEventSink{})
			leaderCh <- err
		}()
		awaitBootstrapSignal(t, buildStarted, "factory Build start")
		if got := client.permissionCallCount(); got != 1 {
			t.Fatalf("RequestPermission calls after denial = %d, want 1", got)
		}

		followerCtx := newBootstrapDoneSignalContext(t)
		followerCh := make(chan error, 1)
		go func() {
			_, err := sess.ensureHost(followerCtx, hostCtx, opts, client, &bootstrapTestEventSink{})
			followerCh <- err
		}()
		awaitBootstrapSignal(t, followerCtx.signalled, "follower waiting on build")
		close(releaseBuild)
		if err := awaitBootstrapError(t, leaderCh, "leader denial failure"); err == nil {
			t.Fatal("leader error = nil, want factory failure")
		}
		if err := awaitBootstrapError(t, followerCh, "follower denial failure"); err == nil {
			t.Fatal("follower error = nil, want factory failure")
		}
		if got := client.permissionCallCount(); got != 1 {
			t.Errorf("RequestPermission calls = %d, want 1 (denial cached, no retry)", got)
		}
		if got := factory.callCount(); got != 1 {
			t.Errorf("factory Build calls = %d, want 1 (no follower retry)", got)
		}
	})
}

func TestCloseSessionBoundsBuildWaitAndRetiresLateHost(t *testing.T) {
	t.Run("late success", func(t *testing.T) {
		sess, _ := newBootstrapSession(t, "close-bounded-success")
		host := &testSessionHost{session: newBootstrapInteractiveSession(t)}
		buildStarted := make(chan struct{}, 1)
		releaseBuild := make(chan struct{})
		factory := &bootstrapScriptedFactory{build: func(context.Context, int, SessionSpec) (SessionHost, error) {
			buildStarted <- struct{}{}
			<-releaseBuild
			return host, nil
		}}
		opts := ServerOptions{Factory: factory, TrustProcessWide: true}
		client := &bootstrapPermissionClient{}
		conn := newBootstrapConnection(t, opts, client)
		if err := conn.registry.insert(sess); err != nil {
			t.Fatalf("insert() error = %v", err)
		}

		leaderCtx := liveBootstrapContext(t)
		ensureCh := make(chan error, 1)
		go func() {
			_, err := sess.ensureHost(leaderCtx, conn.hostCtx, opts, client, &bootstrapTestEventSink{})
			ensureCh <- err
		}()
		awaitBootstrapSignal(t, buildStarted, "factory Build start")
		sess.mu.Lock()
		build := sess.build
		sess.mu.Unlock()
		if build == nil {
			t.Fatal("descriptor has no in-flight build")
		}

		closeCh := make(chan error, 1)
		go func() {
			_, err := conn.closeSession(context.Background(), sess, 25*time.Millisecond)
			closeCh <- err
		}()
		if err := awaitBootstrapError(t, closeCh, "bounded CloseSession"); err != nil {
			t.Fatalf("closeSession() error = %v", err)
		}
		if _, ok := conn.registry.lookup(sess.id); ok {
			t.Fatal("descriptor still registered after bounded close detach")
		}
		if got := host.closes.Load(); got != 0 {
			t.Fatalf("host Close calls before late build result = %d, want 0", got)
		}

		close(releaseBuild)
		select {
		case <-build.done:
		case <-time.After(testTimeout):
			t.Fatal("late build did not finish")
		}
		if got := host.closes.Load(); got != 1 {
			t.Errorf("late host Close calls = %d, want 1", got)
		}
		if sess.sessionHost() != nil {
			t.Errorf("late host published on descriptor: %v", sess.sessionHost())
		}
		if err := awaitBootstrapError(t, ensureCh, "bootstrap after close"); !errors.Is(err, errSessionClosing) {
			t.Errorf("ensureHost() error = %v, want errSessionClosing", err)
		}
		if factoryCtx := factory.ctxAt(); factoryCtx.Err() == nil {
			t.Fatal("late build context still live after retirement, want canceled")
		}
	})

	t.Run("late failure with host", func(t *testing.T) {
		sess, _ := newBootstrapSession(t, "close-bounded-failure")
		host := &testSessionHost{session: newBootstrapInteractiveSession(t)}
		buildStarted := make(chan struct{}, 1)
		releaseBuild := make(chan struct{})
		factory := &bootstrapScriptedFactory{build: func(context.Context, int, SessionSpec) (SessionHost, error) {
			buildStarted <- struct{}{}
			<-releaseBuild
			return host, errors.New("late factory failure")
		}}
		opts := ServerOptions{Factory: factory, TrustProcessWide: true}
		client := &bootstrapPermissionClient{}
		conn := newBootstrapConnection(t, opts, client)
		if err := conn.registry.insert(sess); err != nil {
			t.Fatalf("insert() error = %v", err)
		}

		leaderCtx := liveBootstrapContext(t)
		ensureCh := make(chan error, 1)
		go func() {
			_, err := sess.ensureHost(leaderCtx, conn.hostCtx, opts, client, &bootstrapTestEventSink{})
			ensureCh <- err
		}()
		awaitBootstrapSignal(t, buildStarted, "factory Build start")
		sess.mu.Lock()
		build := sess.build
		sess.mu.Unlock()
		if build == nil {
			t.Fatal("descriptor has no in-flight build")
		}

		closeCh := make(chan error, 1)
		go func() {
			_, err := conn.closeSession(context.Background(), sess, 25*time.Millisecond)
			closeCh <- err
		}()
		if err := awaitBootstrapError(t, closeCh, "bounded CloseSession"); err != nil {
			t.Fatalf("closeSession() error = %v", err)
		}
		if _, ok := conn.registry.lookup(sess.id); ok {
			t.Fatal("descriptor still registered after bounded close detach")
		}

		close(releaseBuild)
		select {
		case <-build.done:
		case <-time.After(testTimeout):
			t.Fatal("late failed build did not finish")
		}
		if got := host.closes.Load(); got != 1 {
			t.Errorf("late partial host Close calls = %d, want 1", got)
		}
		if sess.sessionHost() != nil {
			t.Errorf("late failed host published on descriptor: %v", sess.sessionHost())
		}
		if err := awaitBootstrapError(t, ensureCh, "bootstrap after late failure"); err == nil {
			t.Fatal("ensureHost() error = nil, want late failure")
		}
	})
}

func TestCloseAllWithTimeoutRetiresLateHost(t *testing.T) {
	sess, _ := newBootstrapSession(t, "close-all-bounded")
	host := &testSessionHost{session: newBootstrapInteractiveSession(t)}
	buildStarted := make(chan struct{}, 1)
	releaseBuild := make(chan struct{})
	factory := &bootstrapScriptedFactory{build: func(context.Context, int, SessionSpec) (SessionHost, error) {
		buildStarted <- struct{}{}
		<-releaseBuild
		return host, nil
	}}
	opts := ServerOptions{Factory: factory, TrustProcessWide: true}
	client := &bootstrapPermissionClient{}
	conn := newBootstrapConnection(t, opts, client)
	if err := conn.registry.insert(sess); err != nil {
		t.Fatalf("insert() error = %v", err)
	}

	leaderCtx := liveBootstrapContext(t)
	ensureCh := make(chan error, 1)
	go func() {
		_, err := sess.ensureHost(leaderCtx, conn.hostCtx, opts, client, &bootstrapTestEventSink{})
		ensureCh <- err
	}()
	awaitBootstrapSignal(t, buildStarted, "factory Build start")
	sess.mu.Lock()
	build := sess.build
	sess.mu.Unlock()
	if build == nil {
		t.Fatal("descriptor has no in-flight build")
	}

	closeAllDone := make(chan struct{})
	go func() {
		conn.closeAllWithTimeout(context.Background(), 25*time.Millisecond)
		close(closeAllDone)
	}()
	awaitBootstrapSignal(t, closeAllDone, "bounded closeAll")
	if _, ok := conn.registry.lookup(sess.id); ok {
		t.Fatal("descriptor still registered after bounded closeAll drain")
	}
	if got := host.closes.Load(); got != 0 {
		t.Fatalf("host Close calls before late build result = %d, want 0", got)
	}

	close(releaseBuild)
	select {
	case <-build.done:
	case <-time.After(testTimeout):
		t.Fatal("late build did not finish after closeAll")
	}
	if got := host.closes.Load(); got != 1 {
		t.Errorf("late host Close calls = %d, want 1", got)
	}
	if sess.sessionHost() != nil {
		t.Errorf("late host published on descriptor: %v", sess.sessionHost())
	}
	if err := awaitBootstrapError(t, ensureCh, "bootstrap after closeAll"); !errors.Is(err, errSessionClosing) {
		t.Errorf("ensureHost() error = %v, want errSessionClosing", err)
	}
}

func TestServeHostLifetimeRetiresPublishedHost(t *testing.T) {
	type serveLifetimeKey struct{}
	serveCtx, cancelServe := context.WithCancel(context.WithValue(context.Background(), serveLifetimeKey{}, "serve-value"))
	defer cancelServe()
	buildStarted := make(chan struct{}, 1)
	host := &testSessionHost{session: newBootstrapInteractiveSession(t)}
	factory := &bootstrapScriptedFactory{build: func(context.Context, int, SessionSpec) (SessionHost, error) {
		buildStarted <- struct{}{}
		return host, nil
	}}
	opts := ServerOptions{Factory: factory, TrustProcessWide: true}
	srv := NewServer(opts)
	connCh := make(chan *connection, 1)
	srv.onConnection = func(conn *connection) { connCh <- conn }
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	t.Cleanup(func() {
		_ = inW.Close()
		_ = outR.Close()
	})
	serveDone := make(chan error, 1)
	go func() { serveDone <- srv.Serve(serveCtx, inR, outW) }()

	var conn *connection
	select {
	case conn = <-connCh:
	case <-time.After(testTimeout):
		t.Fatal("Serve did not publish connection state")
	}
	if conn.hostCtx == nil {
		t.Fatal("connection hostCtx = nil, want Serve lifetime context")
	}
	if got := conn.hostCtx.Value(serveLifetimeKey{}); got != "serve-value" {
		t.Errorf("hostCtx value = %v, want serve-value", got)
	}
	sess, _ := newBootstrapSession(t, "serve-lifetime")
	if err := conn.registry.insert(sess); err != nil {
		t.Fatalf("insert() error = %v", err)
	}

	reqCtx, cancelReq := context.WithCancel(context.Background())
	defer cancelReq()
	ensureCh := make(chan error, 1)
	go func() {
		_, err := sess.ensureHost(reqCtx, conn.hostCtx, opts, nil, &bootstrapTestEventSink{})
		ensureCh <- err
	}()
	awaitBootstrapSignal(t, buildStarted, "factory Build start")
	if err := awaitBootstrapError(t, ensureCh, "ensureHost"); err != nil {
		t.Fatalf("ensureHost() error = %v", err)
	}
	factoryCtx := factory.ctxAt()
	if got := factoryCtx.Value(serveLifetimeKey{}); got != "serve-value" {
		t.Errorf("factory ctx value = %v, want serve-value from Serve", got)
	}

	cancelReq()
	if factoryCtx.Err() != nil {
		t.Fatalf("request cancel killed Serve host lifetime: %v", factoryCtx.Err())
	}
	if got := host.closes.Load(); got != 0 {
		t.Fatalf("host Close calls after request cancel = %d, want 0", got)
	}

	cancelServe()
	err := awaitServe(t, serveDone)
	if !errors.Is(err, context.Canceled) {
		t.Errorf("Serve() error = %v, want context.Canceled", err)
	}
	if got := host.closes.Load(); got != 1 {
		t.Errorf("host Close calls after Serve shutdown = %d, want 1", got)
	}
	if factoryCtx.Err() == nil {
		t.Fatal("factory ctx still live after Serve shutdown, want canceled")
	}
	if conn.hostCtx.Err() == nil {
		t.Fatal("connection hostCtx still live after Serve shutdown, want canceled")
	}
}
