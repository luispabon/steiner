package acp

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	sdk "github.com/caelis-labs/acp-go-sdk"

	"github.com/luispabon/steiner/internal/agent"
	"github.com/luispabon/steiner/internal/config"
	"github.com/luispabon/steiner/internal/interactive"
	"github.com/luispabon/steiner/internal/output"
	"github.com/luispabon/steiner/internal/tool"
)

// raceGate is a one-shot signal that survives cleanup after a failed test.
type raceGate struct {
	once sync.Once
	ch   chan struct{}
}

func newRaceGate() *raceGate {
	return &raceGate{ch: make(chan struct{})}
}

func (g *raceGate) release() {
	g.once.Do(func() { close(g.ch) })
}

func (g *raceGate) wait(ctx context.Context) bool {
	select {
	case <-g.ch:
		return true
	case <-ctx.Done():
		return false
	}
}

// raceEventTap forwards session events to the protocol update sink while
// recording them for assertions. It can hold one matching event until the test
// releases it, which supplies the deterministic ordering that real driver
// timing cannot force.
type raceEventTap struct {
	sink output.EventSink
	held chan output.Event

	emitMu  sync.Mutex
	mu      sync.Mutex
	events  []output.Event
	changed chan struct{}
	hold    func(output.Event) bool
}

func newRaceEventTap(sink output.EventSink) *raceEventTap {
	return &raceEventTap{
		sink:    sink,
		held:    make(chan output.Event, 4),
		changed: make(chan struct{}),
	}
}

func (t *raceEventTap) Emit(ev output.Event) {
	t.emitMu.Lock()
	defer t.emitMu.Unlock()
	t.mu.Lock()
	if t.hold != nil && t.hold(ev) {
		t.hold = nil
		t.mu.Unlock()
		select {
		case t.held <- ev:
		default:
		}
		return
	}
	t.mu.Unlock()
	t.forward(ev)
}

func (t *raceEventTap) forward(ev output.Event) {
	t.sink.Emit(ev)
	t.mu.Lock()
	t.events = append(t.events, ev)
	close(t.changed)
	t.changed = make(chan struct{})
	t.mu.Unlock()
}

func (t *raceEventTap) holdNext(pred func(output.Event) bool) {
	t.mu.Lock()
	t.hold = pred
	t.mu.Unlock()
}

func (t *raceEventTap) releaseHeld(ev output.Event) {
	t.emitMu.Lock()
	defer t.emitMu.Unlock()
	t.forward(ev)
}

func (t *raceEventTap) mark() int {
	t.mu.Lock()
	defer t.mu.Unlock()
	return len(t.events)
}

func (tap *raceEventTap) waitEventAfter(t *testing.T, mark int, what string, pred func(output.Event) bool) output.Event {
	t.Helper()
	for {
		tap.mu.Lock()
		for i := mark; i < len(tap.events); i++ {
			if pred(tap.events[i]) {
				ev := tap.events[i]
				tap.mu.Unlock()
				return ev
			}
		}
		changed := tap.changed
		tap.mu.Unlock()
		select {
		case <-changed:
		case <-time.After(testTimeout):
			t.Fatalf("timed out waiting for %s event", what)
			return output.Event{}
		}
	}
}

func (tap *raceEventTap) waitEvent(t *testing.T, what string, pred func(output.Event) bool) output.Event {
	t.Helper()
	return tap.waitEventAfter(t, 0, what, pred)
}

func (t *raceEventTap) snapshot() []output.Event {
	t.mu.Lock()
	defer t.mu.Unlock()
	return slices.Clone(t.events)
}

func raceStateEvent(state string) func(output.Event) bool {
	return func(ev output.Event) bool {
		payload, ok := raceConversationState(ev)
		return ok && payload.State == state
	}
}

func raceAssistantChunk(text string) func(output.Event) bool {
	return func(ev output.Event) bool {
		chunk, ok := raceAssistantChunkPayload(ev)
		return ok && chunk.Content == text
	}
}

