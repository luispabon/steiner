package acp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	sdk "github.com/caelis-labs/acp-go-sdk"

	"github.com/luispabon/steiner/internal/agent"
	"github.com/luispabon/steiner/internal/config"
	"github.com/luispabon/steiner/internal/interactive"
	"github.com/luispabon/steiner/internal/session"
)

// assertWireUpdates compares replayed updates after their client wire
// round-trip, where empty values marshal the same as omitted ones.
func assertWireUpdates(t *testing.T, got, want []sdk.SessionUpdate) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("update count = %d, want %d", len(got), len(want))
	}
	for i := range want {
		gotJSON, err := json.Marshal(got[i])
		if err != nil {
			t.Fatalf("marshal got[%d]: %v", i, err)
		}
		wantJSON, err := json.Marshal(want[i])
		if err != nil {
			t.Fatalf("marshal want[%d]: %v", i, err)
		}
		if string(gotJSON) != string(wantJSON) {
			t.Errorf("update[%d] = %s, want %s", i, gotJSON, wantJSON)
		}
	}
}

type loadTestClient struct {
	mu          sync.Mutex
	updates     []sdk.SessionNotification
	changed     chan struct{}
	first       chan struct{}
	release     chan struct{}
	releaseOnce sync.Once
}

func newLoadTestClient() *loadTestClient {
	return &loadTestClient{
		changed: make(chan struct{}),
		first:   make(chan struct{}),
		release: make(chan struct{}),
	}
}

func (c *loadTestClient) RequestPermission(context.Context, sdk.RequestPermissionRequest) (sdk.RequestPermissionResponse, error) {
	return sdk.RequestPermissionResponse{}, errors.New("unexpected permission request")
}

func (c *loadTestClient) SessionUpdate(_ context.Context, params sdk.SessionNotification) error {
	c.mu.Lock()
	c.updates = append(c.updates, params)
	first := len(c.updates) == 1
	close(c.changed)
	c.changed = make(chan struct{})
	c.mu.Unlock()
	if first {
		close(c.first)
		<-c.release
	}
	return nil
}

func (c *loadTestClient) unblock() {
	c.releaseOnce.Do(func() { close(c.release) })
}

func (c *loadTestClient) snapshot() []sdk.SessionNotification {
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.Clone(c.updates)
}

func (c *loadTestClient) awaitUpdate(t *testing.T, what string, pred func(sdk.SessionUpdate) bool) sdk.SessionNotification {
	t.Helper()
	deadline := time.After(testTimeout)
	for {
		for _, notification := range c.snapshot() {
			if pred(notification.Update) {
				return notification
			}
		}
		c.mu.Lock()
		changed := c.changed
		c.mu.Unlock()
		select {
		case <-changed:
		case <-deadline:
			t.Fatalf("timed out waiting for %s", what)
			return sdk.SessionNotification{}
		}
	}
}

func saveLoadRecord(t *testing.T, store *session.Store, record session.Session) {
	t.Helper()
	if record.CreatedAt.IsZero() {
		record.CreatedAt = record.UpdatedAt
	}
	if err := store.Save(record); err != nil {
		t.Fatalf("Save(%s) error = %v", record.ID, err)
	}
}

func loadFixtureLineage(messages []agent.Message) agent.ConversationLineage {
	return agent.ConversationLineage{
		Generations:      []agent.ConversationGeneration{{ID: 1, Messages: messages}},
		NextGenerationID: 2,
	}
}

func loadReplayFixture(t *testing.T) ([]agent.Message, []agent.SubAgentLedgerEntry, []sdk.SessionUpdate) {
	t.Helper()
	readArgs := map[string]any{"path": "a.go"}
	delegateArgs := map[string]any{"objective": "do work"}
	completion := replayCompletion("code-1", "ok", "call-delegate", `{"output":"finished","status":"ok"}`)
	messages := []agent.Message{
		{Role: agent.MessageRoleUser, Content: "hello", RequestText: "hello"},
		{
			Role:             agent.MessageRoleAssistant,
			Content:          "answer",
			ReasoningContent: "thinking",
			ToolCalls:        []agent.ToolCall{{ID: "call-read", Name: "read", Arguments: readArgs}},
		},
		{Role: agent.MessageRoleTool, ToolCallID: "call-read", Name: "read", Content: "package a"},
		{Role: agent.MessageRoleAssistant, ToolCalls: []agent.ToolCall{{ID: "call-delegate", Name: "sub_agent", Arguments: delegateArgs}}},
		{Role: agent.MessageRoleTool, ToolCallID: "call-delegate", Name: "sub_agent", Content: `{"ok":true,"result":{"status":"running"}}`},
		replayDeliveryMessage(t, agent.DeliveryParts{Completions: []agent.SubAgentCompletion{completion}}),
		{Role: agent.MessageRoleAssistant, Content: "done"},
	}
	ledger := []agent.SubAgentLedgerEntry{{AgentID: "code-1", ParentCallID: "call-delegate", BatchID: "batch-1"}}
	want := []sdk.SessionUpdate{
		sdk.UpdateUserMessageText("hello"),
		sdk.UpdateAgentThoughtText("thinking"),
		sdk.UpdateAgentMessageText("answer"),
		wantToolStart(t, "call-read", "read", readArgs, sdk.ToolCallStatusCompleted),
		wantToolFinish(t, "call-read", "read", "package a", ""),
		wantToolStart(t, "call-delegate", "sub_agent", delegateArgs, sdk.ToolCallStatusCompleted),
		wantToolFinish(t, "call-delegate", "sub_agent", "completed\n\nfinished", ""),
		sdk.UpdateAgentMessageText("done"),
	}
	return messages, ledger, want
}

