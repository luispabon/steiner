package builtin

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/luispabon/steiner/internal/config"
	"github.com/luispabon/steiner/internal/diagnostics"
	"github.com/luispabon/steiner/internal/tool"
)

// mutateErrorCase drives a real mutate call that fails for a specific,
// known reason.
type mutateErrorCase struct {
	name string
	run  func(t *testing.T) *MutateResult
	want string
}

// mutateErrorCases builds real mutate failures — one per classifyMutateError
// reason reachable from mutate's own error space — used both to test the
// classifier and, in TestMutateFailedOps_Invariant, to check that every
// failing MutateResult carries FailedOps detail.
func mutateErrorCases() []mutateErrorCase {
	return []mutateErrorCase{
		{
			name: "no_match",
			run: func(t *testing.T) *MutateResult {
				root := t.TempDir()
				if err := os.WriteFile(filepath.Join(root, "a.txt"), []byte("hello world"), 0o644); err != nil {
					t.Fatalf("setup WriteFile: %v", err)
				}
				toolDef := newMutateTestTool(t, root)
				return runMutate(t, toolDef, map[string]any{
					"operations": []any{
						map[string]any{"type": "replace", "path": "a.txt", "old_string": "nope", "new_string": "x"},
					},
				})
			},
			want: ReasonNoMatch,
		},
		{
			name: "ambiguous_match",
			run: func(t *testing.T) *MutateResult {
				root := t.TempDir()
				if err := os.WriteFile(filepath.Join(root, "a.txt"), []byte("foo foo"), 0o644); err != nil {
					t.Fatalf("setup WriteFile: %v", err)
				}
				toolDef := newMutateTestTool(t, root)
				return runMutate(t, toolDef, map[string]any{
					"operations": []any{
						map[string]any{"type": "replace", "path": "a.txt", "old_string": "foo", "new_string": "bar"},
					},
				})
			},
			want: ReasonAmbiguousMatch,
		},
		{
			name: "missing_file",
			run: func(t *testing.T) *MutateResult {
				root := t.TempDir()
				toolDef := newMutateTestTool(t, root)
				return runMutate(t, toolDef, map[string]any{
					"operations": []any{
						map[string]any{"type": "delete_file", "path": "missing.txt"},
					},
				})
			},
			want: ReasonMissingFile,
		},
		{
			name: "missing_parent_directory",
			run: func(t *testing.T) *MutateResult {
				return runMutate(t, newMutateTestTool(t, t.TempDir()), map[string]any{"operations": []any{map[string]any{"type": "create", "path": "missing/a.txt", "content": "x"}}})
			},
			want: ReasonMissingFile,
		},
		{
			name: "path_policy",
			run: func(t *testing.T) *MutateResult {
				root := t.TempDir()
				outside := "/etc/steiner-stage4-test-outside-root.txt"
				if runtime.GOOS == "windows" {
					// /etc is a relative path on windows, so deny a sibling of the root instead.
					outside = filepath.Join(t.TempDir(), "steiner-stage4-test-outside-root.txt")
				}
				toolDef := newMutateTestTool(t, root)
				return runMutate(t, toolDef, map[string]any{
					"operations": []any{
						map[string]any{"type": "create", "path": outside, "content": "x"},
					},
				})
			},
			want: ReasonPathPolicy,
		},
		{
			name: "stale_read",
			run: func(t *testing.T) *MutateResult {
				root := t.TempDir()
				if err := os.WriteFile(filepath.Join(root, "a.txt"), []byte("hello"), 0o644); err != nil {
					t.Fatalf("setup WriteFile: %v", err)
				}
				policy := tool.NewPathPolicy(root, config.PathsConfig{})
				toolDef := NewMutateTool(Env{WorkDir: root, PathPolicy: &policy})
				return runMutate(t, toolDef, map[string]any{
					"operations": []any{
						map[string]any{"type": "replace", "path": "a.txt", "old_string": "hello", "new_string": "bye"},
					},
				})
			},
			want: ReasonStaleRead,
		},
		{
			name: "io_error",
			run: func(t *testing.T) *MutateResult {
				if runtime.GOOS == "windows" {
					t.Skip("directory permissions are not enforced on windows")
				}
				if os.Geteuid() == 0 {
					t.Skip("test requires non-root")
				}
				root := t.TempDir()
				dir := filepath.Join(root, "sub")
				if err := os.Mkdir(dir, 0o755); err != nil {
					t.Fatalf("setup Mkdir: %v", err)
				}
				path := filepath.Join(dir, "a.txt")
				if err := os.WriteFile(path, []byte("hello"), 0o644); err != nil {
					t.Fatalf("setup WriteFile: %v", err)
				}
				if err := os.Chmod(dir, 0o555); err != nil {
					t.Fatalf("setup Chmod: %v", err)
				}
				t.Cleanup(func() {
					if err := os.Chmod(dir, 0o755); err != nil {
						t.Errorf("cleanup Chmod: %v", err)
					}
				})
				toolDef := newMutateTestTool(t, root)
				return runMutate(t, toolDef, map[string]any{
					"operations": []any{
						map[string]any{"type": "write", "path": "sub/a.txt", "content": "modified"},
					},
				})
			},
			want: ReasonIOError,
		},
		{
			name: "invalid_type",
			run: func(t *testing.T) *MutateResult {
				return runMutate(t, newMutateTestTool(t, t.TempDir()), map[string]any{"operations": []any{map[string]any{"type": "bogus", "path": "a.txt"}}})
			},
			want: ReasonInvalidType,
		},
		{
			name: "invalid_field",
			run: func(t *testing.T) *MutateResult {
				return runMutate(t, newMutateTestTool(t, t.TempDir()), map[string]any{"operations": []any{map[string]any{"type": "create", "path": "a.txt", "old_string": "x"}}})
			},
			want: ReasonInvalidField,
		},
		{
			name: "assertion_failed",
			run: func(t *testing.T) *MutateResult {
				root := t.TempDir()
				if err := os.WriteFile(filepath.Join(root, "a.txt"), []byte("hello"), 0o644); err != nil {
					t.Fatal(err)
				}
				return runMutate(t, newMutateTestTool(t, root), map[string]any{"operations": []any{map[string]any{"type": "write", "path": "a.txt", "content": "updated", "assert_present": []any{"path is required"}}}})
			},
			want: ReasonAssertionFailed,
		},
		{
			name: "already_exists",
			run: func(t *testing.T) *MutateResult {
				root := t.TempDir()
				if err := os.WriteFile(filepath.Join(root, "a.txt"), []byte("hello"), 0o644); err != nil {
					t.Fatal(err)
				}
				return runMutate(t, newMutateTestTool(t, root), map[string]any{"operations": []any{map[string]any{"type": "create", "path": "a.txt", "content": "x"}}})
			},
			want: ReasonAlreadyExists,
		},
		{
			name: "wrong_target",
			run: func(t *testing.T) *MutateResult {
				root := t.TempDir()
				if err := os.Mkdir(filepath.Join(root, "dir"), 0o755); err != nil {
					t.Fatal(err)
				}
				return runMutate(t, newMutateTestTool(t, root), map[string]any{"operations": []any{map[string]any{"type": "write", "path": "dir", "content": "x"}}})
			},
			want: ReasonWrongTarget,
		},
		{
			name: "type_required",
			run: func(t *testing.T) *MutateResult {
				return runMutate(t, newMutateTestTool(t, t.TempDir()), map[string]any{"operations": []any{map[string]any{"path": "a.txt"}}})
			},
			want: ReasonInvalidType,
		},
		{
			name: "path_required",
			run: func(t *testing.T) *MutateResult {
				return runMutate(t, newMutateTestTool(t, t.TempDir()), map[string]any{"operations": []any{map[string]any{"type": "replace", "old_string": "old", "new_string": "new"}}})
			},
			want: ReasonInvalidField,
		},
		{
			name: "empty_old_string_is_invalid_field",
			run: func(t *testing.T) *MutateResult {
				root := t.TempDir()
				if err := os.WriteFile(filepath.Join(root, "a.txt"), []byte("hello"), 0o644); err != nil {
					t.Fatalf("setup WriteFile: %v", err)
				}
				toolDef := newMutateTestTool(t, root)
				return runMutate(t, toolDef, map[string]any{
					"operations": []any{
						map[string]any{"type": "replace", "path": "a.txt", "old_string": "", "new_string": "x"},
					},
				})
			},
			want: ReasonInvalidField,
		},
	}
}

