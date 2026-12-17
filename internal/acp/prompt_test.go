package acp

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	sdk "github.com/caelis-labs/acp-go-sdk"

	"github.com/luispabon/steiner/internal/agent"
	"github.com/luispabon/steiner/internal/config"
	"github.com/luispabon/steiner/internal/interactive"
	"github.com/luispabon/steiner/internal/modelcatalog"
	"github.com/luispabon/steiner/internal/output"
	"github.com/luispabon/steiner/internal/provider"
)

type promptTestClient struct {
	mu         sync.Mutex
	calls      int
	permission func(ctx context.Context, call int) (sdk.RequestPermissionResponse, error)
	updates    chan sdk.SessionNotification
}

func newPromptTestClient() *promptTestClient {
	return &promptTestClient{updates: make(chan sdk.SessionNotification, 64)}
}

func (c *promptTestClient) RequestPermission(ctx context.Context, _ sdk.RequestPermissionRequest) (sdk.RequestPermissionResponse, error) {
	c.mu.Lock()
	c.calls++
	call := c.calls
	fn := c.permission
	c.mu.Unlock()
	if fn != nil {
		return fn(ctx, call)
	}
	return sdk.RequestPermissionResponse{}, errors.New("unexpected permission request")
}

func (c *promptTestClient) SessionUpdate(_ context.Context, params sdk.SessionNotification) error {
	select {
	case c.updates <- params:
	default:
	}
	return nil
}

func (c *promptTestClient) ReadTextFile(context.Context, sdk.ReadTextFileRequest) (sdk.ReadTextFileResponse, error) {
	return sdk.ReadTextFileResponse{}, errors.New("unexpected read request")
}

func (c *promptTestClient) WriteTextFile(context.Context, sdk.WriteTextFileRequest) (sdk.WriteTextFileResponse, error) {
	return sdk.WriteTextFileResponse{}, errors.New("unexpected write request")
}

func (c *promptTestClient) permissionCallCount() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.calls
}

func (c *promptTestClient) setPermission(fn func(ctx context.Context, call int) (sdk.RequestPermissionResponse, error)) {
	c.mu.Lock()
	c.permission = fn
	c.mu.Unlock()
}

func awaitPromptValue[T any](t *testing.T, ch <-chan T, what string) T {
	t.Helper()
	select {
	case v := <-ch:
		return v
	case <-time.After(testTimeout):
		t.Fatalf("timed out waiting for %s", what)
		var zero T
		return zero
	}
}

type promptTestHost struct {
	session  *interactive.Session
	choices  []modelcatalog.ModelChoice
	resolved map[string]provider.ResolvedModel
	closes   atomic.Int32
}

func (h *promptTestHost) Session() *interactive.Session { return h.session }

func (h *promptTestHost) ModelChoices() []modelcatalog.ModelChoice { return h.choices }

func (h *promptTestHost) ResolveModel(alias string) (provider.ResolvedModel, error) {
	if model, ok := h.resolved[alias]; ok {
		return model, nil
	}
	return provider.ResolvedModel{}, errors.New("not used")
}

func (h *promptTestHost) Close(ctx context.Context) error {
	h.closes.Add(1)
	if h.session != nil {
		h.session.Close(ctx)
	}
	return nil
}

type promptTestRunResult struct {
	result interactive.RunResult
	err    error
}

type promptTestRunner struct {
	onRun     func(context.Context, interactive.RunInput) (interactive.RunResult, error)
	onCompact func(context.Context, []agent.Message, agent.ConversationLineage, agent.LastMainRequest, []provider.ToolSpec, string) ([]agent.Message, bool, bool, error)
}

func (r *promptTestRunner) Run(ctx context.Context, in interactive.RunInput) (interactive.RunResult, error) {
	return r.onRun(ctx, in)
}

func (r *promptTestRunner) CompactWithLineage(ctx context.Context, conversation []agent.Message, lineage agent.ConversationLineage, last agent.LastMainRequest, tools []provider.ToolSpec, steering string) ([]agent.Message, bool, bool, error) {
	if r.onCompact != nil {
		return r.onCompact(ctx, conversation, lineage, last, tools, steering)
	}
	return conversation, false, false, nil
}

func promptTestCompleted(in interactive.RunInput, answer string) interactive.RunResult {
	conv := append(append([]agent.Message(nil), in.Conversation...), agent.Message{
		Role:    agent.MessageRoleAssistant,
		Content: answer,
	})
	return interactive.RunResult{Conversation: conv, StopReason: agent.StopReasonComplete}
}

func promptTestLastUserMessage(conv []agent.Message) agent.Message {
	for i := len(conv) - 1; i >= 0; i-- {
		if conv[i].Role == agent.MessageRoleUser {
			return conv[i]
		}
	}
	return agent.Message{}
}

