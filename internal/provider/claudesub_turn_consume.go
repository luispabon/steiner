package provider

import (
	"context"
	"errors"
	"fmt"
	"unicode/utf8"
)

func claudeSubConsume(ctx context.Context, s *claudeSubSession, emit func(ChatChunk) error) error {
	// The per-delivery facts were reset by claudeSubDeliver before it wrote the
	// delta, so they describe this delivery only.
	defer s.noteRecoveredCalls(ctx)
	emit = s.claudeSubAuditEmit(ctx, emit)
	decoder := newClaudeSubDecoder(claudeSubDecodeHooks{
		ToolName: func(name string) string {
			if s.host == nil {
				return name
			}
			return s.host.steinerToolName(name)
		},
		ObserveToolUse: func(id, _ string) {
			s.beginPendingCall(id)
		},
	})
	var ordinary *claudeSubDecoded
	for {
		if err := s.overage(); err != nil {
			return err
		}
		ev, ok, interrupted := s.queue.popInterruptible(ctx, s.overageAbort)
		if interrupted {
			return s.overage()
		}
		if !ok {
			if err := s.overage(); err != nil {
				return err
			}
			if err := s.conn.Err(); err != nil {
				// Typed closed-connection evidence: the queue ended without a terminal
				// result, and the connection reported why. The inner error keeps its
				// own type for display and for errors.Is.
				return claudeSubConnError(err)
			}
			return errClaudeSubConnClosed
		}
		if err := s.overage(); err != nil {
			return err
		}
		if limit := claudeSubEventUsageLimit(ev); limit != nil {
			// The limit stops this delivery, but the CLI may still emit the rest of
			// the turn, so the process cannot serve a later call.
			s.abandon()
			return limit
		}
		if ev.SessionID != "" {
			s.sync.cliSessionID = ev.SessionID
		}
		decoded, err := decoder.decode(ev)
		if err != nil {
			return err
		}
		done, err := s.emitClaudeSubDecoded(decoded, emit, &ordinary)
		if err != nil {
			return err
		}
		if done {
			return nil
		}
	}
}

// emitFinal sends a Done chunk. Only a parent call hands back backend state, as
// of the messages committed so far; advisor and sub-agent calls return none
// (D4).
func (s *claudeSubSession) emitFinal(emit func(ChatChunk) error, chunk ChatChunk) error {
	if s.parentCall {
		state, err := s.sync.backendState(s.key)
		if err != nil {
			return err
		}
		chunk.BackendState = state
	}
	return emit(chunk)
}

// emitClaudeSubDecoded emits one decoded event's items in order and updates the
// ordinary message the terminal result reports. It reports whether an item
// ended the turn.
func (s *claudeSubSession) emitClaudeSubDecoded(items []claudeSubDecoded, emit func(ChatChunk) error, ordinary **claudeSubDecoded) (bool, error) {
	for _, item := range items {
		done, err := s.emitClaudeSubDecodedItem(item, emit, ordinary)
		if err != nil || done {
			return done, err
		}
	}
	return false, nil
}

// emitClaudeSubDecodedItem emits one decoded item. A message with tool calls
// and a terminal result end the turn.
func (s *claudeSubSession) emitClaudeSubDecodedItem(item claudeSubDecoded, emit func(ChatChunk) error, ordinary **claudeSubDecoded) (bool, error) {
	switch item.Kind {
	case claudeSubDecodeText:
		return false, emit(ChatChunk{Delta: Message{Role: MessageRoleAssistant, Content: item.Text}})
	case claudeSubDecodeThinking:
		return false, emit(ChatChunk{Thinking: item.Thinking})
	case claudeSubDecodeUsage:
		return false, emit(ChatChunk{Usage: item.Usage})
	case claudeSubDecodeAPIRetry:
		return false, s.emitClaudeSubAPIRetry(item, emit)
	case claudeSubDecodeToolUse:
		// The observation hook registers the opaque MCP handle before the
		// later assistant message exposes the complete call.
		return false, nil
	case claudeSubDecodeMessage:
		return s.emitClaudeSubMessage(item, emit, ordinary)
	case claudeSubDecodeResult:
		return s.emitClaudeSubResult(item, emit, *ordinary)
	}
	return false, nil
}

// emitClaudeSubAPIRetry reports the CLI retried its own API request before
// producing output, so nothing was discarded and the chunk carries no content.
func (s *claudeSubSession) emitClaudeSubAPIRetry(item claudeSubDecoded, emit func(ChatChunk) error) error {
	if item.Retry == nil {
		return nil
	}
	return emit(claudeSubAPIRetryChunk(*item.Retry))
}

// emitClaudeSubMessage handles an assembled assistant message. A message with
// tool calls ends the turn with its Done chunk; otherwise it is remembered as
// the ordinary message the terminal result reports.
func (s *claudeSubSession) emitClaudeSubMessage(item claudeSubDecoded, emit func(ChatChunk) error, ordinary **claudeSubDecoded) (bool, error) {
	if len(item.Message.ToolCalls) > 0 {
		s.sync.commitAssistant(*item.Message, item.UUID)
		s.delivery.assistant = true
		if s.host != nil {
			s.host.settle()
		}
		if err := s.emitFinal(emit, ChatChunk{Delta: *item.Message, ContentSnapshot: true, Done: true, FinishReason: item.FinishReason, Usage: item.Usage}); err != nil {
			return false, err
		}
		return true, nil
	}
	keptItem := item
	*ordinary = &keptItem
	return false, nil
}

