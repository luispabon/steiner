package acp

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"testing"
	"time"

	sdk "github.com/caelis-labs/acp-go-sdk"

	"github.com/luispabon/steiner/internal/output"
)

type fakeUpdateClient struct {
	unavailableClient

	mu      sync.Mutex
	updates []sdk.SessionNotification
	onCall  func(context.Context, sdk.SessionNotification) error
}

func (c *fakeUpdateClient) SessionUpdate(ctx context.Context, params sdk.SessionNotification) error {
	if c.onCall != nil {
		if err := c.onCall(ctx, params); err != nil {
			return err
		}
	}
	c.mu.Lock()
	c.updates = append(c.updates, params)
	c.mu.Unlock()
	return nil
}

func (c *fakeUpdateClient) recorded() []sdk.SessionNotification {
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.Clone(c.updates)
}

type testTitleSource struct {
	mu    sync.Mutex
	value string
}

func (s *testTitleSource) get() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.value
}

func (s *testTitleSource) set(value string) {
	s.mu.Lock()
	s.value = value
	s.mu.Unlock()
}

func newTestUpdateSink(t *testing.T, opts updateSinkOptions) *updateSink {
	t.Helper()
	if opts.ctx == nil {
		opts.ctx = context.Background()
	}
	if opts.sessionID == "" {
		opts.sessionID = "session-1"
	}
	sink, err := newUpdateSink(opts)
	if err != nil {
		t.Fatalf("newUpdateSink() error = %v", err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), testTimeout)
		defer cancel()
		if err := sink.close(ctx); err != nil {
			t.Errorf("sink.close() error = %v", err)
		}
	})
	return sink
}

func flushUpdateSink(t *testing.T, sink *updateSink) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), testTimeout)
	defer cancel()
	if err := sink.flush(ctx); err != nil {
		t.Fatalf("sink.flush() error = %v", err)
	}
}

func awaitUpdateSinkSignal(t *testing.T, ch <-chan struct{}, what string) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(testTimeout):
		t.Fatalf("timed out waiting for %s", what)
	}
}

func notificationUpdates(notifications []sdk.SessionNotification) []sdk.SessionUpdate {
	updates := make([]sdk.SessionUpdate, len(notifications))
	for i, notification := range notifications {
		updates[i] = notification.Update
	}
	return updates
}

func requireSessionID(t *testing.T, notifications []sdk.SessionNotification, want sdk.SessionId) {
	t.Helper()
	for i, notification := range notifications {
		if notification.SessionId != want {
			t.Errorf("notification %d sessionId = %q, want %q", i, notification.SessionId, want)
		}
	}
}

func expectedTitleUpdate(title string) sdk.SessionUpdate {
	info := &sdk.SessionSessionInfoUpdate{SessionUpdate: "session_info_update"}
	info.SetTitle(title)
	return sdk.SessionUpdate{SessionInfoUpdate: info}
}

func TestNewUpdateSinkValidation(t *testing.T) {
	t.Parallel()
	client := &fakeUpdateClient{}
	tests := []struct {
		name string
		opts updateSinkOptions
	}{
		{name: "missing context", opts: updateSinkOptions{sessionID: "session-1", client: client}},
		{name: "missing session id", opts: updateSinkOptions{ctx: context.Background(), client: client}},
		{name: "missing client", opts: updateSinkOptions{ctx: context.Background(), sessionID: "session-1"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			sink, err := newUpdateSink(tt.opts)
			if err == nil {
				_ = sink.close(context.Background())
				t.Fatal("newUpdateSink() error = nil, want validation error")
			}
		})
	}
}

