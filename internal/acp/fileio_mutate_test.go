package acp

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	sdk "github.com/caelis-labs/acp-go-sdk"

	"github.com/luispabon/steiner/internal/config"
	"github.com/luispabon/steiner/internal/tool"
	"github.com/luispabon/steiner/internal/tool/builtin"
)

func newEditorMutateTool(t *testing.T, root string, fio *editorFileIO, projectRootOnly bool) tool.ToolDef {
	t.Helper()
	policy := tool.NewPathPolicy(root, config.PathsConfig{ProjectRootOnly: projectRootOnly})
	env := builtin.Env{
		WorkDir:      root,
		PathPolicy:   &policy,
		FileObserved: func(string) bool { return true },
	}
	if fio != nil {
		env.FileReader = fio
		env.FileCommitter = fio
	}
	return builtin.NewMutateTool(env)
}

func runEditorMutate(ctx context.Context, t *testing.T, toolDef tool.ToolDef, input map[string]any) *builtin.MutateResult {
	t.Helper()
	result, err := toolDef.Handler(ctx, input)
	if err != nil {
		t.Fatalf("mutate Handler() error = %v", err)
	}
	got, ok := result.(*builtin.MutateResult)
	if !ok {
		t.Fatalf("mutate Handler() result = %T, want *builtin.MutateResult", result)
	}
	return got
}

func replaceOperation(path, oldString, newString string) map[string]any {
	return map[string]any{"type": "replace", "path": path, "old_string": oldString, "new_string": newString}
}

func TestMutateThroughEditorEditsDirtyBuffer(t *testing.T) {
	root := mustEvalSymlinks(t, t.TempDir())
	notePath := mustWriteFile(t, filepath.Join(root, "note.txt"), "disk one\n")
	client := newEditorTestClient(map[string]string{notePath: "dirty one\n"})
	fio := newEditorTestIO(t, client, root)
	toolDef := newEditorMutateTool(t, root, fio, true)

	got := runEditorMutate(context.Background(), t, toolDef, map[string]any{
		"operations": []any{replaceOperation("note.txt", "dirty one", "DIRTY ONE")},
	})
	if got.OperationsFailed != 0 || got.OperationsApplied != 1 {
		t.Fatalf("mutate result = %#v, want one applied operation", got)
	}
	if len(client.writes) != 1 {
		t.Fatalf("client writes = %d, want 1", len(client.writes))
	}
	if client.writes[0].Path != notePath || client.writes[0].Content != "DIRTY ONE\n" {
		t.Errorf("client write = %+v, want %q with the edited content", client.writes[0], notePath)
	}
	if string(client.writes[0].SessionId) != editorTestSessionID {
		t.Errorf("client write session = %q, want %q", client.writes[0].SessionId, editorTestSessionID)
	}
	if buf := client.buffers[notePath]; buf != "DIRTY ONE\n" {
		t.Errorf("editor buffer = %q, want the edit", buf)
	}
	if disk := readEditorDiskFile(t, notePath); disk != "disk one\n" {
		t.Errorf("disk content = %q, want it untouched", disk)
	}
}

