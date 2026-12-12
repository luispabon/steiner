package main

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/luispabon/steiner/internal/agent"
	"github.com/luispabon/steiner/internal/delegation"
	"github.com/luispabon/steiner/internal/interactive"
	"github.com/luispabon/steiner/internal/output"
	"github.com/luispabon/steiner/internal/provider"
	"github.com/luispabon/steiner/internal/session"
	"github.com/luispabon/steiner/internal/tool"
)

// epochScriptProvider scripts interactive run sequences: parent turns replay
// steps in order and child turns answer with the configured marker while
// recording the messages they received. A parent request is the one carrying
// delegation tools, as asyncScript relies on.
type epochScriptProvider struct {
	mu       sync.Mutex
	parent   []provider.ChatResponse
	next     int
	childOut string
	children []string
}

func (p *epochScriptProvider) ChatCompletion(_ context.Context, req provider.ChatRequest) (provider.ChatResponse, error) {
	if !requestHasDelegationTools(req) {
		p.mu.Lock()
		p.children = append(p.children, joinedPromptContents(req))
		out := p.childOut
		p.mu.Unlock()
		return textResponse(out), nil
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.next < len(p.parent) {
		resp := p.parent[p.next]
		p.next++
		return resp, nil
	}
	return textResponse("done"), nil
}

func (p *epochScriptProvider) StreamChatCompletion(context.Context, provider.ChatRequest) (<-chan provider.ChatChunk, error) {
	return nil, fmt.Errorf("stream not used")
}

func (p *epochScriptProvider) SupportsUsageStats() bool { return false }

// script arms the next sequence: the parent steps and the child marker.
func (p *epochScriptProvider) script(childOut string, parent ...provider.ChatResponse) {
	p.mu.Lock()
	p.parent = parent
	p.next = 0
	p.childOut = childOut
	p.mu.Unlock()
}

// childRequest returns one recorded child turn's prompt text.
func (p *epochScriptProvider) childRequest(index int) string {
	p.mu.Lock()
	defer p.mu.Unlock()
	if index < 0 || index >= len(p.children) {
		return ""
	}
	return p.children[index]
}

func (p *epochScriptProvider) childCount() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return len(p.children)
}

func requestHasDelegationTools(req provider.ChatRequest) bool {
	for _, spec := range req.Tools {
		if spec.Function.Name == "sub_agent" {
			return true
		}
	}
	return false
}

func joinedPromptContents(req provider.ChatRequest) string {
	contents := make([]string, 0, len(req.Messages))
	for _, message := range req.Messages {
		contents = append(contents, message.Content)
	}
	return strings.Join(contents, "\n")
}

// contextFromCall is a sub_agent call that inherits named agents' recorded
// outputs, the mechanism that resolves an agent ID against the live epoch's
// output ledger.
func contextFromCall(id, objective string, contextFrom ...string) provider.ToolCall {
	call := subAgentCall(id, objective, "")
	call.Arguments["context_from"] = make([]any, 0, len(contextFrom))
	for _, id := range contextFrom {
		call.Arguments["context_from"] = append(call.Arguments["context_from"].([]any), id)
	}
	return call
}

