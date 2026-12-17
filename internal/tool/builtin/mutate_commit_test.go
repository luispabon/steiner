package builtin

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/luispabon/steiner/internal/config"
	"github.com/luispabon/steiner/internal/tool"
)

func TestCommitAtomicWrite_FailureDoesNotCorruptFirstFile(t *testing.T) {
	root := t.TempDir()

	// Create two files in separate directories; we'll inject failure on the
	// second (alphabetically later) without touching the first file's parent.
	bDir := filepath.Join(root, "bdir")
	if err := os.MkdirAll(bDir, 0o755); err != nil {
		t.Fatalf("mkdir bdir: %v", err)
	}
	aPath := filepath.Join(root, "a.txt")
	bPath := filepath.Join(bDir, "b.txt")
	if err := os.WriteFile(aPath, []byte("original a"), 0o644); err != nil {
		t.Fatalf("setup WriteFile %q: %v", aPath, err)
	}
	if err := os.WriteFile(bPath, []byte("original b"), 0o644); err != nil {
		t.Fatalf("setup WriteFile %q: %v", bPath, err)
	}

	// To inject failure on b.txt, make its parent directory read-only.
	// This causes CreateTemp to fail (can't create in read-only dir), while
	// a.txt's parent (root) remains writable.
	if err := os.Chmod(bDir, 0o555); err != nil {
		t.Fatalf("chmod dir to read-only: %v", err)
	}
	t.Cleanup(func() {
		if err := os.Chmod(bDir, 0o755); err != nil {
			t.Errorf("cleanup chmod %q: %v", bDir, err)
		}
	})

	// Skip test when directory permissions are not enforced.
	if runtime.GOOS == "windows" {
		t.Skip("directory permissions are not enforced on windows")
	}
	if os.Geteuid() == 0 {
		t.Skip("test requires non-root")
	}

	// The first operation plans a replace so the clean rollback path runs
	// with a successful replace in the batch.
	toolDef := newMutateTestTool(t, root)
	got := runMutate(t, toolDef, map[string]any{
		"operations": []any{
			map[string]any{
				"type":       "replace",
				"path":       "a.txt",
				"old_string": "original a",
				"new_string": "modified a",
			},
			map[string]any{
				"type":    "write",
				"path":    "bdir/b.txt",
				"content": "modified b",
			},
		},
	})

	// Commit should have failed.
	if got.OperationsFailed != 1 {
		t.Errorf("OperationsFailed = %d, want 1", got.OperationsFailed)
	}
	if got.StartLines != nil {
		t.Errorf("StartLines = %v, want nil after clean rollback", got.StartLines)
	}
	if _, ok := mutateResultJSONKeys(t, got)["start_lines"]; ok {
		t.Error("clean rollback JSON unexpectedly contains 'start_lines' key")
	}

	// First file (a.txt) should be rolled back to original.
	aContent, err := os.ReadFile(aPath)
	if err != nil {
		t.Fatalf("read rolled-back a.txt: %v", err)
	}
	if string(aContent) != "original a" {
		t.Errorf("a.txt content = %q, want %q (rolled back)", string(aContent), "original a")
	}

	// Second file (b.txt) should never have been touched.
	bContent, err := os.ReadFile(bPath)
	if err != nil {
		t.Fatalf("read b.txt: %v", err)
	}
	if string(bContent) != "original b" {
		t.Errorf("b.txt content = %q, want %q (never touched)", string(bContent), "original b")
	}
}