// TestClassifyMutateError drives classifyMutateError from the actual errors
// mutate returns for each supported operation, rather than fabricated
// strings, so a wording change in the planners breaks this test instead of
// silently drifting the classification.
func TestClassifyMutateError(t *testing.T) {
	for _, tt := range mutateErrorCases() {
		t.Run(tt.name, func(t *testing.T) {
			got := tt.run(t)
			failures := got.FailedOps()
			if len(failures) != 1 {
				t.Fatalf("FailedOps() = %v, want exactly one entry", failures)
			}
			if failures[0].Reason != tt.want {
				t.Errorf("FailedOps()[0].Reason = %q, want %q (output: %s)", failures[0].Reason, tt.want, got.Output)
			}
		})
	}
}

func TestClassifyMutateError_OtherCommitFailure(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "target")
	planner := &mutatePlanner{env: Env{WorkDir: root}, ctx: context.Background(), states: make(map[string]*mutateFileState)}
	op := MutateOperation{Type: "create", Path: "target", Content: "content"}
	if err := planner.planOperation(1, op); err != nil {
		t.Fatalf("planOperation() error = %v", err)
	}
	if err := os.Mkdir(path, 0o755); err != nil {
		t.Fatalf("setup Mkdir: %v", err)
	}

	dirtyPaths, failure, err := planner.commit()
	if err == nil {
		t.Fatal("commit() error = nil, want rename failure")
	}
	if len(dirtyPaths) != 0 {
		t.Fatalf("commit() dirty paths = %v, want none", dirtyPaths)
	}
	if failure.op != "write" || failure.path != "target" {
		t.Fatalf("commit() failure = %+v, want write target", failure)
	}
	if got := classifyMutateError(err); got != ReasonOther {
		t.Errorf("classifyMutateError(commit error) = %q, want %q (error: %v)", got, ReasonOther, err)
	}
}

