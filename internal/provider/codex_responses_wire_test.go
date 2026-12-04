package provider

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// wantCodexCommentaryNote pins the fixed note wording independently of the
// production constant.
const wantCodexCommentaryNote = "Commentary output is visible to the recipient. When a turn only yields a status update, including after tool calls or sub-agent dispatch, do not repeat the commentary in the final answer: state the update once, either as commentary or as the final answer, not both. That final answer may be empty if commentary already conveyed everything needed. Substantive final reports are still required when the task calls for one."

func TestResponsesRequestMarshalJSONIncludesPromptCacheFields(t *testing.T) {
	req := responsesRequest{
		Model:          "gpt-5.5",
		Input:          []responsesItem{{Type: "message", Role: "user"}},
		PromptCacheKey: "session-123",
	}

	data, err := json.Marshal(req)
	if err != nil {
		t.Fatalf("json.Marshal() error = %v", err)
	}

	var payload map[string]any
	if err := json.Unmarshal(data, &payload); err != nil {
		t.Fatalf("json.Unmarshal() error = %v", err)
	}
	if got, want := payload["prompt_cache_key"], "session-123"; got != want {
		t.Fatalf("prompt_cache_key = %v, want %v", got, want)
	}
	if _, present := payload["prompt_cache_retention"]; present {
		t.Fatalf("prompt_cache_retention must not be sent to Codex backend (unsupported, causes 400)")
	}
}

func TestResponsesRequestMarshalJSONOmitsReasoningWhenNil(t *testing.T) {
	req := responsesRequest{
		Model: "gpt-5.5",
		Input: []responsesItem{{Type: "message", Role: "user"}},
	}

	data, err := json.Marshal(req)
	if err != nil {
		t.Fatalf("json.Marshal() error = %v", err)
	}

	var payload map[string]any
	if err := json.Unmarshal(data, &payload); err != nil {
		t.Fatalf("json.Unmarshal() error = %v", err)
	}
	if _, ok := payload["reasoning"]; ok {
		t.Fatal("reasoning present in JSON, want absent when Reasoning is nil")
	}
}

func TestResponsesRequestMarshalJSONIncludesReasoningEffort(t *testing.T) {
	req := responsesRequest{
		Model:     "gpt-5.5",
		Input:     []responsesItem{{Type: "message", Role: "user"}},
		Reasoning: &ReasoningRequest{Effort: "low"},
	}

	data, err := json.Marshal(req)
	if err != nil {
		t.Fatalf("json.Marshal() error = %v", err)
	}

	var payload map[string]any
	if err := json.Unmarshal(data, &payload); err != nil {
		t.Fatalf("json.Unmarshal() error = %v", err)
	}
	reasoning, ok := payload["reasoning"].(map[string]any)
	if !ok {
		t.Fatalf("reasoning = %#v, want map[string]any", payload["reasoning"])
	}
	if got, want := reasoning["effort"], "low"; got != want {
		t.Fatalf("reasoning.effort = %v, want %v", got, want)
	}
	if got, want := reasoning["summary"], "auto"; got != want {
		t.Fatalf("reasoning.summary = %v, want %v", got, want)
	}
}

func TestResponsesRequestMarshalJSONReasoningOverridesParamsAndExtraParams(t *testing.T) {
	req := responsesRequest{
		Model:     "gpt-5.5",
		Input:     []responsesItem{{Type: "message", Role: "user"}},
		Reasoning: &ReasoningRequest{Effort: "high"},
		Params: map[string]any{
			"reasoning": map[string]any{"effort": "low"},
		},
		ExtraParams: map[string]any{
			"reasoning": map[string]any{"effort": "medium"},
		},
	}

	data, err := json.Marshal(req)
	if err != nil {
		t.Fatalf("json.Marshal() error = %v", err)
	}

	var payload map[string]any
	if err := json.Unmarshal(data, &payload); err != nil {
		t.Fatalf("json.Unmarshal() error = %v", err)
	}
	reasoning, ok := payload["reasoning"].(map[string]any)
	if !ok {
		t.Fatalf("reasoning = %#v, want map[string]any", payload["reasoning"])
	}
	if got, want := reasoning["effort"], "high"; got != want {
		t.Fatalf("reasoning.effort = %v, want %v (first-class field must win)", got, want)
	}
	if got, want := reasoning["summary"], "auto"; got != want {
		t.Fatalf("reasoning.summary = %v, want %v", got, want)
	}
}