func TestPromptProtocolCompletionAndClose(t *testing.T) {
	root, _ := testLifecycleRoot(t)
	canonicalRoot := mustEvalSymlinks(t, root)
	client := newPromptTestClient()
	client.setPermission(func(context.Context, int) (sdk.RequestPermissionResponse, error) {
		return sdk.RequestPermissionResponse{}, errors.New("unexpected trust prompt")
	})

	runStarted := make(chan interactive.RunInput, 1)
	runRelease := make(chan promptTestRunResult, 2)
	buildCalls := atomic.Int32{}
	var liveHost *promptTestHost
	var liveHostMu sync.Mutex
	factory := &bootstrapScriptedFactory{build: func(_ context.Context, _ int, spec SessionSpec) (SessionHost, error) {
		buildCalls.Add(1)
		live, err := interactive.NewSession(interactive.Dependencies{
			BaseEvents: spec.Events,
			WorkDir:    spec.ProjectRoot,
		})
		if err != nil {
			return nil, err
		}
		live.SetRunner(&promptTestRunner{onRun: func(ctx context.Context, in interactive.RunInput) (interactive.RunResult, error) {
			live.EventSink().Emit(output.NewAssistantChunkEventWithSource(1, "working", output.ChunkSourceAssistant))
			select {
			case runStarted <- in:
			case <-ctx.Done():
				return interactive.RunResult{}, ctx.Err()
			}
			select {
			case res := <-runRelease:
				if res.err != nil {
					return interactive.RunResult{}, res.err
				}
				if res.result.Conversation == nil {
					res.result = promptTestCompleted(in, "done")
				}
				return res.result, nil
			case <-ctx.Done():
				return interactive.RunResult{}, ctx.Err()
			}
		}})
		host := &promptTestHost{session: live}
		liveHostMu.Lock()
		liveHost = host
		liveHostMu.Unlock()
		return host, nil
	}}
	opts := ServerOptions{Factory: factory, LoadConfig: stubConfigLoader(t, config.Config{}, nil, nil)}
	sdkClient, conn, _, _ := startLifecyclePipe(t, opts, client)
	initializeLifecycleClient(t, sdkClient)
	ctx, cancel := context.WithTimeout(context.Background(), testTimeout)
	defer cancel()

	newResp, err := sdkClient.NewSession(ctx, sdk.NewSessionRequest{Cwd: canonicalRoot, McpServers: []sdk.McpServer{}})
	if err != nil {
		t.Fatalf("NewSession() error = %v", err)
	}
	desc, ok := conn.registry.lookup(string(newResp.SessionId))
	if !ok {
		t.Fatalf("session %q not registered", newResp.SessionId)
	}
	if desc.protocolSnapshot() != nil {
		t.Fatal("session published protocol state before the first prompt")
	}

	imageEncoded, _ := pngPromptImage(t, 2, 2)
	type promptResult struct {
		resp sdk.PromptResponse
		err  error
	}
	promptCh := make(chan promptResult, 1)
	go func() {
		resp, err := sdkClient.Prompt(ctx, sdk.PromptRequest{
			SessionId: newResp.SessionId,
			Prompt: []sdk.ContentBlock{
				sdk.TextBlock("exact prompt"),
				promptImageBlock("image/png", imageEncoded),
			},
		})
		promptCh <- promptResult{resp: resp, err: err}
	}()

	started := awaitPromptValue(t, runStarted, "runner start")
	last := promptTestLastUserMessage(started.Conversation)
	if !strings.Contains(last.Content, "exact prompt") {
		t.Errorf("runner user message = %q, want exact prompt", last.Content)
	}
	if len(last.Images) != 1 || last.Images[0].MediaType != "image/png" || last.Images[0].Data != imageEncoded {
		t.Errorf("runner images = %+v, want one preserved PNG", last.Images)
	}

	update := awaitPromptValue(t, client.updates, "assistant update before completion")
	if update.SessionId != newResp.SessionId {
		t.Errorf("update session id = %q, want %q", update.SessionId, newResp.SessionId)
	}
	select {
	case res := <-promptCh:
		t.Fatalf("Prompt returned before settled state: %+v", res)
	default:
	}

	runRelease <- promptTestRunResult{}
	first := awaitPromptValue(t, promptCh, "first Prompt response")
	if first.err != nil {
		t.Fatalf("Prompt() error = %v", first.err)
	}
	if first.resp.StopReason != sdk.StopReasonEndTurn {
		t.Errorf("Prompt StopReason = %q, want %q", first.resp.StopReason, sdk.StopReasonEndTurn)
	}

	// A second prompt reuses the published host and completes on its own turn.
	promptCh2 := make(chan promptResult, 1)
	go func() {
		resp, err := sdkClient.Prompt(ctx, sdk.PromptRequest{
			SessionId: newResp.SessionId,
			Prompt:    []sdk.ContentBlock{sdk.TextBlock("second prompt")},
		})
		promptCh2 <- promptResult{resp: resp, err: err}
	}()
	secondStarted := awaitPromptValue(t, runStarted, "second runner start")
	if got := promptTestLastUserMessage(secondStarted.Conversation).Content; !strings.Contains(got, "second prompt") {
		t.Errorf("second runner message = %q, want second prompt", got)
	}
	runRelease <- promptTestRunResult{}
	second := awaitPromptValue(t, promptCh2, "second Prompt response")
	if second.err != nil {
		t.Fatalf("second Prompt() error = %v", second.err)
	}
	if second.resp.StopReason != sdk.StopReasonEndTurn {
		t.Errorf("second StopReason = %q, want end_turn", second.resp.StopReason)
	}
	if got := buildCalls.Load(); got != 1 {
		t.Errorf("factory Build calls = %d, want 1", got)
	}

	proto := desc.protocolSnapshot()
	if proto == nil {
		t.Fatal("protocol state nil after prompt")
	}
	if _, err := sdkClient.CloseSession(ctx, sdk.CloseSessionRequest{SessionId: newResp.SessionId}); err != nil {
		t.Fatalf("CloseSession() error = %v", err)
	}
	select {
	case <-proto.sink.done:
	case <-time.After(testTimeout):
		t.Fatal("session update sink goroutine leaked after close")
	}
	liveHostMu.Lock()
	host := liveHost
	liveHostMu.Unlock()
	if host == nil || host.closes.Load() != 1 {
		var got int32
		if host != nil {
			got = host.closes.Load()
		}
		t.Errorf("host closes = %d, want 1", got)
	}
}

