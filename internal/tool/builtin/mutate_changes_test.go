package builtin

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/luispabon/steiner/internal/config"
	"github.com/luispabon/steiner/internal/tool"
)

type changesCtxKey struct{}

type changesNotification struct {
	ctx     context.Context
	callID  string
	changes []FileChange
}

type changesObserver struct {
	calls []changesNotification
}

func (o *changesObserver) FilesChanged(ctx context.Context, callID string, changes []FileChange) {
	o.calls = append(o.calls, changesNotification{
		ctx:     ctx,
		callID:  callID,
		changes: append([]FileChange(nil), changes...),
	})
}

func newChangesMutateTool(root string, reader WorkspaceFileReader, committer FileCommitter, observer FileChangeObserver) tool.ToolDef {
	policy := tool.NewPathPolicy(root, config.PathsConfig{ProjectRootOnly: true})
	return NewMutateTool(Env{
		WorkDir:        root,
		PathPolicy:     &policy,
		FileObserved:   func(string) bool { return true },
		FileReader:     reader,
		FileCommitter:  committer,
		ChangeObserver: observer,
	})
}

func runChangesMutate(ctx context.Context, t *testing.T, toolDef tool.ToolDef, input map[string]any) *MutateResult {
	t.Helper()
	resultI, err := toolDef.Handler(ctx, input)
	if err != nil {
		t.Fatalf("mutate Handler() error = %v", err)
	}
	result, ok := resultI.(*MutateResult)
	if !ok {
		t.Fatalf("mutate Handler() result = %T, want *MutateResult", resultI)
	}
	return result
}

func assertChanges(t *testing.T, got, want []FileChange) {
	t.Helper()
	if !slices.Equal(got, want) {
		t.Errorf("changes = %#v, want %#v", got, want)
	}
}

func TestMutateChangesEmitsAllKindsWithContext(t *testing.T) {
	root := t.TempDir()
	mustWrite(t, filepath.Join(root, "edit.txt"), "before\n")
	mustWrite(t, filepath.Join(root, "old.txt"), "gone\n")
	mustWrite(t, filepath.Join(root, "src.txt"), "moved\n")
	observer := &changesObserver{}
	toolDef := newChangesMutateTool(root, nil, nil, observer)
	ctx := context.WithValue(context.Background(), changesCtxKey{}, "request-ctx")
	ctx = context.WithValue(ctx, tool.ExecutionCallIDKey{}, "call-123")

	got := runChangesMutate(ctx, t, toolDef, map[string]any{
		"operations": []any{
			map[string]any{"type": "create", "path": "new.txt", "content": "new\n"},
			map[string]any{"type": "replace", "path": "edit.txt", "old_string": "before", "new_string": "after"},
			map[string]any{"type": "delete_file", "path": "old.txt"},
			map[string]any{"type": "move", "from": "src.txt", "to": "dst.txt"},
		},
	})
	if got.OperationsFailed != 0 || got.OperationsApplied != 4 {
		t.Fatalf("mutate result = %#v, want 4 applied and 0 failed", got)
	}
	if len(observer.calls) != 1 {
		t.Fatalf("observer calls = %d, want 1", len(observer.calls))
	}
	call := observer.calls[0]
	if call.ctx != ctx {
		t.Errorf("observer ctx = %v, want request context %v", call.ctx, ctx)
	}
	if call.ctx.Value(changesCtxKey{}) != "request-ctx" {
		t.Errorf("observer ctx value = %v, want request-ctx", call.ctx.Value(changesCtxKey{}))
	}
	if call.callID != "call-123" {
		t.Errorf("observer callID = %q, want %q", call.callID, "call-123")
	}
	want := []FileChange{
		{
			Path:      filepath.Join(root, "dst.txt"),
			FromPath:  filepath.Join(root, "src.txt"),
			Op:        fileChangeMove,
			OldText:   "moved\n",
			NewText:   "moved\n",
			OldExists: true,
			NewExists: true,
		},
		{
			Path:      filepath.Join(root, "edit.txt"),
			Op:        fileChangeModify,
			OldText:   "before\n",
			NewText:   "after\n",
			OldExists: true,
			NewExists: true,
		},
		{
			Path:      filepath.Join(root, "new.txt"),
			Op:        fileChangeCreate,
			NewText:   "new\n",
			OldExists: false,
			NewExists: true,
		},
		{
			Path:      filepath.Join(root, "old.txt"),
			Op:        fileChangeDelete,
			OldText:   "gone\n",
			OldExists: true,
			NewExists: false,
		},
	}
	assertChanges(t, call.changes, want)
}

