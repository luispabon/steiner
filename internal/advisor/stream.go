package advisor

import (
	"errors"
	"fmt"
	"strings"

	"github.com/luispabon/steiner/internal/output"
	"github.com/luispabon/steiner/internal/provider"
)

// emitAdvisorChunkDiagnostic reports one provider diagnostic chunk as an event.
// The chunk carries no assistant content, so it never contributes to the answer.
func emitAdvisorChunkDiagnostic(sink output.EventSink, chunk provider.ChatChunk) {
	severity := chunk.Severity
	if severity == "" {
		severity = "warning"
	}
	event := output.ProviderDiagnosticEvent{Severity: severity, Message: chunk.Diagnostic}
	if chunk.RetryAttempt > 0 || chunk.RetryReset {
		event.Kind = output.DiagnosticKindRetry
		event.Attempt = chunk.RetryAttempt
		event.MaxAttempts = chunk.RetryMaxAttempts
		event.Delay = chunk.RetryDelay.String()
	}
	emitEvent(sink, output.NewProviderDiagnosticEvent(event))
}

// emitAdvisorRetryDiagnostic reports a provider retry. A chunk with no message
// reports nothing.
func emitAdvisorRetryDiagnostic(sink output.EventSink, chunk provider.ChatChunk) {
	if chunk.Diagnostic == "" {
		return
	}
	emitAdvisorChunkDiagnostic(sink, chunk)
}

// streamWithEvents reads all chunks from a streaming response, assembles them
// into a single ChatResponse, and emits thinking chunks to the event sink.
// It emits event output for thinking content when sink is non-nil.
func streamWithEvents(chunks <-chan provider.ChatChunk, sink output.EventSink) (provider.ChatResponse, error) {
	response := provider.ChatResponse{}
	message := provider.Message{Role: provider.MessageRoleAssistant}
	sawFinal := false

	for chunk := range chunks {
		if chunk.RetryReset {
			// The provider discarded its partial stream and retries. The retry is
			// reported like any other, so the advisor shows the same indicator the
			// main turn does.
			emitAdvisorRetryDiagnostic(sink, chunk)
			response = provider.ChatResponse{}
			message = provider.Message{Role: provider.MessageRoleAssistant}
			sawFinal = false
			continue
		}
		if errText := strings.TrimSpace(chunk.Error); errText != "" {
			if chunk.OriginalError != nil {
				return provider.ChatResponse{}, chunk.OriginalError
			}
			return provider.ChatResponse{}, errors.New(errText)
		}
		if chunk.Diagnostic != "" {
			// A provider diagnostic carries no assistant content; surface it as an
			// event instead of folding it into the advisor's answer.
			emitAdvisorChunkDiagnostic(sink, chunk)
		}
		if role := chunk.Delta.Role; role != "" {
			message.Role = role
		}
		if !chunk.Done {
			message.Content += chunk.Delta.Content
			if chunk.Thinking != "" {
				// turn=0 is correct here: advisor calls are out-of-band tool invocations
				// that occur outside the primary turn sequence and have no meaningful
				// turn attribution in the agent's turn counter.
				emitEvent(sink, output.NewThinkingChunkEventWithSource(0, chunk.Thinking, output.ChunkSourceAdvisor))
			}
			continue
		}
		// Final chunk
		sawFinal = true
		response.Usage = chunk.Usage
		response.FinishReason = chunk.FinishReason
		response.UpstreamEndpoint = chunk.UpstreamEndpoint
		content := chunk.Delta.Content
		if chunk.ContentSnapshot {
			message.Content = content
		} else if content != "" {
			switch {
			case message.Content == "":
				message.Content = content
			case strings.HasPrefix(content, message.Content):
				message.Content = content
			case strings.HasPrefix(message.Content, content):
				// Final chunk already represented by prior deltas.
			default:
				message.Content += content
			}
		}
	}

	if !sawFinal {
		return provider.ChatResponse{}, fmt.Errorf("stream completed without a final chunk")
	}

	response.Message = message
	return response, nil
}