func TestPromptBootstrapCancelAllowsLaterPrompt(t *testing.T) {
	root, _ := testLifecycleRoot(t)
	canonicalRoot := mustEvalSymlinks(t, root)
	writeTrustProjectConfig(t, canonicalRoot, safeTrustTestConfig)
	client := newPromptTestClient()
	trustCalls := make(chan int, 4)
	releaseFirstTrust := make(chan struct{})
	var releaseOnce sync.Once
	client.setPermission(func(ctx context.Context, call int) (sdk.RequestPermissionResponse, error) {
		trustCalls <- call
		if call == 1 {
			select {
			case <-ctx.Done():
				return sdk.RequestPermissionResponse{}, ctx.Err()
			case <-releaseFirstTrust:
				return trustCancelledResponse(), nil
			}
		}
		return trustSelectedResponse("allow_once"), nil
	})

	buildCalls := atomic.Int32{}
	runStarted := make(chan interactive.RunInput, 1)
	runRelease := make(chan promptTestRunResult, 2)
	factory := &bootstrapScriptedFactory{build: func(_ context.Context, _ int, spec SessionSpec) (SessionHost, error) {
		buildCalls.Add(1)
		live, err := interactive.NewSession(interactive.Dependencies{BaseEvents: spec.Events, WorkDir: spec.ProjectRoot})
		if err != nil {
			return nil, err
		}
		live.SetRunner(&promptTestRunner{onRun: func(ctx context.Context, in interactive.RunInput) (interactive.RunResult, error) {
			select {
			case runStarted <- in:
			case <-ctx.Done():
				return interactive.RunResult{}, ctx.Err()
			}
			select {
			case res := <-runRelease:
				if res.result.Conversation == nil {
					res.result = promptTestCompleted(in, "allowed")
				}
				return res.result, nil
			case <-ctx.Done():
				return interactive.RunResult{}, ctx.Err()
			}
		}})
		return &promptTestHost{session: live}, nil
	}}
	opts := ServerOptions{Factory: factory, LoadConfig: stubConfigLoader(t, config.Config{}, nil, nil)}
	sdkClient, _, _, _ := startLifecyclePipe(t, opts, client)
	initializeLifecycleClient(t, sdkClient)
	ctx, cancel := context.WithTimeout(context.Background(), testTimeout)
	defer cancel()

	newResp, err := sdkClient.NewSession(ctx, sdk.NewSessionRequest{Cwd: canonicalRoot, McpServers: []sdk.McpServer{}})
	if err != nil {
		t.Fatalf("NewSession() error = %v", err)
	}

	type promptResult struct {
		resp sdk.PromptResponse
		err  error
	}
	firstCh := make(chan promptResult, 1)
	go func() {
		resp, err := sdkClient.Prompt(ctx, sdk.PromptRequest{
			SessionId: newResp.SessionId,
			Prompt:    []sdk.ContentBlock{sdk.TextBlock("cancelled first")},
		})
		firstCh <- promptResult{resp: resp, err: err}
	}()
	if got := awaitPromptValue(t, trustCalls, "first trust prompt"); got != 1 {
		t.Fatalf("first trust call = %d, want 1", got)
	}
	if got := buildCalls.Load(); got != 0 {
		t.Fatalf("factory Build calls before trust decision = %d, want 0", got)
	}
	if err := sdkClient.Cancel(ctx, sdk.CancelNotification{SessionId: newResp.SessionId}); err != nil {
		t.Fatalf("Cancel() error = %v", err)
	}
	first := awaitPromptValue(t, firstCh, "cancelled Prompt response")
	releaseOnce.Do(func() { close(releaseFirstTrust) })
	if first.err != nil {
		t.Fatalf("cancelled Prompt() error = %v", first.err)
	}
	if first.resp.StopReason != sdk.StopReasonCancelled {
		t.Errorf("cancelled StopReason = %q, want %q", first.resp.StopReason, sdk.StopReasonCancelled)
	}

	secondCh := make(chan promptResult, 1)
	go func() {
		resp, err := sdkClient.Prompt(ctx, sdk.PromptRequest{
			SessionId: newResp.SessionId,
			Prompt:    []sdk.ContentBlock{sdk.TextBlock("second allowed")},
		})
		secondCh <- promptResult{resp: resp, err: err}
	}()
	if got := awaitPromptValue(t, trustCalls, "second trust prompt"); got != 2 {
		t.Fatalf("second trust call = %d, want 2", got)
	}
	started := awaitPromptValue(t, runStarted, "second runner start")
	last := promptTestLastUserMessage(started.Conversation)
	if !strings.Contains(last.Content, "second allowed") || strings.Contains(last.Content, "cancelled first") {
		t.Errorf("second runner message = %q, want only the later prompt", last.Content)
	}
	runRelease <- promptTestRunResult{}
	second := awaitPromptValue(t, secondCh, "second Prompt response")
	if second.err != nil {
		t.Fatalf("second Prompt() error = %v", second.err)
	}
	if second.resp.StopReason != sdk.StopReasonEndTurn {
		t.Errorf("second StopReason = %q, want end_turn", second.resp.StopReason)
	}
	if got := buildCalls.Load(); got != 1 {
		t.Errorf("factory Build calls = %d, want 1", got)
	}
	if got := client.permissionCallCount(); got != 2 {
		t.Errorf("RequestPermission calls = %d, want 2", got)
	}
	if _, err := sdkClient.CloseSession(ctx, sdk.CloseSessionRequest{SessionId: newResp.SessionId}); err != nil {
		t.Fatalf("CloseSession() error = %v", err)
	}
}

