package delegation

import (
	"sort"

	"github.com/luispabon/steiner/internal/agent"
)

// maxEligibleResults caps the eligible result list reported to the model.
const maxEligibleResults = 20

// refFailureKind classifies a context_from reference. refFailureNone marks a
// reference resolution accepts; every other kind is a rejection it reports.
// classifyOutputRef derives self, unacked, pending, sameBatch, emptyOutput and
// notComplete, so they stay shared with the eligible list; resolution adds
// duplicate and unknown, which judge the listed IDs rather than a record.
type refFailureKind int

const (
	// refFailureNone marks a reference resolution accepts.
	refFailureNone refFailureKind = iota
	// refFailureDuplicate marks an ID listed more than once.
	refFailureDuplicate
	// refFailureSelf marks a follow_up naming its own agent ID.
	refFailureSelf
	// refFailureUnacked marks an ID whose job in this scope has not been
	// acknowledged by the parent, so the parent cannot hold its result yet.
	refFailureUnacked
	// refFailureUnknown marks an ID with no record in the conversation scope.
	refFailureUnknown
	// refFailurePending marks a record whose latest run has not delivered.
	refFailurePending
	// refFailureNotComplete marks a record with no delivered complete response
	// whose latest run ended in another status.
	refFailureNotComplete
	// refFailureSameBatch marks a non-pending record whose latest run ran in
	// the current tool batch, even when that run failed.
	refFailureSameBatch
	// refFailureEmptyOutput marks a record with no delivered complete response
	// whose latest run completed with no output text.
	refFailureEmptyOutput
)

// refFailure is one rejected context_from reference, in listed order.
type refFailure struct {
	ID     string
	Kind   refFailureKind
	Status string
}

// classifyOutputRef classifies agentID against the scope for resolution and the
// eligible list, so both apply the same exclusions. It reports the record
// checks in the order resolution reports them: self, unacked, pending, same
// batch, then a record without a delivered complete response, which is empty
// output when its latest run completed and not complete otherwise. Resolution
// adds the duplicate and unknown checks. A missing record still gets a kind,
// because self and unacked judge the ID and the scope, so only the caller can
// reject one as unknown.
func classifyOutputRef(agentID string, record agent.SubAgentOutput, jobs map[string]*jobState, scope, batchID, selfID string) refFailureKind {
	if agentID == selfID {
		return refFailureSelf
	}
	if state := jobs[agentID]; state != nil && !state.acked && state.job.GroupScope == scope {
		return refFailureUnacked
	}
	status := outputRecordStatus(record)
	if status == agent.SubAgentOutputPending {
		return refFailurePending
	}
	if record.BatchID != "" && record.BatchID == batchID {
		return refFailureSameBatch
	}
	if !outputRecordInheritable(record) {
		if status == agent.SubAgentOutputComplete {
			return refFailureEmptyOutput
		}
		return refFailureNotComplete
	}
	return refFailureNone
}

// resolveOutputs resolves context_from references in listed order against one
// conversation scope. It classifies each ID with the first matching check
// (duplicate, self, unacked, unknown, pending, sameBatch, emptyOutput,
// notComplete) and returns the resolved records in listed order, every failure,
// and the newest eligible results in scope for error guidance.
// classifyOutputRef supplies every check but duplicate and unknown. The
// eligible results are only computed for a rejection, the only case that
// reports them.
// A record is resolvable when it holds a delivered complete response with
// output, so a later failed, partial, cancelled, lost or discarded run does not
// make its earlier responses unreferenceable. The returned records are deep
// copies; callers cannot reach the store through their run history.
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
// supervisor or conversation scope reports references. Eligibility is computed
// only when at least one reference failed.
func resolveOutputsLocked(scope, batchID, selfID string, ids []string, jobs map[string]*jobState, records map[string]agent.SubAgentOutput) (ok []agent.SubAgentOutput, failures []refFailure, eligible []agent.SubAgentOutput) {
	seen := make(map[string]struct{}, len(ids))
	for _, id := range ids {
		if _, duplicate := seen[id]; duplicate {
			failures = append(failures, refFailure{ID: id, Kind: refFailureDuplicate})
			continue
		}
		seen[id] = struct{}{}
		record, exists := records[id]
		// A missing ID reaches the classifier with the zero record, where only
		// self and unacked are meaningful: they judge the ID, not the record.
		// Every other kind describes a stored record, and the zero record would
		// classify as notComplete, so !exists must come first.
		kind := classifyOutputRef(id, record, jobs, scope, batchID, selfID)
		switch {
		case kind == refFailureSelf || kind == refFailureUnacked:
			failures = append(failures, refFailure{ID: id, Kind: kind})
		case !exists:
			failures = append(failures, refFailure{ID: id, Kind: refFailureUnknown})
		case kind == refFailureNone:
			ok = append(ok, record.Clone())
		default:
			failure := refFailure{ID: id, Kind: kind}
			if kind == refFailureNotComplete {
				failure.Status = outputRecordStatus(record)
			}
			failures = append(failures, failure)
		}
	}
	if len(failures) > 0 {
		return ok, failures, eligibleOutputs(records, jobs, scope, batchID, selfID)
	}
	return ok, failures, nil
}

