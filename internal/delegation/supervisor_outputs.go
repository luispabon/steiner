package delegation

import (
	"slices"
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

// maxEligibleResults caps the eligible result list reported to the model.
const maxEligibleResults = 20

// refFailureKind classifies a rejected context_from reference. The constant
// order is the order resolveOutputs applies the checks.
type refFailureKind int

const (
	// refFailureDuplicate marks an ID listed more than once.
	refFailureDuplicate refFailureKind = iota
	// refFailureSelf marks a follow_up naming its own agent ID.
	refFailureSelf
	// refFailureUnacked marks an ID whose job in this scope has not been
	// acknowledged by the parent, so the parent cannot hold its result yet.
	refFailureUnacked
	// refFailureUnknown marks an ID with no record in the conversation scope.
	refFailureUnknown
	// refFailurePending marks a record whose latest run has not delivered.
	refFailurePending
	// refFailureNotComplete marks a record that ended in another status.
	refFailureNotComplete
	// refFailureSameBatch marks a result produced by the current tool batch.
	refFailureSameBatch
	// refFailureEmptyOutput marks a complete record with no output text.
	refFailureEmptyOutput
)

// refFailure is one rejected context_from reference, in listed order.
type refFailure struct {
	ID     string
	Kind   refFailureKind
	Status string
}

// resolveOutputs resolves context_from references in listed order against one
// conversation scope. It classifies each ID with the first matching check
// (duplicate, self, unacked, unknown, pending, notComplete, sameBatch,
// emptyOutput) and returns the eligible records in listed order, every
// failure, and the newest eligible results in scope for error guidance. The
// returned records are copies; callers cannot reach the store through them.
func (s *Supervisor) resolveOutputs(scope, batchID, selfID string, ids []string) (ok []agent.SubAgentOutput, failures []refFailure, eligible []agent.SubAgentOutput) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var records map[string]agent.SubAgentOutput
	if state := s.scopes[scope]; state != nil {
		records = state.outputs
	}
	return resolveOutputsLocked(scope, batchID, selfID, ids, s.jobs, records)
}

// resolveOutputsLocked is the lock-free core of resolveOutputs. A nil jobs or
// records map resolves every ID as unknown, which is how a handler without a
// supervisor or conversation scope reports references.
func resolveOutputsLocked(scope, batchID, selfID string, ids []string, jobs map[string]*jobState, records map[string]agent.SubAgentOutput) (ok []agent.SubAgentOutput, failures []refFailure, eligible []agent.SubAgentOutput) {
	seen := make(map[string]struct{}, len(ids))
	for _, id := range ids {
		if _, duplicate := seen[id]; duplicate {
			failures = append(failures, refFailure{ID: id, Kind: refFailureDuplicate})
			continue
		}
		seen[id] = struct{}{}
		if id == selfID {
			failures = append(failures, refFailure{ID: id, Kind: refFailureSelf})
			continue
		}
		if state := jobs[id]; state != nil && !state.acked && state.job.GroupScope == scope {
			failures = append(failures, refFailure{ID: id, Kind: refFailureUnacked})
			continue
		}
		record, exists := records[id]
		if !exists {
			failures = append(failures, refFailure{ID: id, Kind: refFailureUnknown})
			continue
		}
		switch {
		case record.Status == agent.SubAgentOutputPending:
			failures = append(failures, refFailure{ID: id, Kind: refFailurePending})
		case record.Status != string(StatusComplete):
			failures = append(failures, refFailure{ID: id, Kind: refFailureNotComplete, Status: record.Status})
		case record.BatchID != "" && record.BatchID == batchID:
			failures = append(failures, refFailure{ID: id, Kind: refFailureSameBatch})
		case record.Output == "":
			failures = append(failures, refFailure{ID: id, Kind: refFailureEmptyOutput})
		default:
			ok = append(ok, record)
		}
	}
	return ok, failures, eligibleOutputs(records, batchID, selfID)
}

// eligibleOutputs returns the newest complete, non-empty results of the scope
// that the receiver could reference, newest first, capped at
// maxEligibleResults. It excludes the caller's own record and, mirroring
// classification, a result the current batch produced only when both batch IDs
// are non-empty and equal. Records without a parsed sequence count as oldest,
// so the cap drops them before any parsed result.
func eligibleOutputs(records map[string]agent.SubAgentOutput, batchID, selfID string) []agent.SubAgentOutput {
	eligible := make([]agent.SubAgentOutput, 0, len(records))
	for _, record := range records {
		if record.AgentID == selfID {
			continue
		}
		if record.BatchID != "" && record.BatchID == batchID {
			continue
		}
		if record.Status == string(StatusComplete) && record.Output != "" {
			eligible = append(eligible, record)
		}
	}
	sort.Slice(eligible, func(i, j int) bool {
		iSeq, iOK := ParseAgentSeq(eligible[i].AgentID)
		jSeq, jOK := ParseAgentSeq(eligible[j].AgentID)
		switch {
		case iOK && jOK:
			return iSeq < jSeq
		case iOK != jOK:
			return !iOK
		default:
			return eligible[i].AgentID < eligible[j].AgentID
		}
	})
	if len(eligible) > maxEligibleResults {
		eligible = eligible[len(eligible)-maxEligibleResults:]
	}
	slices.Reverse(eligible)
	return eligible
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
