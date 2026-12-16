package provider

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
)

// anthropicBlockRef locates one content block of the wire request.
type anthropicBlockRef struct {
	msg   int
	block int
}

type anthropicRequest struct {
	Model       string                  `json:"model"`
	System      []anthropicContentBlock `json:"system,omitempty"`
	Messages    []anthropicMessage      `json:"messages"`
	MaxTokens   *int                    `json:"max_tokens,omitempty"`
	Stream      bool                    `json:"stream,omitempty"`
	Tools       []anthropicTool         `json:"tools,omitempty"`
	Params      map[string]any          `json:"-"`
	ExtraParams map[string]any          `json:"-"`

	// segmentBoundary locates the content block of the last input message
	// carrying Message.CacheBoundary, nil when there is none. A coalesced
	// tool-result batch packs several input messages into one wire message, so
	// the block index is recorded exactly rather than re-derived from the last
	// block. Not marshalled: MarshalJSON builds the payload explicitly.
	segmentBoundary *anthropicBlockRef
}

func (r anthropicRequest) MarshalJSON() ([]byte, error) {
	base := map[string]any{
		"model":    r.Model,
		"messages": r.Messages,
	}
	if len(r.System) > 0 {
		base["system"] = r.System
	}
	if r.MaxTokens != nil {
		base["max_tokens"] = *r.MaxTokens
	}
	if r.Stream {
		base["stream"] = true
	}
	if len(r.Tools) > 0 {
		base["tools"] = r.Tools
	}
	m := mergeRequestParams(base, r.Params, r.ExtraParams)
	return json.Marshal(m)
}

type anthropicMessage struct {
	Role    string                  `json:"role"`
	Content []anthropicContentBlock `json:"content"`
}

type anthropicCacheControl struct {
	Type string `json:"type"`
	TTL  string `json:"ttl,omitempty"`
}

type anthropicTool struct {
	Name         string                 `json:"name"`
	Description  string                 `json:"description,omitempty"`
	InputSchema  map[string]any         `json:"input_schema,omitempty"`
	CacheControl *anthropicCacheControl `json:"cache_control,omitempty"`
}

type anthropicImageSource struct {
	Type      string `json:"type"` // always "base64"
	MediaType string `json:"media_type"`
	Data      string `json:"data"`
}

type anthropicContentBlock struct {
	Type      string         `json:"type"`
	Text      string         `json:"text,omitempty"`
	Thinking  string         `json:"thinking,omitempty"`
	Signature string         `json:"signature,omitempty"`
	ID        string         `json:"id,omitempty"`
	Name      string         `json:"name,omitempty"`
	Input     map[string]any `json:"input,omitempty"`
	ToolUseID string         `json:"tool_use_id,omitempty"`
	Content   string         `json:"content,omitempty"`
	// ContentBlocks carries a nested content array (a tool_result's text and
	// image blocks). When non-empty MarshalJSON writes it as "content", taking
	// precedence over the string Content field.
	ContentBlocks []anthropicContentBlock
	Source        *anthropicImageSource  `json:"source,omitempty"`
	CacheControl  *anthropicCacheControl `json:"cache_control,omitempty"`

	// volatile marks blocks whose bytes change on the next request because
	// the agent strips image data after one use. Never serialised.
	volatile bool
}

func (b anthropicContentBlock) MarshalJSON() ([]byte, error) {
	m := map[string]any{
		"type": b.Type,
	}
	if b.Text != "" {
		m["text"] = b.Text
	}
	if b.Thinking != "" {
		m["thinking"] = b.Thinking
	}
	if b.Signature != "" {
		m["signature"] = b.Signature
	}
	if b.ID != "" {
		m["id"] = b.ID
	}
	if b.Name != "" {
		m["name"] = b.Name
	}
	if b.Input != nil {
		m["input"] = b.Input
	}
	if b.ToolUseID != "" {
		m["tool_use_id"] = b.ToolUseID
	}
	if len(b.ContentBlocks) > 0 {
		m["content"] = b.ContentBlocks
	} else if b.Content != "" {
		m["content"] = b.Content
	}
	if b.Source != nil {
		m["source"] = b.Source
	}
	if b.CacheControl != nil {
		m["cache_control"] = b.CacheControl
	}
	return json.Marshal(m)
}