// eligibleOutputs returns the newest results of the scope the receiver could
// reference, newest first, capped at maxEligibleResults. It keeps exactly the
// records classifyOutputRef accepts, the same call resolution makes, so a
// record qualifies when it holds a delivered complete response with output,
// even if a later run ended failed, partial, cancelled, lost or discarded.
// Records without a parsed sequence count as oldest, so the cap drops them
// before any parsed result. The returned records are deep copies, like the
// resolved ones, so callers cannot reach the store through their run history.
func eligibleOutputs(records map[string]agent.SubAgentOutput, jobs map[string]*jobState, scope, batchID, selfID string) []agent.SubAgentOutput {
	eligible := make([]agent.SubAgentOutput, 0, len(records))
	for _, record := range records {
		if classifyOutputRef(record.AgentID, record, jobs, scope, batchID, selfID) != refFailureNone {
			continue
		}
		eligible = append(eligible, record)
	}
	// outputOrder orders parsed IDs ascending and unparsable IDs last; newest
	// first keeps that group order with each group reversed.
	sort.Slice(eligible, func(i, j int) bool {
		a, b := eligible[i].AgentID, eligible[j].AgentID
		_, aOK := ParseAgentSeq(a)
		_, bOK := ParseAgentSeq(b)
		if aOK != bOK {
			return outputOrder(a, b)
		}
		return outputOrder(b, a)
	})
	if len(eligible) > maxEligibleResults {
		eligible = eligible[:maxEligibleResults]
	}
	out := make([]agent.SubAgentOutput, len(eligible))
	for i, record := range eligible {
		out[i] = record.Clone()
	}
	return out
}

// outputRecordStatus returns the status of the record's newest started run, or
// the mirror status for a record without run history. A record mirror can stay
// pending after a clear dropped a held run, so the run history is what decides
// whether a run can still deliver.
func outputRecordStatus(record agent.SubAgentOutput) string {
	if len(record.Runs) == 0 {
		return record.Status
	}
	return record.Runs[len(record.Runs)-1].Status
}

// outputRecordInheritable reports whether the record holds a delivered complete
// response with output text, which is what makes its history referenceable. A
// record without run history relies on the mirror; otherwise any complete run
// with output qualifies, so a degraded latest run keeps the earlier responses
// inheritable.
func outputRecordInheritable(record agent.SubAgentOutput) bool {
	if len(record.Runs) == 0 {
		return record.Status == agent.SubAgentOutputComplete && record.Output != ""
	}
	for _, run := range record.Runs {
		if run.Status == agent.SubAgentOutputComplete && run.Output != "" {
			return true
		}
	}
	return false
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

// SeedSubAgentOutputs replaces the records of a live scope with the persisted
// ledger and raises this supervisor's child ID sequence to the highest sequence
// the ledger holds. It is meant for a newly opened scope before any job is
// accepted; seeding a scope that already holds live records replaces them. A
// scope this runtime does not hold keeps no records, so it seeds no sequence
// either: only the epoch that owns the records continues their numbering, and
// the sequence never moves backwards.
//
// A seeded record left pending belonged to a process that no longer exists, so
// it takes agent.SubAgentOutputLost, the status LostSubAgentCompletion
// delivers, with no output; its metadata and run history are kept, and a
// pending run entry becomes lost the same way. A
// seeded scope has no live run generations, so nothing can publish the record
// until a new run of the same agent ID is accepted, which supersedes it.
func (s *Supervisor) SeedSubAgentOutputs(scope string, l agent.SubAgentOutputLedger) {
	s.mu.Lock()
	defer s.mu.Unlock()
	state := s.scopes[scope]
	if state == nil {
		return
	}
	state.outputs = make(map[string]agent.SubAgentOutput, len(l.Records))
	state.outputRuns = make(map[string]uint64)
	for _, record := range l.Records {
		record = record.Clone()
		if record.Status == agent.SubAgentOutputPending {
			record.Status = agent.SubAgentOutputLost
			record.Output = ""
		}
		for i := range record.Runs {
			if record.Runs[i].Status == agent.SubAgentOutputPending {
				record.Runs[i].Status = agent.SubAgentOutputLost
				record.Runs[i].Output = ""
			}
		}
		state.outputs[record.AgentID] = record
	}
	floor := l.LastAgentSeq
	for _, record := range l.Records {
		if seq, ok := ParseAgentSeq(record.AgentID); ok {
			floor = max(floor, seq)
		}
	}
	s.advanceAgentSeqLocked(floor)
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
		records = append(records, record.Clone())
	}
	last := s.agentSeq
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
