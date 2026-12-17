package provider

import (
	"encoding/json"
	"fmt"
	"strings"
)

// codexCommentaryNote is fixed so the instruction prefix stays cache-stable.
// Adjacent Codex message items are joined with a blank-line boundary in the
// text stream, so a model that repeats its status shows it twice.
const codexCommentaryNote = "Commentary output is visible to the recipient. When a turn only yields a status update, including after tool calls or sub-agent dispatch, do not repeat the commentary in the final answer: state the update once, either as commentary or as the final answer, not both. That final answer may be empty if commentary already conveyed everything needed. Substantive final reports are still required when the task calls for one."

// responsesRequest is serialized exclusively by its MarshalJSON below, which
// builds the wire object field by field. Struct tags would be dead decoration
// here, and worse, a trap: adding a tagged field emits nothing, so a change that
// looks correct silently sends an incomplete payload. Add new fields to
// MarshalJSON. This type is never unmarshalled.
type responsesRequest struct {
	Model          string
	Instructions   string
	Input          []responsesItem
	Store          *bool
	Stream         bool
	Tools          []responsesTool
	Reasoning      *ReasoningRequest
	PromptCacheKey string
	Params         map[string]any
	ExtraParams    map[string]any
}

// MarshalJSON emits the Codex Responses request body. Every field the backend
// sees is listed here; see the type comment before adding one.
func (r responsesRequest) MarshalJSON() ([]byte, error) {
	return json.Marshal(responsesRequestMap(r))
}

func responsesRequestMap(r responsesRequest) map[string]any {
	base := map[string]any{
		"model": r.Model,
		"input": r.Input,
	}
	if r.Instructions != "" {
		base["instructions"] = r.Instructions
	}
	if r.Store != nil {
		base["store"] = *r.Store
	}
	if r.Stream {
		base["stream"] = true
	}
	if len(r.Tools) > 0 {
		base["tools"] = r.Tools
	}
	if r.PromptCacheKey != "" {
		base["prompt_cache_key"] = r.PromptCacheKey
	}
	if r.Reasoning != nil {
		base["reasoning"] = reasoningWirePayload(r.Reasoning)
	}
	return mergeRequestParams(base, r.Params, r.ExtraParams)
}

type responsesItem struct {
	Type    string                 `json:"type,omitempty"`
	Role    string                 `json:"role,omitempty"`
	Content []responsesContentPart `json:"content,omitempty"`
	Summary []responsesContentPart `json:"summary,omitempty"`
	ID      string                 `json:"id,omitempty"`
	CallID  string                 `json:"call_id,omitempty"`
	Name    string                 `json:"name,omitempty"`
	Args    string                 `json:"arguments,omitempty"`
	Output  string                 `json:"output,omitempty"`
	Phase   string                 `json:"phase,omitempty"`
}

type responsesContentPart struct {
	Type     string `json:"type"`
	Text     string `json:"text,omitempty"`
	ImageURL string `json:"image_url,omitempty"`
}

type responsesTool struct {
	Type        string         `json:"type"`
	Name        string         `json:"name"`
	Description string         `json:"description,omitempty"`
	Parameters  map[string]any `json:"parameters,omitempty"`
	Strict      *bool          `json:"strict,omitempty"`
}

type responsesResponse struct {
	Output           []responsesItem `json:"output"`
	Usage            *responsesUsage `json:"usage,omitempty"`
	Status           string          `json:"status,omitempty"`
	IncompleteDetail *struct {
		Reason string `json:"reason"`
	} `json:"incomplete_details,omitempty"`
	Error *struct {
		Code    json.RawMessage `json:"code"`
		Message string          `json:"message"`
	} `json:"error,omitempty"`
}

type responsesUsage struct {
	InputTokens  int `json:"input_tokens"`
	OutputTokens int `json:"output_tokens"`
	TotalTokens  int `json:"total_tokens"`
	// Cache fields are pointers so a present zero is distinguishable from an
	// absent field. Cost is raw so a non-number shape cannot fail the decode.
	InputTokensDetails struct {
		CachedTokens     *int `json:"cached_tokens"`
		CacheWriteTokens *int `json:"cache_write_tokens"`
	} `json:"input_tokens_details"`
	OutputTokensDetails struct {
		ReasoningTokens int `json:"reasoning_tokens"`
	} `json:"output_tokens_details"`
	Cost json.RawMessage `json:"cost"`
}

