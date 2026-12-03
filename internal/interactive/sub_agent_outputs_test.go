package interactive

import (
	"reflect"
	"testing"

	"github.com/luispabon/steiner/internal/agent"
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

	got := resolveSubAgentOutputs(saved, agent.ConversationLineage{}, nil)
	if got == nil || got == saved {
		t.Fatalf("resolveSubAgentOutputs = %p, want an independent clone", got)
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
	got := resolveSubAgentOutputs(saved, agent.ConversationLineage{}, nil)
	if got == nil {
		t.Fatal("resolveSubAgentOutputs returned nil for a current-version ledger")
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
			got := resolveSubAgentOutputs(tt.saved, tt.lineage, tt.entries)
			if !reflect.DeepEqual(got, tt.want) {
				t.Fatalf("resolveSubAgentOutputs = %+v, want %+v", got, tt.want)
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
	got := resolveSubAgentOutputs(saved, agent.ConversationLineage{}, nil)
	if got != nil {
		t.Fatalf("resolveSubAgentOutputs = %+v, want nil", got)
	}
	if saved.Version != agent.SubAgentOutputLedgerVersion+1 || saved.LastAgentSeq != 3 {
		t.Fatalf("saved ledger changed: %+v", *saved)
	}
	if len(saved.Records) != 1 || saved.Records[0].Output != "kept" {
		t.Fatalf("saved records changed: %+v", saved.Records)
	}
}
