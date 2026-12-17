package interactive

import (
	"errors"
	"testing"

	"github.com/luispabon/steiner/internal/evt"
)

func TestEmitSaveWarningEmitsSessionSaveHealthDiagnostic(t *testing.T) {
	t.Parallel()
	var events []evt.Event
	s := testNewSession(t, Dependencies{
		BaseEvents: evt.SinkFunc(func(event evt.Event) {
			events = append(events, event)
		}),
	})
	events = nil

	s.emitSaveWarning(errors.New("disk full"))

	if len(events) != 1 {
		t.Fatalf("events = %#v, want one session_health diagnostic", events)
	}
	payload, ok := events[0].Payload.(evt.ContextSessionHealthEvent)
	if !ok {
		t.Fatalf("payload = %T, want ContextSessionHealthEvent", events[0].Payload)
	}
	if payload.Scope != evt.SessionHealthScopeSave {
		t.Errorf("scope = %q, want %q", payload.Scope, evt.SessionHealthScopeSave)
	}
	if got := evt.ContextDiagnosticSeverity(payload); got != "warning" {
		t.Errorf("severity = %q, want warning", got)
	}
}