// TestMutateFailedOps_Success asserts a fully successful mutate call carries
// no failure detail, so ops_failed derives to zero for the tool diagnostics
// stream.
func TestMutateFailedOps_Success(t *testing.T) {
	root := t.TempDir()
	toolDef := newMutateTestTool(t, root)
	got := runMutate(t, toolDef, map[string]any{
		"operations": []any{
			map[string]any{"type": "create", "path": "a.txt", "content": "hello"},
		},
	})
	if got.OperationsFailed != 0 {
		t.Fatalf("OperationsFailed = %d, want 0", got.OperationsFailed)
	}
	if failures := got.FailedOps(); len(failures) != 0 {
		t.Fatalf("FailedOps() = %v, want none", failures)
	}
}

// TestMutateFailedOps_PartialFailure asserts a batch with one succeeding and
// one failing operation records exactly one nested failure entry — for the
// failing operation only, never for the one that planned fine — and that no
// absolute path appears anywhere in the recorded detail.
func TestMutateFailedOps_PartialFailure(t *testing.T) {
	root := t.TempDir()
	toolDef := newMutateTestTool(t, root)
	got := runMutate(t, toolDef, map[string]any{
		"operations": []any{
			map[string]any{"type": "create", "path": "a.txt", "content": "hello"},
			map[string]any{"type": "delete_file", "path": "missing.txt"},
		},
	})

	failures := got.FailedOps()
	if len(failures) != 1 {
		t.Fatalf("FailedOps() = %v, want exactly one entry", failures)
	}
	f := failures[0]
	if f.Op != "delete_file" {
		t.Errorf("FailedOps()[0].Op = %q, want %q", f.Op, "delete_file")
	}
	if f.Reason != ReasonMissingFile {
		t.Errorf("FailedOps()[0].Reason = %q, want %q", f.Reason, ReasonMissingFile)
	}
	if strings.Contains(f.Path, root) {
		t.Errorf("FailedOps()[0].Path = %q contains the absolute root %q", f.Path, root)
	}
}