func TestLoadSessionReplaysLatestRecordBeforeResponse(t *testing.T) {
	root, rootAlias := testLifecycleRoot(t)
	canonicalRoot := mustEvalSymlinks(t, root)
	store, err := session.NewStore(t.TempDir())
	if err != nil {
		t.Fatalf("NewStore() error = %v", err)
	}
	base := time.Date(2026, 7, 1, 12, 0, 0, 0, time.UTC)
	messages, ledger, want := loadReplayFixture(t)
	saveLoadRecord(t, store, session.Session{
		ID:          "thread-record-old",
		ThreadID:    "thread-1",
		ProjectRoot: canonicalRoot,
		CreatedAt:   base.Add(-time.Hour),
		UpdatedAt:   base.Add(-time.Hour),
		Title:       "Old",
		Lineage: loadFixtureLineage([]agent.Message{
			{Role: agent.MessageRoleUser, Content: "stale question", RequestText: "stale question"},
			{Role: agent.MessageRoleAssistant, Content: "stale answer"},
		}),
	})
	saveLoadRecord(t, store, session.Session{
		ID:             "thread-record-new",
		ThreadID:       "thread-1",
		ProjectRoot:    canonicalRoot,
		CreatedAt:      base.Add(-time.Minute),
		UpdatedAt:      base,
		Title:          "Loaded thread",
		Mode:           string(config.ExecutionModePlan),
		ModelRef:       "slow",
		Lineage:        loadFixtureLineage(messages),
		SubAgentLedger: ledger,
	})

	cfg := configOptionTestConfig(nil)
	factory := &countingFactory{}
	loadSkills := func(context.Context, string, config.Config) ([]SkillInfo, error) {
		return []SkillInfo{
			{Name: "review", Description: "Review changes"},
			{Name: "plan", Description: "Plan work"},
		}, nil
	}
	opts := ServerOptions{
		Factory:    factory,
		Store:      store,
		LoadConfig: stubConfigLoader(t, cfg, nil, nil),
		LoadSkills: loadSkills,
	}
	client := newLoadTestClient()
	sdkClient, conn, _, _ := startLifecyclePipe(t, opts, client)
	initializeLifecycleClient(t, sdkClient)
	ctx, cancel := context.WithTimeout(context.Background(), testTimeout)
	defer cancel()

	type loadResult struct {
		resp sdk.LoadSessionResponse
		err  error
	}
	loadCh := make(chan loadResult, 1)
	go func() {
		resp, err := sdkClient.LoadSession(ctx, sdk.LoadSessionRequest{
			SessionId:  "thread-1",
			Cwd:        rootAlias,
			McpServers: []sdk.McpServer{},
		})
		loadCh <- loadResult{resp: resp, err: err}
	}()

	select {
	case <-client.first:
	case <-time.After(testTimeout):
		t.Fatal("timed out waiting for the first replay update")
	}
	select {
	case res := <-loadCh:
		t.Fatalf("LoadSession returned before replay updates were delivered: %+v", res)
	default:
	}
	client.unblock()

	var res loadResult
	select {
	case res = <-loadCh:
	case <-time.After(testTimeout):
		t.Fatal("timed out waiting for LoadSession")
	}
	if res.err != nil {
		t.Fatalf("LoadSession() error = %v", res.err)
	}
	if factory.calls.Load() != 0 {
		t.Errorf("factory Build calls = %d, want 0 for a lazy load", factory.calls.Load())
	}

	var replay []sdk.SessionNotification
	for _, notification := range client.snapshot() {
		if notification.SessionId != "thread-1" {
			t.Errorf("replay notification session id = %q, want thread-1", notification.SessionId)
		}
		if notification.Update.AvailableCommandsUpdate != nil {
			continue
		}
		replay = append(replay, notification)
	}
	assertWireUpdates(t, notificationUpdates(replay), want)

	commands := client.awaitUpdate(t, "available_commands_update", func(update sdk.SessionUpdate) bool {
		return update.AvailableCommandsUpdate != nil
	})
	var names []string
	for _, command := range commands.Update.AvailableCommandsUpdate.AvailableCommands {
		names = append(names, command.Name)
	}
	wantCommands := []string{"plan", "review", commandCompact, commandStop, commandCancelSubagents, commandProfile, commandModel}
	if !slices.Equal(names, wantCommands) {
		t.Errorf("available commands = %v, want %v", names, wantCommands)
	}

	if res.resp.Modes == nil || res.resp.Modes.CurrentModeId != sdk.SessionModeId(config.ExecutionModePlan) {
		t.Errorf("LoadSession() Modes = %+v, want current plan", res.resp.Modes)
	}
	assertConfigOptionIDs(t, res.resp.ConfigOptions, configOptionMode, configOptionModel, configOptionProfile, configOptionOrchestration)
	assertConfigOptionCurrent(t, res.resp.ConfigOptions, configOptionMode, sdk.SessionConfigValueId(config.ExecutionModePlan))
	assertConfigOptionCurrent(t, res.resp.ConfigOptions, configOptionModel, "slow")

	desc, ok := conn.registry.lookup("thread-1")
	if !ok {
		t.Fatal("session thread-1 not registered after load")
	}
	if got := desc.resumeSessionID(); got != "thread-record-new" {
		t.Errorf("descriptor resumeSessionID = %q, want latest record", got)
	}
	if _, err := sdkClient.SetSessionTitle(ctx, sdk.SetSessionTitleRequest{SessionId: "thread-1", Title: "Idle latest title"}); err != nil {
		t.Fatalf("SetSessionTitle() after load error = %v", err)
	}
	newest, err := store.Load("thread-record-new")
	if err != nil {
		t.Fatal(err)
	}
	older, err := store.Load("thread-record-old")
	if err != nil {
		t.Fatal(err)
	}
	if newest.Title != "Idle latest title" || older.Title != "Old" {
		t.Errorf("titles after idle rename: latest %q, sibling %q", newest.Title, older.Title)
	}
	entries, err := store.List()
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		if entry.ID == newest.ID && entry.Title != "Idle latest title" {
			t.Errorf("latest index title = %q, want renamed", entry.Title)
		}
	}
	if desc.sessionHost() != nil {
		t.Error("descriptor has a session host after session/load, want lazy nil host")
	}
	if got := desc.configCoord.store.pendingCount(); got != 0 {
		t.Errorf("seeded config options registered %d pending selections, want 0", got)
	}
	if !desc.suppressHostReplay {
		t.Error("descriptor suppressHostReplay = false, want true after load")
	}
}