// TestInteractiveRunResolvesRestoredEpochNotCollidedChild drives real
// interactive runs through the CLI composition, where two epochs both complete a
// child-1, and proves that after clearing and reloading the first epoch's saved
// session, an inherited-output dispatch resolves the restored record and never
// the collided child of the epoch that replaced it.
func TestInteractiveRunResolvesRestoredEpochNotCollidedChild(t *testing.T) {
	cfg := testRuntimeConfig("test-model")
	cfg.SubAgent.Enabled = true
	cfg.SubAgent.MaxParallel = 1
	model := cfg.Models.Definitions["test-model"]
	model.Advanced.Limits.ContextWindow = 200_000
	model.Advanced.Limits.MaxOutputTokens = 4096
	cfg.Models.Definitions["test-model"] = model
	cfg.Limits.MaxTurns = 20
	cfg.Limits.MaxTokens = 1_000_000

	store, err := session.NewStore(t.TempDir())
	if err != nil {
		t.Fatalf("session.NewStore() error = %v", err)
	}
	script := &epochScriptProvider{}
	events := newAsyncEventRecorder()
	rt := cliRuntime{
		cfg:          cfg,
		provider:     script,
		registry:     tool.NewRegistry(),
		workDir:      t.TempDir(),
		homeDir:      t.TempDir(),
		events:       events,
		sessionStore: store,
	}
	rt = rt.withDelegation(newDelegationRuntime(cfg))
	sess, err := buildInteractiveSession(rt)
	if err != nil {
		t.Fatalf("buildInteractiveSession() error = %v", err)
	}
	rt = buildInteractiveRuntime(rt, sess)
	// Blocking delegation makes one prompt sequence deterministic: the child runs
	// and finishes inside the parent run, with no completion delivery to wait on.
	runner := wireInteractiveRunner(rt, sess)
	runner.runMode = "exec"
	sess.SetRunner(sessionRunner{runner: runner})
	firstEpoch := sess.CurrentDelegation()
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if epoch := sess.CurrentDelegation(); epoch != nil && epoch.Supervisor != nil {
			epoch.Supervisor.CancelAll(delegation.CancelCauseUser)
			_ = epoch.Supervisor.Shutdown(ctx, delegation.CancelCauseSystem)
		}
		if firstEpoch != nil && firstEpoch.Supervisor != nil {
			firstEpoch.Supervisor.CancelAll(delegation.CancelCauseUser)
			_ = firstEpoch.Supervisor.Shutdown(ctx, delegation.CancelCauseSystem)
		}
		sess.Close(ctx)
	})

	// Epoch A: its first child completes as child-1 with A's output.
	script.script("epoch-A-output",
		toolCallsResponse(subAgentCall("call-a", "epoch A child", "")),
		textResponse("A done"),
	)
	submit(t, sess, "first")
	waitRuns(t, sess)
	if got := acceptedAgentFor(events.snapshot(), "call-a"); got != "child-1" {
		t.Fatalf("epoch A child = %q, want child-1", got)
	}
	savedID := sess.SessionID()

	// An accepted clear installs epoch B, whose first child is child-1 again.
	if err := sess.Handle(context.Background(), interactive.ClearConversation{}); err != nil {
		t.Fatalf("clear conversation error = %v", err)
	}
	secondEpoch := sess.CurrentDelegation()
	if secondEpoch == firstEpoch || secondEpoch.Supervisor == firstEpoch.Supervisor {
		t.Fatal("clear kept the previous epoch's supervisor")
	}
	script.script("epoch-B-output",
		toolCallsResponse(subAgentCall("call-b", "epoch B child", "")),
		textResponse("B done"),
	)
	submit(t, sess, "second")
	waitRuns(t, sess)
	if got := acceptedAgentFor(events.snapshot(), "call-b"); got != "child-1" {
		t.Fatalf("epoch B child = %q, want child-1, the ID epoch A already used", got)
	}

	// A's saved session keeps its completed child-1 outputs across the clear.
	saved, err := store.Load(savedID)
	if err != nil {
		t.Fatalf("load epoch A session error = %v", err)
	}
	if saved.SubAgentOutputs == nil || len(saved.SubAgentOutputs.Records) != 1 {
		t.Fatalf("epoch A saved outputs = %+v, want its completed child-1 record", saved.SubAgentOutputs)
	}
	if record := saved.SubAgentOutputs.Records[0]; record.AgentID != "child-1" || !strings.Contains(record.Output, "epoch-A-output") {
		t.Fatalf("epoch A saved record = %+v, want child-1 with its output", record)
	}

	// Reloading epoch A's session keeps the post-clear epoch and restores the
	// ledger its records live in.
	if err := sess.Handle(context.Background(), interactive.LoadSession{SessionID: savedID}); err != nil {
		t.Fatalf("load epoch A session in the session error = %v", err)
	}
	if sess.CurrentDelegation() != secondEpoch {
		t.Fatal("loading epoch A's ledger revived the pre-clear epoch")
	}

	// Epoch B's own child-1 session is live in the current epoch's store, so the
	// ID alone cannot tell the two epochs apart.
	currentStore := sess.CurrentDelegation().SessionStore
	if currentStore == nil {
		t.Fatal("the current epoch has no child session store")
	}
	if _, ok := currentStore.Get("child-1"); !ok {
		t.Fatal("epoch B's child-1 session is not in the current epoch's store")
	}

	// Resuming child-1 must be refused: the restored record belongs to the
	// retired epoch, and resuming epoch B's same-ID session would answer for it.
	beforeFollowUp := script.childCount()
	script.script("follow-up-output",
		toolCallsResponse(provider.ToolCall{ID: "call-f", Name: "follow_up", Arguments: map[string]any{"agent_id": "child-1", "message": "continue"}}),
		textResponse("F done"),
	)
	submit(t, sess, "follow up")
	waitRuns(t, sess)
	refusal := toolResultInConversation(sess.Conversation(), "call-f")
	if !strings.Contains(refusal, "has no session in this process") {
		t.Fatalf("follow_up on the restored child-1 = %q, want the ownership refusal", refusal)
	}
	if got := acceptedAgentFor(events.snapshot(), "call-f"); got != "" {
		t.Fatalf("follow_up resumed %q across the cleared epoch", got)
	}
	if got := script.childCount(); got != beforeFollowUp {
		t.Fatalf("follow_up started %d child runs, want none", got-beforeFollowUp)
	}

	// An inherited-output dispatch for child-1 must resolve the restored record,
	// not the collided child of the epoch that replaced it.
	before := script.childCount()
	script.script("inherit-output",
		toolCallsResponse(contextFromCall("call-c", "inherit epoch A child", "child-1")),
		textResponse("C done"),
	)
	submit(t, sess, "third")
	waitRuns(t, sess)
	if got := acceptedAgentFor(events.snapshot(), "call-c"); got == "" {
		t.Fatalf("inherited-output dispatch was not accepted; result:\n%s", toolResultInConversation(sess.Conversation(), "call-c"))
	}
	if got := script.childCount(); got != before+1 {
		t.Fatalf("child runs after the inherited dispatch = %d, want %d", got, before+1)
	}
	inherited := script.childRequest(before)
	if !strings.Contains(inherited, "epoch-A-output") {
		t.Fatalf("inherited child prompt lacks epoch A's restored output:\n%s", inherited)
	}
	if strings.Contains(inherited, "epoch-B-output") {
		t.Fatalf("inherited child prompt carries the collided epoch B child's output:\n%s", inherited)
	}
}

