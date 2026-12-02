package advisor

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/luispabon/steiner/internal/agent"
	"github.com/luispabon/steiner/internal/provider"
	"github.com/luispabon/steiner/internal/tool/builtin"
)

func TestSplitInFlightTurnKeepsAssistantAndSiblingResultsVerbatim(t *testing.T) {
	transcript := []provider.Message{{Role: provider.MessageRoleUser, Content: "history"}}
	tail := []provider.Message{
		{Role: provider.MessageRoleAssistant, Content: "call", ToolCalls: []provider.ToolCall{{ID: "advisor", Name: ToolName}, {ID: "sibling", Name: "bash"}}},
		{Role: provider.MessageRoleTool, Name: "bash", ToolCallID: "sibling", Content: "sibling result"},
	}
	transcript = append(transcript, tail...)
	base, gotTail := splitInFlightTurn(transcript)
	if len(base) != 1 || !reflect.DeepEqual(gotTail, tail) {
		t.Fatalf("splitInFlightTurn() = %#v, %#v; want prefix and verbatim tail %#v", base, gotTail, tail)
	}
}

func TestReductionPayloadDedupesAttachmentAgainstInFlightRead(t *testing.T) {
	workDir, policy := newAdvisorTestPolicy(t)
	content := strings.Repeat("package main\n", 20)
	if err := os.WriteFile(filepath.Join(workDir, "main.go"), []byte(content), 0o600); err != nil {
		t.Fatalf("WriteFile() error = %v", err)
	}
	read, err := json.Marshal(builtin.ReadResult{Path: "main.go", StartLine: 1, EndLine: 20, TotalLines: 20, Output: content})
	if err != nil {
		t.Fatalf("json.Marshal() error = %v", err)
	}
	transcript := []provider.Message{{Role: provider.MessageRoleUser, Content: "work"}}
	tail := []provider.Message{
		{Role: provider.MessageRoleAssistant, ToolCalls: []provider.ToolCall{{ID: "read", Name: "read"}, {ID: "advisor", Name: ToolName, Arguments: map[string]any{"question": "review"}}}},
		{Role: provider.MessageRoleTool, Name: "read", ToolCallID: "read", Content: string(read)},
	}
	files, messages := reductionPayload(HandlerDeps{WorkDir: workDir, PathPolicy: policy}, transcript, nil, []advisorFile{{DisplayPath: "main.go", Content: content, TotalBytes: len(content)}}, "review", tail)
	if len(files) != 1 || !files[0].Deduped {
		t.Fatalf("attachment files = %#v, want deduped against preserved read", files)
	}
	if !strings.Contains(messages[len(messages)-1].Content, "already fully present above") {
		t.Fatalf("final message lacks dedupe note: %q", messages[len(messages)-1].Content)
	}
}

func TestReductionBatchReplayPreservesInFlightTailAndLedger(t *testing.T) {
	transcript := reductionSnapshot()
	tail := []provider.Message{
		{Role: provider.MessageRoleAssistant, Content: "parallel advisor", ToolCalls: []provider.ToolCall{{ID: "advisor", Name: ToolName, Arguments: map[string]any{"question": "review"}}, {ID: "read", Name: "read", Arguments: map[string]any{"path": "main.go"}}}},
		{Role: provider.MessageRoleTool, Name: "read", ToolCallID: "read", Content: "tail evidence"},
	}
	snapshot := append(append([]provider.Message(nil), transcript...), tail...)
	deps := HandlerDeps{Model: provider.ResolvedModel{BackendModelID: reductionTestModel}, TransportSession: "tail-replay"}
	initial := estimateAdvisorMessages(context.Background(), deps, buildMessages(snapshot, "review", nil))
	shared := NewSharedState()
	providerStub := &fakeProvider{response: provider.ChatResponse{Message: provider.Message{Role: provider.MessageRoleAssistant, Content: "advice"}}}
	handler := NewHandler(HandlerDeps{Provider: providerStub, Model: deps.Model, TransportSession: deps.TransportSession, CacheKey: "tail-replay", SharedState: shared, Config: Config{MaxUsesPerRun: 2, ContextReductionThresholdTokens: initial.tokens}})
	ctx := agent.WithConversationSnapshot(context.Background(), snapshot)
	if _, err := handler(ctx, map[string]any{"question": "review"}); err != nil {
		t.Fatalf("first handler() error = %v", err)
	}
	if _, err := handler(ctx, map[string]any{"question": "review"}); err != nil {
		t.Fatalf("replay handler() error = %v", err)
	}
	if len(providerStub.requests) != 2 {
		t.Fatalf("provider requests = %d, want 2", len(providerStub.requests))
	}
	for _, request := range providerStub.requests {
		messages := request.Messages
		if !strings.Contains(messages[len(messages)-3].Content, "[tool_call: advisor") || !strings.Contains(messages[len(messages)-3].Content, "[tool_call: read") || !strings.Contains(messages[len(messages)-2].Content, "tail evidence") {
			t.Fatalf("sent request lost raw in-flight tail: %#v", messages)
		}
	}
	tuning := resolveReductionTuning(Config{ContextReductionThresholdTokens: initial.tokens}, deps.Model)
	state := shared.reductionLedger(reductionScopeKey(deps, "tail-replay", tuning))
	if state.epoch != 1 {
		t.Fatalf("ledger epoch = %d after repeated request, want one committed batch reused", state.epoch)
	}
	if !messagesContain(providerStub.requests[0].Messages) || !messagesContain(providerStub.requests[1].Messages) {
		t.Fatal("replay request did not preserve the committed reduction")
	}
	if len(state.entries) != len(transcript) {
		t.Fatalf("ledger entries = %d, want transcript length %d", len(state.entries), len(transcript))
	}
	if replay := replayReductionLedger(transcript, state.entries); replay.valid != len(transcript) {
		t.Fatalf("ledger replay valid = %d, want %d", replay.valid, len(transcript))
	}
}
