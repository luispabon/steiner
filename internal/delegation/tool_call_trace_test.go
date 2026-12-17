package delegation

import (
	"bufio"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/luispabon/steiner/internal/output"
)

func readJSONLLines(t *testing.T, path string) []toolCallTraceLine {
	t.Helper()
	f, err := os.Open(path)
	if err != nil {
		t.Fatalf("open %s: %v", path, err)
	}
	defer func() { _ = f.Close() }()

	var lines []toolCallTraceLine
	scanner := bufio.NewScanner(f)
	for scanner.Scan() {
		var line toolCallTraceLine
		if err := json.Unmarshal(scanner.Bytes(), &line); err != nil {
			t.Fatalf("unmarshal line %q: %v", scanner.Text(), err)
		}
		lines = append(lines, line)
	}
	if err := scanner.Err(); err != nil {
		t.Fatalf("scan %s: %v", path, err)
	}
	return lines
}

func TestToolCallTraceWriter_RecordsStartedFinishedPairs(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	w := newToolCallTraceWriterInEpoch(dir, "agent-1", "", "")
	if w == nil {
		t.Fatal("newToolCallTraceWriterInEpoch returned nil")
	}
	defer w.close()

	sink := withToolCallTrace(nil, w)

	calls := []struct {
		tool   string
		callID string
		args   map[string]any
		result string
		errMsg string
	}{
		{"read", "call-1", map[string]any{"path": "a.go"}, "file contents", ""},
		{"bash", "call-2", map[string]any{"command": "ls"}, "listing", ""},
		{"mutate", "call-3", map[string]any{"operations": []any{"x"}}, "", "failed"},
	}

	for i, c := range calls {
		sink.Emit(output.NewToolCallStartedEvent(i, c.tool, c.callID, c.args))
		var err error
		if c.errMsg != "" {
			err = errString(c.errMsg)
		}
		sink.Emit(output.NewToolCallFinishedEvent(i, c.tool, c.callID, c.result, err))
	}

	path, total, failed, counts := w.snapshot()
	if total != len(calls) {
		t.Errorf("total = %d, want %d", total, len(calls))
	}
	if failed != 1 {
		t.Errorf("failed = %d, want 1", failed)
	}
	if counts["read"] != 1 || counts["bash"] != 1 || counts["mutate"] != 1 {
		t.Errorf("counts = %+v, want one each", counts)
	}

	lines := readJSONLLines(t, path)
	if len(lines) != len(calls) {
		t.Fatalf("len(lines) = %d, want %d", len(lines), len(calls))
	}
	for i, line := range lines {
		if line.Tool != calls[i].tool {
			t.Errorf("line[%d].Tool = %q, want %q", i, line.Tool, calls[i].tool)
		}
		wantOK := calls[i].errMsg == ""
		if line.OK != wantOK {
			t.Errorf("line[%d].OK = %v, want %v", i, line.OK, wantOK)
		}
		if line.ArgBytes == 0 {
			t.Errorf("line[%d].ArgBytes = 0, want > 0", i)
		}
	}
}

func TestToolCallTraceWriter_DurationMsFromEventTimestamps(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	w := newToolCallTraceWriterInEpoch(dir, "agent-duration", "", "")
	defer w.close()

	sink := withToolCallTrace(nil, w)

	base := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	started := output.NewToolCallStartedEvent(0, "read", "call-1", nil)
	started.Timestamp = base
	sink.Emit(started)

	finished := output.NewToolCallFinishedEvent(0, "read", "call-1", "ok", nil)
	finished.Timestamp = base.Add(250 * time.Millisecond)
	sink.Emit(finished)

	path, _, _, _ := w.snapshot()
	lines := readJSONLLines(t, path)
	if len(lines) != 1 {
		t.Fatalf("len(lines) = %d, want 1", len(lines))
	}
	if lines[0].DurationMs != 250 {
		t.Errorf("DurationMs = %d, want 250", lines[0].DurationMs)
	}
	if !lines[0].Time.Equal(finished.Timestamp) {
		t.Errorf("Time = %v, want %v", lines[0].Time, finished.Timestamp)
	}
}

type errString string

func (e errString) Error() string { return string(e) }

