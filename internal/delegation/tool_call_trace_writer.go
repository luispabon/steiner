package delegation

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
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

// mutateFailClass describes one mutate failure class. A class matches when any
// group has all of its literals present in the lowercased failure text, which
// mirrors the || between groups and && within a group in
// scripts/mutate-session-stats.mjs's FAIL_CLASSES.
type mutateFailClass struct {
	name   string
	groups [][]string
}

func (c mutateFailClass) match(text string) bool {
	for _, group := range c.groups {
		if containsAllLiterals(text, group) {
			return true
		}
	}
	return false
}

func containsAllLiterals(text string, literals []string) bool {
	for _, literal := range literals {
		if !strings.Contains(text, literal) {
			return false
		}
	}
	return true
}

// mutateFailClasses mirrors scripts/mutate-session-stats.mjs's FAIL_CLASSES,
// in the same match order. Keep both lists in sync; TestMutateFailClassesSync
// pins the two.
var mutateFailClasses = []mutateFailClass{
	{name: "no_match_whitespace_variant_exists", groups: [][]string{{"no match for old_string", "normalized whitespace match exists"}}},
	{name: "no_match_other", groups: [][]string{{"no match for old_string"}}},
	{name: "ambiguous_match", groups: [][]string{{"ambiguous match"}}},
	{name: "line_replace_guard_mismatch", groups: [][]string{{"contains old_string"}, {"want exactly 1"}}},
	{name: "line_replace_newline_in_old_string", groups: [][]string{{"contains newline characters"}}},
	{name: "line_replace_missing_old_string", groups: [][]string{{"requires old_string for safety"}}},
	{name: "empty_old_string", groups: [][]string{{"old_string is empty"}}},
	{name: "wrong_field_for_op", groups: [][]string{{"is not valid for this operation type"}}},
	{name: "unknown_op_type", groups: [][]string{{"type is required"}, {"unsupported type"}}},
	{name: "line_out_of_range", groups: [][]string{{"is outside file with"}, {"exceeds file length"}}},
	{name: "bad_line_number", groups: [][]string{{"line must be >="}}},
	{name: "file_hash_stale", groups: [][]string{{"file_hash"}}},
	{name: "parent_dir_missing", groups: [][]string{{"parent directory"}}},
	{name: "assertion_failed", groups: [][]string{{"assert_present failed"}, {"assert_absent failed"}}},
	{name: "target_exists", groups: [][]string{{"already exists"}}},
	{name: "target_missing", groups: [][]string{{"does not exist"}}},
	{name: "empty_content_guard", groups: [][]string{{"content is empty but"}}},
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
