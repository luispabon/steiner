package builtin

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// localFlipCommitter is a FileRouter whose route for flipPath is local at
// planning and turns editor-served, or errors, once any write has committed.
type localFlipCommitter struct {
	routingCommitter
	flipPath string
	flipErr  error
	flipped  bool
}

var _ FileRouter = (*localFlipCommitter)(nil)

func (c *localFlipCommitter) RouteFile(path string) (bool, error) {
	if path != c.flipPath || !c.flipped {
		return c.Handles(path), nil
	}
	if c.flipErr != nil {
		return false, c.flipErr
	}
	return true, nil
}

func TestMutateLocalToRoutedAfterPreflightNeverWritesDisk(t *testing.T) {
	tests := []struct {
		name    string
		flipErr error
		wantMsg string
	}{
		{name: "route flips to editor", wantMsg: "route changed to the editor"},
		{name: "route errors", flipErr: errors.New("route unavailable"), wantMsg: "route unavailable"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			root := t.TempDir()
			aPath := filepath.Join(root, "a.txt")
			bPath := filepath.Join(root, "b.txt")
			writeRouteFile(t, aPath, "a one\n")
			writeRouteFile(t, bPath, "b one\n")
			committer := &localFlipCommitter{flipPath: bPath, flipErr: tt.flipErr}
			committer.handles = func(path string) bool { return path == aPath }
			committer.write = func(_ context.Context, _ int, _ FileWrite) error {
				committer.flipped = true
				return nil
			}
			toolDef := newRoutingMutateTool(root, nil, committer)

			got := runRoutingMutate(context.Background(), t, toolDef, map[string]any{
				"operations": []any{
					map[string]any{"type": "replace", "path": "a.txt", "old_string": "a one", "new_string": "A ONE"},
					map[string]any{"type": "replace", "path": "b.txt", "old_string": "b one", "new_string": "B ONE"},
				},
			})
			if got.OperationsFailed != 1 || !strings.Contains(got.Output, tt.wantMsg) {
				t.Errorf("mutate result = %#v, want commit failure containing %q", got, tt.wantMsg)
			}
			aRouted := false
			for _, call := range committer.calls {
				if call.Path == bPath {
					t.Errorf("committer wrote %s after its route moved", bPath)
				}
				if call.Path == aPath {
					aRouted = true
				}
			}
			if !aRouted {
				t.Error("committer never saw a write for a.txt; the flip was not exercised")
			}
			assertFile(t, bPath, "b one\n")
			assertFile(t, aPath, "a one\n")
		})
	}
}

// routeErrorCommitter is a FileRouter whose route for failPath fails.
type routeErrorCommitter struct {
	routingCommitter
	failPath string
}

var _ FileRouter = (*routeErrorCommitter)(nil)

func (c *routeErrorCommitter) RouteFile(path string) (bool, error) {
	if path == c.failPath {
		return false, errors.New("route unavailable")
	}
	return c.Handles(path), nil
}

func writeRouteFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
}

// mkSymlinkRouteFixture writes target.txt and a link.txt that points at it.
func mkSymlinkRouteFixture(t *testing.T) (root, targetPath, linkPath string) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("symlink fixtures need symlink support")
	}
	root = t.TempDir()
	targetPath = filepath.Join(root, "target.txt")
	linkPath = filepath.Join(root, "link.txt")
	writeRouteFile(t, targetPath, "target one\n")
	if err := os.Symlink(targetPath, linkPath); err != nil {
		t.Fatalf("symlink: %v", err)
	}
	return root, targetPath, linkPath
}

