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
	missingToolResultText  = "No result recorded"
)

// replayOptions configures one stored-conversation replay. messages is the
// session's stored transcript, ledger and outputs are its sub-agent ledgers,
// and caps are the client capabilities the server honors.
type replayOptions struct {
	messages []agent.Message
	ledger   []agent.SubAgentLedgerEntry
	outputs  *agent.SubAgentOutputLedger
	caps     clientCapabilities
	// sessionID is the ACP session being replayed. Child sessions are named
	// "<sessionID>:<agentID>", as the live delegation tracker names them.
	sessionID string
	// delegation maps delivered sub-agent results onto delegation tool calls.
	// Nil uses the ledger-derived mapping.
	delegation delegationReplayState
	// emit receives each update with the session it targets, in conversation
	// order. Replay stops at the first error emit returns.
	emit func(sessionID string, update sdk.SessionUpdate) error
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
	opts       replayOptions
	delegation delegationReplayState
	results    map[replayCallKey]agent.Message
	delivered  map[replayCallKey]delegationResult
	// settlements maps the occurrence that settles each child to the child's
	// agent ID. Set only when the client supports subagents.
	settlements   map[replayCallKey]string
	compactionSeq int
}

func newReplayState(opts replayOptions) *replayState {
	delegation := opts.delegation
	if delegation == nil {
		delegation = newLedgerDelegationReplay(opts.messages, opts.ledger, opts.outputs)
	}
	paired, toolOwners := pairToolResults(opts.messages)
	state := &replayState{
		opts:       opts,
		delegation: delegation,
		results:    paired,
		delivered:  make(map[replayCallKey]delegationResult),
	}
	// Delivered results arrive in later user messages than the delegation calls
	// they finish, so resolve them first and render each call with its final
	// status and summary at the call's own position.
	index := newReplayOccurrenceIndex(opts.messages, opts.ledger, opts.outputs, toolOwners)
	claimed := make(map[replayCallKey]bool)
	for messageIndex, msg := range opts.messages {
		if msg.Role != agent.MessageRoleUser {
			continue
		}
		results, ok := deliveryResults(msg)
		if !ok {
			continue
		}
		for _, result := range results {
			resolved, ok := state.delegation.resolveDeliveredResult(result)
			if !ok {
				continue
			}
			// The envelope's call ID names the occurrence first: the seam's call ID is the
			// child's latest occurrence, which an earlier result does not end.
			key, lost, ok := index.resolveAdmitted(result, messageIndex, claimed)
			if !ok {
				key, ok = index.resolve(result, resolved.callID, claimed)
			}
			if !ok {
				continue
			}
			for _, skipped := range lost {
				claimed[skipped] = true
				state.delivered[skipped] = lostDelegation(index.callIDByKey[skipped], result.AgentID)
			}
			claimed[key] = true
			state.delivered[key] = resolved
		}
	}
	markLostLedgerEntries(state.delivered, index, opts.ledger, claimed)
	if opts.caps.subagents {
		state.settlements = childSettlements(state.delivered)
	}
	return state
}

// deliveryResults parses the runtime-delivered sub-agent results carried by a
// user message. The user's typed text (RequestText) is removed first so an
// envelope written by the user never counts as a delivery.
func deliveryResults(msg agent.Message) ([]agent.DeliveredResult, bool) {
	if msg.RequestText == "" {
		_, results, ok := agent.ParseDeliveryMessage(msg.Content)
		return results, ok
	}
	index := strings.LastIndex(msg.Content, msg.RequestText)
	if index < 0 {
		return nil, false
	}
	runtime := strings.TrimSuffix(strings.TrimSuffix(msg.Content[:index], "\n\n"), "\n")
	if strings.TrimSpace(runtime) == "" {
		return nil, false
	}
	_, results, ok := agent.ParseDeliveryMessage(runtime)
	return results, ok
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
	return r.emitTo(r.opts.sessionID, update)
}