func TestResponsesRequestWire_ThreadsReasoning(t *testing.T) {
	tests := []struct {
		name      string
		reasoning *ReasoningRequest
	}{
		{name: "nil reasoning", reasoning: nil},
		{name: "explicit effort", reasoning: &ReasoningRequest{Effort: "medium"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			req := ChatRequest{
				Model:     "test-model",
				Messages:  []Message{{Role: MessageRoleUser, Content: "hi"}},
				Reasoning: tt.reasoning,
			}
			wire, err := responsesRequestWire(req, "test-model", false)
			if err != nil {
				t.Fatalf("responsesRequestWire() error = %v", err)
			}
			if wire.Reasoning != tt.reasoning {
				t.Fatalf("wire.Reasoning = %v, want %v", wire.Reasoning, tt.reasoning)
			}
		})
	}
}

func TestResponsesRequestMarshalJSONOmitsMaxOutputTokens(t *testing.T) {
	tests := []struct {
		name      string
		maxTokens *int
	}{
		{
			name:      "omits max_output_tokens when set",
			maxTokens: intPtr(256),
		},
		{
			name:      "omits max_output_tokens when nil",
			maxTokens: nil,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			req := ChatRequest{
				Model:     "test-model",
				Messages:  []Message{{Role: MessageRoleUser, Content: "hi"}},
				MaxTokens: tt.maxTokens,
			}
			wire, err := responsesRequestWire(req, "test-model", true)
			if err != nil {
				t.Fatalf("responsesRequestWire() error = %v", err)
			}

			data, err := json.Marshal(wire)
			if err != nil {
				t.Fatalf("json.Marshal() error = %v", err)
			}

			var payload map[string]any
			if err := json.Unmarshal(data, &payload); err != nil {
				t.Fatalf("json.Unmarshal() error = %v", err)
			}

			if _, present := payload["max_output_tokens"]; present {
				t.Fatal("max_output_tokens present in JSON, want absent (Codex Responses API does not support it)")
			}
		})
	}
}

func TestNormalizeResponsesResponseReasoning(t *testing.T) {
	payload := responsesResponse{
		Output: []responsesItem{
			{
				Type: "reasoning",
				ID:   "rs_123",
				Summary: []responsesContentPart{
					{Type: "summary_text", Text: "thinking about it"},
				},
			},
			{
				Type:    "message",
				Content: []responsesContentPart{{Type: "output_text", Text: "final answer"}},
			},
		},
	}

	resp, err := normalizeResponsesResponse(payload)
	if err != nil {
		t.Fatalf("normalizeResponsesResponse() error = %v", err)
	}
	if got, want := resp.Message.ReasoningContent, "thinking about it"; got != want {
		t.Fatalf("ReasoningContent = %q, want %q", got, want)
	}
	if resp.Message.ProviderMetadata == nil || resp.Message.ProviderMetadata.Codex == nil {
		t.Fatal("ProviderMetadata.Codex = nil, want set")
	}
	if got, want := resp.Message.ProviderMetadata.Codex.ReasoningID, "rs_123"; got != want {
		t.Fatalf("ReasoningID = %q, want %q", got, want)
	}
	if got, want := resp.Message.Content, "final answer"; got != want {
		t.Fatalf("Content = %q, want %q", got, want)
	}
}

func TestNormalizeResponsesResponseNoReasoning(t *testing.T) {
	payload := responsesResponse{
		Output: []responsesItem{
			{
				Type:    "message",
				Content: []responsesContentPart{{Type: "output_text", Text: "final answer"}},
			},
			{
				Type:   "function_call",
				CallID: "call_1",
				Name:   "tool",
				Args:   "{}",
			},
		},
	}

	resp, err := normalizeResponsesResponse(payload)
	if err != nil {
		t.Fatalf("normalizeResponsesResponse() error = %v", err)
	}
	if resp.Message.ReasoningContent != "" {
		t.Fatalf("ReasoningContent = %q, want empty", resp.Message.ReasoningContent)
	}
	if resp.Message.ProviderMetadata == nil || resp.Message.ProviderMetadata.Codex == nil || len(resp.Message.ProviderMetadata.Codex.Blocks) != 2 {
		t.Fatalf("ProviderMetadata = %v, want ordered Codex blocks", resp.Message.ProviderMetadata)
	}
}