func TestToolCallTraceWriter_MutateFailClassTaxonomy(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		message string
		want    string
	}{
		{"no match other", "mutate: no match for old_string in file.go", "no_match_other"},
		{"ambiguous match", "mutate: ambiguous match for old_string, 3 occurrences", "ambiguous_match"},
		{"whitespace variant", "mutate: no match for old_string; a normalized whitespace match exists", "no_match_whitespace_variant_exists"},
		{"target exists", "mutate: create failed, file already exists", "target_exists"},
		{"missing operation type", "mutate: operation 1: type is required; valid types: create, write", "unknown_op_type"},
		{"unrecognized", "mutate: something completely different went wrong", "other"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			w := newToolCallTraceWriterInEpoch(dir, "agent-mutate", "", "")
			defer w.close()

			sink := withToolCallTrace(nil, w)
			sink.Emit(output.NewToolCallStartedEvent(0, "mutate", "call-1", map[string]any{"operations": []any{"x"}}))
			sink.Emit(output.NewToolCallFinishedEvent(0, "mutate", "call-1", tt.message, errString(tt.message)))

			path, _, _, _ := w.snapshot()
			lines := readJSONLLines(t, path)
			if len(lines) != 1 {
				t.Fatalf("len(lines) = %d, want 1", len(lines))
			}
			if lines[0].FailClass != tt.want {
				t.Errorf("FailClass = %q, want %q", lines[0].FailClass, tt.want)
			}
		})
	}
}

func TestToolCallTraceWriter_NonMutateFailureHasNoFailClass(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	w := newToolCallTraceWriterInEpoch(dir, "agent-read", "", "")
	defer w.close()

	sink := withToolCallTrace(nil, w)
	sink.Emit(output.NewToolCallStartedEvent(0, "read", "call-1", map[string]any{"path": "a.go"}))
	sink.Emit(output.NewToolCallFinishedEvent(0, "read", "call-1", "no such file", errString("no such file")))

	path, _, _, _ := w.snapshot()
	lines := readJSONLLines(t, path)
	if len(lines) != 1 {
		t.Fatalf("len(lines) = %d, want 1", len(lines))
	}
	if lines[0].FailClass != "" {
		t.Errorf("FailClass = %q, want empty for non-mutate failure", lines[0].FailClass)
	}
}

func TestToolCallTraceWriter_ForwardsToInnerSink(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	w := newToolCallTraceWriterInEpoch(dir, "agent-forward", "", "")
	defer w.close()

	var received []output.Event
	inner := output.SinkFunc(func(e output.Event) { received = append(received, e) })
	sink := withToolCallTrace(inner, w)

	sink.Emit(output.NewToolCallStartedEvent(0, "read", "call-1", nil))
	sink.Emit(output.NewToolCallFinishedEvent(0, "read", "call-1", "ok", nil))

	if len(received) != 2 {
		t.Fatalf("len(received) = %d, want 2", len(received))
	}
}

func TestWithToolCallTrace_NilWriterReturnsInnerUnchanged(t *testing.T) {
	t.Parallel()
	inner := output.SinkFunc(func(output.Event) {})
	got := withToolCallTrace(inner, nil)
	if _, ok := got.(scopedToolCallTraceSink); ok {
		t.Error("withToolCallTrace should not wrap when writer is nil")
	}
}

func TestNewToolCallTraceWriter_EmptyWorkDirOrAgentID(t *testing.T) {
	t.Parallel()
	if w := newToolCallTraceWriterInEpoch("", "agent-1", "", ""); w != nil {
		t.Error("expected nil writer for empty workDir")
	}
	if w := newToolCallTraceWriterInEpoch(t.TempDir(), "", "", ""); w != nil {
		t.Error("expected nil writer for empty agentID")
	}
}

func TestToolCallTraceStore_RegisterAndTake(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	st := newToolCallTraceStore("epoch-registry")
	w := st.newWriter(dir, "agent-registry", "")
	if w == nil {
		t.Fatal("newWriter returned nil")
	}

	fields := st.fields("agent-registry")
	if fields == nil {
		t.Fatal("toolCallTraceFields returned nil, want populated fields")
	}
	if _, ok := fields["trace_file"]; !ok {
		t.Error("missing trace_file field")
	}

	if got := st.fields("agent-registry"); got != nil {
		t.Error("second lookup should return nil; the writer was already taken")
	}
}

