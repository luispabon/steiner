package agent

import (
	"context"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/luispabon/steiner/internal/output"
	"github.com/luispabon/steiner/internal/prompt"
	"github.com/luispabon/steiner/internal/provider"
)

func completeResponse(content string) provider.ChatResponse {
	return provider.ChatResponse{
		Message:      provider.Message{Role: provider.MessageRoleAssistant, Content: content},
		FinishReason: "stop",
		Usage:        &provider.UsageStats{TotalTokens: 2, CompletionTokens: 2},
	}
}

// recordingSealer records every seal call as scope + batch id.
type recordingSealer struct {
	mu    sync.Mutex
	calls []sealCall
}

type sealCall struct{ scope, batch string }

func (r *recordingSealer) SealGroupBatch(scope, batchID string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.calls = append(r.calls, sealCall{scope, batchID})
}

func (r *recordingSealer) batchIDs() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	ids := make([]string, len(r.calls))
	for i, c := range r.calls {
		ids[i] = c.batch
	}
	return ids
}

func inboxRunRequest(p provider.Provider, drain func() InboxDrain) RunRequest {
	return RunRequest{
		Provider: p,
		Executor: &fakeExecutor{execute: func(context.Context, string, map[string]any) (any, error) {
			return map[string]any{"ok": true}, nil
		}},
		Prompt: prompt.AssemblyOptions{
			Conversation: []provider.Message{{Role: provider.MessageRoleUser, Content: "go"}},
		},
		Limits:     Limits{MaxTurns: 6, MaxTokens: 1000},
		DrainInbox: drain,
	}
}

func TestRunnerInboxWakeControlsContinuation(t *testing.T) {
	tests := []struct {
		name      string
		wake      bool
		wantCalls int
	}{
		{"quiet delivery does not force a turn", false, 1},
		{"wake delivery forces another turn", true, 2},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			stub := &fakeProvider{responses: []provider.ChatResponse{completeResponse("a"), completeResponse("b")}}
			drained := 0
			var events []output.Event
			req := inboxRunRequest(stub, func() InboxDrain {
				drained++
				if drained > 1 {
					return InboxDrain{}
				}
				msg := Message{Role: MessageRoleUser, Content: "delivered", Source: MessageSourceSubAgentResult}
				return InboxDrain{Message: &msg, Wake: tt.wake}
			})
			req.Events = output.SinkFunc(func(e output.Event) { events = append(events, e) })
			state, err := NewRunner().Run(context.Background(), req)
			if err != nil {
				t.Fatalf("Run() error = %v", err)
			}
			if len(stub.requests) != tt.wantCalls {
				t.Fatalf("provider calls = %d, want %d", len(stub.requests), tt.wantCalls)
			}
			found := false
			for _, m := range state.Conversation {
				found = found || m.Content == "delivered"
			}
			if !found {
				t.Fatal("delivered message missing from conversation")
			}
			for _, e := range events {
				if _, ok := e.Payload.(output.SteerReceivedEvent); ok {
					t.Fatalf("SteerReceived emitted for a drain without UserText")
				}
			}
		})
	}
}

func TestRunnerInboxSteerEventCarriesOnlyUserText(t *testing.T) {
	stub := &fakeProvider{responses: []provider.ChatResponse{completeResponse("a"), completeResponse("b")}}
	drained := 0
	var payloads []string
	req := inboxRunRequest(stub, func() InboxDrain {
		drained++
		if drained > 1 {
			return InboxDrain{}
		}
		msg := Message{Role: MessageRoleUser, Content: "notice\n\ntyped"}
		return InboxDrain{Message: &msg, Wake: true, UserText: "typed"}
	})
	req.Events = output.SinkFunc(func(e output.Event) {
		if p, ok := e.Payload.(output.SteerReceivedEvent); ok {
			payloads = append(payloads, p.Text)
		}
	})
	if _, err := NewRunner().Run(context.Background(), req); err != nil {
		t.Fatalf("Run() error = %v", err)
	}
	if len(payloads) != 1 || payloads[0] != "typed" {
		t.Fatalf("SteerReceived payloads = %q, want [typed]", payloads)
	}
}

