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
}

func TestBuildMessagesSequentialSiblingPrefix(t *testing.T) {
	prior := []provider.Message{
		{Role: provider.MessageRoleUser, Content: "start"},
		{Role: provider.MessageRoleAssistant, ToolCalls: []provider.ToolCall{{ID: "sibling", Name: "bash", Arguments: map[string]any{"command": "test"}}}},
		{Role: provider.MessageRoleTool, Name: "bash", ToolCallID: "sibling", Content: "ok"},
		{Role: provider.MessageRoleAssistant, ToolCalls: []provider.ToolCall{{ID: "advisor", Name: ToolName, Arguments: map[string]any{"question": "review"}}}},
	}
	first := buildMessages(prior, "review", nil)
	nextSnapshot := append(append([]provider.Message(nil), prior...), provider.Message{Role: provider.MessageRoleTool, Name: ToolName, ToolCallID: "advisor", Content: "note"})
	nextSnapshot = append(nextSnapshot, provider.Message{Role: provider.MessageRoleAssistant, ToolCalls: []provider.ToolCall{{ID: "next", Name: ToolName, Arguments: map[string]any{"question": "next"}}}})
	next := buildMessages(nextSnapshot, "next", nil)
	if !reflect.DeepEqual(first[:len(first)-1], next[:len(first)-1]) {
		t.Fatal("sequential advisor call changed the existing prefix")
	}
}
