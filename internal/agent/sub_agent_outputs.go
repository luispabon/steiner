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

// SubAgentOutput is one recorded sub-agent output entry.
type SubAgentOutput struct {
	AgentID   string `json:"agent_id"`
	AgentType string `json:"agent_type"`
	Status    string `json:"status"`
	Objective string `json:"objective,omitempty"`
	BatchID   string `json:"batch_id,omitempty"`
	Origin    string `json:"origin,omitempty"`
	Output    string `json:"output,omitempty"`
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