func TestLoadSessionFirstPromptResumesLatestRecord(t *testing.T) {
	canonicalRoot := raceSingleRoot(t)
	store, err := session.NewStore(t.TempDir())
	if err != nil {
		t.Fatalf("NewStore() error = %v", err)
	}
	base := time.Date(2026, 7, 2, 12, 0, 0, 0, time.UTC)
	saveLoadRecord(t, store, session.Session{
		ID:          "thread-record-old",
		ThreadID:    "thread-1",
		ProjectRoot: canonicalRoot,
		CreatedAt:   base.Add(-time.Hour),
		UpdatedAt:   base.Add(-time.Hour),
		Lineage: loadFixtureLineage([]agent.Message{
			{Role: agent.MessageRoleUser, Content: "stale question", RequestText: "stale question"},
			{Role: agent.MessageRoleAssistant, Content: "stale answer"},
		}),
	})
	saveLoadRecord(t, store, session.Session{
		ID:          "thread-record-new",
		ThreadID:    "thread-1",
		ProjectRoot: canonicalRoot,
		CreatedAt:   base.Add(-time.Minute),
		UpdatedAt:   base,
		Lineage: loadFixtureLineage([]agent.Message{
			{Role: agent.MessageRoleUser, Content: "stored question", RequestText: "stored question"},
			{Role: agent.MessageRoleAssistant, Content: "stored answer"},
		}),
	})

	cfg := configOptionTestConfig(nil)
	runStarted := make(chan interactive.RunInput, 1)
	factory := &bootstrapScriptedFactory{build: func(ctx context.Context, _ int, spec SessionSpec) (SessionHost, error) {
		live, err := interactive.NewSession(interactive.Dependencies{
			BaseEvents:   spec.Events,
			WorkDir:      spec.ProjectRoot,
			ThreadID:     spec.ThreadID,
			SessionStore: store,
			Config:       cfg,
			OnResume:     func() {},
		})
		if err != nil {
			return nil, err
		}
		live.SetRunner(&promptTestRunner{onRun: func(_ context.Context, in interactive.RunInput) (interactive.RunResult, error) {
			select {
			case runStarted <- in:
			default:
			}
			return promptTestCompleted(in, "continued"), nil
		}})
		if spec.ResumeSessionID != "" {
			if err := live.LoadSessionByID(ctx, spec.ResumeSessionID); err != nil {
				live.Close(ctx)
				return nil, err
			}
		}
		return &promptTestHost{session: live}, nil
	}}
	client := newWiringClient()
	opts := ServerOptions{
		Factory:    factory,
		Store:      store,
		LoadConfig: stubConfigLoader(t, cfg, nil, nil),
	}
	sdkClient, _, _, _ := startLifecyclePipe(t, opts, client)
	initializeLifecycleClient(t, sdkClient)
	ctx, cancel := context.WithTimeout(context.Background(), testTimeout)
	defer cancel()

	if _, err := sdkClient.LoadSession(ctx, sdk.LoadSessionRequest{
		SessionId:  "thread-1",
		Cwd:        canonicalRoot,
		McpServers: []sdk.McpServer{},
	}); err != nil {
		t.Fatalf("LoadSession() error = %v", err)
	}
	t.Cleanup(func() {
		closeCtx, cancelClose := context.WithTimeout(context.Background(), testTimeout)
		defer cancelClose()
		if _, err := sdkClient.CloseSession(closeCtx, sdk.CloseSessionRequest{SessionId: "thread-1"}); err != nil {
			t.Errorf("CloseSession() cleanup error = %v", err)
		}
	})
	commandWaitUpdate(t, client, "thread-1", "available_commands_update", func(update sdk.SessionUpdate) bool {
		return update.AvailableCommandsUpdate != nil
	})
	mark := commandUpdateMark(client)

	promptResp, err := sdkClient.Prompt(ctx, sdk.PromptRequest{
		SessionId: "thread-1",
		Prompt:    []sdk.ContentBlock{sdk.TextBlock("next question")},
	})
	if err != nil {
		t.Fatalf("Prompt() error = %v", err)
	}
	if promptResp.StopReason != sdk.StopReasonEndTurn {
		t.Errorf("Prompt() stop reason = %q, want end_turn", promptResp.StopReason)
	}
	if factory.callCount() != 1 {
		t.Fatalf("factory Build calls = %d, want 1", factory.callCount())
	}
	spec := factory.specAt(0)
	if spec.ThreadID != "thread-1" || spec.ResumeSessionID != "thread-record-new" {
		t.Errorf("SessionSpec ThreadID/ResumeSessionID = %q/%q, want thread-1/thread-record-new", spec.ThreadID, spec.ResumeSessionID)
	}
	started := awaitPromptValue(t, runStarted, "resumed run start")
	if !conversationContains(started.Conversation, "stored question") || !conversationContains(started.Conversation, "stored answer") {
		t.Errorf("resumed conversation = %+v, want stored history", started.Conversation)
	}
	if conversationContains(started.Conversation, "stale answer") {
		t.Errorf("resumed conversation = %+v, contains older record history", started.Conversation)
	}
	if last := promptTestLastUserMessage(started.Conversation); !strings.Contains(last.Content, "next question") {
		t.Errorf("last user message = %q, want next question", last.Content)
	}

	client.mu.Lock()
	tail := slices.Clone(client.updates[mark:])
	client.mu.Unlock()
	for _, notification := range tail {
		chunk := notification.Update.AgentMessageChunk
		if chunk == nil || chunk.Content.Text == nil {
			continue
		}
		if strings.Contains(chunk.Content.Text.Text, "stored answer") {
			t.Errorf("first prompt replayed the stored transcript again: %q", chunk.Content.Text.Text)
		}
	}
}