func TestPromptUnknownAndInvalidRequests(t *testing.T) {
	root, _ := testLifecycleRoot(t)
	canonicalRoot := mustEvalSymlinks(t, root)
	factory := &countingFactory{}
	loadCall := loadConfigCall{}
	opts := ServerOptions{Factory: factory, LoadConfig: stubConfigLoader(t, config.Config{}, nil, &loadCall)}
	sdkClient, _, _, _ := startLifecyclePipe(t, opts, newPromptTestClient())
	initializeLifecycleClient(t, sdkClient)
	ctx, cancel := context.WithTimeout(context.Background(), testTimeout)
	defer cancel()

	_, err := sdkClient.Prompt(ctx, sdk.PromptRequest{
		SessionId: "missing-session",
		Prompt:    []sdk.ContentBlock{sdk.TextBlock("hello")},
	})
	requireSessionError(t, "unknown prompt session", err, -32002, "missing-session")

	_, err = sdkClient.Prompt(ctx, sdk.PromptRequest{
		SessionId: "",
		Prompt:    []sdk.ContentBlock{sdk.TextBlock("hello")},
	})
	requireProtocolError(t, "empty prompt session id", err, -32602)

	newResp, err := sdkClient.NewSession(ctx, sdk.NewSessionRequest{Cwd: canonicalRoot, McpServers: []sdk.McpServer{}})
	if err != nil {
		t.Fatalf("NewSession() error = %v", err)
	}
	_, err = sdkClient.Prompt(ctx, sdk.PromptRequest{
		SessionId: newResp.SessionId,
		Prompt:    []sdk.ContentBlock{promptImageBlock("image/png", "%%%")},
	})
	requireProtocolError(t, "invalid prompt content", err, -32602)
	if got := factory.calls.Load(); got != 0 {
		t.Errorf("factory Build calls = %d, want 0", got)
	}

	err = sdkClient.Cancel(ctx, sdk.CancelNotification{SessionId: "missing-session"})
	if err != nil {
		t.Fatalf("Cancel(unknown) error = %v", err)
	}
}

func TestPromptSteerErrorMapping(t *testing.T) {
	proto := &sessionProtocol{sessionID: "s", logger: slog.New(slog.DiscardHandler)}
	if err := proto.steerPrompt("x", nil, "id"); !errors.Is(err, errSessionRuntimeUnavailable) {
		t.Fatalf("steer without actions = %v, want unavailable", err)
	}
	actions := &promptTestActions{steerErr: interactive.ErrNoActiveRun}
	if !proto.installActions(actions) {
		t.Fatal("installActions() = false, want true")
	}
	if err := proto.steerPrompt("prompt text", nil, "id"); !errors.Is(err, errSteerNotRunning) {
		t.Fatalf("steer ErrNoActiveRun = %v, want controller sentinel", err)
	}
	actions.steerErr = &interactive.SteerQueuedError{Err: errors.New("post-enqueue warning")}
	images := []agent.ImageBlock{{MediaType: "image/png", Data: "ZGF0YQ=="}}
	if err := proto.steerPrompt("prompt text", images, "id"); err != nil {
		t.Fatalf("steer SteerQueuedError = %v, want accepted", err)
	}
	if !actions.sawSteerText("prompt text") || !actions.sawSteerImages() {
		t.Fatal("steer input or images not passed through")
	}
	boom := errors.New("boom")
	actions.steerErr = boom
	if err := proto.steerPrompt("prompt text", nil, "id"); !errors.Is(err, boom) {
		t.Fatalf("steer other error = %v, want boom", err)
	}
	if err := proto.submitPrompt("submit text", images, "sid"); err != nil {
		t.Fatalf("submitPrompt() error = %v", err)
	}
	if !actions.sawSubmitText("submit text") || !actions.sawSubmitImages() {
		t.Fatal("submit input or images not passed through")
	}
}