type anthropicResponse struct {
	Role       string                  `json:"role,omitempty"`
	Content    []anthropicContentBlock `json:"content,omitempty"`
	StopReason string                  `json:"stop_reason,omitempty"`
	Usage      *anthropicUsage         `json:"usage,omitempty"`
}

type anthropicUsage struct {
	InputTokens  int `json:"input_tokens,omitempty"`
	OutputTokens int `json:"output_tokens,omitempty"`
	// Cache fields are pointers so a present zero is distinguishable from an
	// absent field: message_delta omits what message_start already reported.
	CacheCreationInputTokens *int                          `json:"cache_creation_input_tokens,omitempty"`
	CacheReadInputTokens     *int                          `json:"cache_read_input_tokens,omitempty"`
	OutputTokensDetails      *anthropicOutputTokensDetails `json:"output_tokens_details,omitempty"`
}

// anthropicOutputTokensDetails carries the optional reasoning breakdown of an
// Anthropic usage object. Most responses omit it.
type anthropicOutputTokensDetails struct {
	ThinkingTokens *int `json:"thinking_tokens,omitempty"`
}

func (u *anthropicUsage) cacheCreationTokens() int {
	if u.CacheCreationInputTokens == nil {
		return 0
	}
	return *u.CacheCreationInputTokens
}

func (u *anthropicUsage) cacheReadTokens() int {
	if u.CacheReadInputTokens == nil {
		return 0
	}
	return *u.CacheReadInputTokens
}

func (u *anthropicUsage) thinkingTokens() int {
	if u.OutputTokensDetails == nil || u.OutputTokensDetails.ThinkingTokens == nil {
		return 0
	}
	return clampReasoningTokens(*u.OutputTokensDetails.ThinkingTokens)
}

func anthropicRequestWire(request ChatRequest, defaultModel string, stream bool) anthropicRequest {
	wire := anthropicRequest{
		Model:       defaultModel,
		Messages:    make([]anthropicMessage, 0, len(request.Messages)),
		Stream:      stream,
		Params:      request.Params,
		ExtraParams: request.ExtraParams,
	}
	if request.MaxTokens != nil {
		wire.MaxTokens = request.MaxTokens
	} else {
		defaultMax := DefaultMaxOutputTokens
		wire.MaxTokens = &defaultMax
	}
	if strings.TrimSpace(request.Model) != "" {
		wire.Model = request.Model
	}
	if len(request.Tools) > 0 {
		wire.Tools = make([]anthropicTool, 0, len(request.Tools))
		for _, tool := range request.Tools {
			wire.Tools = append(wire.Tools, anthropicTool{
				Name:        tool.Function.Name,
				Description: tool.Function.Description,
				InputSchema: tool.Function.Parameters,
			})
		}
	}
	// Anthropic requires every tool_result of one assistant turn in a single
	// user message, so a contiguous run of tool messages is coalesced.
	inToolBatch := false
	for _, msg := range request.Messages {
		wroteBlock := false
		switch msg.Role {
		case MessageRoleTool:
			block := toolMessageToAnthropicBlock(msg)
			if inToolBatch {
				last := &wire.Messages[len(wire.Messages)-1]
				last.Content = append(last.Content, block)
			} else {
				wire.Messages = append(wire.Messages, anthropicMessage{Role: "user", Content: []anthropicContentBlock{block}})
				inToolBatch = true
			}
			wroteBlock = true
		case MessageRoleSystem:
			if strings.TrimSpace(msg.Content) == "" {
				continue
			}
			wire.System = append(wire.System, anthropicContentBlock{
				Type: "text",
				Text: msg.Content,
			})
		default:
			wireMsg := toAnthropicMessage(msg)
			if wireMsg != nil {
				wire.Messages = append(wire.Messages, *wireMsg)
				inToolBatch = false
				wroteBlock = true
			}
		}
		if wroteBlock && msg.CacheBoundary {
			last := len(wire.Messages) - 1
			wire.segmentBoundary = &anthropicBlockRef{msg: last, block: len(wire.Messages[last].Content) - 1}
		}
	}

	if request.AdvisorCacheProfile {
		assignAdvisorCacheBreakpoints(&wire)
	} else {
		assignCacheBreakpoints(&wire)
	}
	return wire
}