func TestMutateThroughEditorRollsBackOnConcurrentEdit(t *testing.T) {
	root := mustEvalSymlinks(t, t.TempDir())
	aPath := mustWriteFile(t, filepath.Join(root, "a.txt"), "a original\n")
	bPath := mustWriteFile(t, filepath.Join(root, "b.txt"), "b original\n")
	client := newEditorTestClient(map[string]string{
		aPath: "a original\n",
		bPath: "b original\n",
	})
	bReads := 0
	client.readFn = func(_ int, req sdk.ReadTextFileRequest) (sdk.ReadTextFileResponse, error) {
		if req.Path == bPath {
			bReads++
			if bReads == 2 {
				client.setBuffer(bPath, "b concurrent\n")
			}
		}
		return client.readBuffer(req.Path)
	}
	fio := newEditorTestIO(t, client, root)
	toolDef := newEditorMutateTool(t, root, fio, true)

	got := runEditorMutate(context.Background(), t, toolDef, map[string]any{
		"operations": []any{
			replaceOperation("a.txt", "a original", "A ORIGINAL"),
			replaceOperation("b.txt", "b original", "B ORIGINAL"),
		},
	})
	if got.OperationsFailed != 1 || got.OperationsApplied != 0 {
		t.Fatalf("mutate result = %#v, want one failure and nothing applied", got)
	}
	if got.OperationsRolledBack != 2 {
		t.Errorf("OperationsRolledBack = %d, want 2", got.OperationsRolledBack)
	}
	if !strings.Contains(got.Output, builtin.ErrFileChanged.Error()) {
		t.Errorf("Output = %q, want the ErrFileChanged message", got.Output)
	}
	if strings.Contains(got.Output, "rollback failed") {
		t.Errorf("Output = %q, want rollback to succeed", got.Output)
	}
	if buf := client.buffers[aPath]; buf != "a original\n" {
		t.Errorf("a buffer = %q, want rollback to the original", buf)
	}
	if buf := client.buffers[bPath]; buf != "b concurrent\n" {
		t.Errorf("b buffer = %q, want the concurrent edit untouched", buf)
	}
	if len(client.writes) != 2 {
		t.Fatalf("client writes = %d, want commit and rollback", len(client.writes))
	}
	if client.writes[0].Path != aPath || client.writes[0].Content != "A ORIGINAL\n" {
		t.Errorf("first write = %+v, want a edit", client.writes[0])
	}
	if client.writes[1].Path != aPath || client.writes[1].Content != "a original\n" {
		t.Errorf("second write = %+v, want a rollback", client.writes[1])
	}
	for _, path := range []string{aPath, bPath} {
		if got := readEditorDiskFile(t, path); !strings.Contains(got, "original") {
			t.Errorf("disk %s = %q, want it untouched", path, got)
		}
	}
}

func TestMutateThroughEditorRollsBackAfterWriteFailure(t *testing.T) {
	root := mustEvalSymlinks(t, t.TempDir())
	aPath := mustWriteFile(t, filepath.Join(root, "a.txt"), "a original\n")
	bPath := mustWriteFile(t, filepath.Join(root, "b.txt"), "b original\n")
	client := newEditorTestClient(map[string]string{
		aPath: "a original\n",
		bPath: "b original\n",
	})
	client.writeFn = func(call int, req sdk.WriteTextFileRequest) error {
		if call == 2 {
			return errors.New("editor save failed")
		}
		client.applyWrite(req)
		return nil
	}
	fio := newEditorTestIO(t, client, root)
	toolDef := newEditorMutateTool(t, root, fio, true)

	got := runEditorMutate(context.Background(), t, toolDef, map[string]any{
		"operations": []any{
			replaceOperation("a.txt", "a original", "A ORIGINAL"),
			replaceOperation("b.txt", "b original", "B ORIGINAL"),
		},
	})
	if got.OperationsFailed != 1 || got.OperationsApplied != 0 {
		t.Fatalf("mutate result = %#v, want one failure and nothing applied", got)
	}
	if !strings.Contains(got.Output, "editor save failed") {
		t.Errorf("Output = %q, want the client write error", got.Output)
	}
	if strings.Contains(got.Output, "rollback failed") {
		t.Errorf("Output = %q, want rollback to succeed", got.Output)
	}
	if len(client.writes) != 3 {
		t.Fatalf("client writes = %d, want commit a, failed b, rollback a", len(client.writes))
	}
	if client.writes[2].Path != aPath || client.writes[2].Content != "a original\n" {
		t.Errorf("rollback write = %+v, want a restored", client.writes[2])
	}
	if buf := client.buffers[aPath]; buf != "a original\n" {
		t.Errorf("a buffer = %q, want rollback to the original", buf)
	}
	if buf := client.buffers[bPath]; buf != "b original\n" {
		t.Errorf("b buffer = %q, want it untouched", buf)
	}
	for _, path := range []string{aPath, bPath} {
		if got := readEditorDiskFile(t, path); !strings.Contains(got, "original") {
			t.Errorf("disk %s = %q, want it untouched", path, got)
		}
	}
}

