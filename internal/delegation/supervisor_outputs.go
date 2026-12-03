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
// published to the parent, and stays pending until then. Its Runs history
// records every started run: the sequence the child session allocated, the
// request that started it, the terminal status, and, for a delivered complete
// result, the exact output the parent got.
//
// Lock order: driver code calls supervisor methods (s.mu), and starting a run
// takes the session store lock while s.mu is held. Session store methods never
// call the supervisor, so that is the only direction. Supervisor code never
// calls the driver while holding s.mu; completions reach the sink through
// postList.deliver() after the unlock. Keep that direction.

// recordAcceptedLocked writes the pending output record for a job that has
// just been registered. It must run with Supervisor.mu held, in the same
// section that stores the job in s.jobs. A job without a group scope, or one
// whose scope is already gone, records nothing. Each accepted record gets a
// fresh run generation so a superseded run's delivery cannot publish over it.
//
// The record keeps the started-run history of the previous record: only the
// mirror describes the run about to start. Pending runs of that history can no
// longer publish once the generation moves on, so they are marked discarded.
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
	record := agent.SubAgentOutput{
		AgentID:   state.job.AgentID,
		AgentType: string(state.job.AgentType),
		Status:    agent.SubAgentOutputPending,
		Objective: state.job.Objective,
		BatchID:   state.job.BatchID,
		Origin:    s.origin,
	}
	if previous, ok := scope.outputs[state.job.AgentID]; ok {
		record.Runs = slices.Clone(previous.Runs)
		record.CancelledBeforeStart = previous.CancelledBeforeStart
	}
	discardPendingRuns(record.Runs)
	scope.outputs[state.job.AgentID] = record
}

// discardPendingRuns closes history entries whose completion can no longer be
// recorded, because their run generation is gone.
func discardPendingRuns(runs []agent.SubAgentRun) {
	for i := range runs {
		if runs[i].Status == agent.SubAgentOutputPending {
			runs[i].Status = agent.SubAgentOutputDiscarded
		}
	}
}

// ownedOutputRecordLocked returns the record this job's accepted run may still
// write, and false when the job recorded nothing, its scope is gone, or a newer
// accepted run or a seed replaced its generation.
func (s *Supervisor) ownedOutputRecordLocked(state *jobState) (agent.SubAgentOutput, bool) {
	if state.outputRun == 0 {
		return agent.SubAgentOutput{}, false
	}
	scope := s.scopes[state.job.GroupScope]
	if scope == nil || scope.outputRuns[state.job.AgentID] != state.outputRun {
		return agent.SubAgentOutput{}, false
	}
	record, ok := scope.outputs[state.job.AgentID]
	return record, ok
}

// storeOutputRecordLocked writes back a record returned by
// ownedOutputRecordLocked in the same locked section.
func (s *Supervisor) storeOutputRecordLocked(state *jobState, record agent.SubAgentOutput) {
	if scope := s.scopes[state.job.GroupScope]; scope != nil {
		scope.outputs[state.job.AgentID] = record
	}
}

// startOutputRunLocked appends the history entry of a run that has just
// started, which is the supervisor dequeuing the job for execution: a cancel
// that arrives before the Execute hook runs closes this run instead of counting
// as a cancellation before start. The run sequence comes from the child session
// store, so runs of a session shared by live forks keep their shared numbering
// and gaps. A job without a stored session (an initial delegation) continues
// its record's own history. Nothing is recorded for a generation a newer accept
// or a seed has already superseded, but the session sequence is still consumed.
func (s *Supervisor) startOutputRunLocked(state *jobState) {
	if state.job.StartRun != nil {
		state.runSeq, _ = state.job.StartRun()
	}
	record, ok := s.ownedOutputRecordLocked(state)
	if !ok {
		return
	}
	if state.runSeq == 0 {
		state.runSeq = 1
		for _, run := range record.Runs {
			state.runSeq = max(state.runSeq, run.Seq+1)
		}
	}
	record.Runs = append(record.Runs, agent.SubAgentRun{
		Seq:         state.runSeq,
		Message:     state.job.Message,
		ContextFrom: slices.Clone(state.job.ContextFrom),
		Status:      agent.SubAgentOutputPending,
	})
	s.storeOutputRecordLocked(state, record)
}