func TestMutateChangesUsesHookInputForBeforeText(t *testing.T) {
	root := t.TempDir()
	notePath := filepath.Join(root, "note.txt")
	mustWrite(t, notePath, "disk stale\n")
	reader := &routingReader{content: map[string]string{notePath: "editor buffer\n"}}
	committer := &routingCommitter{}
	observer := &changesObserver{}
	toolDef := newChangesMutateTool(root, reader, committer, observer)

	got := runChangesMutate(context.Background(), t, toolDef, map[string]any{
		"operations": []any{
			map[string]any{"type": "replace", "path": "note.txt", "old_string": "editor buffer", "new_string": "edited buffer"},
		},
	})
	if got.OperationsFailed != 0 || got.OperationsApplied != 1 {
		t.Fatalf("mutate result = %#v", got)
	}
	if len(committer.calls) != 1 {
		t.Fatalf("committer calls = %d, want 1", len(committer.calls))
	}
	if string(committer.calls[0].Expected) != "editor buffer\n" {
		t.Errorf("committer Expected = %q, want hook bytes", committer.calls[0].Expected)
	}
	if len(observer.calls) != 1 {
		t.Fatalf("observer calls = %d, want 1", len(observer.calls))
	}
	if observer.calls[0].callID != "" {
		t.Errorf("observer callID = %q, want empty without context value", observer.calls[0].callID)
	}
	want := []FileChange{{
		Path:      notePath,
		Op:        fileChangeModify,
		OldText:   "editor buffer\n",
		NewText:   "edited buffer\n",
		OldExists: true,
		NewExists: true,
	}}
	assertChanges(t, observer.calls[0].changes, want)
}

func TestMutateChangesCollapsesMoveChain(t *testing.T) {
	root := t.TempDir()
	sourcePath := filepath.Join(root, "a.txt")
	mustWrite(t, sourcePath, "one\n")
	observer := &changesObserver{}
	toolDef := newChangesMutateTool(root, nil, nil, observer)

	got := runChangesMutate(context.Background(), t, toolDef, map[string]any{
		"operations": []any{
			map[string]any{"type": "replace", "path": "a.txt", "old_string": "one", "new_string": "ONE"},
			map[string]any{"type": "move", "from": "a.txt", "to": "b.txt"},
			map[string]any{"type": "move", "from": "b.txt", "to": "c.txt"},
			map[string]any{"type": "replace", "path": "c.txt", "old_string": "ONE", "new_string": "final"},
		},
	})
	if got.OperationsFailed != 0 || got.OperationsApplied != 4 {
		t.Fatalf("mutate result = %#v", got)
	}
	if len(observer.calls) != 1 {
		t.Fatalf("observer calls = %d, want 1", len(observer.calls))
	}
	want := []FileChange{{
		Path:      filepath.Join(root, "c.txt"),
		FromPath:  sourcePath,
		Op:        fileChangeMove,
		OldText:   "one\n",
		NewText:   "final\n",
		OldExists: true,
		NewExists: true,
	}}
	assertChanges(t, observer.calls[0].changes, want)
}

