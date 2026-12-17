package delegation

import (
	"context"
	"sync"

	"github.com/luispabon/steiner/internal/output"
)

// toolCallTraceStore owns one runtime epoch's tool-call trace writers: the
// active map holds writers for runs in flight, and the retained map keeps each
// agent's writer (file closed between runs) so follow_up can reopen it. The
// epoch names the directory under the session directory, so two runtimes that
// reuse a child ID in the same session write separate files instead of
// appending to one. SpawnDelegate (in task.go) reads a run's counters back from
// the store that registered its writer, without threading a new value through
// agent.RunRequest.
type toolCallTraceStore struct {
	mu       sync.Mutex
	epoch    string
	active   map[string]*toolCallTraceWriter
	retained map[string]*toolCallTraceWriter
}

// newToolCallTraceStore returns an empty store whose files live under the
// session directory's epoch directory.
func newToolCallTraceStore(epoch string) *toolCallTraceStore {
	return &toolCallTraceStore{
		epoch:    epoch,
		active:   make(map[string]*toolCallTraceWriter),
		retained: make(map[string]*toolCallTraceWriter),
	}
}

// newWriter creates the trace writer for agentID under workDir and registers
// it. It returns nil when no writer could be created or the receiver has no
// store, so an ownerless bootstrap simply traces nothing.
func (st *toolCallTraceStore) newWriter(workDir, agentID, sessionID string) *toolCallTraceWriter {
	if st == nil {
		return nil
	}
	w := newToolCallTraceWriterInEpoch(workDir, agentID, sessionID, st.epoch)
	st.register(agentID, w)
	return w
}

// register registers w for agentID so SpawnDelegate can later retrieve it via
// fields and follow_up can reopen it.
func (st *toolCallTraceStore) register(agentID string, w *toolCallTraceWriter) {
	if st == nil || w == nil || agentID == "" {
		return
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	st.active[agentID] = w
	st.retained[agentID] = w
}

// take removes and returns the active trace writer registered for agentID, if
// any. Calling this closes the caller's responsibility to also call close() on
// the returned writer.
func (st *toolCallTraceStore) take(agentID string) *toolCallTraceWriter {
	if st == nil {
		return nil
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	w := st.active[agentID]
	delete(st.active, agentID)
	return w
}

// removeAndClose drops agentID's writer from both maps, closing the file a
// registered-but-never-run child left open.
func (st *toolCallTraceStore) removeAndClose(agentID string) {
	if st == nil {
		return
	}
	if w := st.take(agentID); w != nil {
		w.close()
	}
	st.mu.Lock()
	delete(st.retained, agentID)
	st.mu.Unlock()
}

// reactivate reopens the retained trace writer for agentID (closed when its
// previous run finished) and registers it again so the next run's tool calls
// are traced and the file is closed at run end. No-op when no writer was
// retained (tracing disabled or never created).
func (st *toolCallTraceStore) reactivate(agentID string) error {
	if st == nil {
		return nil
	}
	st.mu.Lock()
	w := st.retained[agentID]
	st.mu.Unlock()
	if w == nil {
		return nil
	}
	if err := w.reopen(); err != nil {
		return err
	}
	st.register(agentID, w)
	return nil
}

// toolCallTraceStoreKey carries the runtime trace store that registered a
// child's writer, so SpawnDelegate reads the counters from the same registry
// bootstrap wrote to.
type toolCallTraceStoreKey struct{}

// withToolCallTraceStore marks ctx with the trace store that owns this child
// run's writer. A nil store leaves ctx unchanged.
func withToolCallTraceStore(ctx context.Context, st *toolCallTraceStore) context.Context {
	if st == nil {
		return ctx
	}
	return context.WithValue(ctx, toolCallTraceStoreKey{}, st)
}

// toolCallTraceStoreFrom returns the trace store carried by ctx, or nil when
// the run was not bootstrapped on a runtime epoch.
func toolCallTraceStoreFrom(ctx context.Context) *toolCallTraceStore {
	st, _ := ctx.Value(toolCallTraceStoreKey{}).(*toolCallTraceStore)
	return st
}

// scopedToolCallTraceSink decorates an EventSink, feeding tool-call started
// and finished events to a toolCallTraceWriter before forwarding to inner.
type scopedToolCallTraceSink struct {
	inner  output.EventSink
	writer *toolCallTraceWriter
}

// withToolCallTrace wraps inner so tool-call events are also recorded by
// writer. Returns inner unchanged when writer is nil.
func withToolCallTrace(inner output.EventSink, writer *toolCallTraceWriter) output.EventSink {
	if writer == nil {
		return inner
	}
	return scopedToolCallTraceSink{inner: inner, writer: writer}
}

func (s scopedToolCallTraceSink) Emit(event output.Event) {
	switch payload := event.Payload.(type) {
	case output.ToolCallStartedEvent:
		s.writer.started(event.Timestamp, payload.Turn, payload.Tool, payload.CallID, payload.Arguments)
	case output.ToolCallFinishedEvent:
		s.writer.finished(event.Timestamp, payload.Turn, payload.Tool, payload.CallID, payload.Result, payload.Error)
	}
	if s.inner != nil {
		s.inner.Emit(event)
	}
}

// fields builds the host-side (never model-facing) trace-log fields describing
// this child's tool-call activity, for the debug log entry appended by
// SpawnDelegate/failedDelegateExecution.
func (st *toolCallTraceStore) fields(agentID string) map[string]any {
	w := st.take(agentID)
	if w == nil {
		return nil
	}
	defer w.close()
	path, total, failed, counts := w.snapshot()
	fields := map[string]any{
		"trace_file":        path,
		"tool_calls_total":  total,
		"tool_calls_failed": failed,
		"tool_counts":       counts,
	}
	if n, err := w.writeFailures(); n > 0 {
		fields["trace_write_errors"] = n
		fields["trace_write_error"] = err.Error()
	}
	return fields
}
