package builtin

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/luispabon/steiner/internal/config"
	"github.com/luispabon/steiner/internal/tool"
)

type routingCtxKey struct{}

type routingReader struct {
	content map[string]string
	err     error
	paths   []string
	ctxs    []context.Context
}

func (r *routingReader) ReadFile(ctx context.Context, path string) ([]byte, bool, error) {
	r.paths = append(r.paths, path)
	r.ctxs = append(r.ctxs, ctx)
	if r.err != nil {
		return nil, true, r.err
	}
	if content, ok := r.content[path]; ok {
		return []byte(content), true, nil
	}
	return nil, false, nil
}

type routingCommitter struct {
	handles func(path string) bool
	write   func(ctx context.Context, call int, w FileWrite) error
	calls   []FileWrite
	ctxs    []context.Context
}

func (c *routingCommitter) Handles(path string) bool {
	if c.handles == nil {
		return true
	}
	return c.handles(path)
}

func (c *routingCommitter) WriteFile(ctx context.Context, w FileWrite) error {
	copied := w
	copied.Expected = append([]byte(nil), w.Expected...)
	copied.Content = append([]byte(nil), w.Content...)
	c.calls = append(c.calls, copied)
	c.ctxs = append(c.ctxs, ctx)
	if c.write != nil {
		return c.write(ctx, len(c.calls), w)
	}
	return nil
}

func newRoutingMutateTool(root string, reader WorkspaceFileReader, committer FileCommitter) tool.ToolDef {
	policy := tool.NewPathPolicy(root, config.PathsConfig{ProjectRootOnly: true})
	return NewMutateTool(Env{
		WorkDir:       root,
		PathPolicy:    &policy,
		FileObserved:  func(string) bool { return true },
		FileReader:    reader,
		FileCommitter: committer,
	})
}

func runRoutingMutate(ctx context.Context, t *testing.T, toolDef tool.ToolDef, input map[string]any) *MutateResult {
	t.Helper()
	result, err := toolDef.Handler(ctx, input)
	if err != nil {
		t.Fatalf("mutate Handler() error = %v", err)
	}
	got, ok := result.(*MutateResult)
	if !ok {
		t.Fatalf("mutate Handler() result = %T, want *MutateResult", result)
	}
	return got
}

func assertRoutingWrite(t *testing.T, label string, call FileWrite, path, expected, content string, expectedExists bool) {
	t.Helper()
	if call.Path != path {
		t.Errorf("%s Path = %q, want %q", label, call.Path, path)
	}
	if string(call.Expected) != expected {
		t.Errorf("%s Expected = %q, want %q", label, call.Expected, expected)
	}
	if call.ExpectedExists != expectedExists {
		t.Errorf("%s ExpectedExists = %v, want %v", label, call.ExpectedExists, expectedExists)
	}
	if string(call.Content) != content {
		t.Errorf("%s Content = %q, want %q", label, call.Content, content)
	}
}

func TestMutateRoutingCommitsThroughCommitter(t *testing.T) {
	t.Run("existing file", func(t *testing.T) {
		root := t.TempDir()
		notePath := filepath.Join(root, "note.txt")
		if err := os.WriteFile(notePath, []byte("disk one\n"), 0o640); err != nil {
			t.Fatalf("write fixture: %v", err)
		}
		// The snapshot mode comes from the OS, which on Windows reports 0666 for a writable file.
		info, err := os.Stat(notePath)
		if err != nil {
			t.Fatalf("stat fixture: %v", err)
		}
		fixtureMode := info.Mode().Perm()
		reader := &routingReader{content: map[string]string{notePath: "hook one\n"}}
		committer := &routingCommitter{}
		toolDef := newRoutingMutateTool(root, reader, committer)
		ctx := context.WithValue(context.Background(), routingCtxKey{}, "call-42")

		got := runRoutingMutate(ctx, t, toolDef, map[string]any{
			"operations": []any{
				map[string]any{"type": "replace", "path": "note.txt", "old_string": "hook one", "new_string": "HOOK ONE"},
			},
		})
		if got.OperationsFailed != 0 || got.OperationsApplied != 1 {
			t.Fatalf("mutate result = %#v", got)
		}
		if len(reader.paths) != 1 || reader.paths[0] != notePath {
			t.Errorf("reader paths = %v, want [%s]", reader.paths, notePath)
		}
		if v := reader.ctxs[0].Value(routingCtxKey{}); v != "call-42" {
			t.Errorf("reader ctx value = %v, want call-42", v)
		}
		if len(committer.calls) != 1 {
			t.Fatalf("committer calls = %d, want 1", len(committer.calls))
		}
		assertRoutingWrite(t, "forward", committer.calls[0], notePath, "hook one\n", "HOOK ONE\n", true)
		if committer.calls[0].Mode != fixtureMode {
			t.Errorf("forward Mode = %v, want %v", committer.calls[0].Mode, fixtureMode)
		}
		if v := committer.ctxs[0].Value(routingCtxKey{}); v != "call-42" {
			t.Errorf("committer ctx value = %v, want call-42", v)
		}
		assertFile(t, notePath, "disk one\n")
		if want := FileContentHash([]byte("HOOK ONE\n")); got.FileHashes["note.txt"] != want {
			t.Errorf("FileHashes[note.txt] = %q, want %q", got.FileHashes["note.txt"], want)
		}
	})

	t.Run("new file", func(t *testing.T) {
		root := t.TempDir()
		newPath := filepath.Join(root, "new.txt")
		reader := &routingReader{}
		committer := &routingCommitter{}
		toolDef := newRoutingMutateTool(root, reader, committer)

		got := runRoutingMutate(context.Background(), t, toolDef, map[string]any{
			"operations": []any{
				map[string]any{"type": "create", "path": "new.txt", "content": "new\n"},
			},
		})
		if got.OperationsFailed != 0 || got.OperationsApplied != 1 {
			t.Fatalf("mutate result = %#v", got)
		}
		if len(reader.paths) != 0 {
			t.Errorf("reader paths = %v, want none", reader.paths)
		}
		if len(committer.calls) != 1 {
			t.Fatalf("committer calls = %d, want 1", len(committer.calls))
		}
		assertRoutingWrite(t, "forward create", committer.calls[0], newPath, "", "new\n", false)
		if committer.calls[0].Mode != 0o644 {
			t.Errorf("forward create Mode = %v, want 0644", committer.calls[0].Mode)
		}
		if _, err := os.Stat(newPath); !os.IsNotExist(err) {
			t.Errorf("new.txt created on disk, err=%v", err)
		}
	})
}

