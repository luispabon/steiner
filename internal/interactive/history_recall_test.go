package interactive

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/luispabon/steiner/internal/evt"
)

func TestRequestHistoryRecallEmitsReport(t *testing.T) {
	t.Parallel()
	const archive = "# Compacted\n\nEarlier turns."
	longErr := errors.New(strings.Repeat("e", 150) + "\nsecond line")
	large := strings.Repeat("archived turn. ", 40000) + "end"
	tests := []struct {
		name        string
		noStore     bool
		setup       func(store *mockSessionStore, id string)
		wantContent string
		wantDisplay string
		wantScroll  bool
	}{
		{
			name:        "success opens overlay scrolled to end",
			setup:       func(store *mockSessionStore, id string) { store.history[id] = archive },
			wantContent: archive,
			wantDisplay: evt.ContextReportDisplayOverlay,
			wantScroll:  true,
		},
		{
			name:        "missing archive is inline notice",
			setup:       func(*mockSessionStore, string) {},
			wantContent: "No archived conversation history for this session yet.",
			wantDisplay: evt.ContextReportDisplayInline,
		},
		{
			name:        "blank archive is inline notice",
			setup:       func(store *mockSessionStore, id string) { store.history[id] = " \n\t " },
			wantContent: "No archived conversation history for this session yet.",
			wantDisplay: evt.ContextReportDisplayInline,
		},
		{
			name:        "nil store is inline notice",
			noStore:     true,
			wantContent: "No archived conversation history for this session yet.",
			wantDisplay: evt.ContextReportDisplayInline,
		},
		{
			name:        "read error is inline notice",
			setup:       func(store *mockSessionStore, _ string) { store.historyErr = errors.New("disk offline") },
			wantContent: "Could not read conversation history: disk offline",
			wantDisplay: evt.ContextReportDisplayInline,
		},
		{
			name:        "long multi-line read error stays inline",
			setup:       func(store *mockSessionStore, _ string) { store.historyErr = longErr },
			wantContent: "Could not read conversation history: " + longErr.Error(),
			wantDisplay: evt.ContextReportDisplayInline,
		},
		{
			name:        "large archive is not truncated",
			setup:       func(store *mockSessionStore, id string) { store.history[id] = large },
			wantContent: large,
			wantDisplay: evt.ContextReportDisplayOverlay,
			wantScroll:  true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			var events []evt.Event
			deps := Dependencies{BaseEvents: evt.SinkFunc(func(event evt.Event) {
				events = append(events, event)
			})}
			store := newMockSessionStore()
			if !tt.noStore {
				deps.SessionStore = store
			}
			s, err := NewSession(deps)
			if err != nil {
				t.Fatalf("NewSession failed: %v", err)
			}
			if tt.setup != nil {
				tt.setup(store, s.SessionID())
			}

			if err := s.Handle(context.Background(), RequestHistoryRecall{}); err != nil {
				t.Fatalf("Handle(RequestHistoryRecall) = %v, want nil", err)
			}

			reports := historyReports(events)
			if len(reports) != 1 {
				t.Fatalf("context report events = %d, want 1", len(reports))
			}
			got := reports[0]
			if got.Title != "Conversation history" {
				t.Fatalf("title = %q, want %q", got.Title, "Conversation history")
			}
			if got.Content != tt.wantContent {
				t.Fatalf("content = %q, want %q", got.Content, tt.wantContent)
			}
			if got.Display != tt.wantDisplay {
				t.Fatalf("display = %q, want %q", got.Display, tt.wantDisplay)
			}
			if got.ScrollToEnd != tt.wantScroll {
				t.Fatalf("scroll_to_end = %v, want %v", got.ScrollToEnd, tt.wantScroll)
			}
		})
	}
}

// historyReports returns the context report payloads in events.
func historyReports(events []evt.Event) []evt.ContextReportEvent {
	var reports []evt.ContextReportEvent
	for _, event := range events {
		if payload, ok := event.Payload.(evt.ContextReportEvent); ok {
			reports = append(reports, payload)
		}
	}
	return reports
}

// Handle is routed to the phase control only for phase-owned actions. The
// history recall must still emit its report while a phase is active.
func TestRequestHistoryRecallDuringPhaseBypassesPhaseControl(t *testing.T) {
	t.Parallel()
	var events []evt.Event
	store := newMockSessionStore()
	s, err := NewSession(Dependencies{
		SessionStore: store,
		BaseEvents: evt.SinkFunc(func(event evt.Event) {
			events = append(events, event)
		}),
	})
	if err != nil {
		t.Fatalf("NewSession failed: %v", err)
	}
	store.history[s.SessionID()] = "phase archive"
	pc := &recordingPhaseControl{}
	release := s.SetActivePhaseControl(pc)
	defer release()

	if err := s.Handle(context.Background(), RequestHistoryRecall{}); err != nil {
		t.Fatalf("Handle(RequestHistoryRecall) = %v, want nil", err)
	}
	if got := pc.got(); len(got) != 0 {
		t.Fatalf("phase control calls = %v, want none", got)
	}
	reports := historyReports(events)
	if len(reports) != 1 {
		t.Fatalf("context report events = %d, want 1", len(reports))
	}
	got := reports[0]
	if got.Content != "phase archive" || got.Display != evt.ContextReportDisplayOverlay || !got.ScrollToEnd {
		t.Fatalf("report = %+v, want overlay of the archive scrolled to end", got)
	}
}