func TestMessageToResponsesItemsWithReasoning(t *testing.T) {
	msg := Message{
		Role:             MessageRoleAssistant,
		Content:          "final answer",
		ReasoningContent: "thinking about it",
		ProviderMetadata: &MessageProviderMetadata{
			Codex: &CodexMessageMetadata{ReasoningID: "rs_123"},
		},
	}

	items, err := messageToResponsesItems(msg)
	if err != nil {
		t.Fatalf("messageToResponsesItems() error = %v", err)
	}
	if len(items) < 2 {
		t.Fatalf("len(items) = %d, want >= 2", len(items))
	}
	reasoningItem := items[0]
	if got, want := reasoningItem.Type, "reasoning"; got != want {
		t.Fatalf("items[0].Type = %q, want %q", got, want)
	}
	if got, want := reasoningItem.ID, "rs_123"; got != want {
		t.Fatalf("items[0].ID = %q, want %q", got, want)
	}
	if len(reasoningItem.Summary) != 1 || reasoningItem.Summary[0].Type != "summary_text" || reasoningItem.Summary[0].Text != "thinking about it" {
		t.Fatalf("items[0].Summary = %+v, want single summary_text part", reasoningItem.Summary)
	}
	if got, want := items[1].Type, "message"; got != want {
		t.Fatalf("items[1].Type = %q, want %q", got, want)
	}
}

func TestMessageToResponsesItemsWithReasoningAndToolCalls(t *testing.T) {
	msg := Message{
		Role:             MessageRoleAssistant,
		ReasoningContent: "thinking about it",
		ProviderMetadata: &MessageProviderMetadata{
			Codex: &CodexMessageMetadata{ReasoningID: "rs_123"},
		},
		ToolCalls: []ToolCall{
			{ID: "call_1", Name: "tool", RawArguments: "{}"},
		},
	}

	items, err := messageToResponsesItems(msg)
	if err != nil {
		t.Fatalf("messageToResponsesItems() error = %v", err)
	}
	if len(items) != 2 {
		t.Fatalf("len(items) = %d, want 2", len(items))
	}
	if got, want := items[0].Type, "reasoning"; got != want {
		t.Fatalf("items[0].Type = %q, want %q", got, want)
	}
	if got, want := items[1].Type, "function_call"; got != want {
		t.Fatalf("items[1].Type = %q, want %q", got, want)
	}
}

func TestMessageToResponsesItemsWithoutReasoning(t *testing.T) {
	msg := Message{
		Role:    MessageRoleAssistant,
		Content: "final answer",
	}

	items, err := messageToResponsesItems(msg)
	if err != nil {
		t.Fatalf("messageToResponsesItems() error = %v", err)
	}
	for _, item := range items {
		if item.Type == "reasoning" {
			t.Fatalf("unexpected reasoning item: %+v", item)
		}
	}
}

func TestReasoningWirePayload(t *testing.T) {
	reasoning := &ReasoningRequest{Effort: "medium"}
	payload := reasoningWirePayload(reasoning)

	if got, want := payload["effort"], "medium"; got != want {
		t.Fatalf("payload[\"effort\"] = %v, want %v", got, want)
	}
	if got, want := payload["summary"], "auto"; got != want {
		t.Fatalf("payload[\"summary\"] = %v, want %v", got, want)
	}
}

func TestResponsesRequestWire_UserMessageFollowsSystemMessage(t *testing.T) {
	req := ChatRequest{
		Model: "gpt-4",
		Messages: []Message{
			{
				Role:    MessageRoleSystem,
				Content: "You are a helpful assistant",
			},
			{
				Role:    MessageRoleUser,
				Content: "Session date: 2026-09-13",
			},
			{
				Role:    MessageRoleUser,
				Content: "Hello",
			},
		},
	}

	wire, err := responsesRequestWire(req, "gpt-4", false)
	if err != nil {
		t.Fatalf("responsesRequestWire() error = %v", err)
	}

	if got, want := wire.Instructions, "You are a helpful assistant\n\n"+wantCodexCommentaryNote; got != want {
		t.Fatalf("instructions = %q, want %q", got, want)
	}

	if len(wire.Input) != 2 {
		t.Fatalf("input items = %d, want 2", len(wire.Input))
	}

	firstItem := wire.Input[0]
	if got, want := firstItem.Role, "user"; got != want {
		t.Fatalf("input[0].role = %q, want %q", got, want)
	}
	if len(firstItem.Content) == 0 {
		t.Fatal("input[0] has no content")
	}
	if got, want := firstItem.Content[0].Text, "Session date: 2026-09-13"; got != want {
		t.Fatalf("input[0].content text = %q, want %q", got, want)
	}

	secondItem := wire.Input[1]
	if got, want := secondItem.Role, "user"; got != want {
		t.Fatalf("input[1].role = %q, want %q", got, want)
	}
	if len(secondItem.Content) == 0 {
		t.Fatal("input[1] has no content")
	}
	if got, want := secondItem.Content[0].Text, "Hello"; got != want {
		t.Fatalf("input[1].content text = %q, want %q", got, want)
	}
}