// publishDeliveredLocked publishes the completion of a job the parent has
// received: the record mirror takes the completion status and, for a complete
// result, the exact output the parent got, and the run entry takes the same
// terminal status. A missing record or scope is a no-op, so a record stays
// pending when its scope is deleted first. The latest accepted run of an agent
// ID publishes: clearing a run does not revoke it, but a newer accepted run
// supersedes it, and a re-seeded scope drops every pending generation.
func (s *Supervisor) publishDeliveredLocked(state *jobState) {
	if state.completion == nil {
		return
	}
	record, ok := s.ownedOutputRecordLocked(state)
	if !ok {
		return
	}
	record.Status = state.completion.Status
	if record.Status == agent.SubAgentOutputComplete {
		record.Output = state.finalOutput
	}
	publishRun(record.Runs, state.runSeq, state.completion.Status, state.finalOutput)
	s.storeOutputRecordLocked(state, record)
}

// publishRun closes the history entry of a delivered run. Publishing is
// idempotent: an entry that already left pending keeps what it recorded, and a
// run that never started (cancelled while queued) has no entry to close. Only
// a complete run stores output, so history never holds undelivered text.
func publishRun(runs []agent.SubAgentRun, seq uint64, status, output string) {
	if seq == 0 {
		return
	}
	for i := range runs {
		if runs[i].Seq != seq || runs[i].Status != agent.SubAgentOutputPending {
			continue
		}
		runs[i].Status = status
		if status == agent.SubAgentOutputComplete {
			runs[i].Output = output
		}
		return
	}
}

// recordCancelledBeforeStartLocked records an accepted run cancelled while
// still queued. It started nothing, so it leaves no history entry and stores no
// message text; a bounded counter records how many such cancellations this
// agent has accumulated. The mirror stays pending until the parent receives the
// completion, like every other terminal status: an undelivered cancellation is
// not a result the record can show.
func (s *Supervisor) recordCancelledBeforeStartLocked(state *jobState) {
	record, ok := s.ownedOutputRecordLocked(state)
	if !ok {
		return
	}
	record.CancelledBeforeStart++
	s.storeOutputRecordLocked(state, record)
}

// discardClearedOutputLocked closes the history of a completion a clear drops.
// The job is acknowledged and pruned, so no later delivery can publish it,
// whether a group held the completion or it was already routed to a sink that
// may still deliver it. A started run becomes discarded; a run that never
// started leaves no history entry, so its mirror takes the terminal status
// instead of staying pending. The mirror of a discarded run stays unchanged, as
// it does for any other run that never delivered.
func (s *Supervisor) discardClearedOutputLocked(state *jobState) {
	record, ok := s.ownedOutputRecordLocked(state)
	if !ok {
		return
	}
	if state.runSeq == 0 {
		if state.completion != nil {
			record.Status = state.completion.Status
			record.Output = ""
		}
		s.storeOutputRecordLocked(state, record)
		return
	}
	for i := range record.Runs {
		if record.Runs[i].Seq != state.runSeq || record.Runs[i].Status != agent.SubAgentOutputPending {
			continue
		}
		record.Runs[i].Status = agent.SubAgentOutputDiscarded
		s.storeOutputRecordLocked(state, record)
		return
	}
}

// maxEligibleResults caps the eligible result list reported to the model.
const maxEligibleResults = 20

// refFailureKind classifies a rejected context_from reference. The constant
// order is the order resolveOutputs reports the checks, which refVerdict
// shares.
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

// refVerdict is the shared eligibility verdict for a context_from reference:
// whether the scope lets the parent reference it, and why not when it does
// not. Resolution reports the verdict as a refFailure and adds the duplicate
// and unknown checks, which judge the listed IDs rather than a scope record.
// The constant order is the order the checks apply, which resolution keeps
// when it reports the failure.
type refVerdict int

const (
	// refVerdictEligible marks a record holding a delivered complete response
	// with output, so the parent can reference it.
	refVerdictEligible refVerdict = iota
	// refVerdictSelf marks a follow_up naming its own agent ID.
	refVerdictSelf
	// refVerdictUnacked marks an ID whose job in this scope has not been
	// acknowledged by the parent, so the parent cannot hold its result yet.
	refVerdictUnacked
	// refVerdictPending marks a record whose latest run has not delivered.
	refVerdictPending
	// refVerdictSameBatch marks a record the current tool batch produced, even
	// when that run failed.
	refVerdictSameBatch
	// refVerdictNotInheritable marks a record without a delivered complete
	// response with output.
	refVerdictNotInheritable
)