func raceConversationState(ev output.Event) (output.ConversationStateEvent, bool) {
	switch p := ev.Payload.(type) {
	case output.ConversationStateEvent:
		return p, true
	case *output.ConversationStateEvent:
		if p != nil {
			return *p, true
		}
	}
	return output.ConversationStateEvent{}, false
}

func raceAssistantChunkPayload(ev output.Event) (output.AssistantChunkEvent, bool) {
	switch p := ev.Payload.(type) {
	case output.AssistantChunkEvent:
		return p, true
	case *output.AssistantChunkEvent:
		if p != nil {
			return *p, true
		}
	}
	return output.AssistantChunkEvent{}, false
}

// raceAcceptanceSummary returns one entry per submission acknowledgement event
// in emission order, pinning the exact submission ID and delivered text.
func raceAcceptanceSummary(tap *raceEventTap) []string {
	var out []string
	for _, ev := range tap.snapshot() {
		switch p := ev.Payload.(type) {
		case output.UserInputEvent:
			if p.SubmissionID != "" {
				out = append(out, fmt.Sprintf("user_input:%s:%s", p.SubmissionID, p.Content))
			}
		case *output.UserInputEvent:
			if p != nil && p.SubmissionID != "" {
				out = append(out, fmt.Sprintf("user_input:%s:%s", p.SubmissionID, p.Content))
			}
		case output.SteerReceivedEvent:
			ids := raceNonEmptyIDs(p.SubmissionIDs)
			if len(ids) > 0 {
				out = append(out, fmt.Sprintf("steer_received:%s:%s", strings.Join(ids, ","), p.Text))
			}
		case *output.SteerReceivedEvent:
			if p != nil {
				ids := raceNonEmptyIDs(p.SubmissionIDs)
				if len(ids) > 0 {
					out = append(out, fmt.Sprintf("steer_received:%s:%s", strings.Join(ids, ","), p.Text))
				}
			}
		}
	}
	return out
}

func raceNonEmptyIDs(ids []string) []string {
	var out []string
	for _, id := range ids {
		if id != "" {
			out = append(out, id)
		}
	}
	return out
}

// raceHistory gives Steer a deterministic callback after the steer has been
// accepted into the session queue, without polling the driver.
type raceHistory struct {
	mu      sync.Mutex
	records []string
	changed chan struct{}
}

func newRaceHistory() *raceHistory {
	return &raceHistory{changed: make(chan struct{})}
}

func (h *raceHistory) Record(text string) error {
	h.mu.Lock()
	h.records = append(h.records, text)
	close(h.changed)
	h.changed = make(chan struct{})
	h.mu.Unlock()
	return nil
}

func (h *raceHistory) Load() ([]string, error) { return nil, nil }

func (h *raceHistory) waitRecorded(t *testing.T, want string) {
	t.Helper()
	for {
		h.mu.Lock()
		for _, record := range h.records {
			if record == want {
				h.mu.Unlock()
				return
			}
		}
		changed := h.changed
		h.mu.Unlock()
		select {
		case <-changed:
		case <-time.After(testTimeout):
			t.Fatalf("timed out waiting for history record %q", want)
		}
	}
}

type raceLiveOptions struct {
	mode    config.ExecutionMode
	history *raceHistory
	runner  func(*interactive.Session, context.Context, interactive.RunInput) (interactive.RunResult, error)
}

type raceLive struct {
	live        *interactive.Session
	host        *promptTestHost
	tap         *raceEventTap
	completions chan agent.CompletionSink
}

func newRaceLive(spec SessionSpec, opts raceLiveOptions) (*raceLive, error) {
	mode := opts.mode
	if mode == "" {
		mode = config.ExecutionModeBuild
	}
	tap := newRaceEventTap(spec.Events)
	capture := &raceLive{
		tap:         tap,
		completions: make(chan agent.CompletionSink, 1),
	}
	deps := interactive.Dependencies{
		BaseEvents: tap,
		WorkDir:    spec.ProjectRoot,
		Config:     config.Config{Modes: config.ModesConfig{Default: mode}},
		SetCompletionSink: func(sink agent.CompletionSink) {
			select {
			case capture.completions <- sink:
			default:
			}
		},
	}
	if opts.history != nil {
		deps.HistoryWriter = opts.history
	}
	live, err := interactive.NewSession(deps)
	if err != nil {
		return nil, err
	}
	runner := opts.runner
	live.SetRunner(&promptTestRunner{onRun: func(ctx context.Context, in interactive.RunInput) (interactive.RunResult, error) {
		if runner != nil {
			return runner(live, ctx, in)
		}
		return promptTestCompleted(in, "done"), nil
	}})
	capture.live = live
	capture.host = &promptTestHost{session: live}
	return capture, nil
}

