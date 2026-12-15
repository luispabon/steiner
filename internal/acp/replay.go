package acp

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	sdk "github.com/caelis-labs/acp-go-sdk"

	"github.com/luispabon/steiner/internal/agent"
	"github.com/luispabon/steiner/internal/output"
	"github.com/luispabon/steiner/internal/prompt"
	"github.com/luispabon/steiner/internal/tool"
)

const (
	compactionReplayTitle  = "Context compacted"
	compactionReplayDetail = 160
	failedToolCallText     = "tool call failed"
)

// replayOptions configures one stored-conversation replay. messages is the
// session's stored transcript, ledger and outputs are its sub-agent ledgers,
// and caps are the client capabilities the server honors.
type replayOptions struct {
	messages []agent.Message
	ledger   []agent.SubAgentLedgerEntry
	outputs  *agent.SubAgentOutputLedger
	caps     clientCapabilities
	// delegation maps delivered sub-agent results onto delegation tool calls.
	// Nil uses the ledger-derived mapping.
	delegation delegationReplayState
	// emit receives each update in conversation order. Replay stops at the
	// first error emit returns.
	emit func(sdk.SessionUpdate) error
}

// replayUpdates converts a stored conversation into session/update replay
// notifications, calling opts.emit for each update in conversation order. It
// runs no tools, performs no client I/O and never echoes raw sub-agent delivery
// envelopes.
func replayUpdates(opts replayOptions) error {
	if opts.emit == nil {
		return errors.New("acp: replay emit callback is required")
	}
	return newReplayState(opts).run()
}

// replayCallKey identifies one tool call occurrence by its assistant message
// and call position, so repeated provider call IDs pair with their own results.
type replayCallKey struct {
	messageIndex int
	callIndex    int
}

// replayState holds the indices replay built before emitting, keeping one
// update in flight so a large transcript never queues every update in memory.
type replayState struct {
	opts          replayOptions
	delegation    delegationReplayState
	results       map[replayCallKey]agent.Message
	delivered     map[string]delegationResult
	compactionSeq int
}

func newReplayState(opts replayOptions) *replayState {
	delegation := opts.delegation
	if delegation == nil {
		delegation = newLedgerDelegationReplay(opts.messages, opts.ledger, opts.outputs)
	}
	state := &replayState{
		opts:       opts,
		delegation: delegation,
		results:    pairToolResultMessages(opts.messages),
		delivered:  make(map[string]delegationResult),
	}
	// Delivered results arrive in later user messages than the delegation calls
	// they finish, so resolve them first and render each call with its final
	// status and summary at the call's own position.
	for _, msg := range opts.messages {
		if msg.Role != agent.MessageRoleUser {
			continue
		}
		_, results, ok := agent.ParseDeliveryMessage(msg.Content)
		if !ok {
			continue
		}
		for _, result := range results {
			resolved, ok := state.delegation.resolveDeliveredResult(result)
			if !ok {
				continue
			}
			state.delivered[resolved.callID] = resolved
		}
	}
	return state
}

func (r *replayState) run() error {
	for i := 0; i < len(r.opts.messages); i++ {
		msg := r.opts.messages[i]
		switch msg.Role {
		case agent.MessageRoleSummary:
			end := summaryRunEnd(r.opts.messages, i)
			if err := r.emitCompaction(r.opts.messages[i:end]); err != nil {
				return err
			}
			i = end - 1
		case agent.MessageRoleUser:
			if err := r.emitUserMessage(msg); err != nil {
				return err
			}
		case agent.MessageRoleAssistant:
			if err := r.emitAssistantMessage(i, msg); err != nil {
				return err
			}
		}
	}
	return nil
}

func (r *replayState) emit(update sdk.SessionUpdate) error {
	if err := r.opts.emit(update); err != nil {
		return fmt.Errorf("emit replay update: %w", err)
	}
	return nil
}

func (r *replayState) emitUserMessage(msg agent.Message) error {
	text := replayUserText(msg)
	if text == "" {
		return nil
	}
	return r.emit(sdk.UpdateUserMessageText(text))
}

// replayUserText returns the user's own words from a stored user message.
// RequestText carries them verbatim; older messages fall back to the delivery
// parser, and synthetic result-only messages carry none.
func replayUserText(msg agent.Message) string {
	if msg.RequestText != "" {
		return msg.RequestText
	}
	if userText, _, ok := agent.ParseDeliveryMessage(msg.Content); ok {
		return userText
	}
	if msg.Source == agent.MessageSourceSubAgentResult {
		return ""
	}
	rest := prompt.SplitMessageBlocks(msg.Content).Rest
	if strings.TrimSpace(rest) == "" {
		return ""
	}
	return rest
}

func (r *replayState) emitAssistantMessage(messageIndex int, msg agent.Message) error {
	if msg.ReasoningContent != "" {
		if err := r.emit(sdk.UpdateAgentThoughtText(msg.ReasoningContent)); err != nil {
			return err
		}
	}
	if msg.Content != "" {
		if err := r.emit(sdk.UpdateAgentMessageText(msg.Content)); err != nil {
			return err
		}
	}
	for callIndex, call := range msg.ToolCalls {
		var result *agent.Message
		if paired, ok := r.results[replayCallKey{messageIndex: messageIndex, callIndex: callIndex}]; ok {
			result = &paired
		}
		delivered, hasDelivered := r.delivered[call.ID]
		if err := r.emitToolCall(call, result, delivered, hasDelivered); err != nil {
			return err
		}
	}
	return nil
}