func TestMutateRoutingSymlinkTargetIdentity(t *testing.T) {
	root := t.TempDir()
	realPath := filepath.Join(root, "real.txt")
	linkPath := filepath.Join(root, "link.txt")
	if err := os.WriteFile(realPath, []byte("disk real\n"), 0o640); err != nil {
		t.Fatalf("write fixture: %v", err)
	}
	mustSymlink(t, "real.txt", linkPath)
	target, err := filepath.EvalSymlinks(linkPath)
	if err != nil {
		t.Fatalf("resolve link: %v", err)
	}
	// The snapshot mode comes from the OS, which on Windows reports 0666 for a writable file.
	info, err := os.Stat(realPath)
	if err != nil {
		t.Fatalf("stat fixture: %v", err)
	}
	fixtureMode := info.Mode().Perm()
	reader := &routingReader{content: map[string]string{target: "hook real\n"}}
	committer := &routingCommitter{}
	toolDef := newRoutingMutateTool(root, reader, committer)

	got := runRoutingMutate(context.Background(), t, toolDef, map[string]any{
		"operations": []any{
			map[string]any{
				"type":       "replace",
				"path":       "link.txt",
				"old_string": "hook real",
				"new_string": "NEW real",
				"file_hash":  FileContentHash([]byte("hook real\n")),
			},
		},
	})
	if got.OperationsFailed != 0 || got.OperationsApplied != 1 {
		t.Fatalf("mutate result = %#v", got)
	}
	if len(reader.paths) != 1 || reader.paths[0] != target {
		t.Errorf("reader paths = %v, want [%s]", reader.paths, target)
	}
	if len(committer.calls) != 1 {
		t.Fatalf("committer calls = %d, want 1", len(committer.calls))
	}
	assertRoutingWrite(t, "symlink write", committer.calls[0], target, "hook real\n", "NEW real\n", true)
	if committer.calls[0].Mode != fixtureMode {
		t.Errorf("symlink write Mode = %v, want %v", committer.calls[0].Mode, fixtureMode)
	}
	assertFile(t, realPath, "disk real\n")
	assertLink(t, linkPath)
	if want := FileContentHash([]byte("NEW real\n")); got.FileHashes["link.txt"] != want {
		t.Errorf("FileHashes[link.txt] = %q, want %q", got.FileHashes["link.txt"], want)
	}
}

func TestMutateRoutingPureLocalDeleteAndMoveSkipHooks(t *testing.T) {
	t.Run("delete", func(t *testing.T) {
		root := t.TempDir()
		notePath := filepath.Join(root, "note.txt")
		assertFileWrite(t, notePath, "disk\n")
		reader := &routingReader{content: map[string]string{notePath: "hook\n"}}
		committer := &routingCommitter{}
		toolDef := newRoutingMutateTool(root, reader, committer)

		got := runRoutingMutate(context.Background(), t, toolDef, map[string]any{
			"operations": []any{
				map[string]any{
					"type":      "delete_file",
					"path":      "note.txt",
					"file_hash": FileContentHash([]byte("disk\n")),
				},
			},
		})
		if got.OperationsFailed != 0 || got.OperationsApplied != 1 {
			t.Fatalf("mutate result = %#v", got)
		}
		if len(reader.paths) != 0 {
			t.Errorf("reader paths = %v, want none", reader.paths)
		}
		if len(committer.calls) != 0 {
			t.Errorf("committer calls = %v, want none", committer.calls)
		}
		if _, err := os.Stat(notePath); !os.IsNotExist(err) {
			t.Errorf("note.txt still present, err=%v", err)
		}
	})

	t.Run("move", func(t *testing.T) {
		root := t.TempDir()
		srcPath := filepath.Join(root, "src.txt")
		dstPath := filepath.Join(root, "dst.txt")
		assertFileWrite(t, srcPath, "disk src\n")
		// Move checks the editor buffer for unsaved changes, so the reader must
		// agree with disk for the local move to proceed.
		reader := &routingReader{content: map[string]string{srcPath: "disk src\n"}}
		committer := &routingCommitter{}
		toolDef := newRoutingMutateTool(root, reader, committer)

		got := runRoutingMutate(context.Background(), t, toolDef, map[string]any{
			"operations": []any{
				map[string]any{
					"type":      "move",
					"from":      "src.txt",
					"to":        "dst.txt",
					"file_hash": FileContentHash([]byte("disk src\n")),
				},
			},
		})
		if got.OperationsFailed != 0 || got.OperationsApplied != 1 {
			t.Fatalf("mutate result = %#v", got)
		}
		if len(reader.paths) != 1 || reader.paths[0] != srcPath {
			t.Errorf("reader paths = %v, want one source check on %s", reader.paths, srcPath)
		}
		if len(committer.calls) != 0 {
			t.Errorf("committer calls = %v, want none", committer.calls)
		}
		assertFile(t, dstPath, "disk src\n")
		if _, err := os.Stat(srcPath); !os.IsNotExist(err) {
			t.Errorf("src.txt still present, err=%v", err)
		}
		if want := FileContentHash([]byte("disk src\n")); got.FileHashes["dst.txt"] != want {
			t.Errorf("FileHashes[dst.txt] = %q, want %q", got.FileHashes["dst.txt"], want)
		}
	})
}

func assertFileWrite(t *testing.T, path, content string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatalf("write fixture %q: %v", path, err)
	}
}