func TestRunnerInboxDrainAnnouncesSubmissionIDs(t *testing.T) {
	tests := []struct {
		name     string
		userText string
		images   []ImageBlock
		ids      []string
		wantText string
		wantIDs  []string
	}{
		{name: "merged text and ids", userText: "typed", ids: []string{"prompt-1", "steer-1"}, wantText: "typed", wantIDs: []string{"prompt-1", "steer-1"}},
		{
			name: "image only with ids", images: []ImageBlock{{ID: "img-1", Data: "bytes"}}, ids: []string{"steer-1"},
			wantIDs: []string{"steer-1"},
		},
		{name: "completion only"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			stub := &fakeProvider{responses: []provider.ChatResponse{completeResponse("a"), completeResponse("b")}}
			drained := 0
			var payloads []output.SteerReceivedEvent
			req := inboxRunRequest(stub, func() InboxDrain {
				drained++
				if drained > 1 {
					return InboxDrain{}
				}
				msg := Message{Role: MessageRoleUser, Content: "delivered", Images: tt.images}
				return InboxDrain{Message: &msg, Wake: true, UserText: tt.userText, Images: tt.images, SubmissionIDs: tt.ids}
			})
			req.Events = output.SinkFunc(func(e output.Event) {
				if p, ok := e.Payload.(output.SteerReceivedEvent); ok {
					payloads = append(payloads, p)
				}
			})
			if _, err := NewRunner().Run(context.Background(), req); err != nil {
				t.Fatalf("Run() error = %v", err)
			}
			if len(tt.wantIDs) == 0 {
				if len(payloads) != 0 {
					t.Fatalf("SteerReceived payloads = %+v, want none for a delivery without text or ids", payloads)
				}
				return
			}
			if len(payloads) != 1 {
				t.Fatalf("SteerReceived payloads = %+v, want exactly one", payloads)
			}
			if payloads[0].Text != tt.wantText {
				t.Errorf("Text = %q, want %q", payloads[0].Text, tt.wantText)
			}
			if !slices.Equal(payloads[0].SubmissionIDs, tt.wantIDs) {
				t.Errorf("SubmissionIDs = %v, want %v", payloads[0].SubmissionIDs, tt.wantIDs)
			}
		})
	}
}

func TestRunnerSealsEachToolBatchInItsScope(t *testing.T) {
	stub := &fakeProvider{responses: []provider.ChatResponse{
		{
			Message: provider.Message{Role: provider.MessageRoleAssistant, ToolCalls: []provider.ToolCall{
				{ID: "call-1", Name: "read", Arguments: map[string]any{}},
				{ID: "call-2", Name: "read", Arguments: map[string]any{}},
			}},
			FinishReason: "tool_calls",
			Usage:        &provider.UsageStats{TotalTokens: 2, CompletionTokens: 2},
		},
		completeResponse("done"),
	}}
	var seen []string
	req := inboxRunRequest(stub, nil)
	req.Executor = &fakeExecutor{execute: func(ctx context.Context, _ string, _ map[string]any) (any, error) {
		seen = append(seen, ToolBatchIDFrom(ctx))
		return map[string]any{"ok": true}, nil
	}}
	sealer := &recordingSealer{}
	req.Sealer, req.GroupScope = sealer, "scope-1"
	if _, err := NewRunner().Run(context.Background(), req); err != nil {
		t.Fatalf("Run() error = %v", err)
	}
	done := sealer.batchIDs()
	if len(done) != 1 || !strings.HasPrefix(done[0], "call-1~"+toolBatchNonce+"#") {
		t.Fatalf("sealed batch ids = %v, want one id with prefix call-1~<nonce>#", done)
	}
	if len(seen) != 2 || seen[0] != done[0] || seen[1] != done[0] {
		t.Fatalf("handler batch ids = %v, want both equal to done id %q", seen, done[0])
	}
}