func TestResponsesRequestWire_AppendsCodexCommentaryNote(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name     string
		messages []Message
		want     string
	}{
		{
			name: "after every system message",
			messages: []Message{
				{Role: MessageRoleSystem, Content: "first system"},
				{Role: MessageRoleUser, Content: "hi"},
				{Role: MessageRoleSystem, Content: "second system"},
			},
			want: "first system\n\nsecond system\n\n" + wantCodexCommentaryNote,
		},
		{
			name:     "without system messages",
			messages: []Message{{Role: MessageRoleUser, Content: "hi"}},
			want:     wantCodexCommentaryNote,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			wire, err := responsesRequestWire(ChatRequest{Model: "m", Messages: tt.messages}, "m", false)
			if err != nil {
				t.Fatalf("responsesRequestWire() error = %v", err)
			}
			if got := wire.Instructions; got != tt.want {
				t.Fatalf("instructions = %q, want %q", got, tt.want)
			}
			if got := strings.Count(wire.Instructions, wantCodexCommentaryNote); got != 1 {
				t.Fatalf("commentary note count = %d, want 1", got)
			}
		})
	}
}

func TestResponsesRequestWire_CodexCommentaryNoteStable(t *testing.T) {
	t.Parallel()
	request := ChatRequest{
		Model: "gpt-5.5",
		Messages: []Message{
			{Role: MessageRoleSystem, Content: "system prompt"},
			{Role: MessageRoleUser, Content: "hi"},
		},
	}
	first, err := responsesRequestWire(request, "gpt-5.5", false)
	if err != nil {
		t.Fatalf("first responsesRequestWire() error = %v", err)
	}
	second, err := responsesRequestWire(request, "gpt-5.5", false)
	if err != nil {
		t.Fatalf("second responsesRequestWire() error = %v", err)
	}
	if first.Instructions != second.Instructions {
		t.Fatalf("instructions changed across equivalent requests:\nfirst  = %q\nsecond = %q", first.Instructions, second.Instructions)
	}
	firstJSON, err := json.Marshal(first)
	if err != nil {
		t.Fatalf("json.Marshal(first) error = %v", err)
	}
	secondJSON, err := json.Marshal(second)
	if err != nil {
		t.Fatalf("json.Marshal(second) error = %v", err)
	}
	if string(firstJSON) != string(secondJSON) {
		t.Fatalf("serialized body changed across equivalent requests:\nfirst  = %s\nsecond = %s", firstJSON, secondJSON)
	}
	if got, want := strings.Count(first.Instructions, wantCodexCommentaryNote), 1; got != want {
		t.Fatalf("commentary note count = %d, want %d", got, want)
	}
}

func TestSystemPromptsDocMirrorsCodexCommentaryNote(t *testing.T) {
	t.Parallel()
	path := filepath.Join("..", "..", "docs", "internals", "system-prompts.md")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("os.ReadFile(%q) error = %v", path, err)
	}
	block := "```text\n" + wantCodexCommentaryNote + "\n```"
	if got := strings.Count(string(data), block); got != 1 {
		t.Fatalf("system prompts doc contains the note block %d times, want 1", got)
	}
}