func TestMutateRoutingRejectsMixedChains(t *testing.T) {
	tests := []struct {
		name           string
		ops            []any
		readerOnly     bool
		diskA          string
		wantReaderCall int
	}{
		{
			name: "content then delete",
			ops: []any{
				map[string]any{"type": "replace", "path": "a.txt", "old_string": "hook a", "new_string": "NEW A"},
				map[string]any{"type": "delete_file", "path": "a.txt"},
			},
			wantReaderCall: 1,
		},
		{
			name: "delete then content",
			ops: []any{
				map[string]any{"type": "delete_file", "path": "a.txt"},
				map[string]any{"type": "replace", "path": "a.txt", "old_string": "hook a", "new_string": "NEW A"},
			},
		},
		{
			name: "content then move",
			ops: []any{
				map[string]any{"type": "replace", "path": "a.txt", "old_string": "hook a", "new_string": "NEW A"},
				map[string]any{"type": "move", "from": "a.txt", "to": "b.txt"},
			},
			wantReaderCall: 1,
		},
		{
			name: "move then content",
			ops: []any{
				map[string]any{"type": "move", "from": "a.txt", "to": "b.txt"},
				map[string]any{"type": "replace", "path": "b.txt", "old_string": "hook b", "new_string": "NEW B"},
			},
			// Move checks the source against the editor buffer, so disk matches
			// the reader here and the mixed chain is what fails.
			diskA:          "hook a\n",
			wantReaderCall: 1,
		},
		{
			name: "reader only content then delete",
			ops: []any{
				map[string]any{"type": "replace", "path": "a.txt", "old_string": "hook a", "new_string": "NEW A"},
				map[string]any{"type": "delete_file", "path": "a.txt"},
			},
			readerOnly:     true,
			wantReaderCall: 1,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			aPath := filepath.Join(root, "a.txt")
			bPath := filepath.Join(root, "b.txt")
			diskA := tc.diskA
			if diskA == "" {
				diskA = "disk a\n"
			}
			assertFileWrite(t, aPath, diskA)
			reader := &routingReader{content: map[string]string{aPath: "hook a\n", bPath: "hook b\n"}}
			var committer FileCommitter
			var fakeCommitter *routingCommitter
			if !tc.readerOnly {
				fakeCommitter = &routingCommitter{}
				committer = fakeCommitter
			}
			toolDef := newRoutingMutateTool(root, reader, committer)

			got := runRoutingMutate(context.Background(), t, toolDef, map[string]any{"operations": tc.ops})
			if got.OperationsFailed != 1 {
				t.Fatalf("OperationsFailed = %d, want 1: %#v", got.OperationsFailed, got)
			}
			if got.OperationsRolledBack != 1 {
				t.Errorf("OperationsRolledBack = %d, want 1", got.OperationsRolledBack)
			}
			if !strings.Contains(got.Output, "separate mutate calls") {
				t.Errorf("Output = %q, want split-into-separate-calls error", got.Output)
			}
			if len(reader.paths) != tc.wantReaderCall {
				t.Errorf("reader paths = %v, want %d calls", reader.paths, tc.wantReaderCall)
			}
			if fakeCommitter != nil && len(fakeCommitter.calls) != 0 {
				t.Errorf("committer calls = %v, want none", fakeCommitter.calls)
			}
			assertFile(t, aPath, diskA)
			if _, err := os.Stat(bPath); !os.IsNotExist(err) {
				t.Errorf("b.txt exists after rejected move, err=%v", err)
			}
		})
	}
}

func TestMutateRoutingNoHooksPreservesChains(t *testing.T) {
	tests := []struct {
		name   string
		files  map[string]string
		ops    []any
		want   map[string]string
		absent []string
	}{
		{
			name:  "replace then delete",
			files: map[string]string{"a.txt": "one\ntwo\n"},
			ops: []any{
				map[string]any{"type": "replace", "path": "a.txt", "old_string": "one", "new_string": "ONE"},
				map[string]any{"type": "delete_file", "path": "a.txt"},
			},
			absent: []string{"a.txt"},
		},
		{
			name:  "write then move",
			files: map[string]string{"a.txt": "old\n"},
			ops: []any{
				map[string]any{"type": "write", "path": "a.txt", "content": "new\n"},
				map[string]any{"type": "move", "from": "a.txt", "to": "b.txt"},
			},
			want:   map[string]string{"b.txt": "new\n"},
			absent: []string{"a.txt"},
		},
		{
			name:  "delete then create",
			files: map[string]string{"a.txt": "old\n"},
			ops: []any{
				map[string]any{"type": "delete_file", "path": "a.txt"},
				map[string]any{"type": "create", "path": "a.txt", "content": "new\n"},
			},
			want: map[string]string{"a.txt": "new\n"},
		},
		{
			name:  "move then write",
			files: map[string]string{"a.txt": "old\n"},
			ops: []any{
				map[string]any{"type": "move", "from": "a.txt", "to": "b.txt"},
				map[string]any{"type": "write", "path": "b.txt", "content": "edited\n"},
			},
			want:   map[string]string{"b.txt": "edited\n"},
			absent: []string{"a.txt"},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			for name, content := range tc.files {
				assertFileWrite(t, filepath.Join(root, name), content)
			}
			toolDef := newRoutingMutateTool(root, nil, nil)

			got := runRoutingMutate(context.Background(), t, toolDef, map[string]any{"operations": tc.ops})
			if got.OperationsFailed != 0 || got.OperationsApplied != len(tc.ops) {
				t.Fatalf("mutate result = %#v", got)
			}
			for name, content := range tc.want {
				assertFile(t, filepath.Join(root, name), content)
			}
			for _, name := range tc.absent {
				if _, err := os.Stat(filepath.Join(root, name)); !os.IsNotExist(err) {
					t.Errorf("%s exists after chain, err=%v", name, err)
				}
			}
		})
	}
}

func TestMutateRoutingLocalFirstPathKeepsLocalViewWithReaderOnly(t *testing.T) {
	root := t.TempDir()
	aPath := filepath.Join(root, "a.txt")
	assertFileWrite(t, aPath, "disk a\n")
	reader := &routingReader{content: map[string]string{aPath: "hook a\n"}}
	toolDef := newRoutingMutateTool(root, reader, nil)

	got := runRoutingMutate(context.Background(), t, toolDef, map[string]any{
		"operations": []any{
			map[string]any{"type": "delete_file", "path": "a.txt"},
			map[string]any{"type": "create", "path": "a.txt", "content": "new\n"},
			map[string]any{"type": "replace", "path": "a.txt", "old_string": "new", "new_string": "NEW"},
		},
	})
	if got.OperationsFailed != 0 || got.OperationsApplied != 3 {
		t.Fatalf("mutate result = %#v", got)
	}
	if len(reader.paths) != 0 {
		t.Errorf("reader paths = %v, want none for local-first path", reader.paths)
	}
	assertFile(t, aPath, "NEW\n")
}