func raceFactory(lives chan<- *raceLive, opts func(SessionSpec) raceLiveOptions) *bootstrapScriptedFactory {
	return &bootstrapScriptedFactory{build: func(_ context.Context, _ int, spec SessionSpec) (SessionHost, error) {
		live, err := newRaceLive(spec, opts(spec))
		if err != nil {
			return nil, err
		}
		lives <- live
		return live.host, nil
	}}
}

// raceUpdateClient records client-side session updates with a broadcast signal,
// so tests wait for pipe delivery without polling or wall-clock sleeps.
type raceUpdateClient struct {
	unavailableClient

	mu          sync.Mutex
	updates     []sdk.SessionNotification
	permissions []sdk.RequestPermissionRequest
	permission  func(context.Context, sdk.RequestPermissionRequest) (sdk.RequestPermissionResponse, error)
	changed     chan struct{}
}

func newRaceUpdateClient() *raceUpdateClient {
	return &raceUpdateClient{changed: make(chan struct{})}
}

func (c *raceUpdateClient) SessionUpdate(_ context.Context, params sdk.SessionNotification) error {
	c.mu.Lock()
	c.updates = append(c.updates, params)
	close(c.changed)
	c.changed = make(chan struct{})
	c.mu.Unlock()
	return nil
}

func (c *raceUpdateClient) waitAgentChunks(t *testing.T, sessionID sdk.SessionId, want int) []sdk.SessionNotification {
	t.Helper()
	for {
		c.mu.Lock()
		count := 0
		for _, notification := range c.updates {
			if notification.SessionId == sessionID && notification.Update.AgentMessageChunk != nil {
				count++
			}
		}
		if count >= want {
			out := slices.Clone(c.updates)
			c.mu.Unlock()
			return out
		}
		changed := c.changed
		c.mu.Unlock()
		select {
		case <-changed:
		case <-time.After(testTimeout):
			t.Fatalf("timed out waiting for %d agent chunks on session %q", want, sessionID)
			return nil
		}
	}
}

// snapshotUpdates returns the client updates recorded so far.
func (c *raceUpdateClient) snapshotUpdates() []sdk.SessionNotification {
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.Clone(c.updates)
}

// setPermission sets how session/request_permission calls are answered. Without
// it a call fails like an unavailable client.
func (c *raceUpdateClient) setPermission(fn func(context.Context, sdk.RequestPermissionRequest) (sdk.RequestPermissionResponse, error)) {
	c.mu.Lock()
	c.permission = fn
	c.mu.Unlock()
}

// RequestPermission records the request and answers it through setPermission.
func (c *raceUpdateClient) RequestPermission(ctx context.Context, req sdk.RequestPermissionRequest) (sdk.RequestPermissionResponse, error) {
	c.mu.Lock()
	c.permissions = append(c.permissions, req)
	fn := c.permission
	close(c.changed)
	c.changed = make(chan struct{})
	c.mu.Unlock()
	if fn == nil {
		return c.unavailableClient.RequestPermission(ctx, req)
	}
	return fn(ctx, req)
}

func (c *raceUpdateClient) waitPermissionRequests(t *testing.T, want int) []sdk.RequestPermissionRequest {
	t.Helper()
	for {
		c.mu.Lock()
		if len(c.permissions) >= want {
			out := slices.Clone(c.permissions)
			c.mu.Unlock()
			return out
		}
		changed := c.changed
		c.mu.Unlock()
		select {
		case <-changed:
		case <-time.After(testTimeout):
			t.Fatalf("timed out waiting for %d permission requests", want)
			return nil
		}
	}
}

