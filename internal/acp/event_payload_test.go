package acp

import (
	"testing"

	"github.com/luispabon/steiner/internal/evt"
)

func TestEventPayload(t *testing.T) {
	value := evt.StopReasonEvent{Reason: "end_turn"}
	tests := []struct {
		name    string
		payload any
		want    evt.StopReasonEvent
		wantOK  bool
	}{
		{name: "value", payload: value, want: value, wantOK: true},
		{name: "pointer", payload: &value, want: value, wantOK: true},
		{name: "nil pointer", payload: (*evt.StopReasonEvent)(nil), wantOK: false},
		{name: "other type", payload: evt.UserInputEvent{}, wantOK: false},
		{name: "nil payload", payload: nil, wantOK: false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, ok := eventPayload[evt.StopReasonEvent](tt.payload)
			if ok != tt.wantOK || got != tt.want {
				t.Errorf("eventPayload() = (%+v, %v), want (%+v, %v)", got, ok, tt.want, tt.wantOK)
			}
		})
	}
}