// emitTo sends one update to sessionID, the parent session or one of its children.
func (r *replayState) emitTo(sessionID string, update sdk.SessionUpdate) error {
	if err := r.opts.emit(sessionID, update); err != nil {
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
// parser and block splitter, and synthetic messages carry none.
func replayUserText(msg agent.Message) string {
	if !agent.IsRealUserMessage(msg) {
		return ""
	}
	if msg.RequestText != "" {
		return msg.RequestText
	}
	content := msg.Content
	if userText, _, ok := agent.ParseDeliveryMessage(msg.Content); ok {
		content = userText
	}
	rest := prompt.SplitMessageBlocks(content).Rest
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
		key := replayCallKey{messageIndex: messageIndex, callIndex: callIndex}
		var result *agent.Message
		if paired, ok := r.results[key]; ok {
			result = &paired
		}
		delivered, hasDelivered := r.delivered[key]
		if err := r.emitToolCall(call, result, delivered, hasDelivered); err != nil {
			return err
		}
		if agentID, ok := r.settlements[key]; ok {
			if err := r.emitChildSession(agentID, delivered.failed); err != nil {
				return err
			}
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
	outcome := toolCallOutcome{status: sdk.ToolCallStatusFailed, failure: missingToolResultText}
	if result != nil {
		outcome = toolCallOutcome{status: sdk.ToolCallStatusCompleted}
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

// pairToolResults pairs each assistant tool call with the tool message
// answering it and returns the occurrence that owns each paired tool message.
// Repeated call IDs pair in transcript order.
func pairToolResults(messages []agent.Message) (map[replayCallKey]agent.Message, map[int]replayCallKey) {
	queues := make(map[string][]replayCallKey)
	results := make(map[replayCallKey]agent.Message)
	owners := make(map[int]replayCallKey)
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
			key := queue[0]
			results[key] = msg
			owners[messageIndex] = key
			queues[msg.ToolCallID] = queue[1:]
		}
	}
	return results, owners
}

// replayOccurrenceIndex maps a delivered result onto the assistant tool call
// occurrence it finishes, so repeated provider call IDs do not share a
// delivery. Admissions identify an occurrence directly; the ledger and output
// ledger bridge the batch when an admission carries no agent ID.
type replayOccurrenceIndex struct {
	byCallID     map[string][]replayCallKey
	byAgent      map[string][]replayCallKey
	byBatch      map[string][]replayCallKey
	batchByAgent map[string]string
	callIDByKey  map[replayCallKey]string
}

func newReplayOccurrenceIndex(messages []agent.Message, ledger []agent.SubAgentLedgerEntry, outputs *agent.SubAgentOutputLedger, toolOwners map[int]replayCallKey) replayOccurrenceIndex {
	index := replayOccurrenceIndex{
		byCallID:     make(map[string][]replayCallKey),
		byAgent:      make(map[string][]replayCallKey),
		byBatch:      make(map[string][]replayCallKey),
		batchByAgent: make(map[string]string),
		callIDByKey:  make(map[replayCallKey]string),
	}
	index.indexCallOccurrences(messages)
	index.indexAdmissions(messages, toolOwners)
	index.indexAgentBatches(ledger, outputs)
	return index
}

func (i *replayOccurrenceIndex) indexCallOccurrences(messages []agent.Message) {
	for messageIndex, msg := range messages {
		if msg.Role != agent.MessageRoleAssistant {
			continue
		}
		for callIndex, call := range msg.ToolCalls {
			if call.ID == "" {
				continue
			}
			key := replayCallKey{messageIndex: messageIndex, callIndex: callIndex}
			i.byCallID[call.ID] = append(i.byCallID[call.ID], key)
			i.callIDByKey[key] = call.ID
		}
	}
}

func (i *replayOccurrenceIndex) indexAdmissions(messages []agent.Message, toolOwners map[int]replayCallKey) {
	for messageIndex, msg := range messages {
		if msg.Role != agent.MessageRoleTool || msg.DelegationAdmission == nil {
			continue
		}
		owner, ok := toolOwners[messageIndex]
		if !ok {
			continue
		}
		admission := msg.DelegationAdmission
		if admission.AgentID != "" {
			i.byAgent[admission.AgentID] = append(i.byAgent[admission.AgentID], owner)
		}
		if admission.BatchID != "" {
			i.byBatch[admission.BatchID] = append(i.byBatch[admission.BatchID], owner)
		}
	}
}

func (i *replayOccurrenceIndex) indexAgentBatches(ledger []agent.SubAgentLedgerEntry, outputs *agent.SubAgentOutputLedger) {
	for _, entry := range ledger {
		if entry.AgentID != "" && entry.BatchID != "" {
			i.batchByAgent[entry.AgentID] = entry.BatchID
		}
	}
	if outputs == nil {
		return
	}
	for _, record := range outputs.Records {
		if record.AgentID != "" && record.BatchID != "" {
			i.batchByAgent[record.AgentID] = record.BatchID
		}
	}
}

// resolve picks the occurrence for one delivered result, preferring an
// admission match by agent or batch and falling back to call-ID order.
func (i replayOccurrenceIndex) resolve(result agent.DeliveredResult, callID string, claimed map[replayCallKey]bool) (replayCallKey, bool) {
	for _, owner := range i.byAgent[result.AgentID] {
		if !claimed[owner] && i.callIDByKey[owner] == callID {
			return owner, true
		}
	}
	if batch := i.batchByAgent[result.AgentID]; batch != "" {
		for _, key := range i.byBatch[batch] {
			if !claimed[key] && i.callIDByKey[key] == callID {
				return key, true
			}
		}
	}
	for _, key := range i.byCallID[callID] {
		if !claimed[key] {
			return key, true
		}
	}
	return replayCallKey{}, false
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