func TestMutateChangesOverlappingMovesFallBackToNetChanges(t *testing.T) {
	tests := []struct {
		name  string
		setup []string
		ops   []any
		want  func(root string) []FileChange
	}{
		{
			name:  "move then recreate source",
			setup: []string{"a.txt=old\n"},
			ops: []any{
				map[string]any{"type": "move", "from": "a.txt", "to": "b.txt"},
				map[string]any{"type": "create", "path": "a.txt", "content": "new\n"},
			},
			want: func(root string) []FileChange {
				return []FileChange{
					{Path: filepath.Join(root, "a.txt"), Op: fileChangeModify, OldText: "old\n", NewText: "new\n", OldExists: true, NewExists: true},
					{Path: filepath.Join(root, "b.txt"), Op: fileChangeCreate, NewText: "old\n", OldExists: false, NewExists: true},
				}
			},
		},
		{
			name:  "move then recreate destination",
			setup: []string{"a.txt=A\n"},
			ops: []any{
				map[string]any{"type": "move", "from": "a.txt", "to": "b.txt"},
				map[string]any{"type": "delete_file", "path": "b.txt"},
				map[string]any{"type": "create", "path": "b.txt", "content": "B\n"},
			},
			want: func(root string) []FileChange {
				return []FileChange{
					{Path: filepath.Join(root, "a.txt"), Op: fileChangeDelete, OldText: "A\n", OldExists: true, NewExists: false},
					{Path: filepath.Join(root, "b.txt"), Op: fileChangeCreate, NewText: "B\n", OldExists: false, NewExists: true},
				}
			},
		},
		{
			name:  "delete recreate then move",
			setup: []string{"a.txt=A\n"},
			ops: []any{
				map[string]any{"type": "delete_file", "path": "a.txt"},
				map[string]any{"type": "create", "path": "a.txt", "content": "NEW\n"},
				map[string]any{"type": "move", "from": "a.txt", "to": "b.txt"},
			},
			want: func(root string) []FileChange {
				return []FileChange{
					{Path: filepath.Join(root, "a.txt"), Op: fileChangeDelete, OldText: "A\n", OldExists: true, NewExists: false},
					{Path: filepath.Join(root, "b.txt"), Op: fileChangeCreate, NewText: "NEW\n", OldExists: false, NewExists: true},
				}
			},
		},
		{
			name:  "moves cross",
			setup: []string{"a.txt=A\n", "c.txt=C\n"},
			ops: []any{
				map[string]any{"type": "move", "from": "a.txt", "to": "b.txt"},
				map[string]any{"type": "move", "from": "c.txt", "to": "a.txt"},
			},
			want: func(root string) []FileChange {
				return []FileChange{
					{Path: filepath.Join(root, "a.txt"), Op: fileChangeModify, OldText: "A\n", NewText: "C\n", OldExists: true, NewExists: true},
					{Path: filepath.Join(root, "b.txt"), Op: fileChangeCreate, NewText: "A\n", OldExists: false, NewExists: true},
					{Path: filepath.Join(root, "c.txt"), Op: fileChangeDelete, OldText: "C\n", OldExists: true, NewExists: false},
				}
			},
		},
		{
			name:  "move then delete destination",
			setup: []string{"a.txt=A\n"},
			ops: []any{
				map[string]any{"type": "move", "from": "a.txt", "to": "b.txt"},
				map[string]any{"type": "delete_file", "path": "b.txt"},
			},
			want: func(root string) []FileChange {
				return []FileChange{
					{Path: filepath.Join(root, "a.txt"), Op: fileChangeDelete, OldText: "A\n", OldExists: true, NewExists: false},
				}
			},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			for _, fixture := range tc.setup {
				name, content, ok := splitFixture(fixture)
				if !ok {
					t.Fatalf("bad fixture %q", fixture)
				}
				mustWrite(t, filepath.Join(root, name), content)
			}
			observer := &changesObserver{}
			toolDef := newChangesMutateTool(root, nil, nil, observer)

			got := runChangesMutate(context.Background(), t, toolDef, map[string]any{"operations": tc.ops})
			if got.OperationsFailed != 0 {
				t.Fatalf("mutate result = %#v", got)
			}
			if len(observer.calls) != 1 {
				t.Fatalf("observer calls = %d, want 1", len(observer.calls))
			}
			assertChanges(t, observer.calls[0].changes, tc.want(root))
		})
	}
}

func splitFixture(fixture string) (string, string, bool) {
	for i := 0; i < len(fixture); i++ {
		if fixture[i] == '=' {
			return fixture[:i], fixture[i+1:], true
		}
	}
	return "", "", false
}

