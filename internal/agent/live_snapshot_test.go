package agent

import (
	"reflect"
	"testing"
)

func TestLiveConversationSnapshotPreservesOnlyIncompleteTrailingTurn(t *testing.T) {
	completed := []Message{
		{Role: MessageRoleUser, Content: "old"},
		{Role: MessageRoleAssistant, Content: "done", ToolCalls: []ToolCall{{ID: "old", Name: "bash"}}},
		{Role: MessageRoleTool, Name: "bash", ToolCallID: "old", Content: "ok"},
	}
	if got, want := liveConversationSnapshot(RunState{Conversation: completed}), ToReplaySafeProviderMessages(completed); !reflect.DeepEqual(got, want) {
		t.Fatalf("completed snapshot = %#v, want replay-safe %#v", got, want)
	}
	incomplete := append([]Message(nil), completed...)
	incomplete = append(incomplete,
		Message{Role: MessageRoleAssistant, Content: "working", ToolCalls: []ToolCall{{ID: "a", Name: "bash"}, {ID: "b", Name: "advisor"}}},
		Message{Role: MessageRoleTool, Name: "bash", ToolCallID: "a", Content: "sibling"},
	)
	got := liveConversationSnapshot(RunState{Conversation: incomplete})
	if len(got) != 5 || len(got[1].ToolCalls) != 1 || len(got[3].ToolCalls) != 2 || got[4].Content != "sibling" {
		t.Fatalf("incomplete snapshot = %#v, want normalized prior turn and raw trailing turn", got)
	}
	if !reflect.DeepEqual(got[:3], ToReplaySafeProviderMessages(completed)) {
		t.Fatalf("completed history was not replay-safe: %#v", got[:3])
	}
}