func TestMutateThroughEditorRollsBackWhenCancelledDuringCommit(t *testing.T) {
	root := mustEvalSymlinks(t, t.TempDir())
	aPath := mustWriteFile(t, filepath.Join(root, "a.txt"), "a original\n")
	bPath := mustWriteFile(t, filepath.Join(root, "b.txt"), "b original\n")
	client := newEditorTestClient(map[string]string{
		aPath: "a original\n",
		bPath: "b original\n",
	})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	client.writeFn = func(call int, req sdk.WriteTextFileRequest) error {
		client.applyWrite(req)
		if call == 1 {
			cancel()
		}
		return nil
	}
	fio := newEditorTestIO(t, client, root)
	toolDef := newEditorMutateTool(t, root, fio, true)

	got := runEditorMutate(ctx, t, toolDef, map[string]any{
		"operations": []any{
			replaceOperation("a.txt", "a original", "A ORIGINAL"),
			replaceOperation("b.txt", "b original", "B ORIGINAL"),
		},
	})
	if got.OperationsFailed != 1 || got.OperationsApplied != 0 {
		t.Fatalf("mutate result = %#v, want one failure and nothing applied", got)
	}
	if !strings.Contains(got.Output, context.Canceled.Error()) {
		t.Errorf("Output = %q, want the cancellation error", got.Output)
	}
	if strings.Contains(got.Output, "rollback failed") {
		t.Errorf("Output = %q, want rollback to survive cancellation", got.Output)
	}
	if len(client.writes) != 2 {
		t.Fatalf("client writes = %d, want a commit and its rollback", len(client.writes))
	}
	if client.writes[1].Path != aPath || client.writes[1].Content != "a original\n" {
		t.Errorf("rollback write = %+v, want a restored", client.writes[1])
	}
	if buf := client.buffers[aPath]; buf != "a original\n" {
		t.Errorf("a buffer = %q, want rollback to the original", buf)
	}
	if buf := client.buffers[bPath]; buf != "b original\n" {
		t.Errorf("b buffer = %q, want it untouched", buf)
	}
}

func TestMutateThroughEditorCreatesNewFile(t *testing.T) {
	t.Run("create routes through write_text_file", func(t *testing.T) {
		root := mustEvalSymlinks(t, t.TempDir())
		newPath := filepath.Join(root, "new.txt")
		client := newEditorTestClient(nil)
		fio := newEditorTestIO(t, client, root)
		toolDef := newEditorMutateTool(t, root, fio, true)

		got := runEditorMutate(context.Background(), t, toolDef, map[string]any{
			"operations": []any{
				map[string]any{"type": "create", "path": "new.txt", "content": "created\n"},
			},
		})
		if got.OperationsFailed != 0 || got.OperationsApplied != 1 {
			t.Fatalf("mutate result = %#v, want one applied operation", got)
		}
		if len(client.writes) != 1 || client.writes[0].Path != newPath || client.writes[0].Content != "created\n" {
			t.Fatalf("client writes = %+v, want one create of %q", client.writes, newPath)
		}
		if buf := client.buffers[newPath]; buf != "created\n" {
			t.Errorf("editor buffer = %q, want the created content", buf)
		}
		if _, err := os.Stat(newPath); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("stat %s = %v, want the file absent from disk", newPath, err)
		}
	})

	t.Run("create failure guides manual creation", func(t *testing.T) {
		root := mustEvalSymlinks(t, t.TempDir())
		client := newEditorTestClient(nil)
		client.writeFn = func(int, sdk.WriteTextFileRequest) error {
			return errors.New("cannot create new files")
		}
		fio := newEditorTestIO(t, client, root)
		toolDef := newEditorMutateTool(t, root, fio, true)

		got := runEditorMutate(context.Background(), t, toolDef, map[string]any{
			"operations": []any{
				map[string]any{"type": "create", "path": "new.txt", "content": "created\n"},
			},
		})
		if got.OperationsFailed != 1 || got.OperationsApplied != 0 {
			t.Fatalf("mutate result = %#v, want one failure", got)
		}
		if !strings.Contains(got.Output, "create it manually") {
			t.Errorf("Output = %q, want manual-create guidance", got.Output)
		}
	})
}

