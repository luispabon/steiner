package output

import (
	"testing"

	"github.com/luispabon/steiner/internal/evt"
)

func TestReplayBoundaryEventsRenderNoText(t *testing.T) {
	t.Parallel()
	for _, event := range []evt.Event{evt.NewReplayStartedEvent(), evt.NewReplayFinishedEvent()} {
		if got := FormatEvent(event); got != "" {
			t.Errorf("FormatEvent(%s) = %q, want empty", event.Type, got)
		}
	}
}
