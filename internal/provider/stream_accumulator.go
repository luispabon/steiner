package provider

import (
	"errors"
	"strings"
)

// errStreamMissingFinal reports a stream that closed without a final chunk.
var errStreamMissingFinal = errors.New("stream completed without a final chunk")

// StreamAccumulator folds streamed ChatChunk values into one ChatResponse. The
// zero value is ready to use. Consumers own event emission: Add reports the
// assistant text each chunk contributes so the caller can surface it in order.
type StreamAccumulator struct {
	response ChatResponse
	message  Message
	streamed strings.Builder
	sawFinal bool
}

// Add folds one chunk into the response under construction. It returns the
// assistant text the chunk contributes and that the caller must emit as output,
// in order: a delta's content, or final-chunk text that has not streamed yet.
// A chunk carrying an error returns that error and changes nothing. A retry
// reset discards the partial attempt and returns no text.
func (a *StreamAccumulator) Add(chunk ChatChunk) (emitted []string, err error) {
	if chunk.RetryReset {
		a.reset()
		return nil, nil
	}
	if errText := strings.TrimSpace(chunk.Error); errText != "" {
		if chunk.OriginalError != nil {
			return nil, chunk.OriginalError
		}
		return nil, errors.New(errText)
	}
	a.ensureRole()
	if role := chunk.Delta.Role; role != "" {
		a.message.Role = role
	}
	if !chunk.Done {
		if content := chunk.Delta.Content; content != "" {
			// WriteString appends in amortized O(1) and String() is a view over
			// the builder's buffer, so keeping message.Content in sync per chunk
			// costs no copy while final-chunk reconciliation still sees the
			// streamed text.
			a.streamed.WriteString(content)
			a.message.Content = a.streamed.String()
			emitted = append(emitted, content)
		}
		if len(chunk.Delta.ToolCalls) > 0 {
			a.message.ToolCalls = CloneToolCalls(chunk.Delta.ToolCalls)
		}
		return emitted, nil
	}
	a.sawFinal = true
	return a.foldFinal(chunk), nil
}

// Finish returns the folded response. A stream that closed without a final
// chunk reports an error and no response.
func (a *StreamAccumulator) Finish() (ChatResponse, error) {
	if !a.sawFinal {
		return ChatResponse{}, errStreamMissingFinal
	}
	a.ensureRole()
	// Clone so the stored reply does not keep the streaming builder's slack
	// capacity alive through the returned message.
	a.message.Content = strings.Clone(a.message.Content)
	a.response.Message = a.message
	return a.response, nil
}

// Partial returns the response a failed stream hands back. It carries only the
// assistant text streamed before the failure, so the caller can preserve what
// the user already saw. Usage, finish reason, backend state and tool calls are
// unknown for an interrupted stream and stay zero: a partial tool call is not a
// callable request.
func (a *StreamAccumulator) Partial() ChatResponse {
	a.ensureRole()
	message := a.message
	message.Content = strings.Clone(message.Content)
	message.ToolCalls = nil
	return ChatResponse{Message: message}
}

// Content returns the assistant text folded so far, including any final-chunk
// reconciliation already applied.
func (a *StreamAccumulator) Content() string {
	return a.message.Content
}

func (a *StreamAccumulator) ensureRole() {
	if a.message.Role == "" {
		a.message.Role = MessageRoleAssistant
	}
}

func (a *StreamAccumulator) reset() {
	a.response = ChatResponse{}
	a.message = Message{Role: MessageRoleAssistant}
	a.streamed.Reset()
	a.sawFinal = false
}

// foldFinal reconciles the final chunk into the response and message. It may
// replace message.Content outright, so replaceContent re-seeds the streaming
// builder and a delta arriving after the final chunk appends to the reconciled
// text instead of the pre-final stream.
func (a *StreamAccumulator) foldFinal(chunk ChatChunk) []string {
	a.response.Usage = chunk.Usage
	a.response.FinishReason = chunk.FinishReason
	a.response.UpstreamEndpoint = chunk.UpstreamEndpoint
	a.response.BackendState = chunk.BackendState
	a.response.ClearBackendState = chunk.ClearBackendState
	// A terminal chunk from a provider that measures nothing carries none, and
	// the folded response then has no diagnostics either.
	if chunk.Diagnostics != nil {
		a.response.Diagnostics = chunk.Diagnostics
	}
	emitted := a.foldFinalContent(chunk)
	if len(chunk.Delta.ToolCalls) > 0 {
		a.message.ToolCalls = CloneToolCalls(chunk.Delta.ToolCalls)
	}
	if chunk.Delta.ReasoningContent != "" {
		a.message.ReasoningContent = chunk.Delta.ReasoningContent
	}
	if chunk.Delta.ProviderMetadata != nil {
		a.message.ProviderMetadata = CloneMessageMetadata(chunk.Delta.ProviderMetadata)
	}
	return emitted
}

func (a *StreamAccumulator) foldFinalContent(chunk ChatChunk) []string {
	content := chunk.Delta.Content
	if chunk.ContentSnapshot {
		streamed := a.message.Content
		a.replaceContent(content)
		if suffix := unseenSuffix(streamed, content); suffix != "" {
			return []string{suffix}
		}
		return nil
	}
	if content == "" {
		return nil
	}
	switch {
	case a.message.Content == "":
		a.replaceContent(content)
		return []string{content}
	case strings.HasPrefix(content, a.message.Content):
		streamed := a.message.Content
		a.replaceContent(content)
		if suffix := unseenSuffix(streamed, content); suffix != "" {
			return []string{suffix}
		}
		return nil
	case strings.HasPrefix(a.message.Content, content):
		// Final chunk already represented by prior deltas.
		return nil
	default:
		a.streamed.WriteString(content)
		a.message.Content = a.streamed.String()
		return []string{content}
	}
}

func (a *StreamAccumulator) replaceContent(content string) {
	a.message.Content = content
	a.streamed.Reset()
	a.streamed.WriteString(content)
}

// unseenSuffix returns the text final settles on beyond what the stream already
// emitted, or empty when the final adds nothing to the screen.
func unseenSuffix(streamed, final string) string {
	switch {
	case strings.HasPrefix(streamed, final):
		// Nothing unseen: the stream already carried all of the final text.
		return ""
	case strings.HasPrefix(final, streamed):
		return final[len(streamed):]
	default:
		return ""
	}
}
