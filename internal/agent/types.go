package agent

import (
	"time"

	"github.com/luispabon/steiner/internal/tool"
)

// MessageRole identifies the semantic role of a conversation message.
type MessageRole string

const (
	// MessageRoleUser identifies end-user input.
	MessageRoleUser MessageRole = "user"
	// MessageRoleAssistant identifies agent-authored content.
	MessageRoleAssistant MessageRole = "assistant"
	// MessageRoleTool identifies a tool result message.
	MessageRoleTool MessageRole = "tool"
	// MessageRoleSummary identifies a compaction summary.
	MessageRoleSummary MessageRole = "summary"
	// MessageRoleContextBlock identifies an injected context block.
	MessageRoleContextBlock MessageRole = "context-block"
)

// ToolCall records a requested tool invocation.
type ToolCall struct {
	ID           string         `json:"id,omitempty"`
	Name         string         `json:"name,omitempty"`
	Arguments    map[string]any `json:"arguments,omitempty"`
	RawArguments string         `json:"raw_arguments,omitempty"`
	// ArgumentDecodeError is set when the provider could not decode the call's
	// arguments. Arguments and RawArguments then hold an empty object.
	ArgumentDecodeError string `json:"argument_decode_error,omitempty"`
}

// MessageRetention describes retention metadata preserved across compaction.
type MessageRetention struct {
	Kind       string `json:"kind,omitempty"`
	AgentID    string `json:"agent_id,omitempty"`
	Status     string `json:"status,omitempty"`
	TurnCount  int    `json:"turn_count,omitempty"`
	TokenCount int    `json:"token_count,omitempty"`
}

// AnthropicMessageMetadata carries Anthropic-native replay fields that must be
// preserved on specific assistant messages.
type AnthropicMessageMetadata struct {
	ThinkingSignature string `json:"thinking_signature,omitempty"`
}

// CodexMessageBlock stores one ordered Codex output item for replay.
type CodexMessageBlock struct {
	Kind   string `json:"kind"`
	Phase  string `json:"phase,omitempty"`
	Text   string `json:"text,omitempty"`
	CallID string `json:"call_id,omitempty"`
}

// CodexMessageMetadata carries Codex-native replay fields that must be
// preserved on specific assistant messages.
type CodexMessageMetadata struct {
	ReasoningID string              `json:"reasoning_id,omitempty"`
	Blocks      []CodexMessageBlock `json:"blocks,omitempty"`
}

// MessageProviderMetadata stores provider-native message fields needed for
// transport replay, plus local bookkeeping that is never projected to a
// provider.
type MessageProviderMetadata struct {
	Anthropic *AnthropicMessageMetadata `json:"anthropic,omitempty"`
	Codex     *CodexMessageMetadata     `json:"codex,omitempty"`
	// ImagePlaceholders lists the image placeholder tokens already appended to
	// Content, in order. It lives here rather than on Message so the hot
	// Message value keeps its size; ToProviderMessages omits it.
	ImagePlaceholders    []string              `json:"image_placeholders,omitempty"`
	PendingImageDelivery *PendingImageDelivery `json:"pending_image_delivery,omitempty"`
}

// SteerMessage carries a between-turn steering message with attached images.
type SteerMessage struct {
	Text   string
	Images []ImageBlock
	// ID is the host's submission ID for this message. It is empty when the
	// host tracks no ID, and is only used to acknowledge consumption.
	ID string
}

// ImageBlock represents an image embedded in a message.
type ImageBlock struct {
	ID        string `json:"id,omitempty"`
	FilePath  string `json:"file_path,omitempty"`
	MediaType string `json:"media_type,omitempty"`
	Data      string `json:"data,omitempty"`
	Width     int    `json:"width,omitempty"`
	Height    int    `json:"height,omitempty"`
	SizeBytes int    `json:"size_bytes,omitempty"`
}

// Message is the agent-side conversation record used across compaction flows.
type Message struct {
	Role             MessageRole  `json:"role"`
	Content          string       `json:"content,omitempty"`
	ReasoningContent string       `json:"reasoning_content,omitempty"`
	Name             string       `json:"name,omitempty"`
	ToolCallID       string       `json:"tool_call_id,omitempty"`
	ToolCalls        []ToolCall   `json:"tool_calls,omitempty"`
	Images           []ImageBlock `json:"images,omitempty"`
	Source           string       `json:"source,omitempty"`
	ByteSize         int          `json:"byte_size,omitempty"`
	Turn             int          `json:"turn,omitempty"`
	// RequestText holds the user's own words from a real user message, without
	// the mode notice, skill blocks, pending line, or sub-agent results its
	// Content may also carry. Compaction reads it for the latest-request block;
	// it is never projected to a provider.
	RequestText string `json:"request_text,omitempty"`
	// VisionRouted marks a real user message whose content image handling
	// rewrote with routed descriptions or placeholder tokens. Those words are
	// model or runtime text, not the user's own, so compaction never selects the
	// message through its content; image handling records the user's original
	// words in RequestText before it rewrites.
	VisionRouted bool `json:"vision_routed,omitempty"`
	// Incomplete marks an assistant message whose model call failed before the
	// message finished. Its content is what streamed before the failure.
	Incomplete bool `json:"incomplete,omitempty"`
	// Timestamp records when the message entered the conversation. It is display
	// metadata for resumed transcripts and never reaches the model.
	//
	// The bool fields stay ahead of Timestamp so they fill its alignment padding:
	// that holds Message at 240 bytes, which keeps a 500-message clone inside one
	// allocator size class (TestBenchmarkAllocationCeilings depends on it).
	Timestamp time.Time `json:"timestamp,omitzero"`
	// Segment marks a summary message as an immutable compaction segment.
	Segment             *SummarySegment           `json:"segment,omitempty"`
	Retention           *MessageRetention         `json:"retention,omitempty"`
	DelegationAdmission *tool.DelegationAdmission `json:"delegation_admission,omitempty"`
	ProviderMetadata    *MessageProviderMetadata  `json:"provider_metadata,omitempty"`
}
