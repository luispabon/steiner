package provider

import (
	"reflect"
	"slices"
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
			state := responsesStreamState{ledger: cloneResponsesLedger(tt.ledger)}
			if tt.current >= 0 {
				current := tt.current
				state.current = &current
			}
			before := cloneResponsesLedger(state.ledger)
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
			if got := ledgerCurrent(state); got != tt.current {
				t.Fatalf("current = %d, want %d", got, tt.current)
			}
		})
	}
}

func TestResponsesStreamStateResolveMatchesAndUpdates(t *testing.T) {
	tests := []struct {
		name          string
		ledger        []responsesLedgerEntry
		current       int
		kind          string
		id            string
		outputIndex   *int
		callID        string
		closeBoundary bool
		wantIndex     int
		wantLedger    []responsesLedgerEntry
		wantCurrent   int
	}{
		{
			name:        "matches by item id",
			ledger:      []responsesLedgerEntry{{kind: "message", itemID: "m1"}},
			current:     -1,
			kind:        "message",
			id:          "m1",
			wantIndex:   0,
			wantLedger:  []responsesLedgerEntry{{kind: "message", itemID: "m1"}},
			wantCurrent: 0,
		},
		{
			name:        "matches by output index alias and records the item id",
			ledger:      []responsesLedgerEntry{{kind: "message", outputIndex: intPointer(2)}},
			current:     -1,
			kind:        "message",
			id:          "m1",
			outputIndex: intPointer(2),
			wantIndex:   0,
			wantLedger:  []responsesLedgerEntry{{kind: "message", itemID: "m1", outputIndex: intPointer(2)}},
			wantCurrent: 0,
		},
		{
			name:        "matches by call id and records the output index",
			ledger:      []responsesLedgerEntry{{kind: "function_call", callID: "call-1"}},
			current:     -1,
			kind:        "function_call",
			id:          "fc1",
			outputIndex: intPointer(3),
			callID:      "call-1",
			wantIndex:   0,
			wantLedger:  []responsesLedgerEntry{{kind: "function_call", itemID: "fc1", outputIndex: intPointer(3), callID: "call-1"}},
			wantCurrent: 0,
		},
		{
			name:        "unknown identity resolves the open current message entry",
			ledger:      []responsesLedgerEntry{{kind: "message", parts: map[int]string{0: "streamed"}}},
			current:     0,
			kind:        "message",
			wantIndex:   0,
			wantLedger:  []responsesLedgerEntry{{kind: "message", parts: map[int]string{0: "streamed"}}},
			wantCurrent: 0,
		},
		{
			name:          "close boundary clears the cursor on a match",
			ledger:        []responsesLedgerEntry{{kind: "message", itemID: "m1"}},
			current:       0,
			kind:          "message",
			id:            "m1",
			closeBoundary: true,
			wantIndex:     0,
			wantLedger:    []responsesLedgerEntry{{kind: "message", itemID: "m1"}},
			wantCurrent:   -1,
		},
		{
			name:          "close boundary clears the cursor on an append",
			ledger:        []responsesLedgerEntry{{kind: "message", itemID: "m1"}},
			current:       0,
			kind:          "function_call",
			id:            "fc1",
			outputIndex:   intPointer(1),
			callID:        "call-1",
			closeBoundary: true,
			wantIndex:     1,
			wantLedger: []responsesLedgerEntry{
				{kind: "message", itemID: "m1"},
				{kind: "function_call", itemID: "fc1", outputIndex: intPointer(1), callID: "call-1"},
			},
			wantCurrent: -1,
		},
		{
			name:        "unmatched identity appends in arrival order",
			ledger:      []responsesLedgerEntry{{kind: "message", itemID: "m1", parts: map[int]string{0: "hi"}}},
			current:     0,
			kind:        "message",
			id:          "m2",
			outputIndex: intPointer(1),
			wantIndex:   1,
			wantLedger: []responsesLedgerEntry{
				{kind: "message", itemID: "m1", parts: map[int]string{0: "hi"}},
				{kind: "message", itemID: "m2", outputIndex: intPointer(1)},
			},
			wantCurrent: 1,
		},
		{
			name:        "empty ledger appends the first entry",
			current:     -1,
			kind:        "message",
			id:          "m1",
			wantIndex:   0,
			wantLedger:  []responsesLedgerEntry{{kind: "message", itemID: "m1"}},
			wantCurrent: 0,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			state := responsesStreamState{ledger: cloneResponsesLedger(tt.ledger)}
			if tt.current >= 0 {
				current := tt.current
				state.current = &current
			}
			entry, err := state.resolve(tt.kind, tt.id, tt.outputIndex, tt.callID, tt.closeBoundary)
			if err != nil {
				t.Fatalf("resolve error = %v, want nil", err)
			}
			if entry == nil {
				t.Fatal("resolve entry = nil, want the matched ledger entry")
			}
			if got := entryIndex(state, entry); got != tt.wantIndex {
				t.Fatalf("resolved index = %d, want %d", got, tt.wantIndex)
			}
			if !reflect.DeepEqual(state.ledger, tt.wantLedger) {
				t.Fatalf("ledger = %#v, want %#v", state.ledger, tt.wantLedger)
			}
			if got := ledgerCurrent(state); got != tt.wantCurrent {
				t.Fatalf("current = %d, want %d", got, tt.wantCurrent)
			}
		})
	}
}

func TestResponsesStreamStateResolveAppendOrder(t *testing.T) {
	state := responsesStreamState{}
	for _, want := range []struct {
		kind        string
		id          string
		outputIndex *int
		callID      string
	}{
		{kind: "message", id: "m1", outputIndex: intPointer(0)},
		{kind: "function_call", id: "fc1", outputIndex: intPointer(1), callID: "call-1"},
		{kind: "message", id: "m2", outputIndex: intPointer(2)},
	} {
		if _, err := state.resolve(want.kind, want.id, want.outputIndex, want.callID, false); err != nil {
			t.Fatal(err)
		}
		last := state.ledger[len(state.ledger)-1]
		if last.kind != want.kind || last.itemID != want.id || last.callID != want.callID {
			t.Fatalf("ledger tail = %#v, want kind=%s id=%s callID=%s", last, want.kind, want.id, want.callID)
		}
		if got := ledgerCurrent(state); got != len(state.ledger)-1 {
			t.Fatalf("current = %d, want %d", got, len(state.ledger)-1)
		}
	}
	if len(state.ledger) != 3 {
		t.Fatalf("ledger = %#v, want three entries", state.ledger)
	}
}

func cloneResponsesLedger(ledger []responsesLedgerEntry) []responsesLedgerEntry {
	if ledger == nil {
		return nil
	}
	cloned := make([]responsesLedgerEntry, len(ledger))
	for i, entry := range ledger {
		cloned[i] = entry
		if entry.outputIndex != nil {
			index := *entry.outputIndex
			cloned[i].outputIndex = &index
		}
		if entry.parts != nil {
			cloned[i].parts = make(map[int]string, len(entry.parts))
			for key, value := range entry.parts {
				cloned[i].parts[key] = value
			}
		}
		cloned[i].partOrder = slices.Clone(entry.partOrder)
		if entry.call != nil {
			call := *entry.call
			call.Arguments = CloneToolArguments(entry.call.Arguments)
			cloned[i].call = &call
		}
	}
	return cloned
}

func entryIndex(state responsesStreamState, entry *responsesLedgerEntry) int {
	for i := range state.ledger {
		if &state.ledger[i] == entry {
			return i
		}
	}
	return -1
}

func ledgerCurrent(state responsesStreamState) int {
	if state.current == nil {
		return -1
	}
	return *state.current
}