// classifyOutputRef returns the shared eligibility verdict for agentID's record
// in the scope, so resolution and the eligible result list apply the same
// exclusions. A missing record still gets a verdict: self and unacked judge the
// ID and the scope, while the record checks read the zero record's empty status
// and batch, so only the caller can turn a missing record into a rejection.
func classifyOutputRef(agentID string, record agent.SubAgentOutput, jobs map[string]*jobState, scope, batchID, selfID string) refVerdict {
	if agentID == selfID {
		return refVerdictSelf
	}
	if state := jobs[agentID]; state != nil && !state.acked && state.job.GroupScope == scope {
		return refVerdictUnacked
	}
	if outputRecordStatus(record) == agent.SubAgentOutputPending {
		return refVerdictPending
	}
	if record.BatchID != "" && record.BatchID == batchID {
		return refVerdictSameBatch
	}
	if !outputRecordInheritable(record) {
		return refVerdictNotInheritable
	}
	return refVerdictEligible
}

// resolveOutputs resolves context_from references in listed order against one
// conversation scope. It classifies each ID with the first matching check
// (duplicate, self, unacked, unknown, then the classifyOutputRef verdicts
// pending, sameBatch, notComplete, emptyOutput) and returns the resolved
// records in listed order, every failure, and the newest eligible results in
// scope for error guidance. The eligible results are only computed for a
// rejection, the only case that reports them.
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
		// Self and unacked judge the ID, so they outrank the unknown check; the
		// record verdicts only describe a record the scope holds.
		verdict := classifyOutputRef(id, record, jobs, scope, batchID, selfID)
		switch {
		case verdict == refVerdictSelf:
			failures = append(failures, refFailure{ID: id, Kind: refFailureSelf})
		case verdict == refVerdictUnacked:
			failures = append(failures, refFailure{ID: id, Kind: refFailureUnacked})
		case !exists:
			failures = append(failures, refFailure{ID: id, Kind: refFailureUnknown})
		case verdict == refVerdictPending:
			failures = append(failures, refFailure{ID: id, Kind: refFailurePending})
		case verdict == refVerdictSameBatch:
			failures = append(failures, refFailure{ID: id, Kind: refFailureSameBatch})
		case verdict == refVerdictEligible:
			ok = append(ok, record.Clone())
		case outputRecordStatus(record) == agent.SubAgentOutputComplete:
			failures = append(failures, refFailure{ID: id, Kind: refFailureEmptyOutput})
		default:
			failures = append(failures, refFailure{ID: id, Kind: refFailureNotComplete, Status: outputRecordStatus(record)})
		}
	}
	if len(failures) > 0 {
		return ok, failures, eligibleOutputs(records, jobs, scope, batchID, selfID)
	}
	return ok, failures, nil
}

// eligibleOutputs returns the newest results of the scope the receiver could
// reference, newest first, capped at maxEligibleResults. It applies the same
// classifyOutputRef verdict as resolution, so a record qualifies exactly when
// resolution accepts it: it holds a delivered complete response with output,
// even if a later run ended failed, partial, cancelled, lost or discarded, and
// no exclusion verdict applies. Records without a parsed sequence count as
// oldest, so the cap drops them before any parsed result. The returned records
// are deep copies, like the resolved ones, so callers cannot reach the store
// through their run history.
func eligibleOutputs(records map[string]agent.SubAgentOutput, jobs map[string]*jobState, scope, batchID, selfID string) []agent.SubAgentOutput {
	eligible := make([]agent.SubAgentOutput, 0, len(records))
	for _, record := range records {
		if classifyOutputRef(record.AgentID, record, jobs, scope, batchID, selfID) != refVerdictEligible {
			continue
		}
		eligible = append(eligible, record)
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
// ledger and raises the agent ID counter to the highest sequence the ledger
// holds. It is meant for a newly opened scope before any job is accepted;
// seeding a scope that already holds live records replaces them. An unknown
// scope still advances the counter, and the counter never moves backwards.
//
// A seeded record left pending belonged to a process that no longer exists, so
// it takes agent.SubAgentOutputLost, the status LostSubAgentCompletion
// delivers, with no output; its metadata and run history are kept, and a
// pending run entry becomes lost the same way. A
// seeded scope has no live run generations, so nothing can publish the record
// until a new run of the same agent ID is accepted, which supersedes it.
func (s *Supervisor) SeedSubAgentOutputs(scope string, l agent.SubAgentOutputLedger) {
	s.mu.Lock()
	if state := s.scopes[scope]; state != nil {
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
		records = append(records, record.Clone())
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
