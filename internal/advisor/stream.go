package advisor

import (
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
// into a single ChatResponse, and emits thinking and diagnostic chunks to the
// event sink.
func streamWithEvents(chunks <-chan provider.ChatChunk, sink output.EventSink) (provider.ChatResponse, error) {
	var acc provider.StreamAccumulator

	for chunk := range chunks {
		if chunk.RetryReset {
			// The provider discarded its partial stream and retries. The retry is
			// reported like any other, so the advisor shows the same indicator the
			// main turn does.
			emitAdvisorRetryDiagnostic(sink, chunk)
			// A retry-reset chunk only resets the accumulator, so Add cannot fail.
			_, _ = acc.Add(chunk)
			continue
		}
		if _, err := acc.Add(chunk); err != nil {
			return provider.ChatResponse{}, err
		}
		if chunk.Diagnostic != "" {
			// A provider diagnostic carries no assistant content; surface it as an
			// event instead of folding it into the advisor's answer.
			emitAdvisorChunkDiagnostic(sink, chunk)
		}
		if !chunk.Done && chunk.Thinking != "" {
			// turn=0 is correct here: advisor calls are out-of-band tool invocations
			// that occur outside the primary turn sequence and have no meaningful
			// turn attribution in the agent's turn counter.
			emitEvent(sink, output.NewThinkingChunkEventWithSource(0, chunk.Thinking, output.ChunkSourceAdvisor))
		}
	}

	return acc.Finish()
}