func TestResponsesRequestWire_ToolResultImageOrdering(t *testing.T) {
	toolResult := func(id, content string, images ...string) Message {
		msg := Message{Role: MessageRoleTool, ToolCallID: id, Content: content}
		for _, data := range images {
			msg.Images = append(msg.Images, ImageBlock{MediaType: "image/png", Data: data})
		}
		return msg
	}
	assistantWithCalls := Message{
		Role: MessageRoleAssistant,
		ToolCalls: []ToolCall{
			{ID: "a", Name: "read", RawArguments: "{}"},
			{ID: "b", Name: "read", RawArguments: "{}"},
			{ID: "c", Name: "read", RawArguments: "{}"},
		},
	}

	tests := []struct {
		name       string
		messages   []Message
		wantKinds  []string
		wantImages []string
		// wantTextAfterImage, when non-empty, asserts the flushed image item
		// precedes the following user text message.
		wantTextAfterImage string
	}{
		{
			name:       "single tool result with image unchanged",
			messages:   []Message{toolResult("a", "ok", "imgA")},
			wantKinds:  []string{"output", "message:user"},
			wantImages: []string{"imgA"},
		},
		{
			name:       "middle tool image flushed after the run",
			messages:   []Message{assistantWithCalls, toolResult("a", "a"), toolResult("b", "b", "imgB"), toolResult("c", "c")},
			wantKinds:  []string{"call", "call", "call", "output", "output", "output", "message:user"},
			wantImages: []string{"imgB"},
		},
		{
			name:       "images from several tool results merge in order",
			messages:   []Message{assistantWithCalls, toolResult("a", "a", "imgA"), toolResult("b", "b"), toolResult("c", "c", "imgC")},
			wantKinds:  []string{"call", "call", "call", "output", "output", "output", "message:user"},
			wantImages: []string{"imgA", "imgC"},
		},
		{
			name:               "images flush before a following user message",
			messages:           []Message{toolResult("a", "a", "imgA"), {Role: MessageRoleUser, Content: "next"}},
			wantKinds:          []string{"output", "message:user", "message:user"},
			wantImages:         []string{"imgA"},
			wantTextAfterImage: "next",
		},
		{
			name:       "images flush at end of request",
			messages:   []Message{{Role: MessageRoleAssistant, Content: "hi"}, toolResult("a", "a", "imgA")},
			wantKinds:  []string{"message:assistant", "output", "message:user"},
			wantImages: []string{"imgA"},
		},
		{
			name: "hoisted system message does not break the tool run",
			messages: []Message{
				assistantWithCalls,
				toolResult("a", "a", "imgA"),
				{Role: MessageRoleSystem, Content: "system note"},
				toolResult("b", "b"),
			},
			wantKinds:  []string{"call", "call", "call", "output", "output", "message:user"},
			wantImages: []string{"imgA"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			wire, err := responsesRequestWire(ChatRequest{Model: "m", Messages: tt.messages}, "m", false)
			if err != nil {
				t.Fatalf("responsesRequestWire() error = %v", err)
			}
			var kinds []string
			var images []string
			for _, item := range wire.Input {
				switch item.Type {
				case "function_call":
					kinds = append(kinds, "call")
				case "function_call_output":
					kinds = append(kinds, "output")
				case "message":
					kinds = append(kinds, "message:"+item.Role)
				default:
					kinds = append(kinds, item.Type)
				}
				for _, part := range item.Content {
					if part.Type != "input_image" {
						continue
					}
					images = append(images, strings.TrimPrefix(part.ImageURL, "data:image/png;base64,"))
				}
			}
			if !slices.Equal(kinds, tt.wantKinds) {
				t.Fatalf("kinds = %v, want %v", kinds, tt.wantKinds)
			}
			if !slices.Equal(images, tt.wantImages) {
				t.Fatalf("images = %v, want %v", images, tt.wantImages)
			}
			if tt.wantTextAfterImage != "" {
				imageIdx, textIdx := -1, -1
				for i, item := range wire.Input {
					for _, part := range item.Content {
						if part.Type == "input_image" {
							imageIdx = i
						}
						if part.Type == "input_text" && part.Text == tt.wantTextAfterImage {
							textIdx = i
						}
					}
				}
				if imageIdx < 0 || textIdx < 0 {
					t.Fatalf("image index = %d, text index = %d, want both present", imageIdx, textIdx)
				}
				if imageIdx > textIdx {
					t.Fatalf("flushed image item at %d must precede following user text at %d", imageIdx, textIdx)
				}
			}
		})
	}
}