func TestMutateRouteErrorFailsWithoutFallback(t *testing.T) {
	root := t.TempDir()
	notePath := filepath.Join(root, "note.txt")
	writeRouteFile(t, notePath, "disk one\n")
	committer := &routeErrorCommitter{failPath: notePath}
	toolDef := newRoutingMutateTool(root, nil, committer)

	got := runRoutingMutate(context.Background(), t, toolDef, map[string]any{
		"operations": []any{
			map[string]any{"type": "replace", "path": "note.txt", "old_string": "disk one", "new_string": "DISK ONE"},
		},
	})
	if got.OperationsFailed != 1 || !strings.Contains(got.Output, "route unavailable") {
		t.Errorf("mutate result = %#v, want routing failure", got)
	}
	if len(committer.calls) != 0 {
		t.Errorf("committer calls = %d, want 0", len(committer.calls))
	}
	assertFile(t, notePath, "disk one\n")
}

func TestMutateLocalDeleteIgnoresRouteError(t *testing.T) {
	root := t.TempDir()
	notePath := filepath.Join(root, "note.txt")
	writeRouteFile(t, notePath, "disk one\n")
	committer := &routeErrorCommitter{failPath: notePath}
	toolDef := newRoutingMutateTool(root, nil, committer)

	got := runRoutingMutate(context.Background(), t, toolDef, map[string]any{
		"operations": []any{
			map[string]any{"type": "delete_file", "path": "note.txt"},
		},
	})
	if got.OperationsFailed != 0 || got.OperationsApplied != 1 {
		t.Fatalf("mutate result = %#v, want local delete applied", got)
	}
	if _, err := os.Lstat(notePath); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("note.txt still present: %v", err)
	}
	if len(committer.calls) != 0 {
		t.Errorf("committer calls = %d, want 0", len(committer.calls))
	}
}

func TestMutateSymlinkAliasConflictFailsBeforeWrites(t *testing.T) {
	linkWrite := map[string]any{"type": "replace", "path": "link.txt", "old_string": "target one", "new_string": "LINK ONE"}
	deleteTarget := map[string]any{"type": "delete_file", "path": "target.txt"}
	tests := []struct {
		name string
		ops  []any
	}{
		{name: "write link then delete target", ops: []any{linkWrite, deleteTarget}},
		{name: "delete target then write link", ops: []any{deleteTarget, linkWrite}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			root, targetPath, linkPath := mkSymlinkRouteFixture(t)
			reader := &routingReader{content: map[string]string{targetPath: "target one\n"}}
			committer := &routingCommitter{}
			toolDef := newRoutingMutateTool(root, reader, committer)

			got := runRoutingMutate(context.Background(), t, toolDef, map[string]any{"operations": tt.ops})
			if got.OperationsFailed == 0 || !strings.Contains(got.Output, "split into separate mutate calls") {
				t.Errorf("mutate result = %#v, want alias conflict", got)
			}
			if len(committer.calls) != 0 {
				t.Errorf("committer calls = %d, want 0", len(committer.calls))
			}
			assertFile(t, targetPath, "target one\n")
			if dest, err := os.Readlink(linkPath); err != nil || dest != targetPath {
				t.Errorf("link = (%q, %v), want %q", dest, err, targetPath)
			}
		})
	}
}

func TestMutateSymlinkAliasWithoutHooksUnchanged(t *testing.T) {
	root, _, _ := mkSymlinkRouteFixture(t)
	toolDef := newRoutingMutateTool(root, nil, nil)

	got := runRoutingMutate(context.Background(), t, toolDef, map[string]any{
		"operations": []any{
			map[string]any{"type": "replace", "path": "link.txt", "old_string": "target one", "new_string": "LINK ONE"},
			map[string]any{"type": "delete_file", "path": "target.txt"},
		},
	})
	if got.OperationsFailed != 0 || strings.Contains(got.Output, "split into separate mutate calls") {
		t.Errorf("mutate result = %#v, want the local chain to run without a hook conflict", got)
	}
}