func TestMutateRoutingErrFileChangedRollsBackEarlierWrites(t *testing.T) {
	root := t.TempDir()
	paths := make(map[string]string, 3)
	readerContent := make(map[string]string, 3)
	for _, name := range []string{"a", "b", "c"} {
		path := filepath.Join(root, name+".txt")
		paths[name] = path
		assertFileWrite(t, path, "disk "+name+"\n")
		readerContent[path] = "hook " + name + "\n"
	}
	committer := &routingCommitter{write: func(_ context.Context, call int, _ FileWrite) error {
		if call == 3 {
			return fmt.Errorf("precondition failed: %w", ErrFileChanged)
		}
		return nil
	}}
	toolDef := newRoutingMutateTool(root, &routingReader{content: readerContent}, committer)

	got := runRoutingMutate(context.Background(), t, toolDef, map[string]any{
		"operations": []any{
			map[string]any{"type": "replace", "path": "a.txt", "old_string": "hook a", "new_string": "NEW A"},
			map[string]any{"type": "replace", "path": "b.txt", "old_string": "hook b", "new_string": "NEW B"},
			map[string]any{"type": "replace", "path": "c.txt", "old_string": "hook c", "new_string": "NEW C"},
		},
	})
	if got.OperationsFailed != 1 {
		t.Fatalf("OperationsFailed = %d, want 1: %#v", got.OperationsFailed, got)
	}
	if !strings.Contains(got.Output, ErrFileChanged.Error()) {
		t.Errorf("Output = %q, want %q", got.Output, ErrFileChanged.Error())
	}
	if strings.Contains(got.Output, "inconsistent state") {
		t.Errorf("Output = %q, want no dirty paths", got.Output)
	}
	if len(got.Paths) != 0 {
		t.Errorf("Paths = %v, want none", got.Paths)
	}
	if len(committer.calls) != 5 {
		t.Fatalf("committer calls = %d, want 5", len(committer.calls))
	}
	assertRoutingWrite(t, "write a", committer.calls[0], paths["a"], "hook a\n", "NEW A\n", true)
	assertRoutingWrite(t, "write b", committer.calls[1], paths["b"], "hook b\n", "NEW B\n", true)
	assertRoutingWrite(t, "write c", committer.calls[2], paths["c"], "hook c\n", "NEW C\n", true)
	assertRoutingWrite(t, "rollback b", committer.calls[3], paths["b"], "NEW B\n", "hook b\n", true)
	assertRoutingWrite(t, "rollback a", committer.calls[4], paths["a"], "NEW A\n", "hook a\n", true)
	for name, path := range paths {
		assertFile(t, path, "disk "+name+"\n")
	}
}

func TestMutateRoutingUncertainWriteCleanup(t *testing.T) {
	root := t.TempDir()
	aPath := filepath.Join(root, "a.txt")
	bPath := filepath.Join(root, "b.txt")
	assertFileWrite(t, aPath, "disk a\n")
	assertFileWrite(t, bPath, "disk b\n")
	editor := map[string]string{aPath: "hook a\n", bPath: "hook b\n"}
	committer := &routingCommitter{write: func(_ context.Context, call int, w FileWrite) error {
		if string(w.Expected) != editor[w.Path] {
			return fmt.Errorf("call %d: %w", call, ErrFileChanged)
		}
		editor[w.Path] = string(w.Content)
		if call == 2 {
			return errors.New("editor connection lost")
		}
		return nil
	}}
	toolDef := newRoutingMutateTool(root, &routingReader{content: map[string]string{
		aPath: "hook a\n",
		bPath: "hook b\n",
	}}, committer)

	got := runRoutingMutate(context.Background(), t, toolDef, map[string]any{
		"operations": []any{
			map[string]any{"type": "replace", "path": "a.txt", "old_string": "hook a", "new_string": "NEW A"},
			map[string]any{"type": "replace", "path": "b.txt", "old_string": "hook b", "new_string": "NEW B"},
		},
	})
	if got.OperationsFailed != 1 {
		t.Fatalf("OperationsFailed = %d, want 1: %#v", got.OperationsFailed, got)
	}
	if !strings.Contains(got.Output, "editor connection lost") {
		t.Errorf("Output = %q, want write error", got.Output)
	}
	if strings.Contains(got.Output, "inconsistent state") {
		t.Errorf("Output = %q, want no dirty paths after cleanup", got.Output)
	}
	if len(got.Paths) != 0 {
		t.Errorf("Paths = %v, want none", got.Paths)
	}
	if len(committer.calls) != 4 {
		t.Fatalf("committer calls = %d, want 4", len(committer.calls))
	}
	assertRoutingWrite(t, "write a", committer.calls[0], aPath, "hook a\n", "NEW A\n", true)
	assertRoutingWrite(t, "write b", committer.calls[1], bPath, "hook b\n", "NEW B\n", true)
	assertRoutingWrite(t, "cleanup b", committer.calls[2], bPath, "NEW B\n", "hook b\n", true)
	assertRoutingWrite(t, "rollback a", committer.calls[3], aPath, "NEW A\n", "hook a\n", true)
	if editor[aPath] != "hook a\n" || editor[bPath] != "hook b\n" {
		t.Errorf("editor state = %v, want original hook bytes", editor)
	}
	assertFile(t, aPath, "disk a\n")
	assertFile(t, bPath, "disk b\n")
}