// TestMutateFailedOpsUsesFixedLabels checks a failed operation's op is a fixed
// label: a valid type passes through, and any other type becomes invalid without
// its text reaching the tool record.
func TestMutateFailedOpsUsesFixedLabels(t *testing.T) {
	tests := []struct {
		name    string
		opType  string
		want    string
		leakRaw bool
	}{
		{name: "valid type unchanged", opType: "delete_file", want: "delete_file"},
		{name: "valid type trimmed", opType: " delete_file\t", want: "delete_file"},
		{name: "unknown word", opType: "rename", want: invalidOpLabel, leakRaw: true},
		{name: "number-like word", opType: "42", want: invalidOpLabel},
		{name: "empty", opType: "", want: invalidOpLabel},
		{name: "blank", opType: "   ", want: invalidOpLabel},
		{name: "oversized", opType: strings.Repeat("x", 200), want: invalidOpLabel, leakRaw: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			root := t.TempDir()
			executor, diagDir := mutateStreamExecutor(t, root)
			result, err := executor.Execute(context.Background(), "mutate", "call-1", map[string]any{
				"operations": []any{map[string]any{"type": tt.opType, "path": "secret-missing.txt"}},
			})
			if err != nil {
				t.Fatalf("Execute() error = %v", err)
			}
			got, ok := result.(*MutateResult)
			if !ok {
				t.Fatalf("Execute() result = %T, want *MutateResult", result)
			}
			failures := got.FailedOps()
			if len(failures) != 1 {
				t.Fatalf("FailedOps() = %v, want exactly one entry", failures)
			}
			if failures[0].Op != tt.want {
				t.Errorf("FailedOps()[0].Op = %q, want %q", failures[0].Op, tt.want)
			}

			_, line := readMutateRecord(t, diagDir)
			if raw := strings.TrimSpace(tt.opType); tt.leakRaw && strings.Contains(line, raw) {
				t.Errorf("tool record contains raw type %q:\n%s", raw, line)
			}
		})
	}
}

// TestMutateFailedOps_EmptyOperations asserts the "operations is required"
// failure — which never enters the per-operation loop — still records a
// failure entry, so it cannot silently surface as outcome "ok" upstream.
func TestMutateFailedOps_EmptyOperations(t *testing.T) {
	root := t.TempDir()
	toolDef := newMutateTestTool(t, root)
	got := runMutate(t, toolDef, map[string]any{"operations": []any{}})

	if got.OperationsFailed == 0 {
		t.Fatalf("OperationsFailed = 0, want nonzero")
	}
	failures := got.FailedOps()
	if len(failures) == 0 {
		t.Fatalf("FailedOps() is empty on a failed call; a failed mutate would be recorded as outcome %q", "ok")
	}
	if failures[0].Reason != ReasonInvalidField {
		t.Errorf("FailedOps()[0].Reason = %q, want %q", failures[0].Reason, ReasonInvalidField)
	}
}

// TestMutateFailedOps_Invariant asserts every failing MutateResult produced
// across this file's scenarios carries at least one FailedOps entry — the
// invariant tool.recordDiagnostics relies on to avoid reporting a failed
// mutate as outcome "ok".
func TestMutateFailedOps_Invariant(t *testing.T) {
	for _, tt := range mutateErrorCases() {
		t.Run(tt.name, func(t *testing.T) {
			got := tt.run(t)
			if got.OperationsFailed != 0 && len(got.FailedOps()) == 0 {
				t.Fatalf("OperationsFailed = %d but FailedOps() is empty (output: %s)", got.OperationsFailed, got.Output)
			}
		})
	}
}

