package interactive

import (
	"reflect"
	"strings"
	"testing"

	"github.com/luispabon/steiner/internal/agent"
	"github.com/luispabon/steiner/internal/delegation"
	"github.com/luispabon/steiner/internal/tool"
)

func TestResolveSubAgentOutputsCurrentVersionClones(t *testing.T) {
	saved := &agent.SubAgentOutputLedger{
		Version:      agent.SubAgentOutputLedgerVersion,
		LastAgentSeq: 4,
		Records: []agent.SubAgentOutput{
			{AgentID: "child-4", AgentType: "code", Status: "complete", Output: "first"},
		},
	}

	got, notes := resolveSubAgentOutputs(saved, agent.ConversationLineage{}, nil)
	if got == nil || got == saved {
		t.Fatalf("resolveSubAgentOutputs = %p, want an independent clone", got)
	}
	if notes != nil {
		t.Fatalf("resolveSubAgentOutputs notes = %v, want none", notes)
	}
	if !reflect.DeepEqual(*got, *saved) {
		t.Fatalf("clone = %+v, want %+v", *got, *saved)
	}

	got.Records[0].Output = "changed"
	got.Records = append(got.Records, agent.SubAgentOutput{AgentID: "child-5"})
	if saved.Records[0].Output != "first" || len(saved.Records) != 1 {
		t.Fatalf("clone aliases saved records: %+v", saved.Records)
	}
}

func TestResolveSubAgentOutputsCurrentVersionNilRecords(t *testing.T) {
	saved := &agent.SubAgentOutputLedger{Version: agent.SubAgentOutputLedgerVersion}
	got, notes := resolveSubAgentOutputs(saved, agent.ConversationLineage{}, nil)
	if got == nil {
		t.Fatal("resolveSubAgentOutputs returned nil for a current-version ledger")
	}
	if notes != nil {
		t.Fatalf("resolveSubAgentOutputs notes = %v, want none", notes)
	}
	if got.Records != nil {
		t.Fatalf("records = %v, want nil", got.Records)
	}
}

func TestResolveSubAgentOutputsBackfill(t *testing.T) {
	lineage := agent.ConversationLineage{Generations: []agent.ConversationGeneration{
		{ID: 1, Messages: []agent.Message{
			{Role: agent.MessageRoleTool, DelegationAdmission: &tool.DelegationAdmission{Status: tool.DelegationAdmissionAccepted, AgentID: "child-2"}},
		}},
		{ID: 2, SummaryPrefix: []agent.Message{
			{Role: agent.MessageRoleTool, DelegationAdmission: &tool.DelegationAdmission{Status: tool.DelegationAdmissionAccepted, AgentID: "child-5"}},
		}, Messages: []agent.Message{
			{Role: agent.MessageRoleTool, DelegationAdmission: &tool.DelegationAdmission{Status: tool.DelegationAdmissionAccepted, AgentID: "child-4"}},
		}},
	}}

	tests := []struct {
		name    string
		saved   *agent.SubAgentOutputLedger
		lineage agent.ConversationLineage
		entries []agent.SubAgentLedgerEntry
		want    *agent.SubAgentOutputLedger
	}{
		{
			name: "no saved ledger and no evidence",
			want: nil,
		},
		{
			name:    "legacy lineage admissions across generations",
			lineage: lineage,
			want:    &agent.SubAgentOutputLedger{Version: agent.SubAgentOutputLedgerVersion, LastAgentSeq: 5},
		},
		{
			name:    "legacy ledger entries raise the floor",
			lineage: lineage,
			entries: []agent.SubAgentLedgerEntry{{AgentID: "child-9"}},
			want:    &agent.SubAgentOutputLedger{Version: agent.SubAgentOutputLedgerVersion, LastAgentSeq: 9},
		},
		{
			name:    "legacy entries without lineage",
			entries: []agent.SubAgentLedgerEntry{{AgentID: "child-3"}, {AgentID: "worker-7"}, {AgentID: ""}},
			want:    &agent.SubAgentOutputLedger{Version: agent.SubAgentOutputLedgerVersion, LastAgentSeq: 3},
		},
		{
			name:    "unknown version drops records and stored sequence",
			saved:   &agent.SubAgentOutputLedger{Version: agent.SubAgentOutputLedgerVersion + 1, LastAgentSeq: 9, Records: []agent.SubAgentOutput{{AgentID: "child-9", Status: "complete", Output: "stale"}}},
			lineage: lineage,
			want:    &agent.SubAgentOutputLedger{Version: agent.SubAgentOutputLedgerVersion, LastAgentSeq: 5},
		},
		{
			name:  "unknown version without evidence",
			saved: &agent.SubAgentOutputLedger{Version: 0, LastAgentSeq: 9, Records: []agent.SubAgentOutput{{AgentID: "child-9", Status: "complete", Output: "stale"}}},
			want:  nil,
		},
		{
			name: "rendered envelope text is not parsed",
			lineage: agent.ConversationLineage{Generations: []agent.ConversationGeneration{{ID: 1, Messages: []agent.Message{
				{Role: agent.MessageRoleTool, Content: `{"agent_id":"child-42","status":"complete"}`},
			}}}},
			want: nil,
		},
		{
			name: "non child agent ids are ignored",
			lineage: agent.ConversationLineage{Generations: []agent.ConversationGeneration{{ID: 1, Messages: []agent.Message{
				{Role: agent.MessageRoleTool, DelegationAdmission: &tool.DelegationAdmission{Status: tool.DelegationAdmissionAccepted, AgentID: "child-0"}},
			}}}},
			entries: []agent.SubAgentLedgerEntry{{AgentID: "worker-7"}},
			want:    nil,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, notes := resolveSubAgentOutputs(tt.saved, tt.lineage, tt.entries)
			if !reflect.DeepEqual(got, tt.want) {
				t.Fatalf("resolveSubAgentOutputs = %+v, want %+v", got, tt.want)
			}
			if notes != nil {
				t.Fatalf("resolveSubAgentOutputs notes = %v, want none", notes)
			}
		})
	}
}

