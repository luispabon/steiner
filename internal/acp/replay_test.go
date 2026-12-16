package acp

import (
	"errors"
	"strings"
	"testing"

	sdk "github.com/caelis-labs/acp-go-sdk"

	"github.com/luispabon/steiner/internal/agent"
	"github.com/luispabon/steiner/internal/config"
	"github.com/luispabon/steiner/internal/output"
	"github.com/luispabon/steiner/internal/prompt"
)

// replayNotice is one replayed update and the session it targets.
type replayNotice struct {
	sessionID string
	update    sdk.SessionUpdate
}

func collectReplayNotices(t *testing.T, opts replayOptions) []replayNotice {
	t.Helper()
	var notices []replayNotice
	opts.emit = func(sessionID string, update sdk.SessionUpdate) error {
		notices = append(notices, replayNotice{sessionID: sessionID, update: update})
		return nil
	}
	if err := replayUpdates(opts); err != nil {
		t.Fatalf("replayUpdates() error = %v", err)
	}
	return notices
}

func collectReplayUpdates(t *testing.T, opts replayOptions) []sdk.SessionUpdate {
	t.Helper()
	var updates []sdk.SessionUpdate
	for _, notice := range collectReplayNotices(t, opts) {
		updates = append(updates, notice.update)
	}
	return updates
}

func wantToolStart(t *testing.T, callID, toolName string, args map[string]any, status sdk.ToolCallStatus) sdk.SessionUpdate {
	t.Helper()
	update, ok := translateToolCallStarted(output.ToolCallStartedEvent{CallID: callID, Tool: toolName, Arguments: args})
	if !ok {
		t.Fatalf("translateToolCallStarted failed for %q", callID)
	}
	update.ToolCall.Status = status
	return update
}

func wantToolFinish(t *testing.T, callID, toolName, result, errText string) sdk.SessionUpdate {
	t.Helper()
	update, ok := translateToolCallFinished(output.ToolCallFinishedEvent{CallID: callID, Tool: toolName, Result: result, Error: errText})
	if !ok {
		t.Fatalf("translateToolCallFinished failed for %q", callID)
	}
	return update
}

func toolUpdateText(t *testing.T, update sdk.SessionUpdate) string {
	t.Helper()
	if update.ToolCallUpdate == nil {
		t.Fatalf("update = %+v, want a tool_call_update", update)
	}
	content := update.ToolCallUpdate.Content
	if len(content) == 0 {
		return ""
	}
	if len(content) != 1 || content[0].Content == nil || content[0].Content.Content.Text == nil {
		t.Fatalf("tool_call_update content = %+v, want one text block", content)
	}
	return content[0].Content.Content.Text.Text
}

func TestReplayUpdatesEmptyConversation(t *testing.T) {
	t.Parallel()
	if updates := collectReplayUpdates(t, replayOptions{}); len(updates) != 0 {
		t.Fatalf("updates = %+v, want none", updates)
	}
}

func TestReplayUpdatesRequiresEmit(t *testing.T) {
	t.Parallel()
	err := replayUpdates(replayOptions{messages: []agent.Message{{Role: agent.MessageRoleUser, Content: "hi"}}})
	if err == nil {
		t.Fatal("replayUpdates() error = nil, want an emit-callback error")
	}
}