func TestMutateRoutingUncertainCleanupFailureReportsDirty(t *testing.T) {
	root := t.TempDir()
	aPath := filepath.Join(root, "a.txt")
	bPath := filepath.Join(root, "b.txt")
	assertFileWrite(t, aPath, "disk a\n")
	assertFileWrite(t, bPath, "disk b\n")
	// The reader and committer share one editor buffer so a write that landed
	// stays visible to the rollback proof.
	editor := map[string]string{aPath: "hook a\n", bPath: "hook b\n"}
	reader := &routingReader{content: editor}
	committer := &routingCommitter{write: func(_ context.Context, call int, w FileWrite) error {
		if string(w.Expected) != editor[w.Path] {
			return fmt.Errorf("call %d cannot verify: %w", call, ErrFileChanged)
		}
		switch call {
		case 1:
			editor[w.Path] = string(w.Content)
			return nil
		case 2:
			// The write landed before the committer failed, and cleanup cannot
			// roll it back, so the new bytes remain in the editor.
			editor[w.Path] = string(w.Content)
			return errors.New("write rejected")
		case 3:
			return errors.New("cleanup failed")
		default:
			editor[w.Path] = string(w.Content)
			return nil
		}
	}}
	toolDef := newRoutingMutateTool(root, reader, committer)

	got := runRoutingMutate(context.Background(), t, toolDef, map[string]any{
		"operations": []any{
			map[string]any{"type": "replace", "path": "a.txt", "old_string": "hook a", "new_string": "NEW A"},
			map[string]any{"type": "replace", "path": "b.txt", "old_string": "hook b", "new_string": "NEW B"},
		},
	})
	if got.OperationsFailed != 1 {
		t.Fatalf("OperationsFailed = %d, want 1: %#v", got.OperationsFailed, got)
	}
	if !strings.Contains(got.Output, "inconsistent state") {
		t.Errorf("Output = %q, want inconsistent-state report", got.Output)
	}
	if !strings.Contains(got.Output, "b.txt") {
		t.Errorf("Output = %q, want b.txt listed dirty", got.Output)
	}
	if !slices.Contains(got.Paths, "b.txt") {
		t.Errorf("Paths = %v, want b.txt", got.Paths)
	}
	if len(committer.calls) != 4 {
		t.Fatalf("committer calls = %d, want 4", len(committer.calls))
	}
	assertRoutingWrite(t, "write a", committer.calls[0], aPath, "hook a\n", "NEW A\n", true)
	assertRoutingWrite(t, "write b", committer.calls[1], bPath, "hook b\n", "NEW B\n", true)
	assertRoutingWrite(t, "cleanup b", committer.calls[2], bPath, "NEW B\n", "hook b\n", true)
	assertRoutingWrite(t, "rollback a", committer.calls[3], aPath, "NEW A\n", "hook a\n", true)
	if editor[aPath] != "hook a\n" || editor[bPath] != "NEW B\n" {
		t.Errorf("editor state = %v, want a restored and b left dirty", editor)
	}
	if len(reader.paths) != 3 || reader.paths[2] != bPath {
		t.Errorf("reader paths = %v, want planning reads then proof read of %s", reader.paths, bPath)
	}
	assertFile(t, aPath, "disk a\n")
	assertFile(t, bPath, "disk b\n")
}

func TestMutateRoutingRoutedCreateReportsDirty(t *testing.T) {
	root := t.TempDir()
	aPath := filepath.Join(root, "a.txt")
	bPath := filepath.Join(root, "b.txt")
	assertFileWrite(t, bPath, "disk b\n")
	committer := &routingCommitter{write: func(_ context.Context, call int, w FileWrite) error {
		if call == 1 {
			// Simulate the editor creating the file so an erroneous local
			// os.Remove during rollback would be observable.
			return os.WriteFile(w.Path, w.Content, w.Mode)
		}
		return fmt.Errorf("precondition: %w", ErrFileChanged)
	}}
	toolDef := newRoutingMutateTool(root, &routingReader{content: map[string]string{bPath: "hook b\n"}}, committer)

	got := runRoutingMutate(context.Background(), t, toolDef, map[string]any{
		"operations": []any{
			map[string]any{"type": "create", "path": "a.txt", "content": "created\n"},
			map[string]any{"type": "replace", "path": "b.txt", "old_string": "hook b", "new_string": "NEW B"},
		},
	})
	if got.OperationsFailed != 1 {
		t.Fatalf("OperationsFailed = %d, want 1: %#v", got.OperationsFailed, got)
	}
	if !strings.Contains(got.Output, "inconsistent state") || !strings.Contains(got.Output, "a.txt") {
		t.Errorf("Output = %q, want a.txt reported dirty", got.Output)
	}
	if !slices.Contains(got.Paths, "a.txt") {
		t.Errorf("Paths = %v, want a.txt", got.Paths)
	}
	if len(committer.calls) != 2 {
		t.Fatalf("committer calls = %d, want 2 (no routed create rollback call)", len(committer.calls))
	}
	assertRoutingWrite(t, "routed create", committer.calls[0], aPath, "", "created\n", false)
	assertFile(t, aPath, "created\n")
	assertFile(t, bPath, "disk b\n")
}