func conversationContains(messages []agent.Message, want string) bool {
	for _, message := range messages {
		if strings.Contains(message.Content, want) || strings.Contains(message.RequestText, want) {
			return true
		}
	}
	return false
}

func TestLoadSessionErrors(t *testing.T) {
	root, _ := testLifecycleRoot(t)
	canonicalRoot := mustEvalSymlinks(t, root)
	otherRoot := mustMkdir(t, filepath.Join(t.TempDir(), "other"))
	store, err := session.NewStore(t.TempDir())
	if err != nil {
		t.Fatalf("NewStore() error = %v", err)
	}
	saveLoadRecord(t, store, session.Session{
		ID:          "record-1",
		ThreadID:    "thread-1",
		ProjectRoot: canonicalRoot,
		UpdatedAt:   time.Date(2026, 7, 3, 12, 0, 0, 0, time.UTC),
		Lineage: loadFixtureLineage([]agent.Message{
			{Role: agent.MessageRoleUser, Content: "hello", RequestText: "hello"},
		}),
	})
	opts := ServerOptions{
		Factory:    &countingFactory{},
		Store:      store,
		LoadConfig: stubConfigLoader(t, config.Config{}, nil, nil),
	}
	client, _, _, _ := startLifecyclePipe(t, opts, newWiringClient())
	initializeLifecycleClient(t, client)
	ctx, cancel := context.WithTimeout(context.Background(), testTimeout)
	defer cancel()

	_, err = client.LoadSession(ctx, sdk.LoadSessionRequest{SessionId: "missing", Cwd: root, McpServers: []sdk.McpServer{}})
	requireSessionError(t, "load unknown", err, -32002, "missing")
	_, err = client.LoadSession(ctx, sdk.LoadSessionRequest{SessionId: "thread-1", Cwd: otherRoot, McpServers: []sdk.McpServer{}})
	requireSessionError(t, "load other project root", err, -32002, "thread-1")
	_, err = client.LoadSession(ctx, sdk.LoadSessionRequest{SessionId: "thread-1", Cwd: filepath.Join(root, "missing"), McpServers: []sdk.McpServer{}})
	requireProtocolError(t, "load invalid cwd", err, -32602)
	_, err = client.LoadSession(ctx, sdk.LoadSessionRequest{SessionId: "", Cwd: root, McpServers: []sdk.McpServer{}})
	requireProtocolError(t, "load missing session id", err, -32602)

	if _, err := client.LoadSession(ctx, sdk.LoadSessionRequest{SessionId: "thread-1", Cwd: root, McpServers: []sdk.McpServer{}}); err != nil {
		t.Fatalf("LoadSession() error = %v", err)
	}
	_, err = client.LoadSession(ctx, sdk.LoadSessionRequest{SessionId: "thread-1", Cwd: root, McpServers: []sdk.McpServer{}})
	requireSessionError(t, "load active", err, -32600, "thread-1")

	nilStoreClient, _, _, _ := startLifecyclePipe(t, ServerOptions{}, newWiringClient())
	initializeLifecycleClient(t, nilStoreClient)
	_, err = nilStoreClient.LoadSession(ctx, sdk.LoadSessionRequest{SessionId: "thread-1", Cwd: root, McpServers: []sdk.McpServer{}})
	requireProtocolError(t, "load nil store", err, -32603)
}

