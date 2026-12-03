package delegation

import (
	"sort"

	"github.com/luispabon/steiner/internal/agent"
)

// Sub-agent output records live on the conversation-scoped delegation state
// (delegationGroupScope.outputs), so a scope key alone selects them and a
// record disappears with its scope. A record is written when a job is
// accepted, keeps the child's final status and output when the result is
// published to the parent, and stays pending until then.
//
// Lock order: driver code calls supervisor methods (s.mu), but supervisor code
// never calls the driver while holding s.mu; completions reach the sink through
// postList.deliver() after the unlock. Keep that direction.

// recordAcceptedLocked writes the pending output record for a job that has
// just been registered. It must run with Supervisor.mu held, in the same
// section that stores the job in s.jobs. A job without a group scope, or one
// whose scope is already gone, records nothing. Each accepted record gets a
// fresh run generation so a superseded run's delivery cannot publish over it.
func (s *Supervisor) recordAcceptedLocked(state *jobState) {
	if state.job.GroupScope == "" {
		return
	}
	scope := s.scopes[state.job.GroupScope]
	if scope == nil {
		return
	}
	s.outputRunSeq++
	state.outputRun = s.outputRunSeq
	scope.outputRuns[state.job.AgentID] = state.outputRun
	scope.outputs[state.job.AgentID] = agent.SubAgentOutput{
		AgentID:   state.job.AgentID,
		AgentType: string(state.job.AgentType),
		Status:    agent.SubAgentOutputPending,
		Objective: state.job.Objective,
		BatchID:   state.job.BatchID,
		Origin:    s.origin,
	}
}

// publishDeliveredLocked publishes the completion of a job the parent has
// received: the record takes the completion status and, for a complete
// result, the exact output the parent got. A missing record or scope is a
// no-op, so a record stays pending when its scope is deleted first. The latest
// accepted run of an agent ID publishes: clearing a run does not revoke it, but
// a newer accepted run supersedes it, and a re-seeded scope drops every pending
// generation.
func (s *Supervisor) publishDeliveredLocked(state *jobState) {
	if state.completion == nil || state.outputRun == 0 {
		return
	}
	scope := s.scopes[state.job.GroupScope]
	if scope == nil || scope.outputRuns[state.job.AgentID] != state.outputRun {
		return
	}
	record, ok := scope.outputs[state.job.AgentID]
	if !ok {
		return
	}
	record.Status = state.completion.Status
	if record.Status == string(StatusComplete) {
		record.Output = state.finalOutput
	}
	scope.outputs[state.job.AgentID] = record
}

// ownsAgent reports whether the conversation scope holds an output record for
// agentID that this supervisor process accepted. Records of another process
// keep their foreign origin, so only a child started here is resumable.
func (s *Supervisor) ownsAgent(scope, id string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	state := s.scopes[scope]
	if state == nil {
		return false
	}
	record, ok := state.outputs[id]
	return ok && record.Origin == s.origin
}

// seededLostStatus is the status a seeded pending record takes: the child's
// supervising process is gone, so the host delivers it as lost
// (agent.LostSubAgentCompletion) and the record must match that vocabulary.
var seededLostStatus = agent.LostSubAgentCompletion(agent.SubAgentLedgerEntry{}).Status

// SeedSubAgentOutputs replaces the records of a live scope with the persisted
// ledger and raises the agent ID counter to the highest sequence the ledger
// holds. It is meant for a newly opened scope before any job is accepted;
// seeding a scope that already holds live records replaces them. An unknown
// scope still advances the counter, and the counter never moves backwards.
//
// A seeded record left pending belonged to a process that no longer exists, so
// it takes the lost completion status with no output; its metadata is kept. A
// seeded scope has no live run generations, so nothing can publish the record
// until a new run of the same agent ID is accepted, which supersedes it.
func (s *Supervisor) SeedSubAgentOutputs(scope string, l agent.SubAgentOutputLedger) {
	s.mu.Lock()
	if state := s.scopes[scope]; state != nil {
		state.outputs = make(map[string]agent.SubAgentOutput, len(l.Records))
		state.outputRuns = make(map[string]uint64)
		for _, record := range l.Records {
			if record.Status == agent.SubAgentOutputPending {
				record.Status = seededLostStatus
				record.Output = ""
			}
			state.outputs[record.AgentID] = record
		}
	}
	floor := l.LastAgentSeq
	for _, record := range l.Records {
		if seq, ok := ParseAgentSeq(record.AgentID); ok {
			floor = max(floor, seq)
		}
	}
	advanceAgentCounter(floor)
	s.mu.Unlock()
}

// SnapshotSubAgentOutputs returns a versioned, independent view of the scope's
// records, sorted by agent sequence, and reports ok=false for a scope that is
// unknown or already deleted.
func (s *Supervisor) SnapshotSubAgentOutputs(scope string) (agent.SubAgentOutputLedger, bool) {
	s.mu.Lock()
	state := s.scopes[scope]
	if state == nil {
		s.mu.Unlock()
		return agent.SubAgentOutputLedger{}, false
	}
	records := make([]agent.SubAgentOutput, 0, len(state.outputs))
	for _, record := range state.outputs {
		records = append(records, record)
	}
	last := agentCounter.Load()
	s.mu.Unlock()

	sort.Slice(records, func(i, j int) bool { return outputOrder(records[i].AgentID, records[j].AgentID) })
	return agent.SubAgentOutputLedger{Version: agent.SubAgentOutputLedgerVersion, LastAgentSeq: last, Records: records}, true
}

// outputOrder sorts agent IDs by parsed sequence, keeping unparsable IDs last
// in string order.
func outputOrder(a, b string) bool {
	seqA, okA := ParseAgentSeq(a)
	seqB, okB := ParseAgentSeq(b)
	switch {
	case okA && okB:
		return seqA < seqB
	case okA != okB:
		return okA
	default:
		return a < b
	}
}