func TestRunnerToolBatchIDsUniqueAcrossRepeatedAndEmptyCallIDs(t *testing.T) {
	call := func(id string) provider.ChatResponse {
		return provider.ChatResponse{
			Message:      provider.Message{Role: provider.MessageRoleAssistant, ToolCalls: []provider.ToolCall{{ID: id, Name: "read", Arguments: map[string]any{}}}},
			FinishReason: "tool_calls",
			Usage:        &provider.UsageStats{TotalTokens: 2, CompletionTokens: 2},
		}
	}
	stub := &fakeProvider{responses: []provider.ChatResponse{call("call_0"), call("call_0"), call(""), completeResponse("done")}}
	var seen []string
	req := inboxRunRequest(stub, nil)
	req.Executor = &fakeExecutor{execute: func(ctx context.Context, _ string, _ map[string]any) (any, error) {
		seen = append(seen, ToolBatchIDFrom(ctx))
		return map[string]any{"ok": true}, nil
	}}
	sealer := &recordingSealer{}
	req.Sealer, req.GroupScope = sealer, "scope-1"
	if _, err := NewRunner().Run(context.Background(), req); err != nil {
		t.Fatalf("Run() error = %v", err)
	}
	done := sealer.batchIDs()
	if len(done) != 3 || len(seen) != 3 {
		t.Fatalf("done = %v, seen = %v, want three batches", done, seen)
	}
	unique := map[string]bool{}
	for i, id := range done {
		if id != seen[i] || id == "" || unique[id] {
			t.Fatalf("batch %d: done %q, seen %q, previous %v; want equal, non-empty, unique", i, id, seen[i], done[:i])
		}
		unique[id] = true
	}
	if !strings.HasPrefix(done[0], "call_0~"+toolBatchNonce+"#") || !strings.HasPrefix(done[1], "call_0~"+toolBatchNonce+"#") || !strings.HasPrefix(done[2], "call_"+toolBatchNonce+"_") {
		t.Fatalf("batch ids = %v, want call_0~<nonce>#, call_0~<nonce>#, call_<nonce>_ prefixes", done)
	}
}

func TestIsStrictlyEmptyAssistant(t *testing.T) {
	tests := []struct {
		name string
		msg  Message
		want bool
	}{
		{"empty", Message{Role: MessageRoleAssistant}, true},
		{"content", Message{Role: MessageRoleAssistant, Content: "x"}, false},
		{"reasoning", Message{Role: MessageRoleAssistant, ReasoningContent: "r"}, false},
		{"metadata", Message{Role: MessageRoleAssistant, ProviderMetadata: &MessageProviderMetadata{}}, false},
		{"tool call", Message{Role: MessageRoleAssistant, ToolCalls: []ToolCall{{ID: "c"}}}, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := isStrictlyEmptyAssistant(tt.msg); got != tt.want {
				t.Fatalf("isStrictlyEmptyAssistant = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestRunnerDropsStrictlyEmptyAssistant(t *testing.T) {
	stub := &fakeProvider{responses: []provider.ChatResponse{{
		Message:      provider.Message{Role: provider.MessageRoleAssistant},
		FinishReason: "stop",
		Usage:        &provider.UsageStats{TotalTokens: 1, CompletionTokens: 1},
	}}}
	state, err := NewRunner().Run(context.Background(), inboxRunRequest(stub, nil))
	if err != nil {
		t.Fatalf("Run() error = %v", err)
	}
	for _, m := range state.Conversation {
		if m.Role == MessageRoleAssistant {
			t.Fatalf("empty assistant message was appended: %+v", m)
		}
	}
}

func TestAppendPendingSubAgentsLine(t *testing.T) {
	pending := []PendingSubAgent{{AgentID: "a1", AgentType: "explore", State: SubAgentRunning}}
	tests := []struct {
		name    string
		fn      func() []PendingSubAgent
		wantMsg bool
	}{
		{"nil hook", nil, false},
		{"empty list", func() []PendingSubAgent { return nil }, false},
		{"pending", func() []PendingSubAgent { return pending }, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			base := []Message{{Role: MessageRoleUser, Content: "u"}}
			state := RunState{Conversation: base, Lineage: newConversationLineage(base)}
			appendPendingSubAgentsLine(RunRequest{PendingSubAgents: tt.fn}, &state)
			if tt.wantMsg != (len(state.Conversation) == 2) {
				t.Fatalf("conversation len = %d, wantMsg %v", len(state.Conversation), tt.wantMsg)
			}
			if !tt.wantMsg {
				return
			}
			last := state.Conversation[1]
			if last.Source != MessageSourceSubAgentResult || IsRealUserMessage(last) {
				t.Fatalf("appended message source = %q, want sub_agent_result", last.Source)
			}
			if got := state.Lineage.FullMessages(); len(got) != 2 {
				t.Fatalf("lineage len = %d, want 2", len(got))
			}
		})
	}
}