func TestReplayUpdatesTextThinkingAndToolOrder(t *testing.T) {
	t.Parallel()
	readArgs := map[string]any{"path": "a.go"}
	bashArgs := map[string]any{"command": "false"}
	messages := []agent.Message{
		{Role: agent.MessageRoleUser, Content: "hello", RequestText: "hello"},
		{
			Role:             agent.MessageRoleAssistant,
			Content:          "answer",
			ReasoningContent: "thinking",
			ToolCalls: []agent.ToolCall{
				{ID: "call-read", Name: "read", Arguments: readArgs},
				{ID: "call-bash", Name: "bash", Arguments: bashArgs},
			},
		},
		{Role: agent.MessageRoleTool, ToolCallID: "call-read", Name: "read", Content: "package a"},
		{Role: agent.MessageRoleTool, ToolCallID: "call-bash", Name: "bash", Content: `{"ok":false,"error":{"kind":"exit_error","message":"exit status 1"}}`},
		{Role: agent.MessageRoleAssistant, Content: "done"},
	}

	got := collectReplayUpdates(t, replayOptions{messages: messages})
	want := []sdk.SessionUpdate{
		sdk.UpdateUserMessageText("hello"),
		sdk.UpdateAgentThoughtText("thinking"),
		sdk.UpdateAgentMessageText("answer"),
		wantToolStart(t, "call-read", "read", readArgs, sdk.ToolCallStatusCompleted),
		wantToolFinish(t, "call-read", "read", "package a", ""),
		wantToolStart(t, "call-bash", "bash", bashArgs, sdk.ToolCallStatusFailed),
		wantToolFinish(t, "call-bash", "bash", "", "exit_error: exit status 1"),
		sdk.UpdateAgentMessageText("done"),
	}
	assertSessionUpdates(t, got, want)

	start := got[3].ToolCall
	if start.ToolCallId != "call-read" || start.Title != "read a.go" || start.Kind != sdk.ToolKindRead || start.Status != sdk.ToolCallStatusCompleted {
		t.Errorf("read tool_call = %+v, want completed read a.go", start)
	}
	if failed := got[5].ToolCall; failed == nil || failed.Status != sdk.ToolCallStatusFailed {
		t.Errorf("bash tool_call = %+v, want failed", failed)
	}
}

func TestReplayUpdatesToolResultTruncation(t *testing.T) {
	t.Parallel()
	long := strings.Repeat("x", maxToolResultBytes+500)
	messages := []agent.Message{
		{Role: agent.MessageRoleAssistant, ToolCalls: []agent.ToolCall{{ID: "call-1", Name: "bash", Arguments: map[string]any{"command": "cat"}}}},
		{Role: agent.MessageRoleTool, ToolCallID: "call-1", Name: "bash", Content: long},
	}

	got := collectReplayUpdates(t, replayOptions{messages: messages})
	if len(got) != 2 {
		t.Fatalf("update count = %d, want 2", len(got))
	}
	text := toolUpdateText(t, got[1])
	if len(text) > maxToolResultBytes {
		t.Errorf("result text length = %d, want at most %d", len(text), maxToolResultBytes)
	}
	if !strings.HasSuffix(text, toolResultTruncationNote) {
		t.Errorf("result text tail = %q, want truncation note", text[len(text)-len(toolResultTruncationNote):])
	}
}

func TestReplayUpdatesPairsRepeatedCallIDsInOrder(t *testing.T) {
	t.Parallel()
	messages := []agent.Message{
		{Role: agent.MessageRoleAssistant, ToolCalls: []agent.ToolCall{
			{ID: "dup", Name: "read"},
			{ID: "dup", Name: "read"},
		}},
		{Role: agent.MessageRoleTool, ToolCallID: "dup", Name: "read", Content: "first"},
		{Role: agent.MessageRoleTool, ToolCallID: "dup", Name: "read", Content: "second"},
	}
	got := collectReplayUpdates(t, replayOptions{messages: messages})
	if len(got) != 4 {
		t.Fatalf("update count = %d, want 4", len(got))
	}
	if text := toolUpdateText(t, got[1]); text != "first" {
		t.Errorf("first call result = %q, want first", text)
	}
	if text := toolUpdateText(t, got[3]); text != "second" {
		t.Errorf("second call result = %q, want second", text)
	}
}

func TestReplayUpdatesUnpairedToolResultIsIgnored(t *testing.T) {
	t.Parallel()
	messages := []agent.Message{
		{Role: agent.MessageRoleTool, ToolCallID: "orphan", Name: "read", Content: "stale"},
		{Role: agent.MessageRoleAssistant, ToolCalls: []agent.ToolCall{{ID: "", Name: "read"}}},
	}
	if updates := collectReplayUpdates(t, replayOptions{messages: messages}); len(updates) != 0 {
		t.Fatalf("updates = %+v, want none", updates)
	}
}

