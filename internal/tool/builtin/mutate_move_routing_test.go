package builtin

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestMutateMoveRejectsUnsavedEditorChanges(t *testing.T) {
	root := t.TempDir()
	aPath := filepath.Join(root, "a.txt")
	writeRouteFile(t, aPath, "OLD\n")
	reader := &routingReader{content: map[string]string{aPath: "NEW\n"}}
	committer := &routingCommitter{}
	toolDef := newRoutingMutateTool(root, reader, committer)

	got := runRoutingMutate(context.Background(), t, toolDef, map[string]any{
		"operations": []any{
			map[string]any{"type": "move", "from": "a.txt", "to": "b.txt"},
		},
	})
	if got.OperationsFailed != 1 || !strings.Contains(got.Output, "unsaved changes in the editor") {
		t.Errorf("mutate result = %#v, want unsaved-changes failure", got)
	}
	if len(committer.calls) != 0 {
		t.Errorf("committer calls = %d, want 0", len(committer.calls))
	}
	assertFile(t, aPath, "OLD\n")
	if _, err := os.Lstat(filepath.Join(root, "b.txt")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("b.txt exists after rejected move: %v", err)
	}
}

func TestMutateMoveWithMatchingReaderContentSucceeds(t *testing.T) {
	tests := []struct {
		name   string
		reader func(aPath string) *routingReader
	}{
		{
			name:   "reader matches disk",
			reader: func(aPath string) *routingReader { return &routingReader{content: map[string]string{aPath: "OLD\n"}} },
		},
		{
			name:   "reader does not serve path",
			reader: func(string) *routingReader { return &routingReader{} },
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			root := t.TempDir()
			aPath := filepath.Join(root, "a.txt")
			writeRouteFile(t, aPath, "OLD\n")
			committer := &routingCommitter{}
			toolDef := newRoutingMutateTool(root, tt.reader(aPath), committer)

			got := runRoutingMutate(context.Background(), t, toolDef, map[string]any{
				"operations": []any{
					map[string]any{"type": "move", "from": "a.txt", "to": "b.txt"},
				},
			})
			if got.OperationsFailed != 0 || got.OperationsApplied != 1 {
				t.Fatalf("mutate result = %#v, want move applied", got)
			}
			if len(committer.calls) != 0 {
				t.Errorf("committer calls = %d, want 0 for a local move", len(committer.calls))
			}
			if _, err := os.Lstat(aPath); !errors.Is(err, os.ErrNotExist) {
				t.Errorf("a.txt still present: %v", err)
			}
			assertFile(t, filepath.Join(root, "b.txt"), "OLD\n")
		})
	}
}

func TestMutateMoveReaderErrorFailsOnlyMove(t *testing.T) {
	root := t.TempDir()
	aPath := filepath.Join(root, "a.txt")
	writeRouteFile(t, aPath, "OLD\n")
	reader := &routingReader{err: errors.New("editor unavailable")}
	committer := &routingCommitter{}
	toolDef := newRoutingMutateTool(root, reader, committer)

	got := runRoutingMutate(context.Background(), t, toolDef, map[string]any{
		"operations": []any{
			map[string]any{"type": "move", "from": "a.txt", "to": "b.txt"},
			map[string]any{"type": "create", "path": "c.txt", "content": "new\n"},
		},
	})
	if got.OperationsFailed != 1 || got.OperationsSkipped != 0 {
		t.Errorf("mutate result = %#v, want one failed operation and no skipped ones", got)
	}
	if !strings.Contains(got.Output, "cannot check editor state: editor unavailable") {
		t.Errorf("mutate output = %q, want editor state check failure for the move", got.Output)
	}
	if strings.Contains(got.Output, "fatal I/O error") {
		t.Errorf("mutate output = %q, want a non-fatal move failure", got.Output)
	}
	assertFile(t, aPath, "OLD\n")
	for _, name := range []string{"b.txt", "c.txt"} {
		if _, err := os.Lstat(filepath.Join(root, name)); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("%s exists after failed batch: %v", name, err)
		}
	}
}

func TestMutateAliasedRoutedStatesConflict(t *testing.T) {
	root, targetPath, linkPath := mkSymlinkRouteFixture(t)
	reader := &routingReader{content: map[string]string{targetPath: "target one\n"}}
	committer := &routingCommitter{}
	toolDef := newRoutingMutateTool(root, reader, committer)

	got := runRoutingMutate(context.Background(), t, toolDef, map[string]any{
		"operations": []any{
			map[string]any{"type": "replace", "path": "link.txt", "old_string": "target one", "new_string": "LINK ONE"},
			map[string]any{"type": "replace", "path": "target.txt", "old_string": "target one", "new_string": "TARGET ONE"},
		},
	})
	if got.OperationsFailed == 0 || !strings.Contains(got.Output, "split into separate mutate calls") {
		t.Errorf("mutate result = %#v, want routed alias conflict", got)
	}
	if len(committer.calls) != 0 {
		t.Errorf("committer calls = %d, want 0", len(committer.calls))
	}
	assertFile(t, targetPath, "target one\n")
	if dest, err := os.Readlink(linkPath); err != nil || dest != targetPath {
		t.Errorf("link = (%q, %v), want %q", dest, err, targetPath)
	}
}