func newWiredOwnershipProtocol(logger *slog.Logger) *sessionProtocol {
	if logger == nil {
		logger = slog.New(slog.DiscardHandler)
	}
	proto := &sessionProtocol{
		sessionID: "session-1",
		ctx:       context.Background(),
		logger:    logger,
	}
	proto.perm = &permissionBridge{}
	proto.handoff = &handoffBridge{}
	wirePromptOwnership(proto)
	return proto
}

func TestPromptWireOwnershipCallbacks(t *testing.T) {
	t.Run("withdraw returns false without actions", func(t *testing.T) {
		proto := newWiredOwnershipProtocol(nil)
		if proto.own.cfg.withdraw("acp-1") {
			t.Error("withdraw without actions = true, want false")
		}
	})

	t.Run("withdraw forwards submission id", func(t *testing.T) {
		proto := newWiredOwnershipProtocol(nil)
		actions := &promptTestActions{withdrawResult: true}
		if !proto.installActions(actions) {
			t.Fatal("installActions() = false, want true")
		}
		if !proto.own.cfg.withdraw("acp-7") {
			t.Error("withdraw() = false, want true")
		}
		if got := actions.withdrawnSubmission(); got != "acp-7" {
			t.Errorf("withdrawn submission = %q, want %q", got, "acp-7")
		}
	})

	t.Run("withdraw forwards false result", func(t *testing.T) {
		proto := newWiredOwnershipProtocol(nil)
		actions := &promptTestActions{withdrawResult: false}
		if !proto.installActions(actions) {
			t.Fatal("installActions() = false, want true")
		}
		if proto.own.cfg.withdraw("acp-9") {
			t.Error("withdraw() = true, want false")
		}
		if got := actions.withdrawnSubmission(); got != "acp-9" {
			t.Errorf("withdrawn submission = %q, want %q", got, "acp-9")
		}
	})

	t.Run("interrupt without actions is a no-op", func(t *testing.T) {
		var logs bytes.Buffer
		logger := slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
		proto := newWiredOwnershipProtocol(logger)
		proto.own.cfg.interrupt()
		if logs.Len() != 0 {
			t.Errorf("interrupt without actions logged %q, want none", logs.String())
		}
	})

	t.Run("interrupt success logs nothing", func(t *testing.T) {
		var logs bytes.Buffer
		logger := slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
		proto := newWiredOwnershipProtocol(logger)
		actions := &promptTestActions{}
		if !proto.installActions(actions) {
			t.Fatal("installActions() = false, want true")
		}
		proto.own.cfg.interrupt()
		handled := actions.handledActions()
		if len(handled) != 1 {
			t.Fatalf("handled actions = %d, want 1", len(handled))
		}
		if _, ok := handled[0].(interactive.InterruptActiveRun); !ok {
			t.Errorf("handled action = %T, want interactive.InterruptActiveRun", handled[0])
		}
		if logs.Len() != 0 {
			t.Errorf("successful interrupt logged %q, want none", logs.String())
		}
	})

	t.Run("interrupt forwards action and logs failure", func(t *testing.T) {
		var logs bytes.Buffer
		logger := slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
		proto := newWiredOwnershipProtocol(logger)
		actions := &promptTestActions{handleErr: errors.New("interrupt failed")}
		if !proto.installActions(actions) {
			t.Fatal("installActions() = false, want true")
		}
		proto.own.cfg.interrupt()
		handled := actions.handledActions()
		if len(handled) != 1 {
			t.Fatalf("handled actions = %d, want 1", len(handled))
		}
		if _, ok := handled[0].(interactive.InterruptActiveRun); !ok {
			t.Errorf("handled action = %T, want interactive.InterruptActiveRun", handled[0])
		}
		if !strings.Contains(logs.String(), "acp interrupt active run failed") {
			t.Errorf("interrupt failure log = %q, want failure entry", logs.String())
		}
	})

	t.Run("cancel permissions cancels permission and handoff requests", func(t *testing.T) {
		proto := newWiredOwnershipProtocol(nil)
		permissionCtx, cancelPermission := context.WithCancel(context.Background())
		defer cancelPermission()
		handoffCtx, cancelHandoff := context.WithCancel(context.Background())
		defer cancelHandoff()
		proto.perm.inflight = map[uint64]inflightPermission{1: {cancel: cancelPermission}}
		proto.handoff.active = &handoffOperation{cancel: cancelHandoff}

		proto.own.cfg.cancelPermissions()
		if permissionCtx.Err() == nil {
			t.Error("permission context is live, want cancelled")
		}
		if handoffCtx.Err() == nil {
			t.Error("handoff context is live, want cancelled")
		}
	})

	t.Run("scoped child permission stays live during cancel permissions", func(t *testing.T) {
		proto := newWiredOwnershipProtocol(nil)
		foregroundCtx, cancelForeground := context.WithCancel(context.Background())
		defer cancelForeground()
		childCtx, cancelChild := context.WithCancel(context.Background())
		defer cancelChild()
		proto.perm.inflight = map[uint64]inflightPermission{
			1: {agentID: "", sessionID: "session-1", cancel: cancelForeground},
			2: {agentID: "child-1", sessionID: "child-session", cancel: cancelChild},
		}

		proto.own.cfg.cancelPermissions()
		if foregroundCtx.Err() == nil {
			t.Error("foreground permission context is live, want cancelled")
		}
		if childCtx.Err() != nil {
			t.Errorf("child permission context error = %v, want live", childCtx.Err())
		}
	})

	t.Run("handoff busy reports bridge flag", func(t *testing.T) {
		proto := newWiredOwnershipProtocol(nil)
		if proto.own.cfg.handoffBusy() {
			t.Error("handoffBusy() = true, want false")
		}
		proto.handoff.busyFlag.Store(true)
		if !proto.own.cfg.handoffBusy() {
			t.Error("handoffBusy() = false, want true")
		}
	})
}