func TestResolveSubAgentOutputsUnknownVersionKeepsSavedLedger(t *testing.T) {
	saved := &agent.SubAgentOutputLedger{
		Version:      agent.SubAgentOutputLedgerVersion + 1,
		LastAgentSeq: 3,
		Records:      []agent.SubAgentOutput{{AgentID: "child-3", Status: "complete", Output: "kept"}},
	}
	got, notes := resolveSubAgentOutputs(saved, agent.ConversationLineage{}, nil)
	if got != nil {
		t.Fatalf("resolveSubAgentOutputs = %+v, want nil", got)
	}
	if notes != nil {
		t.Fatalf("resolveSubAgentOutputs notes = %v, want none", notes)
	}
	if saved.Version != agent.SubAgentOutputLedgerVersion+1 || saved.LastAgentSeq != 3 {
		t.Fatalf("saved ledger changed: %+v", *saved)
	}
	if len(saved.Records) != 1 || saved.Records[0].Output != "kept" {
		t.Fatalf("saved records changed: %+v", saved.Records)
	}
}

// TestResolveSubAgentOutputsKeepsValidLifecycleStates covers the record shapes
// the supervisor writes: a malformed-history check must not reject them.
func TestResolveSubAgentOutputsKeepsValidLifecycleStates(t *testing.T) {
	tests := []struct {
		name   string
		record agent.SubAgentOutput
	}{
		{
			name:   "accepted not started",
			record: agent.SubAgentOutput{AgentID: "child-1", Status: agent.SubAgentOutputPending},
		},
		{
			name: "run in flight",
			record: agent.SubAgentOutput{AgentID: "child-1", Status: agent.SubAgentOutputPending, Runs: []agent.SubAgentRun{
				{Seq: 1, Status: agent.SubAgentOutputPending},
			}},
		},
		{
			name: "delivered complete",
			record: agent.SubAgentOutput{AgentID: "child-1", Status: agent.SubAgentOutputComplete, Output: "done", Runs: []agent.SubAgentRun{
				{Seq: 1, Status: agent.SubAgentOutputComplete, Output: "done"},
			}},
		},
		{
			name: "complete run without output",
			record: agent.SubAgentOutput{AgentID: "child-1", Status: agent.SubAgentOutputComplete, Runs: []agent.SubAgentRun{
				{Seq: 1, Status: agent.SubAgentOutputComplete},
			}},
		},
		{
			name: "delivered failed",
			record: agent.SubAgentOutput{AgentID: "child-1", Status: string(delegation.StatusFailed), Runs: []agent.SubAgentRun{
				{Seq: 1, Status: string(delegation.StatusFailed)},
			}},
		},
		{
			name: "delivered partial",
			record: agent.SubAgentOutput{AgentID: "child-1", Status: string(delegation.StatusPartial), Runs: []agent.SubAgentRun{
				{Seq: 1, Status: string(delegation.StatusPartial)},
			}},
		},
		{
			name: "delivered cancelled after start",
			record: agent.SubAgentOutput{AgentID: "child-1", Status: string(delegation.StatusCancelled), Runs: []agent.SubAgentRun{
				{Seq: 1, Status: string(delegation.StatusCancelled)},
			}},
		},
		{
			name: "never-started cancellation over an earlier complete run",
			record: agent.SubAgentOutput{AgentID: "child-1", Status: string(delegation.StatusCancelled), CancelledBeforeStart: 1, Runs: []agent.SubAgentRun{
				{Seq: 1, Status: agent.SubAgentOutputComplete, Output: "done"},
			}},
		},
		{
			name: "pending mirror over a discarded latest run",
			record: agent.SubAgentOutput{AgentID: "child-1", Status: agent.SubAgentOutputPending, Runs: []agent.SubAgentRun{
				{Seq: 1, Status: agent.SubAgentOutputComplete, Output: "done"},
				{Seq: 2, Status: agent.SubAgentOutputDiscarded},
			}},
		},
		{
			name: "seeded pending run becomes lost",
			record: agent.SubAgentOutput{AgentID: "child-1", Status: agent.SubAgentOutputLost, Runs: []agent.SubAgentRun{
				{Seq: 1, Status: agent.SubAgentOutputLost},
			}},
		},
		{
			name: "seeded lost mirror over an earlier complete run",
			record: agent.SubAgentOutput{AgentID: "child-1", Status: agent.SubAgentOutputLost, Runs: []agent.SubAgentRun{
				{Seq: 1, Status: agent.SubAgentOutputComplete, Output: "done"},
				{Seq: 2, Status: agent.SubAgentOutputLost},
			}},
		},
		{
			name: "shared session run sequence gaps",
			record: agent.SubAgentOutput{AgentID: "child-1", Status: agent.SubAgentOutputPending, Runs: []agent.SubAgentRun{
				{Seq: 2, Status: agent.SubAgentOutputComplete, Output: "done"},
				{Seq: 5, Status: agent.SubAgentOutputPending},
			}},
		},
		{
			name:   "legacy complete mirror without run history",
			record: agent.SubAgentOutput{AgentID: "child-1", Status: agent.SubAgentOutputComplete, Output: "old ledger"},
		},
		{
			name:   "legacy failed mirror without run history",
			record: agent.SubAgentOutput{AgentID: "child-1", Status: string(delegation.StatusFailed)},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			saved := &agent.SubAgentOutputLedger{
				Version:      agent.SubAgentOutputLedgerVersion,
				LastAgentSeq: 1,
				Records:      []agent.SubAgentOutput{tt.record},
			}
			got, notes := resolveSubAgentOutputs(saved, agent.ConversationLineage{}, nil)
			if notes != nil {
				t.Fatalf("notes = %v, want none", notes)
			}
			if !reflect.DeepEqual(got.Records, saved.Records) {
				t.Fatalf("records = %+v, want %+v", got.Records, saved.Records)
			}
		})
	}
}