func TestReplayUpdatesUserTextStripsSyntheticBlocks(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		msg  agent.Message
		want []sdk.SessionUpdate
	}{
		{
			name: "request text wins over raw content",
			msg:  agent.Message{Role: agent.MessageRoleUser, Content: "mode notice\n\nhello", RequestText: "hello"},
			want: []sdk.SessionUpdate{sdk.UpdateUserMessageText("hello")},
		},
		{
			name: "pending line stripped",
			msg: agent.Message{
				Role:    agent.MessageRoleUser,
				Content: "<steiner-sub-agents-pending>code-1 (code, running)</steiner-sub-agents-pending>\n\nhello",
			},
			want: []sdk.SessionUpdate{sdk.UpdateUserMessageText("hello")},
		},
		{
			name: "synthetic result-only message skipped",
			msg:  agent.Message{Role: agent.MessageRoleUser, Source: agent.MessageSourceSubAgentResult, Content: "opaque"},
		},
		{
			name: "runtime notice skipped",
			msg:  agent.Message{Role: agent.MessageRoleUser, Source: agent.MessageSourceRuntimeNotice, Content: "turn budget notice"},
		},
		{
			name: "skill replay skipped",
			msg:  agent.Message{Role: agent.MessageRoleUser, Source: agent.MessageSourceSkillReplay, Content: "skill replay body"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got := collectReplayUpdates(t, replayOptions{messages: []agent.Message{tt.msg}})
			assertSessionUpdates(t, got, tt.want)
		})
	}
}

func TestReplayUpdatesCompactionModes(t *testing.T) {
	t.Parallel()
	messages := []agent.Message{
		{Role: agent.MessageRoleSummary, Content: "earlier segment"},
		{Role: agent.MessageRoleSummary, Content: "latest summary"},
		{Role: agent.MessageRoleUser, Content: "next", RequestText: "next"},
	}

	t.Run("compaction capability", func(t *testing.T) {
		t.Parallel()
		got := collectReplayUpdates(t, replayOptions{messages: messages, caps: clientCapabilities{compaction: true}})
		want := []sdk.SessionUpdate{
			{CompactionSummaryChunk: &sdk.SessionUpdateCompactionSummaryChunk{
				CompactionId:  "replay-compaction-1",
				Content:       sdk.TextBlock("earlier segment\n\nlatest summary"),
				SessionUpdate: "compaction_summary_chunk",
			}},
			compactionUpdate("replay-compaction-1", sdk.CompactionStatusCompleted),
			sdk.UpdateUserMessageText("next"),
		}
		assertSessionUpdates(t, got, want)
	})

	t.Run("fallback message line", func(t *testing.T) {
		t.Parallel()
		got := collectReplayUpdates(t, replayOptions{messages: messages})
		want := []sdk.SessionUpdate{
			sdk.UpdateAgentMessageText("Context compacted: earlier segment latest summary"),
			sdk.UpdateUserMessageText("next"),
		}
		assertSessionUpdates(t, got, want)
	})

	t.Run("fallback line is bounded", func(t *testing.T) {
		t.Parallel()
		long := []agent.Message{{Role: agent.MessageRoleSummary, Content: strings.Repeat("word ", 200)}}
		got := collectReplayUpdates(t, replayOptions{messages: long})
		if len(got) != 1 || got[0].AgentMessageChunk == nil {
			t.Fatalf("updates = %+v, want one agent_message_chunk", got)
		}
		text := got[0].AgentMessageChunk.Content.Text.Text
		if !strings.HasPrefix(text, "Context compacted: ") || len([]rune(text)) > len("Context compacted: ")+compactionReplayDetail {
			t.Errorf("fallback line = %q, want bounded compaction line", text)
		}
	})

	t.Run("separate runs get separate ids", func(t *testing.T) {
		t.Parallel()
		runs := []agent.Message{
			{Role: agent.MessageRoleSummary, Content: "first"},
			{Role: agent.MessageRoleUser, Content: "between", RequestText: "between"},
			{Role: agent.MessageRoleSummary, Content: "second"},
		}
		got := collectReplayUpdates(t, replayOptions{messages: runs, caps: clientCapabilities{compaction: true}})
		if len(got) != 5 {
			t.Fatalf("update count = %d, want 5", len(got))
		}
		if got[0].CompactionSummaryChunk.CompactionId != "replay-compaction-1" {
			t.Errorf("first compaction id = %q, want replay-compaction-1", got[0].CompactionSummaryChunk.CompactionId)
		}
		if got[3].CompactionSummaryChunk.CompactionId != "replay-compaction-2" {
			t.Errorf("second compaction id = %q, want replay-compaction-2", got[3].CompactionSummaryChunk.CompactionId)
		}
	})
}