type promptTestActions struct {
	mu             sync.Mutex
	steerErr       error
	steerText      string
	steerImages    int
	submitText     string
	submitImages   int
	handleErr      error
	handled        []interactive.Action
	withdrawResult bool
	withdrawnID    string
}

func (a *promptTestActions) Handle(_ context.Context, action interactive.Action) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.handled = append(a.handled, action)
	if sub, ok := action.(interactive.SubmitPrompt); ok {
		a.submitText = sub.Text
		a.submitImages = len(sub.Images)
	}
	return a.handleErr
}

func (a *promptTestActions) Steer(_ context.Context, in interactive.SteerInput) error {
	a.mu.Lock()
	a.steerText = in.Text
	a.steerImages = len(in.Images)
	err := a.steerErr
	a.mu.Unlock()
	return err
}

func (a *promptTestActions) WithdrawSubmission(id string) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.withdrawnID = id
	return a.withdrawResult
}

func (a *promptTestActions) HandoffSession() handoffSession { return nil }

func (a *promptTestActions) handledActions() []interactive.Action {
	a.mu.Lock()
	defer a.mu.Unlock()
	return append([]interactive.Action(nil), a.handled...)
}

func (a *promptTestActions) withdrawnSubmission() string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.withdrawnID
}

func (a *promptTestActions) sawSteerText(text string) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.steerText == text
}

func (a *promptTestActions) sawSteerImages() bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.steerImages == 1
}

func (a *promptTestActions) sawSubmitText(text string) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.submitText == text
}

func (a *promptTestActions) sawSubmitImages() bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.submitImages == 1
}

func promptTestDelegationTracker(sessionID string) *delegationTracker {
	tracker := newDelegationTracker(delegationTrackerOptions{
		parentSessionID: sessionID,
		threadID:        sessionID,
		caps:            clientCapabilities{subagents: true},
	})
	// An accepted occurrence with no terminal event stays outstanding until close settles it.
	tracker.Handle(output.NewDelegationAcceptedEvent(output.DelegationOccurrence{
		CallID: "call-1", BatchID: "batch-1", AgentID: "child-1",
	}, ""))
	return tracker
}

func TestUpdateSinkFlushStopped(t *testing.T) {
	t.Parallel()
	stopCause := errors.New("session lifetime stopped")
	canceledCtx, cancelCanceled := context.WithCancel(context.Background())
	cancelCanceled()
	causedCtx, cancelCaused := context.WithCancelCause(context.Background())
	cancelCaused(stopCause)
	closedBarrier := make(chan struct{})
	close(closedBarrier)
	openBarrier := make(chan struct{})
	tests := []struct {
		name    string
		ctx     context.Context
		barrier <-chan struct{}
		want    error
	}{
		{name: "closed barrier live context", ctx: context.Background(), barrier: closedBarrier},
		{name: "closed barrier canceled context", ctx: canceledCtx, barrier: closedBarrier},
		{name: "open barrier live context", ctx: context.Background(), barrier: openBarrier, want: errUpdateSinkClosed},
		{name: "open barrier canceled context", ctx: canceledCtx, barrier: openBarrier, want: context.Canceled},
		{name: "open barrier custom cause", ctx: causedCtx, barrier: openBarrier, want: stopCause},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			sink := &updateSink{ctx: tt.ctx}
			err := sink.flushStopped(tt.barrier)
			if tt.want == nil {
				if err != nil {
					t.Fatalf("flushStopped() error = %v, want nil", err)
				}
				return
			}
			if !errors.Is(err, tt.want) {
				t.Fatalf("flushStopped() error = %v, want %v", err, tt.want)
			}
		})
	}
}