// TestToolCallTraceStore_SupervisorsCannotSeeEachOtherWriter verifies two
// runtime epochs keep separate registries and separate files even when they
// write the same child ID in the same session directory.
func TestToolCallTraceStore_SupervisorsCannotSeeEachOtherWriter(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	const sessionID = "sess-shared"
	const agentID = "child-1"

	first := newToolCallTraceStore("epoch-a")
	second := newToolCallTraceStore("epoch-b")
	firstWriter := first.newWriter(dir, agentID, sessionID)
	secondWriter := second.newWriter(dir, agentID, sessionID)
	if firstWriter == nil || secondWriter == nil {
		t.Fatal("newWriter returned nil")
	}
	if firstWriter.path == secondWriter.path {
		t.Fatalf("both epochs write %q, want distinct files", firstWriter.path)
	}
	wantPath := filepath.Join(dir, ".steiner", "traces", sessionID, "epoch-a", agentID+".jsonl")
	if firstWriter.path != wantPath {
		t.Errorf("trace path = %q, want %q", firstWriter.path, wantPath)
	}

	if got := second.fields(agentID); got == nil {
		t.Fatal("second epoch lost its own writer after the first epoch registered one")
	}
	if got := first.fields(agentID); got == nil {
		t.Fatal("first epoch lost its own writer after the second epoch collected its own")
	}
}

// TestToolCallTraceStore_ReopenAppendsWithinEpoch verifies a follow-up run of
// the same child in one epoch appends to the same file.
func TestToolCallTraceStore_ReopenAppendsWithinEpoch(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	st := newToolCallTraceStore("epoch-reopen")
	const agentID = "child-reopen"
	w := st.newWriter(dir, agentID, "sess-reopen")
	if w == nil {
		t.Fatal("newWriter returned nil")
	}
	ts := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	w.started(ts, 0, "read", "call-1", nil)
	w.finished(ts, 0, "read", "call-1", "ok", "")
	if got := st.fields(agentID); got == nil {
		t.Fatal("fields returned nil for a registered writer")
	}

	if err := st.reactivate(agentID); err != nil {
		t.Fatalf("reactivate() error = %v", err)
	}
	w.started(ts, 1, "read", "call-2", nil)
	w.finished(ts, 1, "read", "call-2", "ok", "")
	if got := st.fields(agentID); got == nil {
		t.Fatal("fields returned nil after the follow-up run")
	}

	lines := readJSONLLines(t, w.path)
	if len(lines) != 2 {
		t.Fatalf("trace file has %d lines, want 2 appended by both runs", len(lines))
	}
}

// testAgentID suffixes base with the subtest name so parallel subtests never
// share a tool-call trace registry key: the registry holds one writer per agent
// ID, so a shared ID lets one subtest's writer replace and orphan another's.
func testAgentID(t *testing.T, base string) string {
	t.Helper()
	suffix := strings.NewReplacer("/", "-", "_", "-", " ", "-").Replace(strings.ToLower(t.Name()))
	return base + "-" + suffix
}

// closeChildTraceWriter is retained for fixtures that build a child run and then
// release its trace handle. Bootstrap registers a writer only on a runtime
// epoch's trace store, so those ownerless fixtures create no writer to close.
func closeChildTraceWriter(t *testing.T, agentID string) {
	t.Helper()
	_ = agentID
}

