package delegation

import (
	"github.com/luispabon/steiner/internal/evt"
)

// jobOccurrence is the delegation occurrence identity of a supervised job.
func jobOccurrence(job ChildJob) evt.DelegationOccurrence {
	return evt.DelegationOccurrence{CallID: job.ParentCallID, BatchID: job.BatchID, AgentID: job.AgentID}
}

// specOccurrence is the delegation occurrence identity of a child spec.
func specOccurrence(spec Spec) evt.DelegationOccurrence {
	return evt.DelegationOccurrence{CallID: spec.ParentCallID, BatchID: spec.BatchID, AgentID: spec.AgentID}
}
