package advisor

import (
	"strings"
	"testing"

	"github.com/luispabon/steiner/internal/provider"
)

func TestBuildMessagesTailAndQuestionCases(t *testing.T) {
	cases := []struct {
		name     string
		snapshot []provider.Message
		question string
		wantQ    bool
	}{
		{name: "completed exchange", snapshot: []provider.Message{{Role: provider.MessageRoleAssistant, ToolCalls: []provider.ToolCall{{ID: "a", Name: ToolName, Arguments: map[string]any{"question": "known"}}}}, {Role: provider.MessageRoleTool, Name: ToolName, ToolCallID: "a", Content: "note"}}, question: "known", wantQ: true},
		{name: "plain assistant tail", snapshot: []provider.Message{{Role: provider.MessageRoleAssistant, Content: "plain"}}, question: "fallback", wantQ: true},
		{name: "exact question", snapshot: []provider.Message{{Role: provider.MessageRoleAssistant, ToolCalls: []provider.ToolCall{{ID: "a", Name: ToolName, Arguments: map[string]any{"question": "known"}}}}}, question: "known"},
		{name: "padded exact question", snapshot: []provider.Message{{Role: provider.MessageRoleAssistant, ToolCalls: []provider.ToolCall{{ID: "a", Name: ToolName, Arguments: map[string]any{"question": "  known  "}}}}}, question: "  known  "},
		{name: "padded exact question", snapshot: []provider.Message{{Role: provider.MessageRoleAssistant, ToolCalls: []provider.ToolCall{{ID: "a", Name: ToolName, Arguments: map[string]any{"question": "  known  "}}}}}, question: "  known  "},
		{name: "non-string historical question", snapshot: []provider.Message{{Role: provider.MessageRoleAssistant, ToolCalls: []provider.ToolCall{{ID: "a", Name: ToolName, Arguments: map[string]any{"question": 42}}}}}, question: "42", wantQ: true},
		{name: "mismatched question", snapshot: []provider.Message{{Role: provider.MessageRoleAssistant, ToolCalls: []provider.ToolCall{{ID: "a", Name: ToolName, Arguments: map[string]any{"question": "known"}}}}}, question: "different", wantQ: true},
		{name: "multiple advisor calls", snapshot: []provider.Message{{Role: provider.MessageRoleAssistant, ToolCalls: []provider.ToolCall{{ID: "a", Name: ToolName, Arguments: map[string]any{"question": "known"}}, {ID: "b", Name: ToolName, Arguments: map[string]any{"question": "other"}}}}}, question: "fallback", wantQ: true},
		{name: "multiple advisor calls matching one", snapshot: []provider.Message{{Role: provider.MessageRoleAssistant, ToolCalls: []provider.ToolCall{{ID: "a", Name: ToolName, Arguments: map[string]any{"question": "known"}}, {ID: "b", Name: ToolName, Arguments: map[string]any{"question": "other"}}}}}, question: "known", wantQ: true},
	}
	for _, tt := range cases {
		t.Run(tt.name, func(t *testing.T) {
			messages := buildMessages(tt.snapshot, tt.question, nil)
			last := messages[len(messages)-1].Content
			if got := strings.Contains(last, tt.question); got != tt.wantQ {
				t.Fatalf("final question presence = %t, want %t: %q", got, tt.wantQ, last)
			}
			if !strings.HasSuffix(last, advisorClosingPrompt) {
				t.Fatalf("final content = %q, want closing suffix", last)
			}
		})
	}
}

func TestBuildMessagesAdvisorQuestionByteBoundaryAndLeadingWhitespace(t *testing.T) {
	for _, size := range []int{maxAdvisorQuestionBytes, maxAdvisorQuestionBytes + 1} {
		question := strings.Repeat("q", size)
		call := provider.Message{Role: provider.MessageRoleAssistant, ToolCalls: []provider.ToolCall{{ID: "a", Name: ToolName, Arguments: map[string]any{"question": question}}}}
		messages := buildMessages([]provider.Message{call}, question, nil)
		want := question
		if size > maxAdvisorQuestionBytes {
			want = elide(question, maxAdvisorQuestionBytes)
		}
		if !strings.Contains(messages[1].Content, want) || messages[len(messages)-1].Content != advisorClosingPrompt {
			t.Fatalf("question size %d not rendered at expected boundary", size)
		}
	}
	question := strings.Repeat(" ", maxAdvisorQuestionBytes+100) + "visible question"
	call := provider.Message{Role: provider.MessageRoleAssistant, ToolCalls: []provider.ToolCall{{ID: "a", Name: ToolName, Arguments: map[string]any{"question": question}}}}
	messages := buildMessages([]provider.Message{call}, question, nil)
	if !strings.Contains(messages[1].Content, "visible question") || strings.Contains(messages[len(messages)-1].Content, "visible question") {
		t.Fatalf("trimmed question placement is wrong: %#v", messages)
	}
}