func TestMutateRoutingCleanupSurvivesCancellation(t *testing.T) {
	root := t.TempDir()
	aPath := filepath.Join(root, "a.txt")
	bPath := filepath.Join(root, "b.txt")
	assertFileWrite(t, aPath, "disk a\n")
	assertFileWrite(t, bPath, "disk b\n")
	reader := &routingReader{content: map[string]string{aPath: "hook a\n", bPath: "hook b\n"}}
	editor := map[string]string{aPath: "hook a\n", bPath: "hook b\n"}
	var cancel context.CancelFunc
	committer := &routingCommitter{write: func(ctx context.Context, call int, w FileWrite) error {
		switch call {
		case 1:
			if string(w.Expected) != editor[w.Path] {
				return ErrFileChanged
			}
			editor[w.Path] = string(w.Content)
			return nil
		case 2:
			cancel()
			editor[w.Path] = string(w.Content)
			return ctx.Err()
		default:
			if ctx.Err() != nil {
				t.Errorf("rollback call %d ctx.Err() = %v, want nil", call, ctx.Err())
			}
			if _, ok := ctx.Deadline(); !ok {
				t.Errorf("rollback call %d has no deadline", call)
			}
			if v := ctx.Value(routingCtxKey{}); v != "call-cancel" {
				t.Errorf("rollback call %d ctx value = %v, want call-cancel", call, v)
			}
			if string(w.Expected) != editor[w.Path] {
				return fmt.Errorf("rollback call %d: %w", call, ErrFileChanged)
			}
			editor[w.Path] = string(w.Content)
			return nil
		}
	}}
	requestCtx, cancelFn := context.WithCancel(context.WithValue(context.Background(), routingCtxKey{}, "call-cancel"))
	cancel = cancelFn
	defer cancelFn()
	toolDef := newRoutingMutateTool(root, reader, committer)

	got := runRoutingMutate(requestCtx, t, toolDef, map[string]any{
		"operations": []any{
			map[string]any{"type": "replace", "path": "a.txt", "old_string": "hook a", "new_string": "NEW A"},
			map[string]any{"type": "replace", "path": "b.txt", "old_string": "hook b", "new_string": "NEW B"},
		},
	})
	if got.OperationsFailed != 1 {
		t.Fatalf("OperationsFailed = %d, want 1: %#v", got.OperationsFailed, got)
	}
	if !strings.Contains(got.Output, context.Canceled.Error()) {
		t.Errorf("Output = %q, want context canceled", got.Output)
	}
	if strings.Contains(got.Output, "inconsistent state") {
		t.Errorf("Output = %q, want clean rollback after cancellation", got.Output)
	}
	if len(got.Paths) != 0 {
		t.Errorf("Paths = %v, want none", got.Paths)
	}
	if len(reader.ctxs) != 2 {
		t.Fatalf("reader calls = %d, want 2", len(reader.ctxs))
	}
	if v := reader.ctxs[0].Value(routingCtxKey{}); v != "call-cancel" {
		t.Errorf("reader ctx value = %v, want call-cancel", v)
	}
	if len(committer.calls) != 4 {
		t.Fatalf("committer calls = %d, want 4", len(committer.calls))
	}
	if editor[aPath] != "hook a\n" || editor[bPath] != "hook b\n" {
		t.Errorf("editor state = %v, want restored hook bytes", editor)
	}
	assertFile(t, aPath, "disk a\n")
	assertFile(t, bPath, "disk b\n")
}

func TestMutateRoutingPreCanceledContextWritesNothing(t *testing.T) {
	root := t.TempDir()
	aPath := filepath.Join(root, "a.txt")
	assertFileWrite(t, aPath, "disk a\n")
	committer := &routingCommitter{}
	toolDef := newRoutingMutateTool(root, &routingReader{content: map[string]string{aPath: "hook a\n"}}, committer)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	got := runRoutingMutate(ctx, t, toolDef, map[string]any{
		"operations": []any{
			map[string]any{"type": "replace", "path": "a.txt", "old_string": "hook a", "new_string": "NEW A"},
		},
	})
	if got.OperationsFailed != 1 {
		t.Fatalf("OperationsFailed = %d, want 1: %#v", got.OperationsFailed, got)
	}
	if !strings.Contains(got.Output, context.Canceled.Error()) {
		t.Errorf("Output = %q, want context canceled", got.Output)
	}
	if len(committer.calls) != 0 {
		t.Errorf("committer calls = %v, want none", committer.calls)
	}
	assertFile(t, aPath, "disk a\n")
}

func TestMutateRoutingHookedWriteWithoutCommitterRejected(t *testing.T) {
	root := t.TempDir()
	aPath := filepath.Join(root, "a.txt")
	assertFileWrite(t, aPath, "disk a\n")
	reader := &routingReader{content: map[string]string{aPath: "hook a\n"}}
	toolDef := newRoutingMutateTool(root, reader, nil)

	got := runRoutingMutate(context.Background(), t, toolDef, map[string]any{
		"operations": []any{
			map[string]any{"type": "replace", "path": "a.txt", "old_string": "hook a", "new_string": "NEW A"},
		},
	})
	if got.OperationsFailed != 1 || got.OperationsApplied != 0 {
		t.Fatalf("mutate result = %#v, want one failed operation and nothing applied", got)
	}
	if !strings.Contains(got.Output, "no file committer handles the path") {
		t.Errorf("Output = %q, want refusal naming the missing committer", got.Output)
	}
	assertFile(t, aPath, "disk a\n")
	if len(reader.paths) != 1 || reader.paths[0] != aPath {
		t.Errorf("reader paths = %v, want [%s]", reader.paths, aPath)
	}
}

func TestMutateRoutingHookedRejectionLeavesEarlierFilesUntouched(t *testing.T) {
	tests := []struct {
		name     string
		buildEnv func(aPath, bPath string) (WorkspaceFileReader, FileCommitter)
	}{
		{
			name: "nil committer",
			buildEnv: func(_, bPath string) (WorkspaceFileReader, FileCommitter) {
				return &routingReader{content: map[string]string{bPath: "hook b\n"}}, nil
			},
		},
		{
			name: "committer handles earlier file only",
			buildEnv: func(aPath, bPath string) (WorkspaceFileReader, FileCommitter) {
				committer := &routingCommitter{handles: func(path string) bool { return path == aPath }}
				return &routingReader{content: map[string]string{bPath: "hook b\n"}}, committer
			},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			aPath := filepath.Join(root, "a.txt")
			bPath := filepath.Join(root, "b.txt")
			assertFileWrite(t, bPath, "disk b\n")
			reader, committer := tc.buildEnv(aPath, bPath)
			toolDef := newRoutingMutateTool(root, reader, committer)

			got := runRoutingMutate(context.Background(), t, toolDef, map[string]any{
				"operations": []any{
					map[string]any{"type": "create", "path": "a.txt", "content": "new\n"},
					map[string]any{"type": "replace", "path": "b.txt", "old_string": "hook b", "new_string": "NEW B"},
				},
			})
			if got.OperationsFailed != 1 {
				t.Fatalf("OperationsFailed = %d, want 1: %#v", got.OperationsFailed, got)
			}
			if !strings.Contains(got.Output, "no file committer handles the path") {
				t.Errorf("Output = %q, want refusal naming the missing committer", got.Output)
			}
			if _, err := os.Stat(aPath); !os.IsNotExist(err) {
				t.Errorf("a.txt exists after preflight rejection, err=%v", err)
			}
			if fake, ok := committer.(*routingCommitter); ok && len(fake.calls) != 0 {
				t.Errorf("committer calls = %v, want none before preflight passes", fake.calls)
			}
			assertFile(t, bPath, "disk b\n")
		})
	}
}

