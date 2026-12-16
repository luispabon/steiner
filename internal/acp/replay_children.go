package acp

import (
	sdk "github.com/caelis-labs/acp-go-sdk"

	"github.com/luispabon/steiner/internal/agent"
	"github.com/luispabon/steiner/internal/output"
)

// childTitleRunes bounds a child title to the live delegation task preview length.
const childTitleRunes = 120

// before reports whether k comes before o in transcript order.
func (k replayCallKey) before(o replayCallKey) bool {
	if k.messageIndex != o.messageIndex {
		return k.messageIndex < o.messageIndex
	}
	return k.callIndex < o.callIndex
}

// childSettlements maps the last delegation occurrence of each child, in
// transcript order, to the child's agent ID. A follow_up reuses its child, so
// the child's final state and output replay once, after that occurrence.
func childSettlements(delivered map[replayCallKey]delegationResult) map[replayCallKey]string {
	last := make(map[string]replayCallKey)
	for key, result := range delivered {
		if result.agentID == "" {
			continue
		}
		if prev, ok := last[result.agentID]; !ok || prev.before(key) {
			last[result.agentID] = key
		}
	}
	settlements := make(map[replayCallKey]string, len(last))
	for agentID, key := range last {
		settlements[key] = agentID
	}
	return settlements
}

// emitChildSession replays one child after its delegation call: the final state
// on the parent session, then the recorded output on the child session. Child
// transcripts are live-only, so no other child traffic replays.
func (r *replayState) emitChildSession(agentID string, failed bool) error {
	childID := r.opts.sessionID + ":" + agentID
	record := subAgentOutputFor(r.opts.outputs, agentID)
	title := output.TruncateWithEllipsis(record.Objective, childTitleRunes)
	if title == "" {
		// A child without a recorded objective, such as a lost one, still needs a title.
		title = "Sub-agent " + agentID
	}
	if err := r.emit(subagentSessionUpdate(childID, title, idleStateUpdate(failed))); err != nil {
		return err
	}
	if record.Output == "" {
		return nil
	}
	return r.emitTo(childID, sdk.UpdateAgentMessageText(record.Output))
}

// subAgentOutputFor returns the output record for agentID, or the zero record
// when the ledger has none.
func subAgentOutputFor(outputs *agent.SubAgentOutputLedger, agentID string) agent.SubAgentOutput {
	if outputs == nil {
		return agent.SubAgentOutput{}
	}
	for _, record := range outputs.Records {
		if record.AgentID == agentID {
			return record
		}
	}
	return agent.SubAgentOutput{}
}