func TestPruneOldToolCallTraces(t *testing.T) {
	t.Parallel()
	tracesDir := t.TempDir()

	staleDir := filepath.Join(tracesDir, "stale-session")
	if err := os.MkdirAll(staleDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(staleDir, "agent.jsonl"), []byte("{}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	staleTime := time.Now().Add(-10 * 24 * time.Hour)
	if err := os.Chtimes(staleDir, staleTime, staleTime); err != nil {
		t.Fatal(err)
	}

	freshDir := filepath.Join(tracesDir, "fresh-session")
	if err := os.MkdirAll(freshDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(freshDir, "agent.jsonl"), []byte("{}\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	pruneOldToolCallTraces(tracesDir, "")

	if _, err := os.Stat(staleDir); !os.IsNotExist(err) {
		t.Errorf("stale session dir still exists: %v", err)
	}
	if _, err := os.Stat(freshDir); err != nil {
		t.Errorf("fresh session dir was removed: %v", err)
	}
}

// TestNewToolCallTraceWriter_ProtectsActiveSessionFromPruning verifies a writer
// opened in a session whose directory predates the retention window keeps that
// session, refreshes its retention clock and still writes, while an unrelated
// stale session is pruned.
func TestNewToolCallTraceWriter_ProtectsActiveSessionFromPruning(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	tracesDir := filepath.Join(dir, ".steiner", "traces")
	const sessionID = "sess-long-lived"

	activeEpoch := filepath.Join(tracesDir, sessionID, "epoch-old")
	if err := os.MkdirAll(activeEpoch, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(activeEpoch, "child-1.jsonl"), []byte("{}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	staleDir := filepath.Join(tracesDir, "stale-session")
	if err := os.MkdirAll(staleDir, 0o755); err != nil {
		t.Fatal(err)
	}

	old := time.Now().Add(-10 * 24 * time.Hour)
	activeSessionDir := filepath.Join(tracesDir, sessionID)
	for _, path := range []string{activeSessionDir, staleDir} {
		if err := os.Chtimes(path, old, old); err != nil {
			t.Fatal(err)
		}
	}

	w := newToolCallTraceWriterInEpoch(dir, "child-3", sessionID, "epoch-old")
	if w == nil {
		t.Fatal("newToolCallTraceWriterInEpoch returned nil for a long-lived session")
	}
	defer w.close()

	if _, err := os.Stat(activeSessionDir); err != nil {
		t.Fatalf("active session directory was pruned: %v", err)
	}
	info, err := os.Stat(activeSessionDir)
	if err != nil {
		t.Fatalf("stat active session directory: %v", err)
	}
	if info.ModTime().Before(time.Now().Add(-time.Hour)) {
		t.Errorf("active session mtime = %v, want it refreshed for the retention clock", info.ModTime())
	}
	ts := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	w.started(ts, 0, "read", "call-1", nil)
	w.finished(ts, 0, "read", "call-1", "ok", "")
	if lines := readJSONLLines(t, w.path); len(lines) != 1 {
		t.Fatalf("trace file has %d lines, want 1 in the surviving session", len(lines))
	}

	if _, err := os.Stat(staleDir); !os.IsNotExist(err) {
		t.Errorf("unrelated stale session dir still exists: %v", err)
	}
}

func TestClassifyMutateFailure_MatchOrder(t *testing.T) {
	t.Parallel()
	// A message matching both "no match for old_string" and the whitespace
	// variant marker must classify as the whitespace variant since it's
	// checked first.
	got := classifyMutateFailure("no match for old_string, but a normalized whitespace match exists")
	if got != "no_match_whitespace_variant_exists" {
		t.Errorf("classifyMutateFailure = %q, want %q", got, "no_match_whitespace_variant_exists")
	}
}

func TestProcessTraceSession_StableWithinProcess(t *testing.T) {
	t.Parallel()
	first := processTraceSession()
	second := processTraceSession()
	if first != second {
		t.Errorf("processTraceSession() changed within the same process: %q vs %q", first, second)
	}
	if len(first) != 12 {
		t.Errorf("processTraceSession() length = %d, want 12", len(first))
	}
	if strings.ContainsAny(first, "ghijklmnopqrstuvwxyzGHIJKLMNOPQRSTUVWXYZ") {
		t.Errorf("processTraceSession() = %q, want hex-only characters", first)
	}
}

func TestTraceSessionID(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name         string
		sessionID    string
		wantFallback bool
	}{
		{"non-empty returns input", "sess-abc123", false},
		{"empty falls back to random", "", true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := traceSessionID(tt.sessionID)
			if tt.wantFallback {
				if got == tt.sessionID {
					t.Errorf("traceSessionID(%q) = %q, want non-empty fallback", tt.sessionID, got)
				}
				// Just verify it's the random process session (stable within process)
				if got != processTraceSession() {
					t.Errorf("traceSessionID(%q) = %q, want %q", tt.sessionID, got, processTraceSession())
				}
			} else if got != tt.sessionID {
				t.Errorf("traceSessionID(%q) = %q, want %q", tt.sessionID, got, tt.sessionID)
			}
		})
	}
}

func TestNewToolCallTraceWriter_WithSessionID(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	sessionID := "test-sess-123"
	w := newToolCallTraceWriterInEpoch(dir, "agent-with-session", sessionID, "")
	if w == nil {
		t.Fatal("newToolCallTraceWriterInEpoch returned nil")
	}
	defer w.close()

	path, _, _, _ := w.snapshot()
	expectedPath := filepath.Join(dir, ".steiner", "traces", sessionID, "agent-with-session.jsonl")
	if path != expectedPath {
		t.Errorf("trace file path = %q, want %q", path, expectedPath)
	}
}