func TestMutateRoutingLocalDeleteRollbackUsesDiskBytes(t *testing.T) {
	root := t.TempDir()
	aPath := filepath.Join(root, "a.txt")
	assertFileWrite(t, aPath, "disk a\n")
	readOnlyDir(t, root)
	reader := &routingReader{content: map[string]string{aPath: "hook a\n"}}
	committer := &routingCommitter{handles: func(string) bool { return false }}
	toolDef := newRoutingMutateTool(root, reader, committer)

	got := runRoutingMutate(context.Background(), t, toolDef, map[string]any{
		"operations": []any{
			map[string]any{"type": "delete_file", "path": "a.txt"},
			map[string]any{"type": "create", "path": "zdir/b.txt", "content": "x"},
		},
	})
	if got.OperationsFailed != 1 {
		t.Fatalf("OperationsFailed = %d, want 1: %#v", got.OperationsFailed, got)
	}
	if len(reader.paths) != 0 {
		t.Errorf("reader paths = %v, want none", reader.paths)
	}
	if len(committer.calls) != 0 {
		t.Errorf("committer calls = %v, want none", committer.calls)
	}
	assertFile(t, aPath, "disk a\n")
}

func TestMutateRoutingNilHookLocalCommitKeepsCanceledBehavior(t *testing.T) {
	root := t.TempDir()
	aPath := filepath.Join(root, "a.txt")
	bPath := filepath.Join(root, "b.txt")
	assertFileWrite(t, aPath, "old a\n")
	assertFileWrite(t, bPath, "old b\n")
	toolDef := newRoutingMutateTool(root, nil, nil)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	got := runRoutingMutate(ctx, t, toolDef, map[string]any{
		"operations": []any{
			map[string]any{"type": "replace", "path": "a.txt", "old_string": "old a", "new_string": "NEW A"},
			map[string]any{"type": "create", "path": "c.txt", "content": "new c\n"},
			map[string]any{"type": "delete_file", "path": "b.txt"},
		},
	})
	if got.OperationsFailed != 0 || got.OperationsApplied != 3 {
		t.Fatalf("mutate result = %#v, want local commit unchanged by cancellation", got)
	}
	assertFile(t, aPath, "NEW A\n")
	assertFile(t, filepath.Join(root, "c.txt"), "new c\n")
	if _, err := os.Stat(bPath); !os.IsNotExist(err) {
		t.Errorf("b.txt still present, err=%v", err)
	}
}

func TestMutateRoutingPreCanceledRoutedCreateWritesNothing(t *testing.T) {
	root := t.TempDir()
	newPath := filepath.Join(root, "new.txt")
	committer := &routingCommitter{}
	toolDef := newRoutingMutateTool(root, nil, committer)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	got := runRoutingMutate(ctx, t, toolDef, map[string]any{
		"operations": []any{
			map[string]any{"type": "create", "path": "new.txt", "content": "new\n"},
		},
	})
	if got.OperationsFailed != 1 {
		t.Fatalf("OperationsFailed = %d, want 1: %#v", got.OperationsFailed, got)
	}
	if !strings.Contains(got.Output, context.Canceled.Error()) {
		t.Errorf("Output = %q, want context canceled", got.Output)
	}
	if len(committer.calls) != 0 {
		t.Errorf("committer calls = %v, want none", committer.calls)
	}
	if _, err := os.Stat(newPath); !os.IsNotExist(err) {
		t.Errorf("new.txt exists on disk, err=%v", err)
	}
}

func TestMutateRoutingUncertainNoWriteProvesClean(t *testing.T) {
	root := t.TempDir()
	aPath := filepath.Join(root, "a.txt")
	bPath := filepath.Join(root, "b.txt")
	assertFileWrite(t, aPath, "disk a\n")
	assertFileWrite(t, bPath, "disk b\n")
	editor := map[string]string{aPath: "hook a\n", bPath: "hook b\n"}
	reader := &routingReader{content: editor}
	committer := &routingCommitter{write: func(_ context.Context, call int, w FileWrite) error {
		if call == 2 {
			// The committer errors before writing, so the editor still holds the
			// planned bytes and the guarded cleanup call cannot verify that.
			return errors.New("write rejected")
		}
		if string(w.Expected) != editor[w.Path] {
			return fmt.Errorf("call %d: %w", call, ErrFileChanged)
		}
		editor[w.Path] = string(w.Content)
		return nil
	}}
	toolDef := newRoutingMutateTool(root, reader, committer)

	got := runRoutingMutate(context.Background(), t, toolDef, map[string]any{
		"operations": []any{
			map[string]any{"type": "replace", "path": "a.txt", "old_string": "hook a", "new_string": "NEW A"},
			map[string]any{"type": "replace", "path": "b.txt", "old_string": "hook b", "new_string": "NEW B"},
		},
	})
	if got.OperationsFailed != 1 {
		t.Fatalf("OperationsFailed = %d, want 1: %#v", got.OperationsFailed, got)
	}
	if !strings.Contains(got.Output, "write rejected") {
		t.Errorf("Output = %q, want the write error", got.Output)
	}
	if strings.Contains(got.Output, "inconsistent state") {
		t.Errorf("Output = %q, want no dirty paths when the reader proves original bytes", got.Output)
	}
	if len(got.Paths) != 0 {
		t.Errorf("Paths = %v, want none", got.Paths)
	}
	if len(committer.calls) != 4 {
		t.Fatalf("committer calls = %d, want 4", len(committer.calls))
	}
	assertRoutingWrite(t, "write a", committer.calls[0], aPath, "hook a\n", "NEW A\n", true)
	assertRoutingWrite(t, "write b", committer.calls[1], bPath, "hook b\n", "NEW B\n", true)
	assertRoutingWrite(t, "cleanup b", committer.calls[2], bPath, "NEW B\n", "hook b\n", true)
	assertRoutingWrite(t, "rollback a", committer.calls[3], aPath, "NEW A\n", "hook a\n", true)
	if len(reader.paths) != 3 || reader.paths[2] != bPath {
		t.Errorf("reader paths = %v, want planning reads then proof read of %s", reader.paths, bPath)
	}
	if editor[aPath] != "hook a\n" || editor[bPath] != "hook b\n" {
		t.Errorf("editor state = %v, want original hook bytes", editor)
	}
	assertFile(t, aPath, "disk a\n")
	assertFile(t, bPath, "disk b\n")
}