// TestResponsesRequestWire_ToolResultImageExactJSON pins the exact serialized
// JSON of a single tool result carrying one image for the Codex Responses wire:
// the function_call_output item, the synthetic user message that carries the
// image, and every field and its order.
func TestResponsesRequestWire_ToolResultImageExactJSON(t *testing.T) {
	msg := Message{Role: MessageRoleTool, ToolCallID: "call_1", Name: "read", Content: `{"ok":true}`, Images: []ImageBlock{{MediaType: "image/png", Data: "QUJD"}}}
	wire, err := responsesRequestWire(ChatRequest{Model: "m", Messages: []Message{msg}}, "m", false)
	if err != nil {
		t.Fatalf("responsesRequestWire() error = %v", err)
	}
	data, err := json.Marshal(wire)
	if err != nil {
		t.Fatalf("json.Marshal() error = %v", err)
	}
	want := `{"input":[{"type":"function_call_output","call_id":"call_1","output":"{\"ok\":true}"},{"type":"message","role":"user","content":[{"type":"input_image","image_url":"data:image/png;base64,QUJD"}]}],"instructions":"` + wantCodexCommentaryNote + `","model":"m"}`
	if got := string(data); got != want {
		t.Fatalf("serialized JSON mismatch:\n got: %s\nwant: %s", got, want)
	}
}

func TestResponsesRequestWire_UserSummaryStaysUser(t *testing.T) {
	t.Parallel()
	systemMessage := Message{Role: MessageRoleSystem, Content: "system prompt"}
	baseline, err := responsesRequestWire(ChatRequest{
		Model: "gpt-4",
		Messages: []Message{
			systemMessage,
			{Role: MessageRoleUser, Content: "next question"},
		},
	}, "gpt-4", false)
	if err != nil {
		t.Fatalf("baseline responsesRequestWire() error = %v", err)
	}
	wire, err := responsesRequestWire(ChatRequest{
		Model: "gpt-4",
		Messages: []Message{
			systemMessage,
			{Role: MessageRoleUser, Content: summaryWireText},
			{Role: MessageRoleUser, Content: "next question"},
		},
	}, "gpt-4", false)
	if err != nil {
		t.Fatalf("responsesRequestWire() error = %v", err)
	}
	if got, want := wire.Instructions, "system prompt\n\n"+wantCodexCommentaryNote; got != want {
		t.Fatalf("instructions = %q, want %q", got, want)
	}
	if wire.Instructions != baseline.Instructions {
		t.Fatalf("instructions changed with a summary: %q vs baseline %q", wire.Instructions, baseline.Instructions)
	}
	if len(wire.Input) != 2 {
		t.Fatalf("input items = %d, want 2", len(wire.Input))
	}
	if got, want := wire.Input[0].Role, "user"; got != want {
		t.Fatalf("summary role = %q, want %q", got, want)
	}
	if len(wire.Input[0].Content) == 0 || wire.Input[0].Content[0].Text != summaryWireText {
		t.Fatalf("summary content = %+v, want exact text", wire.Input[0].Content)
	}
}

// TestResponsesRequestWire_RecallMarkerToolOutput checks that a tool result
// replaced by a compaction recall marker reaches the wire verbatim and paired
// with its original function_call id.
func TestResponsesRequestWire_RecallMarkerToolOutput(t *testing.T) {
	marker := "[Tool output omitted from active context: recall tool-call-012345, read /tmp/session/recall/tool-call-012345.txt; for long lines use bash head -c/tail -c]"
	wire, err := responsesRequestWire(ChatRequest{
		Model: "gpt-5.5",
		Messages: []Message{
			{
				Role: MessageRoleAssistant,
				ToolCalls: []ToolCall{
					{ID: "tool-call-012345", Name: "read", RawArguments: `{"path":"/tmp/session/recall/tool-call-012345.txt"}`},
				},
			},
			{Role: MessageRoleTool, ToolCallID: "tool-call-012345", Content: marker},
		},
	}, "gpt-5.5", false)
	if err != nil {
		t.Fatalf("responsesRequestWire() error = %v", err)
	}
	if got, want := len(wire.Input), 2; got != want {
		t.Fatalf("input items = %d, want %d", got, want)
	}
	call, output := wire.Input[0], wire.Input[1]
	if got, want := call.Type, "function_call"; got != want {
		t.Fatalf("input[0].type = %q, want %q", got, want)
	}
	if got, want := output.Type, "function_call_output"; got != want {
		t.Fatalf("input[1].type = %q, want %q", got, want)
	}
	if got, want := output.CallID, call.CallID; got != want {
		t.Fatalf("function_call_output call_id = %q, want function_call call_id %q", got, want)
	}
	if got, want := output.Output, marker; got != want {
		t.Fatalf("function_call_output output = %q, want %q", got, want)
	}

	data, err := json.Marshal(wire)
	if err != nil {
		t.Fatalf("json.Marshal() error = %v", err)
	}
	if !strings.Contains(string(data), marker) {
		t.Fatalf("serialized JSON does not contain the recall marker: %s", data)
	}
}
