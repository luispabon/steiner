package agent

import (
	"encoding/json"
	"reflect"
	"testing"
)

func TestSubAgentOutputStatusStrings(t *testing.T) {
	tests := []struct {
		name string
		got  string
		want string
	}{
		{name: "pending", got: SubAgentOutputPending, want: "pending"},
		{name: "complete", got: SubAgentOutputComplete, want: "complete"},
		{name: "lost", got: SubAgentOutputLost, want: "lost"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if tt.got != tt.want {
				t.Fatalf("status constant = %q, want %q", tt.got, tt.want)
			}
		})
	}
}

func TestSubAgentOutputLedgerClone(t *testing.T) {
	ledger := SubAgentOutputLedger{
		Version:      SubAgentOutputLedgerVersion,
		LastAgentSeq: 7,
		Records: []SubAgentOutput{
			{AgentID: "a1", AgentType: "code", Status: SubAgentOutputPending, Objective: "goal", BatchID: "b1", Origin: "main", Output: "first"},
			{AgentID: "a2", AgentType: "review", Status: "done"},
		},
	}
	got := ledger.Clone()
	if !reflect.DeepEqual(got, ledger) {
		t.Fatalf("Clone = %+v, want %+v", got, ledger)
	}
	got.Records[0].Output = "changed"
	got.Records[1].AgentID = "changed"
	if ledger.Records[0].Output != "first" || ledger.Records[1].AgentID != "a2" {
		t.Fatal("Clone aliases source records")
	}
	got.Records = append(got.Records, SubAgentOutput{AgentID: "a3"})
	if len(ledger.Records) != 2 {
		t.Fatalf("Clone append grew source to %d records", len(ledger.Records))
	}
}

func TestSubAgentOutputLedgerCloneNilRecords(t *testing.T) {
	ledger := SubAgentOutputLedger{Version: SubAgentOutputLedgerVersion}
	got := ledger.Clone()
	if got.Records != nil {
		t.Fatalf("Clone records = %v, want nil", got.Records)
	}
	if got.Version != SubAgentOutputLedgerVersion || got.LastAgentSeq != 0 {
		t.Fatalf("Clone = %+v, want zero sequence and preserved version", got)
	}
}

func TestCloneSubAgentOutputLedger(t *testing.T) {
	if got := CloneSubAgentOutputLedger(nil); got != nil {
		t.Fatalf("CloneSubAgentOutputLedger(nil) = %+v, want nil", got)
	}

	source := &SubAgentOutputLedger{Version: SubAgentOutputLedgerVersion, Records: []SubAgentOutput{{AgentID: "a1", Status: SubAgentOutputPending}}}
	got := CloneSubAgentOutputLedger(source)
	if got == source {
		t.Fatal("CloneSubAgentOutputLedger returned the source pointer")
	}
	got.Records[0].Status = "done"
	if source.Records[0].Status != SubAgentOutputPending {
		t.Fatal("CloneSubAgentOutputLedger aliases source records")
	}
}

func TestSubAgentOutputJSONTags(t *testing.T) {
	tests := []struct {
		name  string
		value any
		want  string
	}{
		{
			name: "full record",
			value: SubAgentOutput{
				AgentID:   "a1",
				AgentType: "code",
				Status:    SubAgentOutputPending,
				Objective: "goal",
				BatchID:   "b1",
				Origin:    "main",
				Output:    "text",
			},
			want: `{"agent_id":"a1","agent_type":"code","status":"pending","objective":"goal","batch_id":"b1","origin":"main","output":"text"}`,
		},
		{
			name:  "omits empty optionals",
			value: SubAgentOutput{AgentID: "a1", AgentType: "code", Status: SubAgentOutputPending},
			want:  `{"agent_id":"a1","agent_type":"code","status":"pending"}`,
		},
		{
			name:  "ledger omits nil records",
			value: SubAgentOutputLedger{Version: SubAgentOutputLedgerVersion, LastAgentSeq: 3},
			want:  `{"version":1,"last_agent_seq":3}`,
		},
		{
			name:  "ledger records",
			value: SubAgentOutputLedger{Version: SubAgentOutputLedgerVersion, Records: []SubAgentOutput{{AgentID: "a1", AgentType: "code", Status: SubAgentOutputPending}}},
			want:  `{"version":1,"last_agent_seq":0,"records":[{"agent_id":"a1","agent_type":"code","status":"pending"}]}`,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := json.Marshal(tt.value)
			if err != nil {
				t.Fatalf("Marshal: %v", err)
			}
			if string(got) != tt.want {
				t.Fatalf("Marshal = %s, want %s", got, tt.want)
			}
		})
	}
}