// raceRequestApproval runs one approval through the live session's real
// responder, which waits for the ACP permission RPC to decide it. It returns the
// context error when ctx ends before a decision.
func raceRequestApproval(ctx context.Context, live *interactive.Session, callID string) (tool.ApprovalResponse, error) {
	responseCh := make(chan tool.ApprovalResponse, 1)
	err := live.Approver(live.EventSink()).RequestApproval(ctx, tool.ApprovalRequest{
		Tool:     tool.ToolDef{Name: "bash"},
		CallID:   callID,
		Kind:     tool.ApprovalKindPath,
		Reason:   "approval required",
		Response: responseCh,
	})
	if err != nil {
		return tool.ApprovalResponse{}, err
	}
	select {
	case resp := <-responseCh:
		return resp, nil
	case <-ctx.Done():
		return tool.ApprovalResponse{}, ctx.Err()
	}
}

func raceStartConnection(t *testing.T, factory SessionFactory) (*sdk.ClientSideConnection, *connection, *raceUpdateClient) {
	t.Helper()
	client := newRaceUpdateClient()
	opts := ServerOptions{
		Factory:    factory,
		LoadConfig: stubConfigLoader(t, config.Config{}, nil, nil),
	}
	sdkClient, conn, _, _ := startLifecyclePipe(t, opts, client)
	initializeLifecycleClient(t, sdkClient)
	return sdkClient, conn, client
}

func raceLookupProtocol(t *testing.T, conn *connection, id sdk.SessionId) *sessionProtocol {
	t.Helper()
	desc, ok := conn.registry.lookup(string(id))
	if !ok {
		t.Fatalf("session %q not registered", id)
	}
	proto := desc.protocolSnapshot()
	if proto == nil {
		t.Fatalf("session %q has no prompt protocol", id)
	}
	return proto
}

func raceFlush(t *testing.T, proto *sessionProtocol) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), testTimeout)
	defer cancel()
	if err := proto.sink.flush(ctx); err != nil {
		t.Fatalf("update sink flush error = %v", err)
	}
}

type raceOwnershipState struct {
	ownerID   string
	acked     bool
	cancelled bool
	view      conversationView
	queued    int
}

func raceOwnershipSnapshot(proto *sessionProtocol) raceOwnershipState {
	proto.own.mu.Lock()
	defer proto.own.mu.Unlock()
	state := raceOwnershipState{
		view:   proto.own.view,
		queued: len(proto.own.queue),
	}
	if proto.own.owner != nil {
		state.ownerID = proto.own.owner.id
		state.acked = proto.own.owner.acked
		state.cancelled = proto.own.owner.cancelled
	}
	return state
}

func raceCountInConversation(messages []agent.Message, token string) int {
	count := 0
	for _, msg := range messages {
		count += strings.Count(msg.Content, token)
	}
	return count
}

func raceMessageContaining(messages []agent.Message, token string) string {
	for _, msg := range messages {
		if strings.Contains(msg.Content, token) {
			return msg.Content
		}
	}
	return ""
}

func raceAgentChunkTexts(t *testing.T, notifications []sdk.SessionNotification, sessionID sdk.SessionId) []string {
	t.Helper()
	var out []string
	for _, notification := range notifications {
		if notification.SessionId != sessionID {
			continue
		}
		if notification.Update.AgentMessageChunk == nil {
			continue
		}
		text := notification.Update.AgentMessageChunk.Content.Text
		if text == nil {
			t.Fatalf("agent message chunk has no text block: %+v", notification.Update.AgentMessageChunk.Content)
		}
		out = append(out, text.Text)
	}
	return out
}

func raceRequireUpdates(t *testing.T, notifications []sdk.SessionNotification, sessionID sdk.SessionId, want ...string) {
	t.Helper()
	if got := raceAgentChunkTexts(t, notifications, sessionID); !slices.Equal(got, want) {
		t.Fatalf("session %q updates = %v, want %v", sessionID, got, want)
	}
}