// TestLoadSessionAcceptsListedSessionIDs loads every session/list entry under the
// ID it was listed with, including a thread with several records.
func TestLoadSessionAcceptsListedSessionIDs(t *testing.T) {
	root, _ := testLifecycleRoot(t)
	canonicalRoot := mustEvalSymlinks(t, root)
	store, err := session.NewStore(t.TempDir())
	if err != nil {
		t.Fatalf("NewStore() error = %v", err)
	}
	base := time.Date(2026, 7, 4, 12, 0, 0, 0, time.UTC)
	lineage := loadFixtureLineage([]agent.Message{{Role: agent.MessageRoleUser, Content: "hello", RequestText: "hello"}})
	saveLoadRecord(t, store, session.Session{ID: "handoff-old", ThreadID: "thread-handoff", ProjectRoot: canonicalRoot, UpdatedAt: base.Add(-time.Hour), Lineage: lineage})
	saveLoadRecord(t, store, session.Session{ID: "handoff-new", ThreadID: "thread-handoff", ProjectRoot: canonicalRoot, UpdatedAt: base, Lineage: lineage})
	saveLoadRecord(t, store, session.Session{ID: "legacy-solo", ProjectRoot: canonicalRoot, UpdatedAt: base.Add(-2 * time.Hour), Lineage: lineage})

	opts := ServerOptions{
		Factory:    &countingFactory{},
		Store:      store,
		LoadConfig: stubConfigLoader(t, config.Config{}, nil, nil),
	}
	client, _, _, _ := startLifecyclePipe(t, opts, newWiringClient())
	initializeLifecycleClient(t, client)
	ctx, cancel := context.WithTimeout(context.Background(), testTimeout)
	defer cancel()

	listed, err := client.ListSessions(ctx, sdk.ListSessionsRequest{Cwd: sdk.Ptr(root)})
	if err != nil {
		t.Fatalf("ListSessions() error = %v", err)
	}
	ids := sessionIDs(listed)
	assertSessionIDs(t, ids, []string{"thread-handoff", "legacy-solo"})
	for _, id := range ids {
		if _, err := client.LoadSession(ctx, sdk.LoadSessionRequest{SessionId: sdk.SessionId(id), Cwd: root, McpServers: []sdk.McpServer{}}); err != nil {
			t.Errorf("LoadSession(listed %q) error = %v", id, err)
		}
	}
}