// TestInteractiveClearStartsIndependentDelegationEpoch proves the real CLI
// composition keeps one delegation epoch across ordinary driver recreation and
// installs an independent one on an accepted clear: the new epoch numbers its
// children from child-1, owns its own child stores, and a ledger restored from
// before the clear only restores numbering and records, never an old live
// child handle.
func TestInteractiveClearStartsIndependentDelegationEpoch(t *testing.T) {
	store, err := session.NewStore(t.TempDir())
	if err != nil {
		t.Fatalf("session.NewStore() error = %v", err)
	}
	const savedID = "pre-clear-epoch"
	if err := store.Save(session.Session{
		ID:    savedID,
		Model: "test-model",
		Lineage: agent.ConversationLineage{
			Generations:      []agent.ConversationGeneration{{ID: 1, Messages: []agent.Message{{Role: agent.MessageRoleUser, Content: "hi"}}}},
			NextGenerationID: 2,
		},
		SubAgentLedger: []agent.SubAgentLedgerEntry{{AgentID: "child-5", AgentType: "code"}},
		SubAgentOutputs: &agent.SubAgentOutputLedger{
			Version:      agent.SubAgentOutputLedgerVersion,
			LastAgentSeq: 5,
			Records:      []agent.SubAgentOutput{{AgentID: "child-5", AgentType: "code", Status: agent.SubAgentOutputComplete, Output: "kept"}},
		},
	}); err != nil {
		t.Fatalf("store.Save() error = %v", err)
	}

	sess := newDelegationEpochSession(t, store)
	epoch := sess.CurrentDelegation()
	if epoch == nil || epoch.Supervisor == nil {
		t.Fatal("interactive session has no delegation epoch")
	}

	// Loading restores the saved epoch's numbering floor into the live epoch.
	if err := sess.Handle(context.Background(), interactive.LoadSession{SessionID: savedID}); err != nil {
		t.Fatalf("load session error = %v", err)
	}
	if sess.CurrentDelegation() != epoch {
		t.Fatal("load session replaced the delegation epoch")
	}
	if got := epoch.Supervisor.ReserveAgentID(delegation.SubAgentToolName); got != "child-6" {
		t.Fatalf("reserved id after load = %q, want child-6 above the saved floor", got)
	}
	if out := epoch.Supervisor.CancelAgent("child-5", false, delegation.CancelCauseUser); out != delegation.CancelNotActive {
		t.Fatalf("cancelling the restored child = %v, want no active handle", out)
	}

	// Ordinary driver recreation keeps the epoch and its sequence.
	if err := sess.Handle(context.Background(), interactive.RotateSession{}); err != nil {
		t.Fatalf("rotate session error = %v", err)
	}
	if sess.CurrentDelegation() != epoch {
		t.Fatal("rotation replaced the delegation epoch")
	}
	if got := epoch.Supervisor.ReserveAgentID(delegation.SubAgentToolName); got != "child-7" {
		t.Fatalf("reserved id after rotation = %q, want child-7 in the same epoch", got)
	}

	// An accepted clear installs a fresh epoch with its own stores, numbering
	// from child-1 again.
	if err := sess.Handle(context.Background(), interactive.ClearConversation{}); err != nil {
		t.Fatalf("clear conversation error = %v", err)
	}
	cleared := sess.CurrentDelegation()
	if cleared == epoch || cleared.Supervisor == epoch.Supervisor {
		t.Fatal("clear kept the previous epoch's supervisor")
	}
	if cleared.SessionStore == epoch.SessionStore || cleared.CacheKeyStore == epoch.CacheKeyStore {
		t.Fatal("clear shared child stores with the previous epoch")
	}
	if cleared.ActiveController == epoch.ActiveController || cleared.AdvisorBudgetStore == epoch.AdvisorBudgetStore {
		t.Fatal("clear shared the controller or advisor budget with the previous epoch")
	}
	if got := cleared.Supervisor.ReserveAgentID(delegation.SubAgentToolName); got != "child-1" {
		t.Fatalf("reserved id after clear = %q, want child-1 in the new epoch", got)
	}

	// Restoring the pre-clear ledger seeds the post-clear epoch's floor without
	// reviving the old epoch's live handle.
	if err := sess.Handle(context.Background(), interactive.LoadSession{SessionID: savedID}); err != nil {
		t.Fatalf("load pre-clear session error = %v", err)
	}
	if sess.CurrentDelegation() != cleared {
		t.Fatal("loading a pre-clear ledger replaced the post-clear epoch")
	}
	restoredID := cleared.Supervisor.ReserveAgentID(delegation.SubAgentToolName)
	if seq, ok := delegation.ParseAgentSeq(restoredID); !ok || seq < 6 {
		t.Fatalf("reserved id after restoring the ledger = %q, want a sequence above the restored floor, never child-1", restoredID)
	}
	if out := cleared.Supervisor.CancelAgent("child-5", false, delegation.CancelCauseUser); out != delegation.CancelNotActive {
		t.Fatalf("cancelling the restored pre-clear child = %v, want no live handle in the new epoch", out)
	}
}