func (r *replayState) emitToolCall(call agent.ToolCall, result *agent.Message, delivered delegationResult, hasDelivered bool) error {
	started, ok := translateToolCallStarted(output.ToolCallStartedEvent{
		CallID:    call.ID,
		Tool:      call.Name,
		Arguments: call.Arguments,
	})
	if !ok {
		return nil
	}
	outcome := resolveToolCallOutcome(result, delivered, hasDelivered)
	started.ToolCall.Status = outcome.status
	if err := r.emit(started); err != nil {
		return err
	}
	finished, ok := translateToolCallFinished(output.ToolCallFinishedEvent{
		CallID: call.ID,
		Tool:   call.Name,
		Result: outcome.result,
		Error:  outcome.failure,
	})
	if !ok {
		return nil
	}
	return r.emit(finished)
}

type toolCallOutcome struct {
	status  sdk.ToolCallStatus
	result  string
	failure string
}

func resolveToolCallOutcome(result *agent.Message, delivered delegationResult, hasDelivered bool) toolCallOutcome {
	outcome := toolCallOutcome{status: sdk.ToolCallStatusCompleted}
	if result != nil {
		if err := toolResultError(result.Content); err != nil {
			outcome = toolCallOutcome{status: sdk.ToolCallStatusFailed, failure: err.Error()}
		} else {
			outcome.result = result.Content
		}
	}
	// A delivered sub-agent result is the delegation call's final outcome; the
	// stored tool result is only the acknowledgement that started the child.
	if hasDelivered {
		if delivered.failed {
			outcome = toolCallOutcome{status: sdk.ToolCallStatusFailed, failure: delivered.summary}
		} else {
			outcome = toolCallOutcome{status: sdk.ToolCallStatusCompleted, result: delivered.summary}
		}
	}
	if outcome.status == sdk.ToolCallStatusFailed && outcome.failure == "" {
		outcome.failure = failedToolCallText
	}
	return outcome
}

// toolResultError decodes a stored tool result as a tool.JSONEnvelope and
// returns its error, if any. Non-envelope and successful results return nil.
func toolResultError(content string) error {
	var envelope tool.JSONEnvelope
	if err := json.Unmarshal([]byte(content), &envelope); err != nil || envelope.OK {
		return nil
	}
	if envelope.Error == nil {
		return nil
	}
	return envelope.Error
}

// pairToolResultMessages pairs each assistant tool call with the tool message
// answering it. Repeated call IDs pair in transcript order.
func pairToolResultMessages(messages []agent.Message) map[replayCallKey]agent.Message {
	queues := make(map[string][]replayCallKey)
	results := make(map[replayCallKey]agent.Message)
	for messageIndex, msg := range messages {
		switch msg.Role {
		case agent.MessageRoleAssistant:
			for callIndex, call := range msg.ToolCalls {
				if call.ID == "" {
					continue
				}
				key := replayCallKey{messageIndex: messageIndex, callIndex: callIndex}
				queues[call.ID] = append(queues[call.ID], key)
			}
		case agent.MessageRoleTool:
			if msg.ToolCallID == "" {
				continue
			}
			queue := queues[msg.ToolCallID]
			if len(queue) == 0 {
				continue
			}
			results[queue[0]] = msg
			queues[msg.ToolCallID] = queue[1:]
		}
	}
	return results
}

// summaryRunEnd returns the index after the contiguous run of summary messages
// starting at start. A segmented session stores a whole chain of summary
// messages for one compaction.
func summaryRunEnd(messages []agent.Message, start int) int {
	end := start
	for end < len(messages) && messages[end].Role == agent.MessageRoleSummary {
		end++
	}
	return end
}

func (r *replayState) emitCompaction(run []agent.Message) error {
	summary := compactionRunText(run)
	if summary == "" {
		return nil
	}
	if !r.opts.caps.compaction {
		return r.emit(sdk.UpdateAgentMessageText(compactionReplayLine(summary)))
	}
	r.compactionSeq++
	// Live translation numbers compactions "compaction-N"; the replay prefix
	// keeps a replayed banner from colliding with a later live one.
	id := sdk.CompactionId(fmt.Sprintf("replay-compaction-%d", r.compactionSeq))
	if err := r.emit(sdk.SessionUpdate{CompactionSummaryChunk: &sdk.SessionUpdateCompactionSummaryChunk{
		CompactionId:  id,
		Content:       sdk.TextBlock(summary),
		SessionUpdate: "compaction_summary_chunk",
	}}); err != nil {
		return err
	}
	return r.emit(compactionUpdate(id, sdk.CompactionStatusCompleted))
}

func compactionRunText(run []agent.Message) string {
	parts := make([]string, 0, len(run))
	for _, msg := range run {
		if text := strings.TrimSpace(msg.Content); text != "" {
			parts = append(parts, text)
		}
	}
	return strings.Join(parts, "\n\n")
}

// compactionReplayLine renders a compaction summary as one bounded line for
// clients that do not support compaction updates.
func compactionReplayLine(summary string) string {
	preview := output.TruncateWithEllipsis(summary, compactionReplayDetail)
	if preview == "" {
		return compactionReplayTitle
	}
	return compactionReplayTitle + ": " + preview
}
