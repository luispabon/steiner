package provider

import (
	"reflect"
	"testing"
)

func TestResponsesStreamStateResolveConflicts(t *testing.T) {
	tests := []struct {
		name        string
		ledger      []responsesLedgerEntry
		current     int
		kind        string
		id          string
		outputIndex *int
		callID      string
	}{
		{
			name:    "kind conflict",
			ledger:  []responsesLedgerEntry{{kind: "message", itemID: "item-1"}},
			current: 0,
			kind:    "function_call",
			id:      "item-1",
		},
		{
			name:        "id conflict",
			ledger:      []responsesLedgerEntry{{kind: "message", itemID: "item-1", outputIndex: intPointer(0)}},
			current:     0,
			kind:        "message",
			id:          "item-2",
			outputIndex: intPointer(0),
		},
		{
			name:        "output index conflict",
			ledger:      []responsesLedgerEntry{{kind: "message", itemID: "item-1", outputIndex: intPointer(0)}},
			current:     0,
			kind:        "message",
			id:          "item-1",
			outputIndex: intPointer(1),
		},
		{
			name:    "call id conflict",
			ledger:  []responsesLedgerEntry{{kind: "function_call", itemID: "call-item", callID: "call-1"}},
			current: -1,
			kind:    "function_call",
			id:      "call-item",
			callID:  "call-2",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			state := responsesStreamState{ledger: append([]responsesLedgerEntry(nil), tt.ledger...)}
			if tt.current >= 0 {
				current := tt.current
				state.current = &current
			}
			before := append([]responsesLedgerEntry(nil), state.ledger...)
			entry, err := state.resolve(tt.kind, tt.id, tt.outputIndex, tt.callID, false)
			if err == nil || err.Error() != "conflicting Codex item kind or identity" {
				t.Fatalf("resolve error = %v, want conflicting Codex item kind or identity", err)
			}
			if entry != nil {
				t.Fatalf("resolve entry = %#v, want nil", entry)
			}
			if !reflect.DeepEqual(state.ledger, before) {
				t.Fatalf("ledger = %#v, want %#v", state.ledger, before)
			}
			gotCurrent := -1
			if state.current != nil {
				gotCurrent = *state.current
			}
			if gotCurrent != tt.current {
				t.Fatalf("current = %d, want %d", gotCurrent, tt.current)
			}
		})
	}
}