// TestMutateToolStream_EndToEnd exercises the real seam that
// tool.Executor.recordDiagnostics depends on: a genuine *MutateResult
// returned through tool.Executor.Execute, asserted via the emitted
// diagnostics JSON decoded generically (not through the writer's own
// payload struct), so a wrong json tag can't round-trip clean. This is the
// path executor_tool_stream_test.go's fakeMutateResult cannot cover, since
// that package cannot import builtin without cycling.
func TestMutateToolStream_EndToEnd(t *testing.T) {
	root := t.TempDir()
	diagDir := t.TempDir()

	writer, err := diagnostics.New(diagnostics.Options{Dir: diagDir, Streams: diagnostics.Streams{Tool: true}})
	if err != nil {
		t.Fatalf("diagnostics.New() error = %v", err)
	}
	t.Cleanup(func() { _ = writer.Close() })

	policy := tool.NewPathPolicy(root, config.PathsConfig{})
	toolDef := NewMutateTool(Env{WorkDir: root, PathPolicy: &policy, FileObserved: func(string) bool { return true }})
	registry := tool.NewRegistry(toolDef)
	executor := tool.NewExecutor(registry, config.Config{}, nil, root, "", tool.Unsandboxed{})
	executor.WithDiagnostics(writer)

	if _, err := executor.Execute(context.Background(), "mutate", "call-1", map[string]any{
		"operations": []any{
			map[string]any{"type": "create", "path": "a.txt", "content": "hello"},
			map[string]any{"type": "delete_file", "path": "missing.txt"},
		},
	}); err != nil {
		t.Fatalf("Execute() error = %v", err)
	}

	raw, err := os.ReadFile(filepath.Join(diagDir, "tool.jsonl"))
	if err != nil {
		t.Fatalf("read tool.jsonl: %v", err)
	}
	if strings.Contains(string(raw), root) {
		t.Fatalf("tool.jsonl contains the absolute root %q:\n%s", root, raw)
	}

	lines := strings.Split(strings.TrimSpace(string(raw)), "\n")
	if len(lines) != 1 {
		t.Fatalf("tool.jsonl has %d lines, want 1:\n%s", len(lines), raw)
	}

	var rec map[string]any
	if err := json.Unmarshal([]byte(lines[0]), &rec); err != nil {
		t.Fatalf("unmarshal record: %v", err)
	}
	payload, ok := rec["payload"].(map[string]any)
	if !ok {
		t.Fatalf("payload = %v, want an object", rec["payload"])
	}

	if got := payload["tool"]; got != "mutate" {
		t.Errorf("payload[tool] = %v, want %q", got, "mutate")
	}
	if got := payload["outcome"]; got != "error" {
		t.Errorf("payload[outcome] = %v, want %q", got, "error")
	}
	if got := payload["ops_total"]; got != float64(2) {
		t.Errorf("payload[ops_total] = %v, want 2", got)
	}
	if got := payload["ops_failed"]; got != float64(1) {
		t.Errorf("payload[ops_failed] = %v, want 1", got)
	}

	failures, ok := payload["failures"].([]any)
	if !ok || len(failures) != 1 {
		t.Fatalf("payload[failures] = %v, want exactly one entry", payload["failures"])
	}
	failure, ok := failures[0].(map[string]any)
	if !ok {
		t.Fatalf("failures[0] = %v, want an object", failures[0])
	}
	if got := failure["op"]; got != "delete_file" {
		t.Errorf("failures[0][op] = %v, want %q", got, "delete_file")
	}
	if got := failure["reason"]; got != ReasonMissingFile {
		t.Errorf("failures[0][reason] = %v, want %q", got, ReasonMissingFile)
	}
	if got := failure["path_ext"]; got != ".txt" {
		t.Errorf("failures[0][path_ext] = %v, want %q", got, ".txt")
	}
}