func TestLoadSessionRequiresCodexAuth(t *testing.T) {
	isolateCodexSignIn(t)
	root, _ := testLifecycleRoot(t)
	canonicalRoot := mustEvalSymlinks(t, root)
	store, err := session.NewStore(t.TempDir())
	if err != nil {
		t.Fatalf("NewStore() error = %v", err)
	}
	saveLoadRecord(t, store, session.Session{
		ID:          "thread-record",
		ThreadID:    "thread-1",
		ProjectRoot: canonicalRoot,
		UpdatedAt:   time.Date(2026, 7, 4, 12, 0, 0, 0, time.UTC),
		Lineage: loadFixtureLineage([]agent.Message{
			{Role: agent.MessageRoleUser, Content: "hello", RequestText: "hello"},
		}),
	})
	cfg := selectedModelAuthConfig("codex", config.ProviderTypeCodex)
	opts := ServerOptions{
		Factory:    &countingFactory{},
		Store:      store,
		LoadConfig: stubConfigLoader(t, cfg, nil, nil),
	}
	client, conn, _, _ := startLifecyclePipe(t, opts, newWiringClient())
	initializeLifecycleClient(t, client)
	ctx, cancel := context.WithTimeout(context.Background(), testTimeout)
	defer cancel()

	_, err = client.LoadSession(ctx, sdk.LoadSessionRequest{
		SessionId:  "thread-1",
		Cwd:        root,
		McpServers: []sdk.McpServer{},
	})
	reqErr := requireBootstrapRPCError(t, err, -32000)
	if reqErr.Message != "Authentication required" {
		t.Errorf("error message = %q, want Authentication required", reqErr.Message)
	}
	if msg := bootstrapRPCErrorMessage(t, reqErr); msg != "authentication required" {
		t.Errorf("error data = %q, want authentication required", msg)
	}
	if got := registrySessionCount(conn); got != 0 {
		t.Errorf("registry sessions = %d, want 0 published sessions", got)
	}

	writeStoredCodexSignIn(t)
	if _, err := client.LoadSession(ctx, sdk.LoadSessionRequest{
		SessionId:  "thread-1",
		Cwd:        root,
		McpServers: []sdk.McpServer{},
	}); err != nil {
		t.Fatalf("LoadSession() after sign-in error = %v", err)
	}
	if got := registrySessionCount(conn); got != 1 {
		t.Errorf("registry sessions = %d, want 1 published session", got)
	}
}

func TestLoadSessionRejectsPromptAndConcurrentLoadDuringReplay(t *testing.T) {
	root, _ := testLifecycleRoot(t)
	canonicalRoot := mustEvalSymlinks(t, root)
	store, err := session.NewStore(t.TempDir())
	if err != nil {
		t.Fatalf("NewStore() error = %v", err)
	}
	saveLoadRecord(t, store, session.Session{
		ID:          "thread-record",
		ThreadID:    "thread-1",
		ProjectRoot: canonicalRoot,
		UpdatedAt:   time.Date(2026, 7, 5, 12, 0, 0, 0, time.UTC),
		Lineage: loadFixtureLineage([]agent.Message{
			{Role: agent.MessageRoleUser, Content: "stored", RequestText: "stored"},
		}),
	})
	cfg := configOptionTestConfig(nil)
	factory := &countingFactory{}
	client := newBlockingReplayClient()
	conn := &connection{
		server:  NewServer(ServerOptions{Factory: factory, Store: store, LoadConfig: stubConfigLoader(t, cfg, nil, nil)}),
		hostCtx: context.Background(),
		client:  client,
	}
	ctx, cancel := context.WithTimeout(context.Background(), testTimeout)
	defer cancel()
	if _, err := conn.Initialize(ctx, sdk.InitializeRequest{ProtocolVersion: sdk.ProtocolVersion(sdk.WireProtocolVersion)}); err != nil {
		t.Fatalf("Initialize() error = %v", err)
	}
	defer conn.closeAll(ctx)

	type loadResult struct {
		err error
	}
	loadCh := make(chan loadResult, 1)
	go func() {
		_, err := conn.LoadSession(ctx, sdk.LoadSessionRequest{
			SessionId:  "thread-1",
			Cwd:        root,
			McpServers: []sdk.McpServer{},
		})
		loadCh <- loadResult{err: err}
	}()
	select {
	case <-client.started:
	case <-time.After(testTimeout):
		t.Fatal("timed out waiting for replay to block")
	}

	_, err = conn.Prompt(ctx, sdk.PromptRequest{
		SessionId: "thread-1",
		Prompt:    []sdk.ContentBlock{sdk.TextBlock("during replay")},
	})
	requireSessionError(t, "prompt during replay", err, -32002, "thread-1")

	_, err = conn.LoadSession(ctx, sdk.LoadSessionRequest{
		SessionId:  "thread-1",
		Cwd:        root,
		McpServers: []sdk.McpServer{},
	})
	requireSessionError(t, "concurrent load", err, -32600, "thread-1")

	if _, ok := conn.registry.lookup("thread-1"); ok {
		t.Fatal("descriptor published before replay completed")
	}
	if factory.calls.Load() != 0 {
		t.Errorf("factory Build calls = %d, want 0", factory.calls.Load())
	}

	client.unblock()
	select {
	case res := <-loadCh:
		if res.err != nil {
			t.Fatalf("LoadSession() error = %v", res.err)
		}
	case <-time.After(testTimeout):
		t.Fatal("timed out waiting for load to finish")
	}
	if _, ok := conn.registry.lookup("thread-1"); !ok {
		t.Fatal("descriptor not published after replay")
	}
}