func TestMutateThroughEditorLeavesUnservedPathsLocal(t *testing.T) {
	t.Run("steiner state path", func(t *testing.T) {
		root := mustEvalSymlinks(t, t.TempDir())
		planPath := mustWriteFile(t, filepath.Join(root, ".steiner", "plans", "plan.md"), "plan\n")
		client := newEditorTestClient(map[string]string{planPath: "dirty plan\n"})
		fio := newEditorTestIO(t, client, root)
		toolDef := newEditorMutateTool(t, root, fio, true)

		got := runEditorMutate(context.Background(), t, toolDef, map[string]any{
			"operations": []any{replaceOperation(".steiner/plans/plan.md", "plan", "PLAN")},
		})
		if got.OperationsFailed != 0 || got.OperationsApplied != 1 {
			t.Fatalf("mutate result = %#v, want one applied operation", got)
		}
		if disk := readEditorDiskFile(t, planPath); disk != "PLAN\n" {
			t.Errorf("disk content = %q, want the edit written locally", disk)
		}
		if len(client.reads) != 0 || len(client.writes) != 0 {
			t.Errorf("client calls = reads %d writes %d, want none", len(client.reads), len(client.writes))
		}
	})

	t.Run("path outside session roots", func(t *testing.T) {
		base := mustEvalSymlinks(t, t.TempDir())
		root := mustMkdir(t, filepath.Join(base, "project"))
		outsidePath := mustWriteFile(t, filepath.Join(base, "outside", "note.txt"), "outside old\n")
		client := newEditorTestClient(map[string]string{outsidePath: "dirty outside\n"})
		fio := newEditorTestIO(t, client, root)
		toolDef := newEditorMutateTool(t, root, fio, false)

		got := runEditorMutate(context.Background(), t, toolDef, map[string]any{
			"operations": []any{replaceOperation(outsidePath, "outside old", "OUTSIDE NEW")},
		})
		if got.OperationsFailed != 0 || got.OperationsApplied != 1 {
			t.Fatalf("mutate result = %#v, want one applied operation", got)
		}
		if disk := readEditorDiskFile(t, outsidePath); disk != "OUTSIDE NEW\n" {
			t.Errorf("disk content = %q, want the edit written locally", disk)
		}
		if len(client.reads) != 0 || len(client.writes) != 0 {
			t.Errorf("client calls = reads %d writes %d, want none", len(client.reads), len(client.writes))
		}
	})
}

func TestMutateWithoutEditorHooksWritesLocalDisk(t *testing.T) {
	root := mustEvalSymlinks(t, t.TempDir())
	notePath := mustWriteFile(t, filepath.Join(root, "note.txt"), "local one\n")
	toolDef := newEditorMutateTool(t, root, nil, true)

	got := runEditorMutate(context.Background(), t, toolDef, map[string]any{
		"operations": []any{replaceOperation("note.txt", "local one", "LOCAL ONE")},
	})
	if got.OperationsFailed != 0 || got.OperationsApplied != 1 {
		t.Fatalf("mutate result = %#v, want one applied operation", got)
	}
	if disk := readEditorDiskFile(t, notePath); disk != "LOCAL ONE\n" {
		t.Errorf("disk content = %q, want the edit written locally", disk)
	}
}
