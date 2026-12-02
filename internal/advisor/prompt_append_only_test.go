package advisor

import (
	"reflect"
	"strings"
	"testing"

	"github.com/luispabon/steiner/internal/provider"
)

func TestBuildMessagesAppendOnlyQuestionFilesAndFallback(t *testing.T) {
	longQuestion := strings.Repeat("q", 1500)
	questionCall := provider.Message{Role: provider.MessageRoleAssistant, ToolCalls: []provider.ToolCall{{ID: "advisor", Name: ToolName, Arguments: map[string]any{"question": longQuestion}}}}
	snapshot := []provider.Message{{Role: provider.MessageRoleUser, Content: "request"}, questionCall}
	files := []advisorFile{{DisplayPath: "note.txt", Content: "attached"}}
	first := buildMessages(snapshot, longQuestion, files)
	nextSnapshot := append(append([]provider.Message(nil), snapshot...), provider.Message{Role: provider.MessageRoleTool, Name: ToolName, ToolCallID: "advisor", Content: "note"})
	nextSnapshot = append(nextSnapshot, provider.Message{Role: provider.MessageRoleAssistant, ToolCalls: []provider.ToolCall{{ID: "advisor-next", Name: ToolName, Arguments: map[string]any{"question": longQuestion}}}})
	next := buildMessages(nextSnapshot, longQuestion, nil)
	if !reflect.DeepEqual(first[:len(first)-1], next[:len(first)-1]) {
		t.Fatal("messages before final user message differ across calls")
	}
	if first[len(first)-1].Content == advisorClosingPrompt || !strings.Contains(first[len(first)-1].Content, "File: note.txt") {
		t.Fatalf("file attachment missing from final message: %q", first[len(first)-1].Content)
	}
	if strings.Contains(first[len(first)-1].Content, longQuestion) || !strings.Contains(first[2].Content, longQuestion) {
		t.Fatal("question should be in the tool-call line only")
	}
	if next[len(next)-1].Content != advisorClosingPrompt {
		t.Fatalf("final message = %q, want fixed closing prompt", next[len(next)-1].Content)
	}

	fallback := buildMessages([]provider.Message{{Role: provider.MessageRoleUser, Content: "no matching advisor call"}}, "fallback question", nil)
	if fallback[len(fallback)-1].Content != "fallback question\n\n"+advisorClosingPrompt {
		t.Fatalf("fallback final message = %q", fallback[len(fallback)-1].Content)
	}
	bare := buildMessages([]provider.Message{{Role: provider.MessageRoleAssistant, ToolCalls: []provider.ToolCall{{ID: "bare", Name: ToolName, Arguments: map[string]any{}}}}}, "", nil)
	if bare[len(bare)-1].Content != advisorGeneralClosingPrompt {
		t.Fatalf("bare-call final message = %q, want %q", bare[len(bare)-1].Content, advisorGeneralClosingPrompt)
	}
	withSiblingQuestion := buildMessages([]provider.Message{{Role: provider.MessageRoleAssistant, ToolCalls: []provider.ToolCall{{ID: "other", Name: ToolName, Arguments: map[string]any{"question": "unrelated"}}, {ID: "bare", Name: ToolName, Arguments: map[string]any{}}}}}, "", nil)
	if withSiblingQuestion[len(withSiblingQuestion)-1].Content != advisorGeneralClosingPrompt {
		t.Fatalf("bare-call with sibling final message = %q, want %q", withSiblingQuestion[len(withSiblingQuestion)-1].Content, advisorGeneralClosingPrompt)
	}
}

func TestBuildMessagesSequentialSiblingPrefix(t *testing.T) {
	prior := []provider.Message{
		{Role: provider.MessageRoleUser, Content: "start"},
		{Role: provider.MessageRoleAssistant, ToolCalls: []provider.ToolCall{{ID: "sibling", Name: "read", Arguments: map[string]any{"path": "main.go"}}, {ID: "advisor", Name: ToolName, Arguments: map[string]any{"question": "review"}}}},
		{Role: provider.MessageRoleTool, Name: "read", ToolCallID: "sibling", Content: "ok"},
	}
	first := buildMessages(prior, "review", nil)
	nextSnapshot := append(append([]provider.Message(nil), prior...), provider.Message{Role: provider.MessageRoleTool, Name: ToolName, ToolCallID: "advisor", Content: "note"})
	nextSnapshot = append(nextSnapshot, provider.Message{Role: provider.MessageRoleAssistant, ToolCalls: []provider.ToolCall{{ID: "next", Name: ToolName, Arguments: map[string]any{"question": "next"}}}})
	next := buildMessages(nextSnapshot, "next", nil)
	if !reflect.DeepEqual(first[:len(first)-1], next[:len(first)-1]) {
		t.Fatal("sequential advisor call changed the existing prefix")
	}
	if first[len(first)-1].Content != advisorClosingPrompt || next[len(next)-1].Content != advisorClosingPrompt {
		t.Fatal("matching question should leave only the fixed closing prompt")
	}
	if !strings.Contains(first[2].Content, "[tool_call: read") || !strings.Contains(first[2].Content, "[tool_call: advisor") || !strings.Contains(first[3].Content, "[tool_result: read]") {
		t.Fatalf("serial snapshot prefix does not contain read and advisor exchange: %#v", first)
	}
	if strings.Contains(first[len(first)-1].Content, "[tool_call: advisor") {
		t.Fatal("advisor call was moved into the final suffix")
	}
	if !strings.Contains(next[4].Content, "Your earlier note (update if circumstances have changed):") {
		t.Fatalf("next snapshot lacks the earlier advisor note: %#v", next)
	}
}