func TestMutateChangesSkipsAbsentBeforeAndAfter(t *testing.T) {
	root := t.TempDir()
	observer := &changesObserver{}
	toolDef := newChangesMutateTool(root, nil, nil, observer)

	got := runChangesMutate(context.Background(), t, toolDef, map[string]any{
		"operations": []any{
			map[string]any{"type": "create", "path": "temp.txt", "content": "temp\n"},
			map[string]any{"type": "delete_file", "path": "temp.txt"},
		},
	})
	if got.OperationsFailed != 0 {
		t.Fatalf("mutate result = %#v", got)
	}
	if len(observer.calls) != 1 {
		t.Fatalf("observer calls = %d, want 1", len(observer.calls))
	}
	if len(observer.calls[0].changes) != 0 {
		t.Errorf("changes = %#v, want none", observer.calls[0].changes)
	}
}

func TestMutateChangesPreservesFlagsForBinaryAndEmptyText(t *testing.T) {
	root := t.TempDir()
	notePath := filepath.Join(root, "note.txt")
	mustWrite(t, notePath, "disk\n")
	reader := &routingReader{content: map[string]string{notePath: string([]byte{0xff, 0xfe})}}
	committer := &routingCommitter{}
	observer := &changesObserver{}
	toolDef := newChangesMutateTool(root, reader, committer, observer)

	got := runChangesMutate(context.Background(), t, toolDef, map[string]any{
		"operations": []any{
			map[string]any{"type": "write", "path": "note.txt", "content": "text\n"},
			map[string]any{"type": "create", "path": "empty.txt", "content": ""},
		},
	})
	if got.OperationsFailed != 0 {
		t.Fatalf("mutate result = %#v", got)
	}
	if len(observer.calls) != 1 {
		t.Fatalf("observer calls = %d, want 1", len(observer.calls))
	}
	want := []FileChange{
		{Path: filepath.Join(root, "empty.txt"), Op: fileChangeCreate, OldExists: false, NewExists: true},
		{Path: notePath, Op: fileChangeModify, NewText: "text\n", OldBinary: true, OldExists: true, NewExists: true},
	}
	assertChanges(t, observer.calls[0].changes, want)
}

func TestStateFileChangeTextRules(t *testing.T) {
	binary := []byte{0xff, 0xfe}
	tests := []struct {
		name  string
		state *mutateFileState
		want  FileChange
		ok    bool
	}{
		{
			name:  "binary create",
			state: &mutateFileState{path: "/tmp/new.bin", originalExists: false, exists: true, content: binary},
			want:  FileChange{Path: "/tmp/new.bin", Op: fileChangeCreate, NewBinary: true, OldExists: false, NewExists: true},
			ok:    true,
		},
		{
			name:  "binary modify",
			state: &mutateFileState{path: "/tmp/a.bin", originalExists: true, original: binary, exists: true, content: binary},
			want:  FileChange{Path: "/tmp/a.bin", Op: fileChangeModify, OldBinary: true, NewBinary: true, OldExists: true, NewExists: true},
			ok:    true,
		},
		{
			name:  "binary delete",
			state: &mutateFileState{path: "/tmp/a.bin", originalExists: true, original: binary, exists: false},
			want:  FileChange{Path: "/tmp/a.bin", Op: fileChangeDelete, OldBinary: true, OldExists: true, NewExists: false},
			ok:    true,
		},
		{
			name:  "text to binary modify",
			state: &mutateFileState{path: "/tmp/a.bin", originalExists: true, original: []byte("old\n"), exists: true, content: binary},
			want:  FileChange{Path: "/tmp/a.bin", Op: fileChangeModify, OldText: "old\n", NewBinary: true, OldExists: true, NewExists: true},
			ok:    true,
		},
		{
			name:  "empty delete",
			state: &mutateFileState{path: "/tmp/empty.txt", originalExists: true, original: []byte{}, exists: false},
			want:  FileChange{Path: "/tmp/empty.txt", Op: fileChangeDelete, OldExists: true, NewExists: false},
			ok:    true,
		},
		{
			name:  "absent throughout",
			state: &mutateFileState{path: "/tmp/gone.txt"},
			ok:    false,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := stateFileChange(tc.state)
			if ok != tc.ok {
				t.Fatalf("stateFileChange ok = %v, want %v", ok, tc.ok)
			}
			if !ok {
				return
			}
			if got != tc.want {
				t.Errorf("stateFileChange = %#v, want %#v", got, tc.want)
			}
		})
	}
}