func TestLoadSessionConcurrentDoubleLoad(t *testing.T) {
	root, _ := testLifecycleRoot(t)
	canonicalRoot := mustEvalSymlinks(t, root)
	store, err := session.NewStore(t.TempDir())
	if err != nil {
		t.Fatalf("NewStore() error = %v", err)
	}
	saveLoadRecord(t, store, session.Session{
		ID:          "thread-record",
		ThreadID:    "thread-1",
		ProjectRoot: canonicalRoot,
		UpdatedAt:   time.Date(2026, 7, 6, 12, 0, 0, 0, time.UTC),
		Lineage: loadFixtureLineage([]agent.Message{
			{Role: agent.MessageRoleUser, Content: "stored", RequestText: "stored"},
		}),
	})
	cfg := configOptionTestConfig(nil)
	client := newBlockingReplayClient()
	conn := &connection{
		server:  NewServer(ServerOptions{Factory: &countingFactory{}, Store: store, LoadConfig: stubConfigLoader(t, cfg, nil, nil)}),
		hostCtx: context.Background(),
		client:  client,
	}
	ctx, cancel := context.WithTimeout(context.Background(), testTimeout)
	defer cancel()
	if _, err := conn.Initialize(ctx, sdk.InitializeRequest{ProtocolVersion: sdk.ProtocolVersion(sdk.WireProtocolVersion)}); err != nil {
		t.Fatalf("Initialize() error = %v", err)
	}
	defer conn.closeAll(ctx)

	start := make(chan struct{})
	results := make(chan error, 2)
	for range 2 {
		go func() {
			<-start
			_, err := conn.LoadSession(ctx, sdk.LoadSessionRequest{
				SessionId:  "thread-1",
				Cwd:        root,
				McpServers: []sdk.McpServer{},
			})
			results <- err
		}()
	}
	close(start)
	select {
	case <-client.started:
	case <-time.After(testTimeout):
		t.Fatal("timed out waiting for replay to block")
	}
	client.unblock()

	var succeeded, conflicts int
	for range 2 {
		select {
		case err := <-results:
			if err == nil {
				succeeded++
				continue
			}
			requireProtocolError(t, "concurrent load", err, -32600)
			conflicts++
		case <-time.After(testTimeout):
			t.Fatal("timed out waiting for load result")
		}
	}
	if succeeded != 1 || conflicts != 1 {
		t.Fatalf("load results = %d succeeded, %d conflicted, want one of each", succeeded, conflicts)
	}
}

func requireACPRequestError(t *testing.T, name string, reqErr *sdk.RequestError, wantCode int, wantMessage string, wantData map[string]any) {
	t.Helper()
	if reqErr == nil {
		t.Fatalf("%s error = nil, want code %d", name, wantCode)
	}
	if reqErr.Code != wantCode {
		t.Errorf("%s code = %d, want %d", name, reqErr.Code, wantCode)
	}
	if reqErr.Message != wantMessage {
		t.Errorf("%s message = %q, want %q", name, reqErr.Message, wantMessage)
	}
	data, ok := reqErr.Data.(map[string]any)
	if !ok {
		t.Fatalf("%s data = %T, want map[string]any", name, reqErr.Data)
	}
	if len(data) != len(wantData) {
		t.Errorf("%s data = %v, want %v", name, data, wantData)
	}
	for key, want := range wantData {
		if got := data[key]; got != want {
			t.Errorf("%s data[%q] = %v, want %v", name, key, got, want)
		}
	}
}

func TestLoadSessionDescriptorErrorMapping(t *testing.T) {
	t.Parallel()
	inner := errors.New("cwd must be absolute")
	tests := []struct {
		name        string
		err         error
		wantCode    int
		wantMessage string
		wantData    map[string]any
	}{
		{
			name:        "invalid session input",
			err:         invalidSessionInput(inner),
			wantCode:    -32602,
			wantMessage: "Invalid params",
			wantData:    map[string]any{"error": "cwd must be absolute"},
		},
		{
			name:        "wrapped invalid session input",
			err:         fmt.Errorf("descriptor: %w", invalidSessionInput(inner)),
			wantCode:    -32602,
			wantMessage: "Invalid params",
			wantData:    map[string]any{"error": "descriptor: cwd must be absolute"},
		},
		{
			name:        "dependency failure",
			err:         errors.New("acp: config loader is not configured"),
			wantCode:    -32603,
			wantMessage: "Internal error",
			wantData:    map[string]any{"error": "acp: config loader is not configured"},
		},
		{
			name:        "wrapped dependency failure",
			err:         fmt.Errorf("inspect project config: %w", errors.New("permission denied")),
			wantCode:    -32603,
			wantMessage: "Internal error",
			wantData:    map[string]any{"error": "inspect project config: permission denied"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			requireACPRequestError(t, "loadDescriptorError", loadDescriptorError(tt.err), tt.wantCode, tt.wantMessage, tt.wantData)
		})
	}
}