func (u *responsesUsage) toUsageStats() *UsageStats {
	if u == nil {
		return nil
	}
	stats := &UsageStats{
		PromptTokens:     u.InputTokens,
		CompletionTokens: u.OutputTokens,
		ReasoningTokens:  clampReasoningTokens(u.OutputTokensDetails.ReasoningTokens),
		TotalTokens:      u.TotalTokens,
		CacheReported:    u.InputTokensDetails.CachedTokens != nil || u.InputTokensDetails.CacheWriteTokens != nil,
		CostUSD:          usageCostUSD(u.Cost),
	}
	if u.InputTokensDetails.CachedTokens != nil {
		stats.CacheReadInputTokens = *u.InputTokensDetails.CachedTokens
	}
	if u.InputTokensDetails.CacheWriteTokens != nil {
		stats.CacheCreationInputTokens = *u.InputTokensDetails.CacheWriteTokens
	}
	return stats
}

func responsesRequestWire(request ChatRequest, defaultModel string, stream bool) (responsesRequest, error) {
	wire := responsesRequest{
		Model:       defaultModel,
		Input:       make([]responsesItem, 0, len(request.Messages)),
		Stream:      stream,
		Reasoning:   request.Reasoning,
		Params:      request.Params,
		ExtraParams: request.ExtraParams,
	}
	if strings.TrimSpace(request.Model) != "" {
		wire.Model = request.Model
	}
	if len(request.Tools) > 0 {
		wire.Tools = make([]responsesTool, 0, len(request.Tools))
		for _, tool := range request.Tools {
			wire.Tools = append(wire.Tools, responsesTool{
				Type:        tool.Type,
				Name:        tool.Function.Name,
				Description: tool.Function.Description,
				Parameters:  tool.Function.Parameters,
				Strict:      boolValuePtr(false),
			})
		}
	}

	var instructions []string
	// Codex Responses requires function_call_output items to follow the
	// assistant turn contiguously. A tool result's image parts would break that
	// run, so defer them and emit them as one user message once the run ends.
	// System messages are hoisted into instructions and must not flush the run.
	var pendingImageParts []responsesContentPart
	flushImages := func() {
		if len(pendingImageParts) == 0 {
			return
		}
		wire.Input = append(wire.Input, messageItem("user", pendingImageParts))
		pendingImageParts = nil
	}
	for _, msg := range request.Messages {
		if msg.Role == MessageRoleSystem {
			if text := strings.TrimSpace(msg.Content); text != "" {
				instructions = append(instructions, text)
			}
			continue
		}
		if msg.Role != MessageRoleTool {
			flushImages()
		}
		items, err := messageToResponsesItems(msg)
		if err != nil {
			return responsesRequest{}, err
		}
		if msg.Role == MessageRoleTool && len(items) > 1 {
			wire.Input = append(wire.Input, items[0])
			for _, extra := range items[1:] {
				pendingImageParts = append(pendingImageParts, extra.Content...)
			}
			continue
		}
		wire.Input = append(wire.Input, items...)
	}
	flushImages()
	// Unconditional: requests without system messages still carry the note.
	instructions = append(instructions, codexCommentaryNote)
	wire.Instructions = strings.Join(instructions, "\n\n")
	return wire, nil
}

func messageToResponsesItems(msg Message) ([]responsesItem, error) {
	switch msg.Role {
	case MessageRoleUser:
		return []responsesItem{messageItem("user", inputContentParts(msg))}, nil
	case MessageRoleAssistant:
		return assistantMessageToResponsesItems(msg)
	case MessageRoleTool:
		items := []responsesItem{{
			Type:   "function_call_output",
			CallID: msg.ToolCallID,
			Output: msg.Content,
		}}
		if len(msg.Images) > 0 {
			items = append(items, messageItem("user", inputContentParts(Message{Images: msg.Images})))
		}
		return items, nil
	default:
		return []responsesItem{messageItem(string(msg.Role), inputContentParts(msg))}, nil
	}
}

