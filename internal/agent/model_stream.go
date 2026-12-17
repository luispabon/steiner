package agent

import (
	"context"
	"log/slog"
	"strings"
	"time"

	"github.com/luispabon/steiner/internal/output"
	"github.com/luispabon/steiner/internal/provider"
)

//nolint:unparam // source is the assistant stream's tag; keeping it explicit lets another caller stream a different source without editing the consumer.
func consumeModelStream(ctx context.Context, sink output.EventSink, turn int, chunks <-chan provider.ChatChunk, source output.ChunkSource, firstChunkOut *time.Time) (provider.ChatResponse, error) {
	var acc provider.StreamAccumulator
	var consumeErr error

	for chunk := range chunks {
		if consumeErr != nil {
			// The turn already failed and the request carries a backend state
			// retirement signal, so keep draining until the producer closes the
			// channel: its terminal work, such as retiring backend state, must
			// complete before the caller reads the signal. Chunks after the
			// first error are discarded rather than processed.
			continue
		}
		if err := consumeModelChunk(sink, turn, source, chunk, &acc, firstChunkOut); err != nil {
			consumeErr = err
			if !provider.HasBackendStateRetirement(ctx) {
				return acc.Partial(), consumeErr
			}
		}
	}

	if consumeErr != nil {
		return acc.Partial(), consumeErr
	}
	response, err := acc.Finish()
	if err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return acc.Partial(), ctxErr
		}
		return acc.Partial(), err
	}
	return response, nil
}

// consumeModelChunk translates one streamed chunk into output events and folds
// it into acc, returning the chunk's error when it carries one.
func consumeModelChunk(sink output.EventSink, turn int, source output.ChunkSource, chunk provider.ChatChunk, acc *provider.StreamAccumulator, firstChunkOut *time.Time) error {
	if chunk.RetryReset {
		consumeRetryResetChunk(sink, turn, chunk, acc, firstChunkOut)
		return nil
	}
	if chunk.Diagnostic != "" {
		emitModelChunkDiagnostic(sink, turn, chunk)
		return nil
	}
	streamed := ""
	if chunk.Done && chunk.ContentSnapshot {
		streamed = acc.Content()
	}
	emitted, err := acc.Add(chunk)
	if err != nil {
		return err
	}
	emitStreamingChunkEvents(sink, turn, source, chunk, firstChunkOut)
	if chunk.Done && chunk.ContentSnapshot {
		warnDivergentFinalContent(turn, streamed, chunk.Delta.Content)
	}
	for _, content := range emitted {
		emitEvent(sink, output.NewAssistantChunkEventWithSource(turn, content, source))
	}
	return nil
}

// consumeRetryResetChunk reports a retry that discarded the partial stream and
// resets the accumulator for the next attempt.
func consumeRetryResetChunk(sink output.EventSink, turn int, chunk provider.ChatChunk, acc *provider.StreamAccumulator, firstChunkOut *time.Time) {
	// The event is emitted even when the chunk carries no diagnostic text: the
	// reset itself tells a consumer to drop the abandoned attempt's output,
	// which is independent of any retry notice the provider supplied.
	emitEvent(sink, output.NewProviderDiagnosticEvent(output.ProviderDiagnosticEvent{
		Kind:        output.DiagnosticKindRetry,
		Turn:        turn,
		Severity:    chunk.Severity,
		Message:     chunk.Diagnostic,
		Attempt:     chunk.RetryAttempt,
		MaxAttempts: chunk.RetryMaxAttempts,
		Delay:       chunk.RetryDelay.String(),
		RetryReset:  true,
	}))
	if firstChunkOut != nil {
		*firstChunkOut = time.Time{}
	}
	// A retry-reset chunk only resets the accumulator, so Add cannot fail.
	_, _ = acc.Add(chunk)
}

// emitStreamingChunkEvents captures the first-chunk timestamp and emits a
// non-final chunk's thinking event.
func emitStreamingChunkEvents(sink output.EventSink, turn int, source output.ChunkSource, chunk provider.ChatChunk, firstChunkOut *time.Time) {
	if chunk.Done {
		return
	}
	// Capture first-chunk timestamp on first content or thinking chunk
	if firstChunkOut != nil && firstChunkOut.IsZero() && (chunk.Thinking != "" || chunk.Delta.Content != "") {
		*firstChunkOut = time.Now()
	}
	if thinking := chunk.Thinking; thinking != "" {
		emitEvent(sink, output.NewThinkingChunkEventWithSource(turn, thinking, source))
	}
}

// warnDivergentFinalContent logs a final that does not extend the streamed text
// and therefore cannot be placed in order. Lengths only, no content, so the loss
// is observable instead of silent.
func warnDivergentFinalContent(turn int, streamed, final string) {
	if strings.HasPrefix(streamed, final) || strings.HasPrefix(final, streamed) {
		return
	}
	slog.Warn("final assistant content diverges from streamed content; not re-emitted",
		"turn", turn, "streamed_len", len(streamed), "final_len", len(final))
}

func emitModelChunkDiagnostic(sink output.EventSink, turn int, chunk provider.ChatChunk) {
	event := output.ProviderDiagnosticEvent{
		Turn:     turn,
		Severity: chunk.Severity,
		Message:  chunk.Diagnostic,
	}
	if chunk.RetryAttempt > 0 {
		// A provider that retries before producing output, such as the claude
		// CLI retrying an API request, keeps everything it already delivered and
		// reports the retry without a stream reset.
		event.Kind = output.DiagnosticKindRetry
		event.Attempt = chunk.RetryAttempt
		event.MaxAttempts = chunk.RetryMaxAttempts
		event.Delay = chunk.RetryDelay.String()
	}
	emitEvent(sink, output.NewProviderDiagnosticEvent(event))
}