func TestMutateSymlinkLocalOpsStayLocal(t *testing.T) {
	tests := []struct {
		name string
		op   map[string]any
		want string // path that must exist after the call, empty when none
	}{
		{name: "delete link", op: map[string]any{"type": "delete_file", "path": "link.txt"}},
		{name: "move link", op: map[string]any{"type": "move", "from": "link.txt", "to": "moved.txt"}, want: "moved.txt"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			root, targetPath, linkPath := mkSymlinkRouteFixture(t)
			reader := &routingReader{content: map[string]string{targetPath: "target one\n"}}
			committer := &routingCommitter{}
			toolDef := newRoutingMutateTool(root, reader, committer)

			got := runRoutingMutate(context.Background(), t, toolDef, map[string]any{"operations": []any{tt.op}})
			if got.OperationsFailed != 0 {
				t.Fatalf("mutate result = %#v, want local op applied", got)
			}
			if _, err := os.Lstat(linkPath); !errors.Is(err, os.ErrNotExist) {
				t.Errorf("link still present: %v", err)
			}
			if tt.want != "" {
				if _, err := os.Lstat(filepath.Join(root, tt.want)); err != nil {
					t.Errorf("%s missing: %v", tt.want, err)
				}
			}
			assertFile(t, targetPath, "target one\n")
			if len(committer.calls) != 0 {
				t.Errorf("committer calls = %d, want 0 for a local op", len(committer.calls))
			}
		})
	}
}

func TestMutateCreateRouteFlipFailsBeforeWrites(t *testing.T) {
	root := t.TempDir()
	newPath := filepath.Join(root, "new.txt")
	routeCalls := 0
	committer := &routingCommitter{handles: func(path string) bool {
		if path != newPath {
			return true
		}
		routeCalls++
		return routeCalls == 1
	}}
	toolDef := newRoutingMutateTool(root, nil, committer)

	got := runRoutingMutate(context.Background(), t, toolDef, map[string]any{
		"operations": []any{
			map[string]any{"type": "create", "path": "new.txt", "content": "created\n"},
		},
	})
	if got.OperationsFailed != 1 || !strings.Contains(got.Output, "route changed") {
		t.Errorf("mutate result = %#v, want route changed failure", got)
	}
	if len(committer.calls) != 0 {
		t.Errorf("committer calls = %d, want 0", len(committer.calls))
	}
	if _, err := os.Stat(newPath); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("new.txt written after route change: %v", err)
	}
}

func TestMutateRouteFlipAfterPreflightNeverWritesDisk(t *testing.T) {
	root := t.TempDir()
	aPath := filepath.Join(root, "a.txt")
	bPath := filepath.Join(root, "b.txt")
	writeRouteFile(t, aPath, "a one\n")
	writeRouteFile(t, bPath, "b one\n")
	reader := &routingReader{content: map[string]string{aPath: "a one\n", bPath: "b one\n"}}
	flipped := false
	committer := &routingCommitter{
		handles: func(path string) bool { return !flipped || path != bPath },
		write: func(_ context.Context, _ int, w FileWrite) error {
			if w.Path == aPath {
				flipped = true
				return nil
			}
			return fmt.Errorf("b route gone: %w", ErrFileNotWritten)
		},
	}
	toolDef := newRoutingMutateTool(root, reader, committer)

	got := runRoutingMutate(context.Background(), t, toolDef, map[string]any{
		"operations": []any{
			map[string]any{"type": "replace", "path": "a.txt", "old_string": "a one", "new_string": "A ONE"},
			map[string]any{"type": "replace", "path": "b.txt", "old_string": "b one", "new_string": "B ONE"},
		},
	})
	if got.OperationsFailed != 1 {
		t.Errorf("mutate result = %#v, want commit failure", got)
	}
	bCalled := false
	for _, call := range committer.calls {
		if call.Path == bPath {
			bCalled = true
		}
	}
	if !bCalled {
		t.Error("committer never saw a write for b.txt; the flip was not exercised")
	}
	assertFile(t, bPath, "b one\n")
	assertFile(t, aPath, "a one\n")
}