func TestUnavailableClientMethods(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	client := unavailableClient{}
	tests := []struct {
		name string
		call func() (any, error)
		want any
	}{
		{
			name: "SessionUpdate",
			call: func() (any, error) {
				return nil, client.SessionUpdate(ctx, sdk.SessionNotification{})
			},
		},
		{
			name: "RequestPermission",
			call: func() (any, error) {
				resp, err := client.RequestPermission(ctx, sdk.RequestPermissionRequest{})
				return resp, err
			},
			want: sdk.RequestPermissionResponse{},
		},
		{
			name: "ReadTextFile",
			call: func() (any, error) {
				resp, err := client.ReadTextFile(ctx, sdk.ReadTextFileRequest{})
				return resp, err
			},
			want: sdk.ReadTextFileResponse{},
		},
		{
			name: "WriteTextFile",
			call: func() (any, error) {
				resp, err := client.WriteTextFile(ctx, sdk.WriteTextFileRequest{})
				return resp, err
			},
			want: sdk.WriteTextFileResponse{},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := tt.call()
			if !errors.Is(err, errClientUnavailable) {
				t.Errorf("%s error = %v, want %v", tt.name, err, errClientUnavailable)
			}
			if !reflect.DeepEqual(got, tt.want) {
				t.Errorf("%s result = %#v, want %#v", tt.name, got, tt.want)
			}
		})
	}
}

func TestPromptEnsurePromptProtocolRequiresClient(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		conn *connection
	}{
		{name: "nil connection"},
		{name: "nil client", conn: &connection{server: NewServer(ServerOptions{})}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			sess := &acpSession{id: "session-1"}
			proto, err := sess.ensurePromptProtocol(tt.conn)
			if !errors.Is(err, errClientUnavailable) {
				t.Fatalf("ensurePromptProtocol() error = %v, want %v", err, errClientUnavailable)
			}
			if proto != nil {
				t.Errorf("ensurePromptProtocol() protocol = %+v, want nil", proto)
			}
			if got := sess.protocolSnapshot(); got != nil {
				t.Errorf("descriptor protocol = %+v, want nil", got)
			}
		})
	}
}

func TestPromptEnsurePromptProtocolSinkFailure(t *testing.T) {
	t.Parallel()
	conn := &connection{server: NewServer(ServerOptions{}), client: newPromptTestClient()}
	sess := &acpSession{id: ""}
	proto, err := sess.ensurePromptProtocol(conn)
	if err == nil {
		t.Fatal("ensurePromptProtocol() error = nil, want wrapped sink session id error")
	}
	if !strings.Contains(err.Error(), "create session update sink") || !strings.Contains(err.Error(), "session id is required") {
		t.Fatalf("ensurePromptProtocol() error = %v, want wrapped sink session id error", err)
	}
	inner := errors.Unwrap(err)
	if inner == nil {
		t.Fatalf("ensurePromptProtocol() error = %v, want wrapped inner error", err)
	}
	if !strings.Contains(inner.Error(), "session id is required") {
		t.Errorf("ensurePromptProtocol() inner error = %v, want update sink session id error", inner)
	}
	if proto != nil {
		t.Errorf("ensurePromptProtocol() protocol = %+v, want nil", proto)
	}
	if got := sess.protocolSnapshot(); got != nil {
		t.Errorf("descriptor protocol = %+v, want nil", got)
	}
}

func TestPromptEnsurePromptProtocolNilHostContext(t *testing.T) {
	client := newPromptTestClient()
	conn := &connection{server: NewServer(ServerOptions{}), client: client}
	sess := &acpSession{id: "session-1"}
	proto, err := sess.ensurePromptProtocol(conn)
	if err != nil {
		t.Fatalf("ensurePromptProtocol() error = %v", err)
	}
	if proto == nil {
		t.Fatal("ensurePromptProtocol() protocol = nil, want published protocol")
	}
	closeProtoSink := func() {
		closeCtx, cancelClose := context.WithTimeout(context.Background(), testTimeout)
		defer cancelClose()
		proto.closeSink(closeCtx)
	}
	t.Cleanup(closeProtoSink)
	if sess.protocolSnapshot() != proto {
		t.Error("ensurePromptProtocol() did not publish the protocol on the descriptor")
	}
	if proto.ctx == nil {
		t.Fatal("protocol context = nil, want background context")
	}
	if proto.ctx.Err() != nil {
		t.Errorf("protocol context error = %v, want nil", proto.ctx.Err())
	}
	if proto.ctx.Done() != nil {
		t.Errorf("protocol context Done() = %v, want nil background channel", proto.ctx.Done())
	}
	if _, ok := proto.ctx.Deadline(); ok {
		t.Error("protocol context has a deadline, want background context")
	}
	closeProtoSink()
	awaitPromptValue(t, proto.sink.done, "update sink done after close")
}