func toAnthropicMessage(message Message) *anthropicMessage {
	switch message.Role {
	case MessageRoleUser:
		return userMessageToAnthropic(message)
	case MessageRoleAssistant:
		return assistantMessageToAnthropic(message)
	case MessageRoleTool:
		return toolMessageToAnthropic(message)
	default:
		return genericMessageToAnthropic(message)
	}
}

func userMessageToAnthropic(message Message) *anthropicMessage {
	content := make([]anthropicContentBlock, 0, 1+len(message.Images))
	if message.Content != "" {
		content = append(content, anthropicContentBlock{Type: "text", Text: message.Content})
	}
	content = appendImageBlocks(content, message.Images)
	if len(content) == 0 {
		// keep at least empty text block to avoid empty content array
		content = append(content, anthropicContentBlock{Type: "text", Text: ""})
	}
	if len(message.Images) > 0 {
		for i := range content {
			content[i].volatile = true
		}
	}
	return &anthropicMessage{Role: "user", Content: content}
}

func assistantMessageToAnthropic(message Message) *anthropicMessage {
	content := make([]anthropicContentBlock, 0, 1+len(message.ToolCalls))
	if thinking := assistantThinkingBlock(message); thinking != nil {
		content = append(content, *thinking)
	}
	if message.Content != "" {
		content = append(content, anthropicContentBlock{
			Type: "text",
			Text: message.Content,
		})
	}
	for _, toolCall := range message.ToolCalls {
		content = append(content, anthropicContentBlock{
			Type:  "tool_use",
			ID:    toolCall.ID,
			Name:  toolCall.Name,
			Input: anthropicToolInput(toolCall.Arguments),
		})
	}
	if len(content) == 0 {
		return nil
	}
	return &anthropicMessage{Role: "assistant", Content: content}
}

func assistantThinkingBlock(message Message) *anthropicContentBlock {
	if message.ReasoningContent == "" {
		return nil
	}
	// The Anthropic Messages API rejects replayed thinking blocks that
	// lack a signature. Only emit the block when we captured one;
	// otherwise drop the reasoning text rather than send an invalid
	// request.
	var signature string
	if metadata := message.ProviderMetadata; metadata != nil && metadata.Anthropic != nil {
		signature = metadata.Anthropic.ThinkingSignature
	}
	if strings.TrimSpace(signature) == "" {
		return nil
	}
	return &anthropicContentBlock{
		Type:      "thinking",
		Thinking:  message.ReasoningContent,
		Signature: signature,
	}
}

func toolMessageToAnthropic(message Message) *anthropicMessage {
	return &anthropicMessage{Role: "user", Content: []anthropicContentBlock{toolMessageToAnthropicBlock(message)}}
}

func toolMessageToAnthropicBlock(message Message) anthropicContentBlock {
	block := anthropicContentBlock{
		Type:      "tool_result",
		ToolUseID: message.ToolCallID,
	}
	if len(message.Images) > 0 {
		// Anthropic requires tool_result content to come first in the user
		// message. Images returned by a tool belong inside the block's nested
		// content array, not as sibling blocks.
		var blocks []anthropicContentBlock
		if message.Content != "" {
			blocks = append(blocks, anthropicContentBlock{Type: "text", Text: message.Content})
		}
		block.ContentBlocks = appendImageBlocks(blocks, message.Images)
		block.volatile = true
	} else {
		block.Content = message.Content
	}
	return block
}

func genericMessageToAnthropic(message Message) *anthropicMessage {
	if strings.TrimSpace(message.Content) == "" {
		return nil
	}
	return &anthropicMessage{
		Role: string(message.Role),
		Content: []anthropicContentBlock{{
			Type: "text",
			Text: message.Content,
		}},
	}
}