func TestResolveSubAgentOutputsDropsMalformedHistory(t *testing.T) {
	mirror := agent.SubAgentOutput{AgentID: "child-4", AgentType: "code", Objective: "keep me", BatchID: "batch-1", Origin: "dead"}
	tests := []struct {
		name   string
		record agent.SubAgentOutput
	}{
		{
			name: "run sequence zero",
			record: agent.SubAgentOutput{AgentID: "child-4", Status: agent.SubAgentOutputPending, Runs: []agent.SubAgentRun{
				{Seq: 0, Status: agent.SubAgentOutputPending},
			}},
		},
		{
			name: "repeated run sequence",
			record: agent.SubAgentOutput{AgentID: "child-4", Status: agent.SubAgentOutputPending, Runs: []agent.SubAgentRun{
				{Seq: 2, Status: agent.SubAgentOutputComplete, Output: "done"},
				{Seq: 2, Status: agent.SubAgentOutputPending},
			}},
		},
		{
			name: "out of order run sequence",
			record: agent.SubAgentOutput{AgentID: "child-4", Status: agent.SubAgentOutputPending, Runs: []agent.SubAgentRun{
				{Seq: 3, Status: agent.SubAgentOutputComplete, Output: "done"},
				{Seq: 1, Status: agent.SubAgentOutputPending},
			}},
		},
		{
			name: "unknown run status",
			record: agent.SubAgentOutput{AgentID: "child-4", Status: agent.SubAgentOutputPending, Runs: []agent.SubAgentRun{
				{Seq: 1, Status: string(delegation.StatusRunning)},
			}},
		},
		{
			name: "output on a failed run",
			record: agent.SubAgentOutput{AgentID: "child-4", Status: string(delegation.StatusFailed), Runs: []agent.SubAgentRun{
				{Seq: 1, Status: string(delegation.StatusFailed), Output: "leaked"},
			}},
		},
		{
			name:   "unknown mirror status",
			record: agent.SubAgentOutput{AgentID: "child-4", Status: string(delegation.StatusRunning)},
		},
		{
			name:   "output on a failed mirror",
			record: agent.SubAgentOutput{AgentID: "child-4", Status: string(delegation.StatusFailed), Output: "leaked"},
		},
		{
			name:   "negative cancelled-before-start count",
			record: agent.SubAgentOutput{AgentID: "child-4", Status: agent.SubAgentOutputPending, CancelledBeforeStart: -2},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tt.record.AgentType, tt.record.Objective = mirror.AgentType, mirror.Objective
			tt.record.BatchID, tt.record.Origin = mirror.BatchID, mirror.Origin
			saved := &agent.SubAgentOutputLedger{
				Version:      agent.SubAgentOutputLedgerVersion,
				LastAgentSeq: 9,
				Records:      []agent.SubAgentOutput{tt.record},
			}
			got, notes := resolveSubAgentOutputs(saved, agent.ConversationLineage{}, nil)
			if len(notes) != 1 || !strings.Contains(notes[0], "child-4") || !strings.Contains(notes[0], "malformed run history") {
				t.Fatalf("notes = %v, want one warning naming the record", notes)
			}
			if got.LastAgentSeq != 9 || len(got.Records) != 1 {
				t.Fatalf("ledger = %+v, want the record kept with its sequence floor", got)
			}
			record := got.Records[0]
			if record.Runs != nil || record.CancelledBeforeStart != 0 {
				t.Fatalf("record = %+v, want the history dropped", record)
			}
			mirrorStatus := tt.record.Status
			if record.Status != mirrorStatus || record.Output != tt.record.Output {
				t.Fatalf("mirror = %+v, want status %q and output %q kept", record, mirrorStatus, tt.record.Output)
			}
			if record.AgentType != "code" || record.Objective != "keep me" || record.BatchID != "batch-1" || record.Origin != "dead" {
				t.Fatalf("record metadata = %+v, want the saved metadata kept", record)
			}
		})
	}
}