// TestRefreshConfigOptionsEmitsChangedOptions pins the nil-return invariant of
// the emit callback: the refresh completes and delivers changed options, and a
// repeat refresh with unchanged options emits nothing.
func TestRefreshConfigOptionsEmitsChangedOptions(t *testing.T) {
	client := newPromptTestClient()
	sink := newTestUpdateSink(t, updateSinkOptions{client: client})
	sess := &acpSession{id: "session-1", preConfig: configOptionTestConfig(nil)}
	proto := &sessionProtocol{
		sessionID: "session-1",
		logger:    slog.New(slog.DiscardHandler),
		session:   sess,
		sink:      sink,
	}

	proto.refreshConfigOptions()
	flushUpdateSink(t, sink)
	var options []sdk.SessionConfigOption
	for len(client.updates) > 0 {
		update := <-client.updates
		if update.Update.ConfigOptionUpdate != nil {
			options = update.Update.ConfigOptionUpdate.ConfigOptions
		}
	}
	if configOptionSelectByID(options, configOptionMode) == nil {
		t.Fatalf("refresh emitted config options %+v, want mode option", options)
	}

	proto.refreshConfigOptions()
	flushUpdateSink(t, sink)
	select {
	case extra := <-client.updates:
		t.Errorf("second refresh emitted %+v, want none", extra.Update)
	default:
	}
}

func TestPromptCloseSinkFailureBehavior(t *testing.T) {
	t.Run("stopped sink", func(t *testing.T) {
		client := newPromptTestClient()
		stopCause := errors.New("session lifetime stopped")
		parentCtx, cancelParent := context.WithCancelCause(context.Background())
		cancelParent(stopCause)
		sink := newTestUpdateSink(t, updateSinkOptions{ctx: parentCtx, client: client})
		delegations := promptTestDelegationTracker("session-1")
		proto := &sessionProtocol{
			sessionID:   "session-1",
			logger:      slog.New(slog.DiscardHandler),
			sink:        sink,
			delegations: delegations,
		}

		closeCtx, cancelClose := context.WithTimeout(context.Background(), testTimeout)
		defer cancelClose()
		returned := make(chan struct{})
		go func() {
			proto.closeSink(closeCtx)
			close(returned)
		}()
		awaitPromptValue(t, returned, "closeSink return for stopped sink")

		if cause := context.Cause(sink.ctx); !errors.Is(cause, stopCause) {
			t.Errorf("sink stop cause after closeSink = %v, want %v", cause, stopCause)
		}
		if left := delegations.settleOutstanding(); len(left) != 0 {
			t.Errorf("settleOutstanding() after closeSink = %+v, want none", left)
		}
		awaitPromptValue(t, sink.done, "stopped sink done")
		select {
		case update := <-client.updates:
			t.Errorf("closeSink delivered update %+v to a stopped sink, want none", update)
		default:
		}
	})

	t.Run("canceled close context with blocked sender", func(t *testing.T) {
		client := newPromptTestClient()
		observerStarted := make(chan struct{})
		release := make(chan struct{})
		var releaseOnce sync.Once
		sink := newTestUpdateSink(t, updateSinkOptions{
			ctx:    context.Background(),
			client: client,
			onEvent: func(output.Event) {
				close(observerStarted)
				<-release
			},
		})
		t.Cleanup(func() { releaseOnce.Do(func() { close(release) }) })

		sink.Emit(output.NewReplayStartedEvent())
		awaitPromptValue(t, observerStarted, "blocked sink observer")

		delegations := promptTestDelegationTracker("session-1")
		proto := &sessionProtocol{
			sessionID:   "session-1",
			logger:      slog.New(slog.DiscardHandler),
			sink:        sink,
			delegations: delegations,
		}
		closeCtx, cancelClose := context.WithCancel(context.Background())
		cancelClose()
		returned := make(chan struct{})
		go func() {
			proto.closeSink(closeCtx)
			close(returned)
		}()
		awaitPromptValue(t, returned, "closeSink return with canceled context")

		if cause := context.Cause(sink.ctx); !errors.Is(cause, errUpdateSinkClosed) {
			t.Errorf("sink stop cause after closeSink = %v, want %v", cause, errUpdateSinkClosed)
		}
		if left := delegations.settleOutstanding(); len(left) != 0 {
			t.Errorf("settleOutstanding() after closeSink = %+v, want none", left)
		}
		releaseOnce.Do(func() { close(release) })
		awaitPromptValue(t, sink.done, "sink done after observer release")
		select {
		case update := <-client.updates:
			t.Errorf("closeSink delivered update %+v while closing, want none", update)
		default:
		}
	})
}