func appendImageBlocks(content []anthropicContentBlock, images []ImageBlock) []anthropicContentBlock {
	for _, img := range images {
		content = append(content, anthropicContentBlock{
			Type: "image",
			Source: &anthropicImageSource{
				Type:      "base64",
				MediaType: img.MediaType,
				Data:      img.Data,
			},
		})
	}
	return content
}

func normalizeAnthropicChatResponse(payload *anthropicResponse) (ChatResponse, error) {
	if payload == nil {
		return ChatResponse{}, fmt.Errorf("empty provider response")
	}
	message, err := normalizeAnthropicMessage(payload.Role, payload.Content)
	if err != nil {
		return ChatResponse{}, err
	}
	return ChatResponse{
		Message:      message,
		Usage:        payload.Usage.toUsageStats(),
		FinishReason: normalizeAnthropicFinishReason(payload.StopReason),
	}, nil
}

func normalizeAnthropicMessage(role string, content []anthropicContentBlock) (Message, error) {
	out := Message{Role: MessageRoleAssistant}
	if strings.TrimSpace(role) != "" {
		out.Role = MessageRole(role)
	}
	for _, block := range content {
		switch block.Type {
		case "thinking":
			out.ReasoningContent += block.Thinking
			if strings.TrimSpace(block.Signature) != "" {
				if out.ProviderMetadata == nil {
					out.ProviderMetadata = &MessageProviderMetadata{}
				}
				if out.ProviderMetadata.Anthropic == nil {
					out.ProviderMetadata.Anthropic = &AnthropicMessageMetadata{}
				}
				out.ProviderMetadata.Anthropic.ThinkingSignature = block.Signature
			}
		case "text":
			out.Content += block.Text
		case "tool_use":
			input, err := normalizeAnthropicToolInput(block.Name, block.Input)
			if err != nil {
				var decodeErr *argumentDecodeError
				if !errors.As(err, &decodeErr) {
					return Message{}, err
				}
				out.ToolCalls = append(out.ToolCalls, markArgumentDecodeError(ToolCall{ID: block.ID, Name: block.Name}, decodeErr.err))
				continue
			}
			out.ToolCalls = append(out.ToolCalls, ToolCall{
				ID:        block.ID,
				Name:      block.Name,
				Arguments: input,
			})
		}
	}
	return out, nil
}

func normalizeAnthropicToolInput(name string, input map[string]any) (map[string]any, error) {
	if len(input) == 0 {
		return map[string]any{}, nil
	}
	data, err := json.Marshal(input)
	if err != nil {
		return nil, fmt.Errorf("encode tool call %q arguments: %w", name, err)
	}
	var out map[string]any
	if err := json.Unmarshal(data, &out); err != nil {
		return nil, &argumentDecodeError{err: err}
	}
	return out, nil
}

func normalizeAnthropicFinishReason(reason string) string {
	switch reason {
	case "tool_use":
		return "tool_calls"
	case "end_turn", "stop_sequence":
		return "stop"
	case "max_tokens":
		return "length"
	default:
		return reason
	}
}

func anthropicToolInput(arguments map[string]any) map[string]any {
	if arguments == nil {
		return nil
	}
	if len(arguments) == 0 {
		return map[string]any{}
	}
	return CloneToolArguments(arguments)
}

func (u *anthropicUsage) toUsageStats() *UsageStats {
	if u == nil {
		return nil
	}
	usage := &UsageStats{
		PromptTokens:     u.InputTokens,
		CompletionTokens: u.OutputTokens,
		ReasoningTokens:  u.thinkingTokens(),
		CacheReported:    u.CacheCreationInputTokens != nil || u.CacheReadInputTokens != nil,
	}
	if u.CacheCreationInputTokens != nil {
		usage.PromptTokens += *u.CacheCreationInputTokens
		usage.CacheCreationInputTokens = *u.CacheCreationInputTokens
	}
	if u.CacheReadInputTokens != nil {
		usage.PromptTokens += *u.CacheReadInputTokens
		usage.CacheReadInputTokens = *u.CacheReadInputTokens
	}
	usage.TotalTokens = usage.PromptTokens + usage.CompletionTokens
	return usage
}