func TestUpdateSinkTranslatesToolAndEventUpdates(t *testing.T) {
	t.Parallel()
	client := &fakeUpdateClient{}
	sink := newTestUpdateSink(t, updateSinkOptions{client: client})

	sink.Emit(output.NewToolCallStartedEvent(1, "read", "call-1", map[string]any{"path": "internal/acp/translate.go"}))
	sink.Emit(output.NewToolCallFinishedEvent(1, "read", "call-1", "package acp", nil))
	sink.Emit(output.NewAssistantChunkEventWithSource(1, "hello", output.ChunkSourceAssistant))
	sink.Emit(output.NewContextDiagnosticsEvent(output.ContextDiagnosticsEvent{
		Kind: "budget", ContextTokens: 300, PromptTokens: 120, ContextWindow: 1000,
	}))
	sink.Emit(output.NewModelCallFinishedEvent(output.ModelCallFinishedParams{PromptTokens: 120}))
	flushUpdateSink(t, sink)

	notifications := client.recorded()
	requireSessionID(t, notifications, "session-1")
	if len(notifications) != 4 {
		t.Fatalf("updates = %d, want 4", len(notifications))
	}
	start := notifications[0].Update.ToolCall
	if start == nil || start.ToolCallId != "call-1" || *start.Name != "read" {
		t.Fatalf("update 0 = %+v, want read tool_call", notifications[0].Update)
	}
	finish := notifications[1].Update.ToolCallUpdate
	if finish == nil || finish.ToolCallId != "call-1" || finish.Status == nil || *finish.Status != sdk.ToolCallStatusCompleted {
		t.Fatalf("update 1 = %+v, want completed tool_call_update", notifications[1].Update)
	}
	if notifications[2].Update.AgentMessageChunk == nil {
		t.Fatalf("update 2 = %+v, want agent_message_chunk", notifications[2].Update)
	}
	usage := notifications[3].Update.UsageUpdate
	if usage == nil || usage.Used != 300 || usage.Size != 1000 {
		t.Fatalf("update 3 = %+v, want usage_update 300/1000", notifications[3].Update)
	}
}

func TestUpdateSinkConcurrentEmitOrdering(t *testing.T) {
	t.Parallel()
	client := &fakeUpdateClient{}
	sink := newTestUpdateSink(t, updateSinkOptions{client: client})
	sink.Emit(output.NewReplayStartedEvent())
	flushUpdateSink(t, sink)

	const (
		workers         = 8
		eventsPerWorker = 20
	)
	var wg sync.WaitGroup
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < eventsPerWorker; i++ {
				content := fmt.Sprintf("w%d-%d", w, i)
				sink.Emit(output.NewUserInputEvent(content, "resume", []output.ImageBlock{{
					MediaType: "image/png",
					Data:      content,
				}}))
			}
		}()
	}
	wg.Wait()
	flushUpdateSink(t, sink)

	notifications := client.recorded()
	requireSessionID(t, notifications, "session-1")
	if len(notifications) != workers*eventsPerWorker*2 {
		t.Fatalf("updates = %d, want %d", len(notifications), workers*eventsPerWorker*2)
	}
	next := make([]int, workers)
	for i := 0; i < len(notifications); i += 2 {
		textChunk := notifications[i].Update.UserMessageChunk
		if textChunk == nil || textChunk.Content.Text == nil {
			t.Fatalf("update %d = %+v, want user text chunk", i, notifications[i].Update)
		}
		imageChunk := notifications[i+1].Update.UserMessageChunk
		if imageChunk == nil || imageChunk.Content.Image == nil {
			t.Fatalf("update %d = %+v, want paired user image chunk", i+1, notifications[i+1].Update)
		}
		var w, seq int
		if _, err := fmt.Sscanf(textChunk.Content.Text.Text, "w%d-%d", &w, &seq); err != nil {
			t.Fatalf("update %d text = %q, want worker sequence", i, textChunk.Content.Text.Text)
		}
		if seq != next[w] {
			t.Fatalf("worker %d sequence = %d, want %d", w, seq, next[w])
		}
		if imageChunk.Content.Image.Data != textChunk.Content.Text.Text {
			t.Fatalf("update %d image data = %q, want paired %q", i+1, imageChunk.Content.Image.Data, textChunk.Content.Text.Text)
		}
		next[w]++
	}
	for w, seq := range next {
		if seq != eventsPerWorker {
			t.Errorf("worker %d emitted %d events, want %d", w, seq, eventsPerWorker)
		}
	}
}