func TestReplayUpdatesToolCallWithoutResultFails(t *testing.T) {
	t.Parallel()
	args := map[string]any{"path": "a.go"}
	messages := []agent.Message{
		{Role: agent.MessageRoleAssistant, ToolCalls: []agent.ToolCall{{ID: "call-1", Name: "read", Arguments: args}}},
	}
	got := collectReplayUpdates(t, replayOptions{messages: messages})
	want := []sdk.SessionUpdate{
		wantToolStart(t, "call-1", "read", args, sdk.ToolCallStatusFailed),
		wantToolFinish(t, "call-1", "read", "", missingToolResultText),
	}
	assertSessionUpdates(t, got, want)
}

func TestReplayUpdatesDeliveryBatchUserText(t *testing.T) {
	t.Parallel()
	completion := replayCompletion("code-1", "ok", "call-delegate", `{"output":"done"}`)
	notice := prompt.ModeNotice(config.ExecutionModePlan) + "\n\n"
	skill, _ := prompt.RenderSkillActivation("review", "Review body")
	tests := []struct {
		name             string
		parts            agent.DeliveryParts
		stripRequestText bool
		want             []sdk.SessionUpdate
	}{
		{
			name:  "result-only mode notice stays hidden",
			parts: agent.DeliveryParts{ModeNotice: notice, Completions: []agent.SubAgentCompletion{completion}},
		},
		{
			name:  "result-only skill block stays hidden",
			parts: agent.DeliveryParts{SkillBlocks: []string{skill}, Completions: []agent.SubAgentCompletion{completion}},
		},
		{
			name: "mixed batch replays only typed text",
			parts: agent.DeliveryParts{
				ModeNotice:  notice,
				SkillBlocks: []string{skill},
				Completions: []agent.SubAgentCompletion{completion},
				UserText:    "typed question",
			},
			want: []sdk.SessionUpdate{sdk.UpdateUserMessageText("typed question")},
		},
		{
			name: "legacy mixed batch splits delivery framing",
			parts: agent.DeliveryParts{
				ModeNotice:  notice,
				SkillBlocks: []string{skill},
				Completions: []agent.SubAgentCompletion{completion},
				UserText:    "typed question",
			},
			stripRequestText: true,
			want:             []sdk.SessionUpdate{sdk.UpdateUserMessageText("typed question")},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			msg := replayDeliveryMessage(t, tt.parts)
			if tt.stripRequestText {
				msg.RequestText = ""
			}
			got := collectReplayUpdates(t, replayOptions{messages: []agent.Message{msg}})
			assertSessionUpdates(t, got, tt.want)
		})
	}
}

func TestReplayUpdatesStopsOnEmitError(t *testing.T) {
	t.Parallel()
	boom := errors.New("boom")
	messages := []agent.Message{
		{Role: agent.MessageRoleUser, Content: "one", RequestText: "one"},
		{Role: agent.MessageRoleUser, Content: "two", RequestText: "two"},
		{Role: agent.MessageRoleUser, Content: "three", RequestText: "three"},
	}
	calls := 0
	err := replayUpdates(replayOptions{
		messages: messages,
		emit: func(string, sdk.SessionUpdate) error {
			calls++
			if calls == 2 {
				return boom
			}
			return nil
		},
	})
	if !errors.Is(err, boom) {
		t.Fatalf("replayUpdates() error = %v, want boom", err)
	}
	if calls != 2 {
		t.Errorf("emit calls = %d, want 2", calls)
	}
}

func TestToolResultError(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		content string
		wantErr string
	}{
		{name: "success envelope", content: `{"ok":true,"result":"x"}`},
		{name: "non envelope", content: "plain text"},
		{name: "error envelope", content: `{"ok":false,"error":{"kind":"read_error","message":"no such file"}}`, wantErr: "read_error: no such file"},
		{name: "failed without error", content: `{"ok":false}`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			err := toolResultError(tt.content)
			if tt.wantErr == "" {
				if err != nil {
					t.Fatalf("toolResultError(%q) = %v, want nil", tt.content, err)
				}
				return
			}
			if err == nil || err.Error() != tt.wantErr {
				t.Fatalf("toolResultError(%q) = %v, want %q", tt.content, err, tt.wantErr)
			}
		})
	}
}