func TestCommittedMoveChangeBinaryFlags(t *testing.T) {
	binary := []byte{0xff, 0xfe}
	from := &mutateFileState{path: "/tmp/src.bin", original: binary, originalExists: true, exists: false}
	to := &mutateFileState{path: "/tmp/dst.bin", content: binary, exists: true}

	got := committedMoveChange(from, to)
	want := FileChange{
		Path:      "/tmp/dst.bin",
		FromPath:  "/tmp/src.bin",
		Op:        fileChangeMove,
		OldBinary: true,
		NewBinary: true,
		OldExists: true,
		NewExists: true,
	}
	if got != want {
		t.Errorf("committedMoveChange = %#v, want %#v", got, want)
	}
}

func TestMutateChangesNotNotifiedOnFailedCalls(t *testing.T) {
	t.Run("plan failure", func(t *testing.T) {
		root := t.TempDir()
		mustWrite(t, filepath.Join(root, "note.txt"), "disk\n")
		observer := &changesObserver{}
		toolDef := newChangesMutateTool(root, nil, nil, observer)

		got := runChangesMutate(context.Background(), t, toolDef, map[string]any{
			"operations": []any{
				map[string]any{"type": "create", "path": "new.txt", "content": "new\n"},
				map[string]any{"type": "replace", "path": "note.txt", "old_string": "missing", "new_string": "x"},
			},
		})
		if got.OperationsFailed == 0 {
			t.Fatalf("mutate result = %#v, want failure", got)
		}
		if len(observer.calls) != 0 {
			t.Errorf("observer calls = %d, want none", len(observer.calls))
		}
		if _, err := os.Stat(filepath.Join(root, "new.txt")); !os.IsNotExist(err) {
			t.Errorf("new.txt exists after failed plan, stat err = %v", err)
		}
	})

	commitFailures := []struct {
		name     string
		failure  func(call int) error
		wantCall int
	}{
		{
			name: "conflict failure",
			failure: func(call int) error {
				if call == 2 {
					return fmt.Errorf("precondition failed: %w", ErrFileChanged)
				}
				return nil
			},
			wantCall: 3,
		},
		{
			name: "uncertain failure",
			failure: func(call int) error {
				if call == 2 {
					return errors.New("editor write failed")
				}
				return nil
			},
			wantCall: 4,
		},
	}
	for _, tc := range commitFailures {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			aPath := filepath.Join(root, "a.txt")
			bPath := filepath.Join(root, "b.txt")
			mustWrite(t, aPath, "disk a\n")
			mustWrite(t, bPath, "disk b\n")
			reader := &routingReader{content: map[string]string{aPath: "hook a\n", bPath: "hook b\n"}}
			committer := &routingCommitter{write: func(_ context.Context, call int, _ FileWrite) error {
				return tc.failure(call)
			}}
			observer := &changesObserver{}
			toolDef := newChangesMutateTool(root, reader, committer, observer)

			got := runChangesMutate(context.Background(), t, toolDef, map[string]any{
				"operations": []any{
					map[string]any{"type": "replace", "path": "a.txt", "old_string": "hook a", "new_string": "NEW A"},
					map[string]any{"type": "replace", "path": "b.txt", "old_string": "hook b", "new_string": "NEW B"},
				},
			})
			if got.OperationsFailed == 0 {
				t.Fatalf("mutate result = %#v, want failure", got)
			}
			if len(observer.calls) != 0 {
				t.Errorf("observer calls = %d, want none", len(observer.calls))
			}
			if len(committer.calls) != tc.wantCall {
				t.Errorf("committer calls = %d, want %d", len(committer.calls), tc.wantCall)
			}
		})
	}
}
