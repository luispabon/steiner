package delegation

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/luispabon/steiner/internal/output"
)

const toolCallTraceRetention = 7 * 24 * time.Hour

var (
	processTraceSessionID     string
	processTraceSessionIDOnce sync.Once
)

// processTraceSession returns a random 12-hex-character ID generated once per
// process and reused for every child spawned by this run. This is a fallback
// for callers with no real interactive-session or oneshot run ID threaded
// through. It groups this run's trace files together when no better session ID
// is available.
func processTraceSession() string {
	processTraceSessionIDOnce.Do(func() {
		buf := make([]byte, 6)
		if _, err := rand.Read(buf); err != nil {
			processTraceSessionID = "unknown"
			return
		}
		processTraceSessionID = hex.EncodeToString(buf)
	})
	return processTraceSessionID
}

// toolCallTraceLine is one JSONL record describing a single tool call made by
// a delegated child. It records sizes only, never argument or result bodies.
type toolCallTraceLine struct {
	Time        time.Time `json:"time"`
	Turn        int       `json:"turn"`
	Tool        string    `json:"tool"`
	ArgBytes    int       `json:"arg_bytes"`
	ResultBytes int       `json:"result_bytes"`
	OK          bool      `json:"ok"`
	DurationMs  int64     `json:"duration_ms"`
	FailClass   string    `json:"fail_class,omitempty"`
}

type pendingToolCall struct {
	start    time.Time
	turn     int
	tool     string
	argBytes int
}

// toolCallTraceWriter records one JSONL line per tool call for a single
// delegated child, to .steiner/traces/<session-id>/<agent-id>.jsonl. It is a
// separate mechanism from TraceLogger/traceCollector, which record coarse
// lifecycle events for the debug log.
type toolCallTraceWriter struct {
	mu      sync.Mutex
	file    *os.File
	enc     *json.Encoder
	path    string
	pending map[string]pendingToolCall

	closed bool

	toolCallsTotal  int
	toolCallsFailed int
	toolCounts      map[string]int
	writeErrors     int
	firstWriteErr   error
}

// traceSessionID returns sessionID if non-empty, otherwise the process-scoped
// random fallback used when no real session ID was threaded through.
func traceSessionID(sessionID string) string {
	if sessionID != "" {
		return sessionID
	}
	return processTraceSession()
}

// newToolCallTraceWriter creates a trace writer for agentID under workDir. It
// is the epoch-free form, used by fixtures that exercise the writer alone.
// Delegated children go through toolCallTraceStore.newWriter, which adds the
// runtime epoch segment. Returns nil when the trace file cannot be created;
// tracing is best-effort instrumentation and must never break delegation.
func newToolCallTraceWriter(workDir, agentID, sessionID string) *toolCallTraceWriter {
	return newToolCallTraceWriterInEpoch(workDir, agentID, sessionID, "")
}

// newToolCallTraceWriterInEpoch writes to
// .steiner/traces/<session-id>/<epoch>/<agent-id>.jsonl. The epoch keeps the
// file apart from another runtime that reuses the same child ID in the same
// session directory. An empty epoch writes directly under the session directory.
func newToolCallTraceWriterInEpoch(workDir, agentID, sessionID, epoch string) *toolCallTraceWriter {
	if workDir == "" || agentID == "" {
		return nil
	}
	tracesDir := filepath.Join(workDir, ".steiner", "traces")
	sessionDir := filepath.Join(tracesDir, traceSessionID(sessionID))
	dir := filepath.Join(sessionDir, epoch)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil
	}
	// Writes land in the epoch directory, which leaves the session directory's
	// modification time alone, so refresh the retention clock here; then prune
	// with this session protected. Best-effort like pruning: a failed timestamp
	// must not break execution.
	now := time.Now()
	_ = os.Chtimes(sessionDir, now, now)
	pruneOldToolCallTraces(tracesDir, sessionDir)

	path := filepath.Join(dir, agentID+".jsonl")
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return nil
	}
	return &toolCallTraceWriter{
		file:       f,
		enc:        json.NewEncoder(f),
		path:       path,
		pending:    make(map[string]pendingToolCall),
		toolCounts: make(map[string]int),
	}
}

// pruneOldToolCallTraces removes session directories under tracesDir whose
// modification time is older than the retention window, never the keepDir
// session a writer is about to use. Best-effort; a pruning error must not break
// execution.
func pruneOldToolCallTraces(tracesDir, keepDir string) {
	entries, err := os.ReadDir(tracesDir)
	if err != nil {
		return
	}
	cutoff := time.Now().Add(-toolCallTraceRetention)
	for _, entry := range entries {
		sessionDir := filepath.Join(tracesDir, entry.Name())
		if keepDir != "" && sessionDir == keepDir {
			continue
		}
		info, err := entry.Info()
		if err != nil {
			continue
		}
		if info.ModTime().Before(cutoff) {
			_ = os.RemoveAll(sessionDir)
		}
	}
}