func assistantMessageToResponsesItems(msg Message) ([]responsesItem, error) {
	itemsCap := 1 + len(msg.ToolCalls)
	if msg.ReasoningContent != "" {
		itemsCap++
	}
	items := make([]responsesItem, 0, itemsCap)
	if msg.ReasoningContent != "" {
		var reasoningID string
		if msg.ProviderMetadata != nil && msg.ProviderMetadata.Codex != nil {
			reasoningID = msg.ProviderMetadata.Codex.ReasoningID
		}
		items = append(items, responsesItem{
			Type:    "reasoning",
			ID:      reasoningID,
			Summary: []responsesContentPart{{Type: "summary_text", Text: msg.ReasoningContent}},
		})
	}
	var blocks []CodexMessageBlock
	if msg.ProviderMetadata != nil && msg.ProviderMetadata.Codex != nil {
		blocks = msg.ProviderMetadata.Codex.Blocks
	}
	if len(blocks) == 0 {
		if msg.Content != "" {
			items = append(items, messageItem("assistant", outputContentParts(msg.Content)))
		}
		for _, call := range msg.ToolCalls {
			item, err := responsesFunctionCallItem(call)
			if err != nil {
				return nil, err
			}
			items = append(items, item)
		}
		return dropLoneReasoning(items), nil
	}
	// Replayed blocks follow the reasoning item, so append them in order.
	blockItems, err := responsesItemsFromCodexBlocks(msg, blocks)
	if err != nil {
		return nil, err
	}
	items = append(items, blockItems...)
	return dropLoneReasoning(items), nil
}

// responsesItemsFromCodexBlocks replays ordered codex blocks as items, matching
// each function_call block to a tool call by call ID or by order. Calls without
// a block are appended last.
func responsesItemsFromCodexBlocks(msg Message, blocks []CodexMessageBlock) ([]responsesItem, error) {
	items := make([]responsesItem, 0, len(blocks)+len(msg.ToolCalls))
	callIndex := 0
	usedCalls := make([]bool, len(msg.ToolCalls))
	for _, block := range blocks {
		if block.Kind == "message" {
			// The API rejects message items without content, and the model can
			// emit empty ones (e.g. an empty final_answer after commentary).
			if block.Text != "" {
				items = append(items, responsesItem{Type: "message", Role: "assistant", Content: outputContentParts(block.Text), Phase: block.Phase})
			}
			continue
		}
		if block.Kind != "function_call" {
			continue
		}
		found, next := nextResponsesBlockCall(block, msg.ToolCalls, usedCalls, callIndex)
		callIndex = next
		if found < 0 {
			continue
		}
		usedCalls[found] = true
		item, err := responsesFunctionCallItem(msg.ToolCalls[found])
		if err != nil {
			return nil, err
		}
		items = append(items, item)
	}
	for i, call := range msg.ToolCalls {
		if !usedCalls[i] {
			item, err := responsesFunctionCallItem(call)
			if err != nil {
				return nil, err
			}
			items = append(items, item)
		}
	}
	return items, nil
}

// nextResponsesBlockCall selects the unclaimed tool call a function_call block
// replays: by call ID when the block carries one, otherwise by call order from
// callIndex. It returns -1 when no call matches and callIndex unchanged on a
// call-ID match so ordered matching still sees that slot.
func nextResponsesBlockCall(block CodexMessageBlock, calls []ToolCall, used []bool, callIndex int) (found, nextIndex int) {
	if block.CallID != "" {
		for i := range calls {
			if !used[i] && calls[i].ID == block.CallID {
				return i, callIndex
			}
		}
		return -1, callIndex
	}
	for callIndex < len(calls) && used[callIndex] {
		callIndex++
	}
	if callIndex < len(calls) {
		return callIndex, callIndex + 1
	}
	return -1, callIndex
}

// dropLoneReasoning removes a reasoning item that nothing follows; the API
// requires reasoning to be followed by an output item.
func dropLoneReasoning(items []responsesItem) []responsesItem {
	if len(items) == 1 && items[0].Type == "reasoning" {
		return nil
	}
	return items
}

func responsesFunctionCallItem(call ToolCall) (responsesItem, error) {
	args := call.RawArguments
	if args == "" {
		data, err := json.Marshal(call.Arguments)
		if err != nil {
			return responsesItem{}, fmt.Errorf("marshal arguments for tool call %q: %w", call.Name, err)
		}
		args = string(data)
	}
	return responsesItem{Type: "function_call", CallID: call.ID, Name: call.Name, Args: args}, nil
}

func messageItem(role string, content []responsesContentPart) responsesItem {
	return responsesItem{Type: "message", Role: role, Content: content}
}

func inputContentParts(msg Message) []responsesContentPart {
	parts := make([]responsesContentPart, 0, 1+len(msg.Images))
	if msg.Content != "" {
		parts = append(parts, responsesContentPart{Type: "input_text", Text: msg.Content})
	}
	for _, img := range msg.Images {
		parts = append(parts, responsesContentPart{
			Type:     "input_image",
			ImageURL: imageDataURL(img),
		})
	}
	return parts
}

func outputContentParts(content string) []responsesContentPart {
	if content == "" {
		return nil
	}
	return []responsesContentPart{{Type: "output_text", Text: content}}
}

