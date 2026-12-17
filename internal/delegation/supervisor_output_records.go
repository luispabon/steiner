package delegation

import (
	"slices"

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