func TestUpdateSinkSlowClientFlushBarrier(t *testing.T) {
	t.Parallel()
	client := &fakeUpdateClient{}
	started := make(chan struct{}, 1)
	release := make(chan struct{})
	client.onCall = func(ctx context.Context, _ sdk.SessionNotification) error {
		select {
		case started <- struct{}{}:
		default:
		}
		select {
		case <-release:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	sink := newTestUpdateSink(t, updateSinkOptions{client: client})
	sink.Emit(output.NewAssistantChunkEventWithSource(1, "first", output.ChunkSourceAssistant))
	awaitUpdateSinkSignal(t, started, "slow client call")

	emitDone := make(chan struct{})
	go func() {
		sink.Emit(output.NewAssistantChunkEventWithSource(2, "second", output.ChunkSourceAssistant))
		close(emitDone)
	}()
	awaitUpdateSinkSignal(t, emitDone, "Emit while client is blocked")

	flushCtx, cancelFlush := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancelFlush()
	if err := sink.flush(flushCtx); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("flush() while client is blocked error = %v, want deadline exceeded", err)
	}

	close(release)
	flushUpdateSink(t, sink)
	assertSessionUpdates(t, notificationUpdates(client.recorded()), []sdk.SessionUpdate{
		sdk.UpdateAgentMessageText("first"),
		sdk.UpdateAgentMessageText("second"),
	})
}

func TestUpdateSinkCancelStopsBlockedClient(t *testing.T) {
	t.Parallel()
	client := &fakeUpdateClient{}
	started := make(chan struct{}, 1)
	clientCancelled := make(chan struct{})
	client.onCall = func(ctx context.Context, _ sdk.SessionNotification) error {
		select {
		case started <- struct{}{}:
		default:
		}
		<-ctx.Done()
		close(clientCancelled)
		return ctx.Err()
	}
	sink := newTestUpdateSink(t, updateSinkOptions{client: client})
	sink.Emit(output.NewAssistantChunkEventWithSource(1, "blocked", output.ChunkSourceAssistant))
	awaitUpdateSinkSignal(t, started, "client call before cancel")

	sink.cancel()
	awaitUpdateSinkSignal(t, clientCancelled, "client context cancellation")
	joinCtx, cancelJoin := context.WithTimeout(context.Background(), testTimeout)
	defer cancelJoin()
	if err := sink.join(joinCtx); err != nil {
		t.Fatalf("join() error = %v", err)
	}
	if updates := client.recorded(); len(updates) != 0 {
		t.Fatalf("recorded %d updates after cancel, want 0", len(updates))
	}
	sink.Emit(output.NewAssistantChunkEventWithSource(2, "dropped", output.ChunkSourceAssistant))
	if err := sink.flush(context.Background()); !errors.Is(err, errUpdateSinkClosed) {
		t.Fatalf("flush() after cancel error = %v, want %v", err, errUpdateSinkClosed)
	}
	closeCtx, cancelClose := context.WithTimeout(context.Background(), testTimeout)
	defer cancelClose()
	if err := sink.close(closeCtx); err != nil {
		t.Fatalf("close() after cancel error = %v", err)
	}
}

func TestUpdateSinkParentContextStopsLifetime(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(context.Background())
	client := &fakeUpdateClient{}
	sink := newTestUpdateSink(t, updateSinkOptions{ctx: ctx, client: client})

	sink.Emit(output.NewAssistantChunkEventWithSource(1, "before", output.ChunkSourceAssistant))
	flushUpdateSink(t, sink)
	cancel()

	joinCtx, cancelJoin := context.WithTimeout(context.Background(), testTimeout)
	defer cancelJoin()
	if err := sink.join(joinCtx); err != nil {
		t.Fatalf("join() error = %v", err)
	}
	sink.Emit(output.NewAssistantChunkEventWithSource(2, "after", output.ChunkSourceAssistant))
	flushCtx, cancelFlush := context.WithTimeout(context.Background(), testTimeout)
	defer cancelFlush()
	if err := sink.flush(flushCtx); !errors.Is(err, context.Canceled) {
		t.Fatalf("flush() after parent cancel error = %v, want context.Canceled", err)
	}
	assertSessionUpdates(t, notificationUpdates(client.recorded()), []sdk.SessionUpdate{
		sdk.UpdateAgentMessageText("before"),
	})
}

func TestUpdateSinkTitleTracking(t *testing.T) {
	t.Parallel()

	t.Run("deduplicates and follows acknowledgements", func(t *testing.T) {
		t.Parallel()
		source := &testTitleSource{}
		source.set("Initial")
		client := &fakeUpdateClient{}
		sink := newTestUpdateSink(t, updateSinkOptions{
			client:       client,
			title:        source.get,
			initialTitle: "Initial",
		})

		sink.Emit(output.NewUserInputEventWithSubmission("hello", "acp", nil, "sub-1"))
		flushUpdateSink(t, sink)
		if got := client.recorded(); len(got) != 0 {
			t.Fatalf("initial title sent %d updates, want 0", len(got))
		}

		source.set("Renamed")
		sink.Emit(output.NewUserInputEventWithSubmission("next", "acp", nil, "sub-2"))
		flushUpdateSink(t, sink)
		assertSessionUpdates(t, notificationUpdates(client.recorded()), []sdk.SessionUpdate{
			expectedTitleUpdate("Renamed"),
		})

		sink.Emit(output.NewSteerReceivedEventWithSubmissions("steer", nil, []string{"sub-3"}))
		flushUpdateSink(t, sink)
		if got := len(client.recorded()); got != 1 {
			t.Fatalf("duplicate ack sent updates, total = %d, want 1", got)
		}

		source.set("Steered")
		sink.Emit(output.NewSteerReceivedEventWithSubmissions("steer", nil, []string{"", "sub-4"}))
		flushUpdateSink(t, sink)
		assertSessionUpdates(t, notificationUpdates(client.recorded())[1:], []sdk.SessionUpdate{
			expectedTitleUpdate("Steered"),
		})
		requireSessionID(t, client.recorded(), "session-1")

		source.set("Ignored")
		sink.Emit(output.NewUserInputEvent("no submission id", "acp", nil))
		sink.Emit(output.NewSteerReceivedEvent("no submission ids", nil))
		flushUpdateSink(t, sink)
		if got := len(client.recorded()); got != 2 {
			t.Fatalf("unacknowledged events sent title update, total updates = %d, want 2", got)
		}

		source.set("   ")
		sink.Emit(output.NewUserInputEventWithSubmission("blank title", "acp", nil, "sub-5"))
		flushUpdateSink(t, sink)
		if got := len(client.recorded()); got != 2 {
			t.Fatalf("blank title sent update, total updates = %d, want 2", got)
		}
	})

	t.Run("follows event updates", func(t *testing.T) {
		t.Parallel()
		source := &testTitleSource{}
		source.set("Replay title")
		client := &fakeUpdateClient{}
		sink := newTestUpdateSink(t, updateSinkOptions{
			client: client,
			title:  source.get,
		})
		sink.Emit(output.NewReplayStartedEvent())
		sink.Emit(output.NewUserInputEventWithSubmission("replayed", "resume", nil, "sub-1"))
		flushUpdateSink(t, sink)
		assertSessionUpdates(t, notificationUpdates(client.recorded()), []sdk.SessionUpdate{
			sdk.UpdateUserMessageText("replayed"),
			expectedTitleUpdate("Replay title"),
		})
	})

	t.Run("nil getter", func(t *testing.T) {
		t.Parallel()
		client := &fakeUpdateClient{}
		sink := newTestUpdateSink(t, updateSinkOptions{client: client})
		sink.Emit(output.NewUserInputEventWithSubmission("hi", "acp", nil, "sub-1"))
		flushUpdateSink(t, sink)
		if got := len(client.recorded()); got != 0 {
			t.Fatalf("nil title getter sent %d updates, want 0", got)
		}
	})
}

func TestUpdateSinkUnscopedEventOrdering(t *testing.T) {
	t.Parallel()

	var mu sync.Mutex
	var trace []string
	record := func(entry string) {
		mu.Lock()
		trace = append(trace, entry)
		mu.Unlock()
	}

	client := &fakeUpdateClient{}
	client.onCall = func(_ context.Context, params sdk.SessionNotification) error {
		update := params.Update
		switch {
		case update.UserMessageChunk != nil:
			record("update:user_message")
		case update.AgentMessageChunk != nil:
			record("update:agent_message")
		case update.SessionInfoUpdate != nil:
			title := ""
			if update.SessionInfoUpdate.Title != nil {
				title = *update.SessionInfoUpdate.Title
			}
			record("update:title:" + title)
		default:
			record("update:other")
		}
		return nil
	}

	source := &testTitleSource{}
	source.set("Initial")
	var observed []output.Event
	sink := newTestUpdateSink(t, updateSinkOptions{
		client:       client,
		title:        source.get,
		initialTitle: "Initial",
		onEvent: func(event output.Event) {
			mu.Lock()
			trace = append(trace, "observer:"+event.Type)
			observed = append(observed, event)
			mu.Unlock()
		},
		onScopedEvent: func(event output.Event) {
			record("scoped:" + event.Type)
		},
	})

	source.set("Renamed")
	sink.Emit(output.NewReplayStartedEvent())
	sink.Emit(output.NewUserInputEventWithSubmission("hello", "resume", nil, "sub-1"))
	sink.Emit(output.NewAssistantChunkEventWithSource(1, "done", output.ChunkSourceAssistant))
	sink.Emit(output.WithAgentScope(output.NewReplayFinishedEvent(), "child-1"))
	sink.Emit(output.NewReplayFinishedEvent())
	flushUpdateSink(t, sink)

	mu.Lock()
	gotTrace := slices.Clone(trace)
	gotObserved := slices.Clone(observed)
	mu.Unlock()

	wantTrace := []string{
		"observer:replay_started",
		"update:user_message",
		"update:title:Renamed",
		"observer:user_input",
		"update:agent_message",
		"observer:assistant_chunk",
		"scoped:replay_finished",
		"observer:replay_finished",
	}
	if !slices.Equal(gotTrace, wantTrace) {
		t.Fatalf("trace = %v, want %v", gotTrace, wantTrace)
	}
	gotObservedTypes := make([]string, len(gotObserved))
	for i, event := range gotObserved {
		gotObservedTypes[i] = event.Type
	}
	wantObservedTypes := []string{
		output.EventTypeReplayStarted,
		output.EventTypeUserInput,
		output.EventTypeAssistantChunk,
		output.EventTypeReplayFinished,
	}
	if !slices.Equal(gotObservedTypes, wantObservedTypes) {
		t.Fatalf("observer event types = %v, want %v", gotObservedTypes, wantObservedTypes)
	}
}

func TestUpdateSinkBlockedObserverDoesNotBlockEmit(t *testing.T) {
	t.Parallel()
	client := &fakeUpdateClient{}
	observerStarted := make(chan struct{}, 1)
	releaseObserver := make(chan struct{})
	var releaseOnce sync.Once
	release := func() {
		releaseOnce.Do(func() { close(releaseObserver) })
	}
	defer release()

	var mu sync.Mutex
	var observed []string
	sink := newTestUpdateSink(t, updateSinkOptions{
		client: client,
		onEvent: func(event output.Event) {
			mu.Lock()
			observed = append(observed, event.Type)
			mu.Unlock()
			chunk, ok := event.Payload.(output.AssistantChunkEvent)
			if !ok || chunk.Content != "first" {
				return
			}
			select {
			case observerStarted <- struct{}{}:
			default:
			}
			<-releaseObserver
		},
	})
	sink.Emit(output.NewAssistantChunkEventWithSource(1, "first", output.ChunkSourceAssistant))
	awaitUpdateSinkSignal(t, observerStarted, "blocked observer call")

	emitDone := make(chan struct{})
	go func() {
		sink.Emit(output.NewAssistantChunkEventWithSource(2, "second", output.ChunkSourceAssistant))
		sink.Emit(output.NewUserInputEventWithSubmission("queued", "acp", nil, "sub-1"))
		close(emitDone)
	}()
	awaitUpdateSinkSignal(t, emitDone, "Emit while observer is blocked")

	release()
	flushUpdateSink(t, sink)
	assertSessionUpdates(t, notificationUpdates(client.recorded()), []sdk.SessionUpdate{
		sdk.UpdateAgentMessageText("first"),
		sdk.UpdateAgentMessageText("second"),
	})

	mu.Lock()
	gotObserved := slices.Clone(observed)
	mu.Unlock()
	wantObserved := []string{
		output.EventTypeAssistantChunk,
		output.EventTypeAssistantChunk,
		output.EventTypeUserInput,
	}
	if !slices.Equal(gotObserved, wantObserved) {
		t.Fatalf("observer event types = %v, want %v", gotObserved, wantObserved)
	}
}

func TestUpdateSinkSuppressReplay(t *testing.T) {
	t.Parallel()
	client := &fakeUpdateClient{}
	sink := newTestUpdateSink(t, updateSinkOptions{client: client, suppressReplay: true})
	sink.Emit(output.NewReplayStartedEvent())
	sink.Emit(output.NewUserInputEvent("replayed prompt", "resume", nil))
	sink.Emit(output.NewAssistantMessageEvent(0, "assistant", "replayed reply"))
	sink.Emit(output.NewReplayFinishedEvent())
	sink.Emit(output.NewAssistantChunkEventWithSource(1, "live reply", output.ChunkSourceAssistant))
	flushUpdateSink(t, sink)
	assertSessionUpdates(t, notificationUpdates(client.recorded()), []sdk.SessionUpdate{
		sdk.UpdateAgentMessageText("live reply"),
	})
}

func TestUpdateSinkSuppressReplayReleasesActiveCalls(t *testing.T) {
	t.Parallel()
	client := &fakeUpdateClient{}
	sink := newTestUpdateSink(t, updateSinkOptions{client: client, suppressReplay: true})
	sink.Emit(output.NewReplayStartedEvent())
	sink.Emit(output.NewToolCallStartedEvent(1, "mutate", "replayed-call", nil))
	sink.Emit(output.NewToolCallFinishedEvent(1, "mutate", "replayed-call", "ok", nil))
	sink.Emit(output.NewReplayFinishedEvent())
	flushUpdateSink(t, sink)

	if got := client.recorded(); len(got) != 0 {
		t.Fatalf("suppressed replay produced %d updates, want none", len(got))
	}
	if active, diffs := updateSinkTrackingCounts(sink); active != 0 || diffs != 0 {
		t.Fatalf("tracking after suppressed replay = active %d diffs %d, want none", active, diffs)
	}
}

func TestUpdateSinkScopedEventRouting(t *testing.T) {
	t.Parallel()
	scopedEvent := output.WithAgentScope(
		output.NewAssistantChunkEventWithSource(1, "child output", output.ChunkSourceAssistant), "child-1")

	t.Run("routes scoped events to hook and keeps them off parent", func(t *testing.T) {
		t.Parallel()
		client := &fakeUpdateClient{}
		var hookMu sync.Mutex
		var hooked []output.Event
		sink := newTestUpdateSink(t, updateSinkOptions{
			client: client,
			onScopedEvent: func(event output.Event) {
				hookMu.Lock()
				hooked = append(hooked, event)
				hookMu.Unlock()
			},
		})
		sink.Emit(scopedEvent)
		sink.Emit(output.NewAssistantChunkEventWithSource(1, "parent output", output.ChunkSourceAssistant))
		flushUpdateSink(t, sink)

		hookMu.Lock()
		gotHooked := slices.Clone(hooked)
		hookMu.Unlock()
		if len(gotHooked) != 1 {
			t.Fatalf("scoped hook calls = %d, want 1", len(gotHooked))
		}
		if gotHooked[0].Scope.AgentID != "child-1" {
			t.Errorf("scoped hook AgentID = %q, want %q", gotHooked[0].Scope.AgentID, "child-1")
		}
		assertSessionUpdates(t, notificationUpdates(client.recorded()), []sdk.SessionUpdate{
			sdk.UpdateAgentMessageText("parent output"),
		})
	})

	t.Run("drops scoped events without hook", func(t *testing.T) {
		t.Parallel()
		client := &fakeUpdateClient{}
		sink := newTestUpdateSink(t, updateSinkOptions{client: client})
		sink.Emit(scopedEvent)
		sink.Emit(output.WithAgentScope(
			output.NewToolCallStartedEvent(1, "read", "child-call", map[string]any{"path": "x.go"}), "child-2"))
		flushUpdateSink(t, sink)
		if got := client.recorded(); len(got) != 0 {
			t.Fatalf("scoped event without hook produced %d updates, want 0", len(got))
		}
	})

	t.Run("blocking hook does not block Emit", func(t *testing.T) {
		t.Parallel()
		client := &fakeUpdateClient{}
		hookStarted := make(chan struct{}, 1)
		releaseHook := make(chan struct{})
		sink := newTestUpdateSink(t, updateSinkOptions{
			client: client,
			onScopedEvent: func(output.Event) {
				select {
				case hookStarted <- struct{}{}:
				default:
				}
				<-releaseHook
			},
		})
		sink.Emit(scopedEvent)
		awaitUpdateSinkSignal(t, hookStarted, "scoped hook call")

		emitDone := make(chan struct{})
		go func() {
			sink.Emit(output.NewAssistantChunkEventWithSource(1, "parent", output.ChunkSourceAssistant))
			close(emitDone)
		}()
		awaitUpdateSinkSignal(t, emitDone, "Emit while scoped hook blocks")

		close(releaseHook)
		flushUpdateSink(t, sink)
		assertSessionUpdates(t, notificationUpdates(client.recorded()), []sdk.SessionUpdate{
			sdk.UpdateAgentMessageText("parent"),
		})
	})
}
