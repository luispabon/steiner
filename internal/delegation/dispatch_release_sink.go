package delegation

import (
	"sync"

	"github.com/luispabon/steiner/internal/evt"
)

type dispatchReleaseSink struct {
	inner   evt.EventSink
	release func()
	once    sync.Once
}

func newDispatchReleaseSink(inner evt.EventSink, release func()) *dispatchReleaseSink {
	return &dispatchReleaseSink{inner: inner, release: release}
}

func (s *dispatchReleaseSink) Emit(event evt.Event) {
	if s.inner != nil {
		s.inner.Emit(event)
	}
	if event.Type == evt.EventTypeAPIResponse {
		s.once.Do(s.release)
	}
}