func TestCommitNoLeftoverTempFiles(t *testing.T) {
	root := t.TempDir()

	// Test 1: Successful commit
	toolDef := newMutateTestTool(t, root)
	_ = runMutate(t, toolDef, map[string]any{
		"operations": []any{
			map[string]any{
				"type":    "create",
				"path":    "file1.txt",
				"content": "content1",
			},
			map[string]any{
				"type":    "create",
				"path":    "file2.txt",
				"content": "content2",
			},
		},
	})

	assertDirEntries(t, root, "file1.txt", "file2.txt")

	// Test 2: Failed commit with read-only dir
	bDir := filepath.Join(root, "readonly_dir")
	if err := os.Mkdir(bDir, 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := os.Chmod(bDir, 0o555); err != nil {
		t.Fatalf("chmod: %v", err)
	}
	t.Cleanup(func() {
		if err := os.Chmod(bDir, 0o755); err != nil {
			t.Errorf("cleanup chmod %q: %v", bDir, err)
		}
	})

	if runtime.GOOS == "windows" {
		t.Skip("directory permissions are not enforced on windows")
	}
	if os.Geteuid() == 0 {
		t.Skip("test requires non-root")
	}

	toolDef = newMutateTestTool(t, root)
	_ = runMutate(t, toolDef, map[string]any{
		"operations": []any{
			map[string]any{
				"type":    "create",
				"path":    "readonly_dir/file.txt",
				"content": "content",
			},
		},
	})

	assertDirEntries(t, bDir)
}

func TestCommitRollbackFailureReportsAffectedPaths(t *testing.T) {
	root := t.TempDir()

	if runtime.GOOS == "windows" {
		t.Skip("directory permissions are not enforced on windows")
	}
	if os.Geteuid() == 0 {
		t.Skip("test requires non-root")
	}

	// Create file a.txt with mode 0o444 (read-only). Commit will succeed (temp+rename bypasses
	// the read-only file). But rollback will fail when trying to restore it with os.WriteFile.
	aPath := filepath.Join(root, "a.txt")
	if err := os.WriteFile(aPath, []byte("original a"), 0o444); err != nil {
		t.Fatalf("setup aPath: %v", err)
	}
	t.Cleanup(func() {
		if err := os.Chmod(aPath, 0o755); err != nil {
			t.Errorf("cleanup chmod %q: %v", aPath, err)
		}
	})

	// Create b.txt in a subdirectory that will become read-only.
	bDir := filepath.Join(root, "bdir")
	if err := os.Mkdir(bDir, 0o755); err != nil {
		t.Fatalf("mkdir bDir: %v", err)
	}
	bPath := filepath.Join(bDir, "b.txt")
	if err := os.WriteFile(bPath, []byte("original b"), 0o644); err != nil {
		t.Fatalf("setup bPath: %v", err)
	}

	// Make bDir read-only to fail the write of b.txt (CreateTemp will fail).
	if err := os.Chmod(bDir, 0o555); err != nil {
		t.Fatalf("chmod bDir: %v", err)
	}
	t.Cleanup(func() {
		if err := os.Chmod(bDir, 0o755); err != nil {
			t.Errorf("cleanup chmod %q: %v", bDir, err)
		}
	})

	toolDef := newMutateTestTool(t, root)
	got := runMutate(t, toolDef, map[string]any{
		"operations": []any{
			map[string]any{
				"type":       "replace",
				"path":       "a.txt",
				"old_string": "original a",
				"new_string": "modified a",
			},
			map[string]any{
				"type":    "write",
				"path":    "bdir/b.txt",
				"content": "modified b",
			},
		},
	})

	// Commit should have failed.
	if got.OperationsFailed != 1 {
		t.Errorf("OperationsFailed = %d, want 1", got.OperationsFailed)
	}
	if got.StartLines != nil {
		t.Errorf("StartLines = %v, want nil after dirty rollback", got.StartLines)
	}
	if _, ok := mutateResultJSONKeys(t, got)["start_lines"]; ok {
		t.Error("dirty rollback JSON unexpectedly contains 'start_lines' key")
	}

	// On rollback failure, result should report affected paths.
	if len(got.Paths) == 0 {
		t.Errorf("Paths = %v, want non-empty list of affected paths", got.Paths)
	}

	// Output should mention rollback failure or inconsistent state.
	if !strings.Contains(got.Output, "rollback failure") && !strings.Contains(got.Output, "inconsistent") {
		t.Errorf("Output = %q, want mention of rollback failure or inconsistent state", got.Output)
	}
}

func TestCommitCreatesParentDirInSandbox(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the virtual /tmp tree is POSIX-only; /tmp paths resolve inside the workspace on windows")
	}
	root := t.TempDir()
	sandboxTmpDir := filepath.Join(root, "sandbox_tmp")
	if err := os.Mkdir(sandboxTmpDir, 0o755); err != nil {
		t.Fatalf("mkdir sandbox: %v", err)
	}

	// Create a policy with sandbox tmp dir.
	policy := tool.NewPathPolicyWithSandbox(root, config.PathsConfig{}, sandboxTmpDir)
	toolDef := NewMutateTool(Env{WorkDir: root, PathPolicy: &policy})

	got := runMutate(t, toolDef, map[string]any{
		"operations": []any{
			map[string]any{
				"type":    "create",
				"path":    "/tmp/nested/deep/file.txt",
				"content": "test content",
			},
		},
	})

	// Commit should succeed.
	if got.OperationsFailed != 0 {
		t.Errorf("OperationsFailed = %d, want 0; output: %s", got.OperationsFailed, got.Output)
	}

	// The parent directory should have been created in sandbox.
	nestedPath := filepath.Join(sandboxTmpDir, "nested", "deep")
	info, err := os.Stat(nestedPath)
	if err != nil {
		t.Fatalf("stat nested path: %v", err)
	}
	if !info.IsDir() {
		t.Errorf("nested path is not a directory")
	}

	// The file should exist.
	filePath := filepath.Join(nestedPath, "file.txt")
	content, err := os.ReadFile(filePath)
	if err != nil {
		t.Fatalf("read file: %v", err)
	}
	if string(content) != "test content" {
		t.Errorf("file content = %q, want %q", string(content), "test content")
	}
}