type racePromptResult struct {
	resp sdk.PromptResponse
	err  error
}

func raceStartPrompt(ctx context.Context, sdkClient *sdk.ClientSideConnection, sessionID sdk.SessionId, text string, trailing ...sdk.ContentBlock) <-chan racePromptResult {
	ch := make(chan racePromptResult, 1)
	go func() {
		prompt := append([]sdk.ContentBlock{sdk.TextBlock(text)}, trailing...)
		resp, err := sdkClient.Prompt(ctx, sdk.PromptRequest{
			SessionId: sessionID,
			Prompt:    prompt,
		})
		ch <- racePromptResult{resp: resp, err: err}
	}()
	return ch
}

func raceAwaitPrompt(t *testing.T, ch <-chan racePromptResult, what string) sdk.PromptResponse {
	t.Helper()
	res := awaitPromptValue(t, ch, what)
	if res.err != nil {
		t.Fatalf("%s error = %v", what, res.err)
	}
	return res.resp
}

func raceRequirePromptStopped(t *testing.T, ch <-chan racePromptResult, what string, want sdk.StopReason) {
	t.Helper()
	resp := raceAwaitPrompt(t, ch, what)
	if resp.StopReason != want {
		t.Errorf("%s stopReason = %q, want %q", what, resp.StopReason, want)
	}
}

func raceRequirePending(t *testing.T, ch <-chan racePromptResult, what string) {
	t.Helper()
	select {
	case res := <-ch:
		t.Fatalf("%s resolved early: resp=%+v err=%v", what, res.resp, res.err)
	default:
	}
}

func raceWaitSinkDone(t *testing.T, proto *sessionProtocol) {
	t.Helper()
	select {
	case <-proto.sink.done:
	case <-time.After(testTimeout):
		t.Fatal("session update sink did not stop")
	}
}

func raceRequireRegistryDetached(t *testing.T, conn *connection, id sdk.SessionId) {
	t.Helper()
	if _, ok := conn.registry.lookup(string(id)); ok {
		t.Fatalf("session %q still registered after close", id)
	}
}