func TestResolveSubAgentOutputsMalformedRecordKeepsOthers(t *testing.T) {
	good := agent.SubAgentOutput{AgentID: "child-2", Status: agent.SubAgentOutputComplete, Output: "kept", Runs: []agent.SubAgentRun{
		{Seq: 1, Status: agent.SubAgentOutputComplete, Output: "kept"},
	}}
	bad := agent.SubAgentOutput{AgentID: "child-3", Status: agent.SubAgentOutputPending, Runs: []agent.SubAgentRun{
		{Seq: 0, Status: agent.SubAgentOutputPending},
	}}
	saved := &agent.SubAgentOutputLedger{
		Version:      agent.SubAgentOutputLedgerVersion,
		LastAgentSeq: 3,
		Records:      []agent.SubAgentOutput{bad, good},
	}

	got, notes := resolveSubAgentOutputs(saved, agent.ConversationLineage{}, nil)
	if len(notes) != 1 {
		t.Fatalf("notes = %v, want one warning", notes)
	}
	if !reflect.DeepEqual(got.Records[1], good) {
		t.Fatalf("valid record = %+v, want %+v", got.Records[1], good)
	}
	if got.Records[0].Runs != nil || got.Records[0].Status != agent.SubAgentOutputPending {
		t.Fatalf("malformed record = %+v, want mirror kept and history dropped", got.Records[0])
	}
	if saved.Records[0].Runs == nil {
		t.Fatal("resolveSubAgentOutputs mutated the saved ledger")
	}
	got.Records[1].Runs[0].Status = agent.SubAgentOutputLost
	if saved.Records[1].Runs[0].Status != agent.SubAgentOutputComplete {
		t.Fatal("resolved records alias the saved ledger")
	}
}