// TestCommitRenameFailureCleansUpTempFile drives the final rename to fail after
// planning passed: the target becomes a directory before commit, so
// fsatomic.WriteFile's rename fails and its cleanup must remove the temp file,
// leaving only the target directory in the workspace. The commit failure is
// then reported through handleCommitFailure so the planner result carries the
// failed status.
func TestCommitRenameFailureCleansUpTempFile(t *testing.T) {
	root := t.TempDir()
	target := filepath.Join(root, "target")
	if err := os.WriteFile(target, []byte("original"), 0o644); err != nil {
		t.Fatalf("setup WriteFile: %v", err)
	}
	planner := &mutatePlanner{env: Env{WorkDir: root}, ctx: context.Background(), states: make(map[string]*mutateFileState)}
	if err := planner.planOperation(1, MutateOperation{Type: "write", Path: "target", Content: "new"}); err != nil {
		t.Fatalf("planOperation() error = %v", err)
	}
	if err := os.Remove(target); err != nil {
		t.Fatalf("setup Remove: %v", err)
	}
	if err := os.Mkdir(target, 0o755); err != nil {
		t.Fatalf("setup Mkdir: %v", err)
	}

	dirtyPaths, failure, err := planner.commit()
	if err == nil {
		t.Fatal("commit() error = nil, want rename failure")
	}
	if !strings.Contains(err.Error(), "rename temp file") {
		t.Errorf("commit() error = %v, want rename temp file failure", err)
	}
	if len(dirtyPaths) != 0 {
		t.Errorf("commit() dirty paths = %v, want none", dirtyPaths)
	}
	if failure.op != "write" || failure.path != "target" {
		t.Errorf("commit() failure = %+v, want write target", failure)
	}

	result := planner.handleCommitFailure(1, dirtyPaths, failure, err)
	if result.OperationsFailed != 1 || result.OperationsApplied != 0 || result.OperationsRolledBack != 1 {
		t.Errorf("result counts = (applied %d, failed %d, rolled back %d), want (0, 1, 1)", result.OperationsApplied, result.OperationsFailed, result.OperationsRolledBack)
	}
	if !strings.Contains(result.Output, "mutate: commit failed") || !strings.Contains(result.Output, "rename temp file") {
		t.Errorf("result.Output = %q, want commit failed with rename temp file", result.Output)
	}
	if result.WasMutated() {
		t.Error("result.WasMutated() = true, want false")
	}
	failedOps := result.FailedOps()
	if len(failedOps) != 1 || failedOps[0].Op != "write" || failedOps[0].Path != "target" || failedOps[0].Reason != ReasonOther {
		t.Errorf("result.FailedOps() = %+v, want one write failure on target with reason %q", failedOps, ReasonOther)
	}
	serialized, marshalErr := json.Marshal(result)
	if marshalErr != nil {
		t.Fatalf("marshal result: %v", marshalErr)
	}
	for _, want := range []string{`"operations_failed":1`, `"operations_applied":0`, "rename temp file"} {
		if !strings.Contains(string(serialized), want) {
			t.Errorf("serialized result = %s, want %q", serialized, want)
		}
	}
	assertDirEntries(t, root, "target")
}

