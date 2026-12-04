package agent

import "slices"

// SubAgentOutputLedgerVersion is the current SubAgentOutputLedger format version.
const SubAgentOutputLedgerVersion = 1

// SubAgentOutputPending is the status of a sub-agent whose output has not been
// recorded yet.
const SubAgentOutputPending = "pending"

// SubAgentOutputComplete is the status of a sub-agent that finished
// successfully and whose output was recorded.
const SubAgentOutputComplete = "complete"

// SubAgentOutputLost is the status of a sub-agent whose supervising process is
// gone before its output was published.
const SubAgentOutputLost = "lost"

// SubAgentOutputDiscarded is the status of a started run whose completion can
// no longer be recorded: a clear dropped it while a group held it, or a newer
// accepted run superseded it. It appears only on run history entries, never as
// a record status.
const SubAgentOutputDiscarded = "discarded"

// SubAgentRun is one started run of a delegated child, in start order.
//
// Seq is the run sequence the child session allocated at start; it is
// independent of the follow-up count, so a gap marks a run that started on
// another live branch of a shared session. Message is the exact follow-up
// message that started the run, empty for an initial delegation, and
// ContextFrom lists the agent IDs the request referenced. Status is
// SubAgentOutputPending until the parent receives the run's result, then the
// completion status. Output holds only a delivered complete result, so a run
// never carries text the parent did not get.
type SubAgentRun struct {
	Seq         uint64   `json:"seq"`
	Message     string   `json:"message,omitempty"`
	ContextFrom []string `json:"context_from,omitempty"`
	Status      string   `json:"status"`
	Output      string   `json:"output,omitempty"`
}

// SubAgentOutput is one recorded sub-agent output entry. Status, Output and
// BatchID mirror the latest accepted run for readers that predate Runs; a
// record from an older ledger has no Runs and the mirror is the whole story.
// Runs is the chronological history of started runs and CancelledBeforeStart
// counts accepted runs cancelled before they ran, which leave no history entry
// so they store no message text.
type SubAgentOutput struct {
	AgentID              string        `json:"agent_id"`
	AgentType            string        `json:"agent_type"`
	Status               string        `json:"status"`
	Objective            string        `json:"objective,omitempty"`
	BatchID              string        `json:"batch_id,omitempty"`
	Origin               string        `json:"origin,omitempty"`
	Output               string        `json:"output,omitempty"`
	Runs                 []SubAgentRun `json:"runs,omitempty"`
	CancelledBeforeStart int           `json:"cancelled_before_start,omitempty"`
}

// Clone returns an independent copy of the record, including its run history
// and every run's referenced IDs. A nil Runs slice stays nil.
func (o SubAgentOutput) Clone() SubAgentOutput {
	out := o
	out.Runs = slices.Clone(o.Runs)
	for i := range out.Runs {
		out.Runs[i].ContextFrom = slices.Clone(o.Runs[i].ContextFrom)
	}
	return out
}

// SubAgentOutputLedger is the durable set of sub-agent outputs for one session.
type SubAgentOutputLedger struct {
	Version      int              `json:"version"`
	LastAgentSeq uint64           `json:"last_agent_seq"`
	Records      []SubAgentOutput `json:"records,omitempty"`
}

// Clone returns an independent copy of the ledger. A nil Records slice stays
// nil in the clone.
func (l SubAgentOutputLedger) Clone() SubAgentOutputLedger {
	out := SubAgentOutputLedger{Version: l.Version, LastAgentSeq: l.LastAgentSeq}
	out.Records = slices.Clone(l.Records)
	for i := range out.Records {
		out.Records[i] = out.Records[i].Clone()
	}
	return out
}

// CloneSubAgentOutputLedger returns a cloned ledger, or nil for a nil ledger.
func CloneSubAgentOutputLedger(l *SubAgentOutputLedger) *SubAgentOutputLedger {
	if l == nil {
		return nil
	}
	clone := l.Clone()
	return &clone
}