// emitClaudeSubResult handles one CLI turn's terminal result envelope.
func (s *claudeSubSession) emitClaudeSubResult(item claudeSubDecoded, emit func(ChatChunk) error, ordinary *claudeSubDecoded) (bool, error) {
	s.delivery.terminal = true
	if s.host != nil {
		// The turn has no tool calls left to wait for.
		s.host.settle()
	}
	if item.Result.IsError {
		return false, claudeSubTurnFailure(item.Result)
	}
	// The result's usage is cumulative over the whole CLI query and is not
	// context occupancy. The final chunk reports the terminal assistant
	// message's own usage, or none when that message has no usage.
	if ordinary != nil {
		s.sync.commitAssistant(*ordinary.Message, ordinary.UUID)
		s.delivery.assistant = true
		if err := s.emitFinal(emit, ChatChunk{Delta: *ordinary.Message, ContentSnapshot: true, Done: true, FinishReason: normalizeAnthropicFinishReason(item.Result.StopReason), Usage: ordinary.Usage}); err != nil {
			return false, err
		}
		return true, nil
	}
	if err := s.emitFinal(emit, ChatChunk{Done: true, FinishReason: normalizeAnthropicFinishReason(item.Result.StopReason)}); err != nil {
		return false, err
	}
	return true, nil
}

// claudeSubAPIRetryChunk reports the CLI's own API retry as a warning the user
// sees. It carries no assistant content and is not a stream reset: the CLI
// retries before it produces output, so nothing already delivered is discarded.
func claudeSubAPIRetryChunk(retry claudeSubAPIRetry) ChatChunk {
	return ChatChunk{
		Diagnostic:       claudeSubAPIRetryMessage(retry),
		Severity:         "warning",
		RetryAttempt:     retry.Attempt,
		RetryMaxAttempts: retry.MaxRetries,
		RetryDelay:       retry.RetryDelay,
		cliRetry:         &retry,
	}
}

// claudeSubAPIRetryNotice reports a chunk that only reports the CLI's own API
// retry. It produced no output, so it must not close the pre-output retry
// window and it must not trigger the pending replacement warning.
func claudeSubAPIRetryNotice(chunk ChatChunk) bool {
	return chunk.cliRetry != nil
}

// claudeSubAPIRetrySummary reports the CLI's own API retries of one folded call
// as a single warning. A non-streaming call has no activity row to show them on.
func claudeSubAPIRetrySummary(count int, last *claudeSubAPIRetry) string {
	category := last.Error
	if category == "" {
		category = "unknown"
	}
	summary := fmt.Sprintf("claude CLI retried the API request %d time(s) (last: %s", count, category)
	if last.ErrorStatus != 0 {
		summary += fmt.Sprintf(", status %d", last.ErrorStatus)
	}
	return summary + ")"
}

// claudeSubAPIRetryMessage describes one CLI API retry. It never claims content
// was discarded, because the CLI retries before it produces any.
func claudeSubAPIRetryMessage(retry claudeSubAPIRetry) string {
	category := retry.Error
	if category == "" {
		category = "unknown"
	}
	message := "claude CLI retrying API request after " + category
	if retry.ErrorStatus != 0 {
		message += fmt.Sprintf(" (status %d)", retry.ErrorStatus)
	}
	// The CLI does not always report a limit, so an unknown one is left out
	// rather than shown as zero.
	attempt := fmt.Sprintf("attempt %d", retry.Attempt)
	if retry.MaxRetries > 0 {
		attempt = fmt.Sprintf("attempt %d/%d", retry.Attempt, retry.MaxRetries)
	}
	return fmt.Sprintf("%s, %s, next try in %s", message, attempt, retry.RetryDelay)
}

// claudeSubFailureTextMax bounds the result text quoted in a turn failure.
const claudeSubFailureTextMax = 300

// errClaudeSubConnClosed reports that the CLI connection ended before the turn
// reported its terminal result.
var errClaudeSubConnClosed = errors.New("claude CLI connection closed")

// claudeSubFailedTurnError is a turn the CLI ended with an error result. It keeps
// the result facts the recovery decision reads; its message is the failure the
// caller sees, unchanged.
type claudeSubFailedTurnError struct {
	subtype        string
	terminalReason string
	text           string
	err            error
}

func (e *claudeSubFailedTurnError) Error() string { return e.err.Error() }

func (e *claudeSubFailedTurnError) Unwrap() error { return e.err }

// claudeSubTurnFailure reports a failed turn, quoting the result text when the
// CLI supplied one. Long text is cut at a rune boundary and marked with "...".
func claudeSubTurnFailure(r *claudeSubResult) error {
	text := r.Text
	if len(text) > claudeSubFailureTextMax {
		cut := claudeSubFailureTextMax
		for cut > 0 && !utf8.RuneStart(text[cut]) {
			cut--
		}
		text = text[:cut] + "..."
	}
	var err error
	if text == "" {
		err = fmt.Errorf("claude_subscription turn failed: %s", r.Subtype)
	} else {
		err = &claudeSubDetailError{
			detail: fmt.Errorf("claude_subscription turn failed: %s: %s", r.Subtype, text),
			safe:   fmt.Errorf("claude_subscription turn failed: %s", r.Subtype),
		}
	}
	return &claudeSubFailedTurnError{subtype: r.Subtype, terminalReason: r.TerminalReason, text: r.Text, err: err}
}
