package provider

import (
	"encoding/json"
	"time"
)

// MessageRole identifies the provider-side role for a chat message.
type MessageRole string

const (
	// MessageRoleSystem identifies a system instruction message.
	MessageRoleSystem MessageRole = "system"
	// MessageRoleUser identifies an end-user message.
	MessageRoleUser MessageRole = "user"
	// MessageRoleAssistant identifies an assistant response message.
	MessageRoleAssistant MessageRole = "assistant"
	// MessageRoleTool identifies a tool result message.
	MessageRoleTool MessageRole = "tool"
)

// ToolFunctionSpec describes the callable portion of a tool schema.
type ToolFunctionSpec struct {
	Name        string         `json:"name"`
	Description string         `json:"description,omitempty"`
	Parameters  map[string]any `json:"parameters,omitempty"`
}

// ToolSpec is the provider-facing schema for a callable tool.
type ToolSpec struct {
	Type     string           `json:"type"`
	Function ToolFunctionSpec `json:"function"`
}

// ToolCall records a model-requested tool invocation.
type ToolCall struct {
	ID           string         `json:"id,omitempty"`
	Name         string         `json:"name,omitempty"`
	Arguments    map[string]any `json:"arguments,omitempty"`
	RawArguments string         `json:"raw_arguments,omitempty"`
	// ArgumentDecodeError is set when the provider could not decode the call's
	// arguments. Arguments and RawArguments then hold an empty object.
	ArgumentDecodeError string `json:"argument_decode_error,omitempty"`
}

// UnparsedToolInputKey is the reserved ToolCall.Arguments key marking input the
// CLI certified but the provider could not parse. internal/tool rejects such
// calls before policy, approval, or dispatch.
const UnparsedToolInputKey = "__unparsedToolInput"

// AnthropicMessageMetadata carries Anthropic-native replay fields that must be
// preserved on specific assistant messages.
type AnthropicMessageMetadata struct {
	ThinkingSignature string `json:"thinking_signature,omitempty"`
}

// CodexMessageMetadata carries Codex-native replay fields that must be
// preserved on specific assistant messages.
type CodexMessageMetadata struct {
	ReasoningID string              `json:"reasoning_id,omitempty"`
	Blocks      []CodexMessageBlock `json:"blocks,omitempty"`
}

// CodexMessageBlock preserves the ordered output-item structure of a Codex response.
type CodexMessageBlock struct {
	Kind   string `json:"kind"`
	Phase  string `json:"phase,omitempty"`
	Text   string `json:"text,omitempty"`
	CallID string `json:"call_id,omitempty"`
}