func (w *toolCallTraceWriter) started(ts time.Time, turn int, tool, callID string, arguments map[string]any) {
	if w == nil {
		return
	}
	argBytes := 0
	if len(arguments) > 0 {
		if data, err := json.Marshal(arguments); err == nil {
			argBytes = len(data)
		}
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	w.pending[callID] = pendingToolCall{
		start:    ts,
		turn:     turn,
		tool:     tool,
		argBytes: argBytes,
	}
}

func (w *toolCallTraceWriter) finished(ts time.Time, turn int, tool, callID, result, errMsg string) {
	if w == nil {
		return
	}
	w.mu.Lock()
	defer w.mu.Unlock()

	pc, found := w.pending[callID]
	if found {
		delete(w.pending, callID)
	} else {
		// No matching start event: duration cannot be derived, report zero
		// rather than a garbage delta.
		pc = pendingToolCall{start: ts, turn: turn, tool: tool}
	}

	ok := errMsg == ""
	line := toolCallTraceLine{
		Time:        ts,
		Turn:        turn,
		Tool:        tool,
		ArgBytes:    pc.argBytes,
		ResultBytes: len(result),
		OK:          ok,
		DurationMs:  ts.Sub(pc.start).Milliseconds(),
	}
	if !ok && tool == "mutate" {
		failText := result
		if failText == "" {
			failText = errMsg
		}
		line.FailClass = classifyMutateFailure(failText)
	}

	w.toolCallsTotal++
	if !ok {
		w.toolCallsFailed++
	}
	w.toolCounts[tool]++

	// Best-effort: a failed write must not break execution, but it is counted
	// and surfaced in the host-side trace-log fields so silent loss is visible.
	if w.closed {
		w.writeErrors++
		if w.firstWriteErr == nil {
			w.firstWriteErr = os.ErrClosed
		}
		return
	}
	if err := w.enc.Encode(line); err != nil {
		w.writeErrors++
		if w.firstWriteErr == nil {
			w.firstWriteErr = err
		}
	}
}

// reopen reopens a closed writer's file in append mode so a follow-up run of
// the same agent keeps tracing to the same file. No-op when still open.
func (w *toolCallTraceWriter) reopen() error {
	if w == nil {
		return nil
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if !w.closed {
		return nil
	}
	f, err := os.OpenFile(w.path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return fmt.Errorf("reopen tool call trace: %w", err)
	}
	w.file = f
	w.enc = json.NewEncoder(f)
	w.closed = false
	return nil
}

// writeFailures returns the number of failed trace writes and the first error.
func (w *toolCallTraceWriter) writeFailures() (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.writeErrors, w.firstWriteErr
}

// snapshot returns a copy of the accumulated counters for host-side (never
// model-facing) diagnostics.
func (w *toolCallTraceWriter) snapshot() (path string, total, failed int, counts map[string]int) {
	if w == nil {
		return "", 0, 0, nil
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	countsCopy := make(map[string]int, len(w.toolCounts))
	for k, v := range w.toolCounts {
		countsCopy[k] = v
	}
	return w.path, w.toolCallsTotal, w.toolCallsFailed, countsCopy
}

func (w *toolCallTraceWriter) close() {
	if w == nil {
		return
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.closed {
		return
	}
	w.closed = true
	// Best-effort; delegation tracing must not break execution.
	_ = w.file.Close()
}

// mutateFailClasses mirrors scripts/mutate-session-stats.mjs's FAIL_CLASSES,
// in the same match order. Keep both lists in sync.
var mutateFailClasses = []struct {
	name  string
	match func(string) bool
}{
	{"no_match_whitespace_variant_exists", func(s string) bool {
		return strings.Contains(s, "no match for old_string") && strings.Contains(s, "normalized whitespace match exists")
	}},
	{"no_match_other", func(s string) bool { return strings.Contains(s, "no match for old_string") }},
	{"ambiguous_match", func(s string) bool { return strings.Contains(s, "ambiguous match") }},
	{"line_replace_guard_mismatch", func(s string) bool {
		return strings.Contains(s, "contains old_string") || strings.Contains(s, "want exactly 1")
	}},
	{"line_replace_newline_in_old_string", func(s string) bool { return strings.Contains(s, "contains newline characters") }},
	{"line_replace_missing_old_string", func(s string) bool { return strings.Contains(s, "requires old_string for safety") }},
	{"empty_old_string", func(s string) bool { return strings.Contains(s, "old_string is empty") }},
	{"wrong_field_for_op", func(s string) bool { return strings.Contains(s, "is not valid for this operation type") }},
	{"unknown_op_type", func(s string) bool {
		return strings.Contains(s, "type is required") || strings.Contains(s, "unsupported type")
	}},
	{"line_out_of_range", func(s string) bool {
		return strings.Contains(s, "is outside file with") || strings.Contains(s, "exceeds file length")
	}},
	{"bad_line_number", func(s string) bool { return strings.Contains(s, "line must be >=") }},
	{"file_hash_stale", func(s string) bool { return strings.Contains(s, "file_hash") }},
	{"parent_dir_missing", func(s string) bool { return strings.Contains(s, "parent directory") }},
	{"assertion_failed", func(s string) bool {
		return strings.Contains(s, "assert_present failed") || strings.Contains(s, "assert_absent failed")
	}},
	{"target_exists", func(s string) bool { return strings.Contains(s, "already exists") }},
	{"target_missing", func(s string) bool { return strings.Contains(s, "does not exist") }},
	{"empty_content_guard", func(s string) bool { return strings.Contains(s, "content is empty but") }},
}

// classifyMutateFailure classifies a failed mutate call's failure text using
// the same taxonomy and match order as scripts/mutate-session-stats.mjs's
// classify function. Falls back to "other" when nothing matches.
func classifyMutateFailure(text string) string {
	s := strings.ToLower(text)
	for _, class := range mutateFailClasses {
		if class.match(s) {
			return class.name
		}
	}
	return "other"
}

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