// TestRaceCancelWhileClientUpdateHeld holds one client update at the event tap,
// issues session/cancel while it is held, and releases it only after the prompt
// returns. The cancel path settles the prompt without waiting for the held
// update, the client sees no agent chunk until the release, and the release
// delivers that chunk once behind the cancelled result without a second result.
func TestRaceCancelWhileClientUpdateHeld(t *testing.T) {
	root := raceSingleRoot(t)
	lives := make(chan *raceLive, 2)
	const heldText = "held-cancel-work"
	var calls atomic.Int32
	runStarted := make(chan struct{}, 1)
	runInterrupted := make(chan struct{}, 1)

	factory := raceFactory(lives, func(SessionSpec) raceLiveOptions {
		return raceLiveOptions{runner: func(live *interactive.Session, ctx context.Context, in interactive.RunInput) (interactive.RunResult, error) {
			switch call := int(calls.Add(1)); call {
			case 1:
				return promptTestCompleted(in, "WARMDONE"), nil
			case 2:
				live.EventSink().Emit(output.NewAssistantChunkEventWithSource(1, heldText, output.ChunkSourceAssistant))
				runStarted <- struct{}{}
				<-ctx.Done()
				runInterrupted <- struct{}{}
				live.EventSink().Emit(output.NewStopReasonEvent(1, string(agent.StopReasonCancelled), nil))
				return interactive.RunResult{Conversation: in.Conversation, StopReason: agent.StopReasonCancelled}, nil
			default:
				return interactive.RunResult{}, fmt.Errorf("unexpected run call %d", call)
			}
		}}
	})
	sdkClient, conn, client := raceStartConnection(t, factory)
	ctx, cancel := context.WithTimeout(context.Background(), testTimeout)
	defer cancel()

	resp, err := sdkClient.NewSession(ctx, sdk.NewSessionRequest{Cwd: root, McpServers: []sdk.McpServer{}})
	if err != nil {
		t.Fatalf("NewSession() error = %v", err)
	}
	sessionID := resp.SessionId
	warmCh := raceStartPrompt(ctx, sdkClient, sessionID, "WARMUPPROMPT")
	live := awaitPromptValue(t, lives, "live build")
	raceRequirePromptStopped(t, warmCh, "warmup prompt", sdk.StopReasonEndTurn)
	proto := raceLookupProtocol(t, conn, sessionID)

	live.tap.holdNext(raceAssistantChunk(heldText))
	promptCh := raceStartPrompt(ctx, sdkClient, sessionID, "HELDCANCELPROMPT")
	heldWork := awaitPromptValue(t, live.tap.held, "held client update")
	chunk, ok := raceAssistantChunkPayload(heldWork)
	if !ok || chunk.Content != heldText {
		t.Fatalf("held event = %+v, want assistant chunk %q", heldWork, heldText)
	}
	awaitPromptValue(t, runStarted, "held update run start")
	live.tap.waitEvent(t, "owner ack", func(ev output.Event) bool {
		p, ok := ev.Payload.(output.UserInputEvent)
		return ok && p.SubmissionID == "acp-2"
	})
	raceFlush(t, proto)
	snap := raceOwnershipSnapshot(proto)
	if snap.ownerID != "acp-2" || !snap.acked || snap.cancelled {
		t.Fatalf("owner while update held = %+v, want live acked acp-2", snap)
	}
	if got := raceAgentChunkTexts(t, client.snapshotUpdates(), sessionID); len(got) != 0 {
		t.Fatalf("client agent chunks while update held = %v, want none", got)
	}

	if err := sdkClient.Cancel(ctx, sdk.CancelNotification{SessionId: sessionID}); err != nil {
		t.Fatalf("Cancel() error = %v", err)
	}
	awaitPromptValue(t, runInterrupted, "held update run interruption")
	raceRequirePromptStopped(t, promptCh, "cancelled prompt while update held", sdk.StopReasonCancelled)
	select {
	case res := <-promptCh:
		t.Fatalf("second prompt result: resp=%+v err=%v", res.resp, res.err)
	default:
	}
	if !live.live.WaitRuns(ctx) {
		t.Fatal("interactive run did not reach idle after cancel")
	}
	raceFlush(t, proto)
	if got := raceAgentChunkTexts(t, client.snapshotUpdates(), sessionID); len(got) != 0 {
		t.Fatalf("client agent chunks after cancel while held = %v, want none", got)
	}
	if snap := raceOwnershipSnapshot(proto); snap.ownerID != "" {
		t.Fatalf("owner after cancelled settlement = %+v, want nil", snap)
	}

	live.tap.releaseHeld(heldWork)
	raceFlush(t, proto)
	raceRequireUpdates(t, client.waitAgentChunks(t, sessionID, 1), sessionID, heldText)
	if got := raceAgentChunkTexts(t, client.snapshotUpdates(), sessionID); !slices.Equal(got, []string{heldText}) {
		t.Fatalf("client agent chunks after release = %v, want [%q]", got, heldText)
	}
	wantAcceptances := []string{
		"user_input:acp-1:WARMUPPROMPT",
		"user_input:acp-2:HELDCANCELPROMPT",
	}
	if got := raceAcceptanceSummary(live.tap); !slices.Equal(got, wantAcceptances) {
		t.Fatalf("acceptances = %v, want %v", got, wantAcceptances)
	}
	if got := calls.Load(); got != 2 {
		t.Errorf("run calls = %d, want 2", got)
	}
	if got := raceCountInConversation(live.live.Conversation(), "HELDCANCELPROMPT"); got != 1 {
		t.Errorf("HELDCANCELPROMPT occurrences = %d, want 1", got)
	}

	if _, err := sdkClient.CloseSession(ctx, sdk.CloseSessionRequest{SessionId: sessionID}); err != nil {
		t.Fatalf("CloseSession() error = %v", err)
	}
	raceWaitSinkDone(t, proto)
	if live.host.closes.Load() != 1 {
		t.Errorf("host closes = %d, want 1", live.host.closes.Load())
	}
}