// TestInteractiveClearWithoutSessionStoreReplacesDelegationEpoch proves an
// accepted clear replaces the epoch even when no session store rotates the
// session identity.
func TestInteractiveClearWithoutSessionStoreReplacesDelegationEpoch(t *testing.T) {
	sess := newDelegationEpochSession(t, nil)
	epoch := sess.CurrentDelegation()
	if got := epoch.Supervisor.ReserveAgentID(delegation.SubAgentToolName); got != "child-1" {
		t.Fatalf("first reserved id = %q, want child-1", got)
	}
	if err := sess.Handle(context.Background(), interactive.ClearConversation{}); err != nil {
		t.Fatalf("clear conversation error = %v", err)
	}
	cleared := sess.CurrentDelegation()
	if cleared == epoch || cleared.Supervisor == epoch.Supervisor {
		t.Fatal("clear without a session store kept the previous epoch")
	}
	if got := cleared.Supervisor.ReserveAgentID(delegation.SubAgentToolName); got != "child-1" {
		t.Fatalf("reserved id after clear = %q, want child-1 in the new epoch", got)
	}
}

// newDelegationEpochSession builds the real CLI interactive composition over a
// real delegation epoch, with a session store unless store is nil.
func newDelegationEpochSession(t *testing.T, store *session.Store) *interactive.Session {
	t.Helper()
	cfg := testRuntimeConfig("test-model")
	rt := cliRuntime{
		cfg:          cfg,
		events:       output.NoopSink{},
		workDir:      t.TempDir(),
		homeDir:      t.TempDir(),
		sessionStore: store,
	}
	rt = rt.withDelegation(newDelegationRuntime(cfg))
	sess, err := buildInteractiveSession(rt)
	if err != nil {
		t.Fatalf("buildInteractiveSession() error = %v", err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if epoch := sess.CurrentDelegation(); epoch != nil && epoch.Supervisor != nil {
			epoch.Supervisor.CancelAll(delegation.CancelCauseUser)
			_ = epoch.Supervisor.Shutdown(ctx, delegation.CancelCauseSystem)
		}
		sess.Close(ctx)
	})
	return sess
}