func TestCommitErrFileNotWrittenSkipsUncertainCreate(t *testing.T) {
	root := t.TempDir()
	aPath := filepath.Join(root, "a.txt")
	bPath := filepath.Join(root, "b.txt")
	assertFileWrite(t, aPath, "disk a\n")
	editor := map[string]string{aPath: "hook a\n"}
	committer := &routingCommitter{write: func(_ context.Context, call int, w FileWrite) error {
		if string(w.Expected) != editor[w.Path] {
			return fmt.Errorf("call %d: %w", call, ErrFileChanged)
		}
		if call == 2 {
			return fmt.Errorf("client cannot create files: %w", ErrFileNotWritten)
		}
		editor[w.Path] = string(w.Content)
		return nil
	}}
	toolDef := newRoutingMutateTool(root, &routingReader{content: editor}, committer)

	got := runRoutingMutate(context.Background(), t, toolDef, map[string]any{
		"operations": []any{
			map[string]any{"type": "replace", "path": "a.txt", "old_string": "hook a", "new_string": "NEW A"},
			map[string]any{"type": "create", "path": "b.txt", "content": "new b\n"},
		},
	})
	if got.OperationsFailed != 1 {
		t.Fatalf("OperationsFailed = %d, want 1: %#v", got.OperationsFailed, got)
	}
	if !strings.Contains(got.Output, "client cannot create files") {
		t.Errorf("Output = %q, want the create error", got.Output)
	}
	if strings.Contains(got.Output, "inconsistent state") {
		t.Errorf("Output = %q, want no inconsistent-state report", got.Output)
	}
	if len(got.Paths) != 0 {
		t.Errorf("Paths = %v, want none", got.Paths)
	}
	if len(got.Modified) != 0 {
		t.Errorf("Modified = %v, want none", got.Modified)
	}
	if len(committer.calls) != 3 {
		t.Fatalf("committer calls = %d, want 3 (a write, rejected create, a rollback)", len(committer.calls))
	}
	assertRoutingWrite(t, "write a", committer.calls[0], aPath, "hook a\n", "NEW A\n", true)
	assertRoutingWrite(t, "rejected create", committer.calls[1], bPath, "", "new b\n", false)
	assertRoutingWrite(t, "rollback a", committer.calls[2], aPath, "NEW A\n", "hook a\n", true)
	if editor[aPath] != "hook a\n" {
		t.Errorf("editor[a.txt] = %q, want restored hook bytes", editor[aPath])
	}
	if content, ok := editor[bPath]; ok {
		t.Errorf("editor[b.txt] = %q, want no write for the rejected create", content)
	}
	assertFile(t, aPath, "disk a\n")
	if _, err := os.Stat(bPath); !os.IsNotExist(err) {
		t.Errorf("b.txt stat err = %v, want absent", err)
	}
}

func assertDirEntries(t *testing.T, dir string, want ...string) {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("read dir %q: %v", dir, err)
	}
	got := make([]string, 0, len(entries))
	for _, entry := range entries {
		got = append(got, entry.Name())
	}
	slices.Sort(got)
	want = slices.Clone(want)
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Errorf("entries in %q = %v, want %v", dir, got, want)
	}
}