// responsesPartText returns the assistant text a message content part carries.
// Refusal parts are deliberately not text: a refusal must not become a compaction summary.
func responsesPartText(part responsesContentPart) (string, bool) {
	if part.Type == "output_text" || part.Type == "text" {
		return part.Text, true
	}
	return "", false
}

// responsesContentText joins the assistant text of a message's content parts.
func responsesContentText(parts []responsesContentPart) string {
	var sb strings.Builder
	for _, part := range parts {
		if text, ok := responsesPartText(part); ok {
			sb.WriteString(text)
		}
	}
	return sb.String()
}

func normalizeResponsesResponse(payload responsesResponse) (ChatResponse, error) {
	message := responsesMessageFromOutput(payload.Output)
	finish := "stop"
	if payload.Status == "incomplete" && payload.IncompleteDetail != nil {
		finish = responsesIncompleteFinishReason(payload.IncompleteDetail.Reason)
	}
	return ChatResponse{
		Message:      message,
		Usage:        payload.Usage.toUsageStats(),
		FinishReason: finish,
	}, nil
}

// responsesMessageFromOutput builds the assistant message a final response
// output describes, filling both the block metadata and the legacy flattened
// content and reasoning fields.
func responsesMessageFromOutput(output []responsesItem) Message {
	message := Message{Role: MessageRoleAssistant}
	var content strings.Builder
	var reasoning strings.Builder
	var reasoningID string
	var blocks []CodexMessageBlock
	for _, item := range output {
		switch item.Type {
		case "message":
			block := CodexMessageBlock{Kind: "message", Phase: item.Phase, Text: responsesContentText(item.Content)}
			content.WriteString(codexMessageBoundary(content.String(), block.Text))
			content.WriteString(block.Text)
			blocks = append(blocks, block)
		case "function_call":
			call := responsesToolCall(item)
			message.ToolCalls = append(message.ToolCalls, call)
			blocks = append(blocks, CodexMessageBlock{Kind: "function_call", CallID: call.ID})
		case "reasoning":
			reasoning.WriteString(responsesReasoningSummaryText(item))
			reasoningID = item.ID
		}
	}
	message.Content = content.String()
	message.ProviderMetadata = responsesOutputMetadata(blocks, reasoningID, reasoning.Len() > 0)
	if reasoning.Len() > 0 {
		message.ReasoningContent = reasoning.String()
	}
	return message
}

// responsesReasoningSummaryText joins the summary_text parts of a reasoning item.
func responsesReasoningSummaryText(item responsesItem) string {
	var text strings.Builder
	for _, part := range item.Summary {
		if part.Type == "summary_text" {
			text.WriteString(part.Text)
		}
	}
	return text.String()
}

// responsesOutputMetadata carries the blocks and reasoning identity only when
// they add replay information beyond the flattened message fields.
func responsesOutputMetadata(blocks []CodexMessageBlock, reasoningID string, sawReasoning bool) *MessageProviderMetadata {
	codex := &CodexMessageMetadata{}
	if len(blocks) > 1 || hasCodexPhase(blocks) {
		codex.Blocks = blocks
	}
	if sawReasoning && reasoningID != "" {
		codex.ReasoningID = reasoningID
	}
	if len(codex.Blocks) == 0 && codex.ReasoningID == "" {
		return nil
	}
	return &MessageProviderMetadata{Codex: codex}
}

// responsesIncompleteFinishReason maps an incomplete_details reason to the
// normalized finish reason. max_output_tokens is "length"; other reasons, such
// as content_filter, pass through unchanged.
func responsesIncompleteFinishReason(reason string) string {
	if reason == "max_output_tokens" {
		return "length"
	}
	return reason
}

func responsesToolCall(item responsesItem) ToolCall {
	id := item.CallID
	if id == "" {
		id = item.ID
	}
	args := make(map[string]any)
	rawArgs := strings.TrimSpace(item.Args)
	sanitizedRawArgs := ""
	if rawArgs != "" {
		sanitizedRawArgs = sanitizeToolCallJSON(rawArgs)
		if err := json.Unmarshal([]byte(sanitizedRawArgs), &args); err != nil {
			return markArgumentDecodeError(ToolCall{ID: id, Name: item.Name}, err)
		}
	}
	call := ToolCall{
		ID:        id,
		Name:      item.Name,
		Arguments: args,
	}
	if sanitizedRawArgs != "" {
		call.RawArguments = sanitizedRawArgs
	}
	return call
}