// TestInteractiveSessionWiresSubAgentOutputPersistence proves the interactive
// host seeds the delegation supervisor from a loaded session's output ledger
// and snapshots the live scope back into the saved session.
func TestInteractiveSessionWiresSubAgentOutputPersistence(t *testing.T) {
	store, err := session.NewStore(t.TempDir())
	if err != nil {
		t.Fatalf("session.NewStore() error = %v", err)
	}
	const savedID = "saved-outputs"
	if err := store.Save(session.Session{
		ID:    savedID,
		Model: "test-model",
		Lineage: agent.ConversationLineage{
			Generations:      []agent.ConversationGeneration{{ID: 1, Messages: []agent.Message{{Role: agent.MessageRoleUser, Content: "hi"}}}},
			NextGenerationID: 2,
		},
		SubAgentOutputs: &agent.SubAgentOutputLedger{
			Version:      agent.SubAgentOutputLedgerVersion,
			LastAgentSeq: 5000,
			Records:      []agent.SubAgentOutput{{AgentID: "child-5000", AgentType: "code", Status: "complete", Output: "kept"}},
		},
	}); err != nil {
		t.Fatalf("store.Save() error = %v", err)
	}

	sup := delegation.NewSupervisor(delegation.SupervisorOptions{})
	sess, err := buildInteractiveSession(cliRuntime{
		cfg:                  testRuntimeConfig("test-model"),
		events:               output.NoopSink{},
		workDir:              t.TempDir(),
		homeDir:              t.TempDir(),
		sessionStore:         store,
		delegationSupervisor: sup,
	})
	if err != nil {
		t.Fatalf("buildInteractiveSession() error = %v", err)
	}
	if err := sess.Handle(context.Background(), interactive.LoadSession{SessionID: savedID}); err != nil {
		t.Fatalf("load session error = %v", err)
	}

	id := sess.CurrentDelegation().Supervisor.ReserveAgentID(delegation.SubAgentToolName)
	seq, ok := delegation.ParseAgentSeq(id)
	if !ok || seq <= 5000 {
		t.Fatalf("minted agent id = %q, want a sequence above the saved 5000", id)
	}

	sess.Close(context.Background())
	saved, err := store.Load(savedID)
	if err != nil {
		t.Fatalf("store.Load() error = %v", err)
	}
	if saved.SubAgentOutputs == nil || len(saved.SubAgentOutputs.Records) != 1 || saved.SubAgentOutputs.Records[0].Output != "kept" {
		t.Fatalf("saved outputs = %+v, want the loaded record", saved.SubAgentOutputs)
	}
}