// proofFailReader fails every read from call failFrom onward so a rollback
// proof cannot fall back to the underlying content map.
type proofFailReader struct {
	*routingReader
	failFrom int
}

func (r *proofFailReader) ReadFile(ctx context.Context, path string) ([]byte, bool, error) {
	if len(r.paths) >= r.failFrom {
		r.paths = append(r.paths, path)
		return nil, false, errors.New("editor unavailable")
	}
	return r.routingReader.ReadFile(ctx, path)
}

func TestMutateRoutingUncertainNoWriteStaysDirtyWithoutProof(t *testing.T) {
	tests := []struct {
		name      string
		corrupt   func(editor map[string]string, bPath string)
		wrap      func(*routingReader) WorkspaceFileReader
		wantFinal string
	}{
		{
			name:      "reader shows a third party change",
			corrupt:   func(editor map[string]string, bPath string) { editor[bPath] = "third party\n" },
			wantFinal: "third party\n",
		},
		{
			name:      "reader does not handle the path",
			corrupt:   func(editor map[string]string, bPath string) { delete(editor, bPath) },
			wantFinal: "",
		},
		{
			name: "reader fails",
			wrap: func(r *routingReader) WorkspaceFileReader {
				return &proofFailReader{routingReader: r, failFrom: 2}
			},
			wantFinal: "hook b\n",
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			aPath := filepath.Join(root, "a.txt")
			bPath := filepath.Join(root, "b.txt")
			assertFileWrite(t, aPath, "disk a\n")
			assertFileWrite(t, bPath, "disk b\n")
			editor := map[string]string{aPath: "hook a\n", bPath: "hook b\n"}
			base := &routingReader{content: editor}
			var reader WorkspaceFileReader = base
			if tc.wrap != nil {
				reader = tc.wrap(base)
			}
			committer := &routingCommitter{write: func(_ context.Context, call int, w FileWrite) error {
				if string(w.Expected) != editor[w.Path] {
					return fmt.Errorf("call %d: %w", call, ErrFileChanged)
				}
				if call == 2 {
					if tc.corrupt != nil {
						tc.corrupt(editor, bPath)
					}
					return errors.New("write rejected")
				}
				editor[w.Path] = string(w.Content)
				return nil
			}}
			toolDef := newRoutingMutateTool(root, reader, committer)

			got := runRoutingMutate(context.Background(), t, toolDef, map[string]any{
				"operations": []any{
					map[string]any{"type": "replace", "path": "a.txt", "old_string": "hook a", "new_string": "NEW A"},
					map[string]any{"type": "replace", "path": "b.txt", "old_string": "hook b", "new_string": "NEW B"},
				},
			})
			if got.OperationsFailed != 1 {
				t.Fatalf("OperationsFailed = %d, want 1: %#v", got.OperationsFailed, got)
			}
			if !strings.Contains(got.Output, "inconsistent state") || !strings.Contains(got.Output, "b.txt") {
				t.Errorf("Output = %q, want b.txt reported dirty", got.Output)
			}
			if !slices.Contains(got.Paths, "b.txt") {
				t.Errorf("Paths = %v, want b.txt", got.Paths)
			}
			if len(committer.calls) != 4 {
				t.Fatalf("committer calls = %d, want 4", len(committer.calls))
			}
			assertRoutingWrite(t, "cleanup b", committer.calls[2], bPath, "NEW B\n", "hook b\n", true)
			assertRoutingWrite(t, "rollback a", committer.calls[3], aPath, "NEW A\n", "hook a\n", true)
			if editor[aPath] != "hook a\n" {
				t.Errorf("editor[a.txt] = %q, want restored hook bytes", editor[aPath])
			}
			if editor[bPath] != tc.wantFinal {
				t.Errorf("editor[b.txt] = %q, want %q untouched", editor[bPath], tc.wantFinal)
			}
			assertFile(t, aPath, "disk a\n")
			assertFile(t, bPath, "disk b\n")
		})
	}
}

func TestMutateRoutingUncertainCreateIsNotProvenClean(t *testing.T) {
	root := t.TempDir()
	aPath := filepath.Join(root, "a.txt")
	// An empty content map entry would match a routed create's missing
	// original bytes, so the reader proof must never apply to creates.
	reader := &routingReader{content: map[string]string{aPath: ""}}
	committer := &routingCommitter{write: func(context.Context, int, FileWrite) error {
		return errors.New("editor connection lost")
	}}
	toolDef := newRoutingMutateTool(root, reader, committer)

	got := runRoutingMutate(context.Background(), t, toolDef, map[string]any{
		"operations": []any{
			map[string]any{"type": "create", "path": "a.txt", "content": ""},
		},
	})
	if got.OperationsFailed != 1 {
		t.Fatalf("OperationsFailed = %d, want 1: %#v", got.OperationsFailed, got)
	}
	if !strings.Contains(got.Output, "inconsistent state") || !strings.Contains(got.Output, "a.txt") {
		t.Errorf("Output = %q, want a.txt reported dirty", got.Output)
	}
	if !slices.Contains(got.Paths, "a.txt") {
		t.Errorf("Paths = %v, want a.txt", got.Paths)
	}
	if len(committer.calls) != 1 {
		t.Errorf("committer calls = %d, want 1", len(committer.calls))
	}
	if len(reader.paths) != 0 {
		t.Errorf("reader paths = %v, want none for a routed create proof", reader.paths)
	}
}