func TestLoadSessionInsertErrorMapping(t *testing.T) {
	t.Parallel()
	const sessionID = "thread-1"
	closingErr := fmt.Errorf("%w: %q", errSessionClosing, sessionID)
	tests := []struct {
		name        string
		err         error
		wantCode    int
		wantMessage string
		wantData    map[string]any
	}{
		{
			name:        "exists",
			err:         fmt.Errorf("%w: %q", errSessionExists, sessionID),
			wantCode:    -32600,
			wantMessage: "Invalid request",
			wantData:    map[string]any{"error": "session is active", "sessionId": sessionID},
		},
		{
			name:        "deleting",
			err:         fmt.Errorf("%w: %q", errSessionDeleting, sessionID),
			wantCode:    -32600,
			wantMessage: "Invalid request",
			wantData:    map[string]any{"error": "session delete already in progress", "sessionId": sessionID},
		},
		{
			name:        "loading",
			err:         fmt.Errorf("%w: %q", errSessionLoading, sessionID),
			wantCode:    -32600,
			wantMessage: "Invalid request",
			wantData:    map[string]any{"error": "session is loading", "sessionId": sessionID},
		},
		{
			name:        "closing dependency",
			err:         closingErr,
			wantCode:    -32603,
			wantMessage: "Internal error",
			wantData:    map[string]any{"error": closingErr.Error()},
		},
		{
			name:        "other dependency",
			err:         errors.New("publish session failed"),
			wantCode:    -32603,
			wantMessage: "Internal error",
			wantData:    map[string]any{"error": "publish session failed"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			requireACPRequestError(t, "loadSessionInsertError", loadSessionInsertError(sessionID, tt.err), tt.wantCode, tt.wantMessage, tt.wantData)
		})
	}
}

func TestInvalidSessionInputErrorUnwrap(t *testing.T) {
	t.Parallel()
	inner := errors.New("cwd is required")
	err := invalidSessionInput(inner)
	if err == nil {
		t.Fatal("invalidSessionInput() = nil, want wrapped error")
	}
	if got := err.Error(); got != inner.Error() {
		t.Errorf("Error() = %q, want %q", got, inner.Error())
	}
	unwrapped := errors.Unwrap(err)
	if !errors.Is(unwrapped, inner) {
		t.Errorf("errors.Is(Unwrap(), inner) = false, want true (Unwrap() = %v)", unwrapped)
	}
	if unwrapped != inner { //nolint:errorlint // This assertion pins the exact inner error value returned by Unwrap.
		t.Errorf("Unwrap() = %v, want %v", unwrapped, inner)
	}
	if !errors.Is(err, inner) {
		t.Errorf("errors.Is(%v, inner) = false, want true", err)
	}
	if !errors.Is(err, errInvalidSessionInput) {
		t.Errorf("errors.Is(%v, errInvalidSessionInput) = false, want true", err)
	}
	if got := invalidSessionInput(nil); got != nil {
		t.Errorf("invalidSessionInput(nil) = %v, want nil", got)
	}
}

type blockingReplayClient struct {
	started     chan struct{}
	release     chan struct{}
	startOnce   sync.Once
	releaseOnce sync.Once
	mu          sync.Mutex
	updates     []sdk.SessionNotification
}

func newBlockingReplayClient() *blockingReplayClient {
	return &blockingReplayClient{
		started: make(chan struct{}),
		release: make(chan struct{}),
	}
}

func (c *blockingReplayClient) SessionUpdate(_ context.Context, params sdk.SessionNotification) error {
	c.mu.Lock()
	c.updates = append(c.updates, params)
	c.mu.Unlock()
	first := false
	c.startOnce.Do(func() { first = true })
	if first {
		close(c.started)
		<-c.release
	}
	return nil
}

func (c *blockingReplayClient) unblock() {
	c.releaseOnce.Do(func() { close(c.release) })
}

func (*blockingReplayClient) RequestPermission(context.Context, sdk.RequestPermissionRequest) (sdk.RequestPermissionResponse, error) {
	return sdk.RequestPermissionResponse{}, errors.New("unexpected permission request")
}

func (*blockingReplayClient) ReadTextFile(context.Context, sdk.ReadTextFileRequest) (sdk.ReadTextFileResponse, error) {
	return sdk.ReadTextFileResponse{}, errors.New("unexpected read request")
}

func (*blockingReplayClient) WriteTextFile(context.Context, sdk.WriteTextFileRequest) (sdk.WriteTextFileResponse, error) {
	return sdk.WriteTextFileResponse{}, errors.New("unexpected write request")
}
