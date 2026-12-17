package delegation

import (
	"reflect"
	"testing"
	"time"

	"github.com/luispabon/steiner/internal/evt"
)

func TestDispatchReleaseSinkForwardsAndReleasesOnce(t *testing.T) {
	t.Parallel()
	wantEvents := []evt.Event{
		{Type: evt.EventTypeModelCallStarted, Payload: "started"},
		{Type: evt.EventTypeThinkingChunk, Payload: "thinking"},
		{Type: evt.EventTypeAssistantChunk, Payload: "assistant"},
		{Type: evt.EventTypeAssistantMessage, Payload: "message"},
		{Type: evt.EventTypeAPIResponse, Payload: "response"},
		{Type: evt.EventTypeAPIResponse, Payload: "response again"},
	}
	var gotEvents []evt.Event
	releaseCalls := 0
	sink := newDispatchReleaseSink(evt.SinkFunc(func(event evt.Event) {
		gotEvents = append(gotEvents, event)
	}), func() {
		releaseCalls++
	})

	for _, event := range wantEvents {
		sink.Emit(event)
	}

	if !reflect.DeepEqual(gotEvents, wantEvents) {
		t.Errorf("forwarded events = %#v, want %#v", gotEvents, wantEvents)
	}
	if releaseCalls != 1 {
		t.Errorf("release called %d times, want 1", releaseCalls)
	}
}

func TestDispatchReleaseSinkNilInnerStillReleases(t *testing.T) {
	t.Parallel()
	releaseCalls := 0
	sink := newDispatchReleaseSink(nil, func() {
		releaseCalls++
	})

	sink.Emit(evt.Event{Type: evt.EventTypeAPIResponse})
	if releaseCalls != 1 {
		t.Errorf("release called %d times, want 1", releaseCalls)
	}
}

func TestDispatchReleaseSinkReleaseRunsAfterForward(t *testing.T) {
	t.Parallel()
	order := []string{}
	sink := newDispatchReleaseSink(evt.SinkFunc(func(evt.Event) {
		order = append(order, "forward")
	}), func() {
		order = append(order, "release")
	})

	sink.Emit(evt.Event{Type: evt.EventTypeAPIResponse})
	want := []string{"forward", "release"}
	if !reflect.DeepEqual(order, want) {
		t.Errorf("call order = %v, want %v", order, want)
	}
}

func TestDispatchReleaseSinkNonMatchingEventsDoNotRelease(t *testing.T) {
	t.Parallel()
	releaseCalls := 0
	sink := newDispatchReleaseSink(evt.NoopSink{}, func() {
		releaseCalls++
	})

	sink.Emit(evt.Event{Type: evt.EventTypeModelCallStarted})
	sink.Emit(evt.Event{Type: evt.EventTypeThinkingChunk})
	sink.Emit(evt.Event{Type: evt.EventTypeAssistantChunk})
	sink.Emit(evt.Event{Type: evt.EventTypeAssistantMessage})
	if releaseCalls != 0 {
		t.Errorf("release called %d times, want 0", releaseCalls)
	}

	// Ensure API response release remains immediate after non-matching events.
	done := make(chan struct{})
	sink = newDispatchReleaseSink(nil, func() {
		close(done)
	})
	sink.Emit(evt.Event{Type: evt.EventTypeAPIResponse})
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("release did not run for API response event")
	}
}