// MessageProviderMetadata stores provider-native message fields needed for
// transport replay without changing prompt assembly semantics.
type MessageProviderMetadata struct {
	Anthropic *AnthropicMessageMetadata `json:"anthropic,omitempty"`
	Codex     *CodexMessageMetadata     `json:"codex,omitempty"`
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

// Message is the provider-facing chat message envelope.
type Message struct {
	Role             MessageRole              `json:"role"`
	Content          string                   `json:"content,omitempty"`
	ReasoningContent string                   `json:"reasoning_content,omitempty"`
	Name             string                   `json:"name,omitempty"`
	ToolCallID       string                   `json:"tool_call_id,omitempty"`
	ToolCalls        []ToolCall               `json:"tool_calls,omitempty"`
	Images           []ImageBlock             `json:"images,omitempty"`
	Turn             int                      `json:"turn,omitempty"`
	ProviderMetadata *MessageProviderMetadata `json:"provider_metadata,omitempty"`
	// IncompleteText, when non-empty, is the text of an assistant message that
	// ended before it was complete, exactly as it streamed and without the
	// interrupted note Content carries. It is local provenance for rendering a
	// transcript, so no provider sends it, it is not part of any digest, and no
	// persisted format stores it.
	IncompleteText string `json:"-"`
	// CacheBoundary marks the end of an immutable prefix (last summary segment).
	// Only the Anthropic normal cache profile reads it; it is never serialized.
	CacheBoundary bool `json:"-"`
}

// UsageStats carries token accounting returned by a provider.
type UsageStats struct {
	// PromptTokens is the TOTAL input token count for the turn, including any
	// cached portion (CacheReadInputTokens/CacheCreationInputTokens are not
	// additional to this total, they are subsets of it).
	PromptTokens     int `json:"prompt_tokens,omitempty"`
	CompletionTokens int `json:"completion_tokens,omitempty"`
	// ReasoningTokens is the part of CompletionTokens spent on reasoning. It is
	// a subset of CompletionTokens and is never added to any total.
	ReasoningTokens          int `json:"reasoning_tokens,omitempty"`
	TotalTokens              int `json:"total_tokens,omitempty"`
	CacheCreationInputTokens int `json:"cache_creation_input_tokens,omitempty"`
	CacheReadInputTokens     int `json:"cache_read_input_tokens,omitempty"`
	// CacheReported is true when the provider's usage object carried any cache
	// field, even one reporting zero tokens. False means the provider said
	// nothing about caching, which must not be read as a cache miss.
	CacheReported bool `json:"cache_reported,omitempty"`
	// CostUSD is the provider-reported cost of this call in US dollars, when the
	// provider reports one. Nil means the provider reported no cost. Only an
	// OpenRouter cost is recorded into usage statistics as a reported cost (see
	// RecordedCostUSD); other providers' cost fields are envelope or session
	// totals, not this call's price.
	CostUSD *float64 `json:"cost_usd,omitempty"`
}

// ChatRequest is the normalized provider request payload.
type ChatRequest struct {
	// TransportSession routes this request within transports that support per-request sessions.
	TransportSession string `json:"-"`
	// ParentTransportSession identifies the parent session for supported transport routing.
	ParentTransportSession string     `json:"-"`
	Model                  string     `json:"model"`
	Messages               []Message  `json:"messages"`
	MaxTokens              *int       `json:"max_tokens,omitempty"`
	Stream                 bool       `json:"stream,omitempty"`
	Tools                  []ToolSpec `json:"tools,omitempty"`
	PromptCacheKey         string     `json:"-"`

	// RawPromptTokenEstimate is the uncalibrated token estimate for exactly the
	// request it is set on, carried from the pre-send fit so the post-response
	// calibration reuses it instead of estimating again. Zero means unknown and
	// the calibration estimates the request itself.
	RawPromptTokenEstimate int               `json:"-"`
	Params                 map[string]any    `json:"-"` // Normalized generation params (temperature, top_p, etc.)
	ExtraParams            map[string]any    `json:"-"` // Raw provider-specific passthrough
	IncludeEmptyReasoning  bool              `json:"-"` // Fill empty reasoning_content on assistant messages before sending
	Reasoning              *ReasoningRequest `json:"-"` // Resolved reasoning effort; nil means provider default applies
	// AdvisorCacheProfile opts an Anthropic request into the advisor-shaped
	// cache profile: an extended 1h cache TTL on breakpoints, and breakpoint
	// placement redistributed across the reusable conversation tail instead
	// of wasting a breakpoint on the per-call unique final message. Defaults
	// to false for every other caller, leaving their requests unchanged.
	AdvisorCacheProfile bool `json:"-"`
	// BackendState is the opaque, provider-owned state the issuing conversation
	// generation stored from its previous response. Generic layers never decode it.
	BackendState json.RawMessage `json:"-"`
	// CompactionSummary marks a request that asks for a conversation summary
	// for compaction. Only providers with a compaction transition read it.
	CompactionSummary bool `json:"-"`
	// HistoryCompacted reports that an accepted compaction rewrote the messages
	// since the last successful normal call, so a provider that must replay
	// history may treat that replay as expected. Other providers ignore it.
	HistoryCompacted bool `json:"-"`
	// CompactionSourceMessages is the number of leading non-system request
	// messages that the summary covers. The request holds exactly those source
	// messages followed by one summary instruction; retained messages after the
	// source are not sent. Set with CompactionSummary.
	CompactionSourceMessages int `json:"-"`
}

// ChatResponse is the normalized provider response payload.
type ChatResponse struct {
	Message      Message     `json:"message"`
	Usage        *UsageStats `json:"usage,omitempty"`
	FinishReason string      `json:"finish_reason,omitempty"`
	// UpstreamEndpoint is the upstream endpoint id reported by compatible gateways.
	UpstreamEndpoint string `json:"-"`
	// BackendState, when non-nil, replaces the opaque state stored on the
	// generation that issued the request. Nil means no change.
	BackendState json.RawMessage `json:"-"`
	// ClearBackendState removes the stored backend state from the issuing
	// generation. It takes precedence over BackendState.
	ClearBackendState bool `json:"-"`
	// Diagnostics carries per-call measurement metadata. Nil when the provider
	// measured nothing.
	Diagnostics *CallDiagnostics `json:"-"`
	// Warnings holds non-fatal diagnostic messages a non-streaming call could not
	// deliver as stream chunks. A caller reports them after a successful call; a
	// failed call returns no response, because the provider keeps its replacement
	// notice pending for the next request. A streaming caller reads warnings from
	// ChatChunk.Diagnostic instead.
	Warnings []string `json:"-"`
}

// CallDiagnostics carries per-call measurement metadata about how a model call
// was served. It describes the successful call only and never affects request
// content. Providers that measure nothing leave ChatResponse.Diagnostics nil.
type CallDiagnostics struct {
	// Attempts is the number of transport attempts the successful call spent,
	// counting the attempt that succeeded. It is 0 for claude_subscription,
	// which does not count its turns even when a pre-output failure makes
	// claudeSubNormalTurn run a second delivery.
	Attempts int
	// CacheAffinityDropped reports that the successful attempt was sent with
	// PromptCacheKey blanked, after a previous attempt hit the known
	// cache-retention rejection.
	CacheAffinityDropped bool
	// ClaudeSub is set only by the claude_subscription provider.
	ClaudeSub *ClaudeSubCallDiagnostics
}

// ClaudeSubCallDiagnostics carries claude_subscription measurement for one
// call: how its CLI process was obtained, why it reseeded, and what the usage
// gate cost.
type ClaudeSubCallDiagnostics struct {
	// Process is "reuse" when a live process accepted the request, "resume"
	// when the request resumed a stored CLI session on a new process, and
	// "spawn" when a new process started without a resume target.
	Process string
	// ReseedReason names the branch that reseeded the transcript. Empty unless
	// the call reseeded.
	ReseedReason string
	// Recovery names how the call recovered a turn that stopped before it
	// finished: "drained_reuse" when it reused the drained process one stopped
	// delivery ahead of the stored checkpoint, and "resume_after_stop" when it
	// retired that process and resumed the stored session at its final uuid.
	// Empty for every other call.
	Recovery string
	// SyncMismatchIndex is the position, counting the request's non-system
	// messages from zero, where the live record comparison first failed. It is
	// set only when that mismatch is what made the call reseed. It is a pointer
	// so a divergence at the first message is reported. A refusal that names no
	// request position, such as a summary refused on the record's state, reports
	// -1.
	SyncMismatchIndex *int
	// SyncMismatchRole is the role at SyncMismatchIndex: the request message's
	// role, or, when the request ends before the record, the recorded entry's
	// role. It is empty when the refusal names no position.
	SyncMismatchRole string
	// SyncMismatchCheck names the comparison that failed: "role", "digest",
	// "images", "tool_calls", "shape", or "length" at a request position, and
	// "interrupted", "drained", "tainted", or "not_started" for a summary the
	// record's state refused.
	SyncMismatchCheck string
	// SummaryDrainedCalls is the number of stale pending tool calls the summary
	// path drained before planning an in-place compaction summary. Zero for every
	// other call, and zero when the drain failed or the calls were retired as
	// terminal-stale instead.
	SummaryDrainedCalls int
	// UsageGateMillis is the wall time the extra-usage gate spent on the call,
	// truncated to whole milliseconds.
	UsageGateMillis int64
	// UsageGatePolls is the number of get_usage calls the gate made.
	UsageGatePolls int
	// UsageProbeSpawned reports that a fresh probe process was started to
	// confirm the account's usage state for this call.
	UsageProbeSpawned bool
}

// StatefulCompactor is implemented by StatefulTranscript providers that accept
// compaction summary requests through their transition contract. Other
// stateful providers still refuse compaction.
type StatefulCompactor interface {
	SupportsStatefulCompaction() bool
}

// SupportsStatefulCompaction reports whether p implements StatefulCompactor and
// reports support.
func SupportsStatefulCompaction(p Provider) bool {
	c, ok := p.(StatefulCompactor)
	return ok && c.SupportsStatefulCompaction()
}

// ChatChunk is a streamed response fragment from a provider.
type ChatChunk struct {
	Delta Message `json:"delta"`
	// ContentSnapshot marks Delta.Content as the complete authoritative assistant text, not a fragment.
	ContentSnapshot bool        `json:"content_snapshot,omitempty"`
	Thinking        string      `json:"thinking,omitempty"`
	Usage           *UsageStats `json:"usage,omitempty"`
	Done            bool        `json:"done,omitempty"`
	FinishReason    string      `json:"finish_reason,omitempty"`
	Error           string      `json:"error,omitempty"`
	Diagnostic      string      `json:"diagnostic,omitempty"`
	Severity        string      `json:"severity,omitempty"`
	RetryReset      bool        `json:"retry_reset,omitempty"`
	OriginalError   error       `json:"-"` // preserves the original error type (not serialized)
	// RetryAttempt, RetryMaxAttempts and RetryDelay describe a retry the
	// provider reports. RetryReset marks a retry that discarded the partial
	// stream; a provider that retries before producing output, such as the
	// claude CLI retrying an API request, reports it without a reset.
	RetryAttempt     int           `json:"retry_attempt,omitempty"`
	RetryMaxAttempts int           `json:"retry_max_attempts,omitempty"`
	RetryDelay       time.Duration `json:"retry_delay,omitempty"`
	// cliRetry holds the notice details when this chunk only reports the claude
	// CLI retrying an API request itself. It carries no output and does not reset
	// the stream, so the claude_subscription turn keeps it out of the pre-output
	// retry window and out of the replacement-warning trigger, and a folded call
	// collapses the notices into one summary warning.
	cliRetry *claudeSubAPIRetry
	// UpstreamEndpoint is the upstream endpoint id reported by compatible gateways.
	UpstreamEndpoint string `json:"-"`
	// BackendState, when non-nil, is the opaque state the final chunk hands to
	// the issuing generation. Only a Done chunk's value is used. Nil means no change.
	BackendState json.RawMessage `json:"-"`
	// ClearBackendState removes the stored backend state from the issuing
	// generation. It takes precedence over BackendState.
	ClearBackendState bool `json:"-"`
	// Diagnostics carries per-call measurement metadata on the terminal chunk.
	// The agent copies it onto the folded response.
	Diagnostics *CallDiagnostics `json:"-"`
}
