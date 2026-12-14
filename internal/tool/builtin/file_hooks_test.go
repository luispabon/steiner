package builtin

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/luispabon/steiner/internal/config"
	"github.com/luispabon/steiner/internal/tool"
)

type fileHooksCtxKey struct{}

type fileHooksReader struct {
	calls []string
	read  func(ctx context.Context, path string) ([]byte, bool, error)
}

func (r *fileHooksReader) ReadFile(ctx context.Context, path string) ([]byte, bool, error) {
	r.calls = append(r.calls, path)
	if r.read == nil {
		return nil, false, nil
	}
	return r.read(ctx, path)
}

func newFileHookReadTool(root string, reader WorkspaceFileReader) tool.ToolDef {
	policy := tool.NewPathPolicy(root, config.PathsConfig{})
	return NewReadTool(Env{WorkDir: root, PathPolicy: &policy, FileReader: reader})
}

func newFileHookMutateTool(root string, reader WorkspaceFileReader) tool.ToolDef {
	policy := tool.NewPathPolicy(root, config.PathsConfig{ProjectRootOnly: true})
	return NewMutateTool(Env{
		WorkDir:      root,
		PathPolicy:   &policy,
		FileObserved: func(string) bool { return true },
		FileReader:   reader,
	})
}

func TestReadUsesWorkspaceFileReader(t *testing.T) {
	root := t.TempDir()
	localPath := filepath.Join(root, "note.txt")
	if err := os.WriteFile(localPath, []byte("disk line\n"), 0o600); err != nil {
		t.Fatalf("write fixture: %v", err)
	}
	hookContent := []byte("hook one\nhook two\n")
	var gotPath string
	var gotCtx context.Context
	reader := &fileHooksReader{read: func(ctx context.Context, path string) ([]byte, bool, error) {
		gotCtx = ctx
		gotPath = path
		return hookContent, true, nil
	}}
	toolDef := newFileHookReadTool(root, reader)
	ctx := context.WithValue(context.Background(), fileHooksCtxKey{}, "call-ctx")

	resultI, err := toolDef.Handler(ctx, map[string]any{
		"path":   "note.txt",
		"offset": 2,
		"limit":  1,
	})
	if err != nil {
		t.Fatalf("Handler() error = %v", err)
	}
	result, ok := resultI.(ReadResult)
	if !ok {
		t.Fatalf("result type = %T, want ReadResult", resultI)
	}
	if result.Output != "hook two\n" {
		t.Errorf("Output = %q, want %q", result.Output, "hook two\n")
	}
	if result.StartLine != 2 || result.EndLine != 2 || result.TotalLines != 2 {
		t.Errorf("range = (%d, %d, %d), want (2, 2, 2)", result.StartLine, result.EndLine, result.TotalLines)
	}
	if want := FileContentHash(hookContent); result.FileHash != want {
		t.Errorf("FileHash = %q, want %q", result.FileHash, want)
	}
	if want := filepath.ToSlash(localPath); result.Path != want {
		t.Errorf("Path = %q, want %q", result.Path, want)
	}
	if len(reader.calls) != 1 || reader.calls[0] != localPath {
		t.Errorf("reader calls = %v, want [%s]", reader.calls, localPath)
	}
	if gotPath != localPath {
		t.Errorf("reader path = %q, want %q", gotPath, localPath)
	}
	if value := gotCtx.Value(fileHooksCtxKey{}); value != "call-ctx" {
		t.Errorf("reader ctx value = %v, want call-ctx", value)
	}
	assertFile(t, localPath, "disk line\n")
}

func TestReadWorkspaceFileReaderPreservesBounds(t *testing.T) {
	cases := []struct {
		name string
		body []byte
		want string
	}{
		{name: "binary", body: []byte("\x00binary"), want: "cannot read binary file"},
		{name: "oversize", body: []byte(strings.Repeat("x", maxReadFileBytes+1)), want: "file too large"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			if err := os.WriteFile(filepath.Join(root, "note.txt"), []byte("disk\n"), 0o600); err != nil {
				t.Fatalf("write fixture: %v", err)
			}
			reader := &fileHooksReader{read: func(context.Context, string) ([]byte, bool, error) {
				return tc.body, true, nil
			}}
			toolDef := newFileHookReadTool(root, reader)
			resultI, err := toolDef.Handler(context.Background(), map[string]any{"path": "note.txt"})
			if err != nil {
				t.Fatalf("Handler() error = %v", err)
			}
			result, ok := resultI.(*ReadResult)
			if !ok {
				t.Fatalf("result type = %T, want *ReadResult", resultI)
			}
			if !strings.Contains(strings.ToLower(result.Output), tc.want) {
				t.Errorf("Output = %q, want %q", result.Output, tc.want)
			}
			if result.Path != "" {
				t.Errorf("Path = %q, want empty for rejected content", result.Path)
			}
			if len(reader.calls) != 1 {
				t.Errorf("reader calls = %d, want 1", len(reader.calls))
			}
		})
	}
}

func TestReadWorkspaceReaderUnhandledUsesLocalDisk(t *testing.T) {
	root := t.TempDir()
	localPath := filepath.Join(root, "note.txt")
	localContent := []byte("local one\nlocal two\n")
	if err := os.WriteFile(localPath, localContent, 0o600); err != nil {
		t.Fatalf("write fixture: %v", err)
	}
	reader := &fileHooksReader{}
	toolDef := newFileHookReadTool(root, reader)

	resultI, err := toolDef.Handler(context.Background(), map[string]any{"path": "note.txt"})
	if err != nil {
		t.Fatalf("Handler() error = %v", err)
	}
	result, ok := resultI.(ReadResult)
	if !ok {
		t.Fatalf("result type = %T, want ReadResult", resultI)
	}
	if result.Output != string(localContent) {
		t.Errorf("Output = %q, want local content", result.Output)
	}
	if want := FileContentHash(localContent); result.FileHash != want {
		t.Errorf("FileHash = %q, want %q", result.FileHash, want)
	}
	if len(reader.calls) != 1 || reader.calls[0] != localPath {
		t.Errorf("reader calls = %v, want [%s]", reader.calls, localPath)
	}
}

func TestReadWorkspaceReaderErrorPropagatesWithoutFallback(t *testing.T) {
	errHook := errors.New("editor unavailable")
	for _, handled := range []bool{true, false} {
		name := "unhandled"
		if handled {
			name = "handled"
		}
		t.Run(name, func(t *testing.T) {
			root := t.TempDir()
			if err := os.WriteFile(filepath.Join(root, "note.txt"), []byte("local\n"), 0o600); err != nil {
				t.Fatalf("write fixture: %v", err)
			}
			reader := &fileHooksReader{read: func(context.Context, string) ([]byte, bool, error) {
				return []byte("hook\n"), handled, errHook
			}}
			toolDef := newFileHookReadTool(root, reader)
			resultI, err := toolDef.Handler(context.Background(), map[string]any{"path": "note.txt"})
			if !errors.Is(err, errHook) {
				t.Fatalf("Handler() error = %v, want %v", err, errHook)
			}
			if resultI != nil {
				t.Fatalf("Handler() result = %#v, want nil", resultI)
			}
			if len(reader.calls) != 1 {
				t.Errorf("reader calls = %d, want 1", len(reader.calls))
			}
		})
	}
}

func TestReadWorkspaceReaderSkipsNonRegularPaths(t *testing.T) {
	root := t.TempDir()
	reader := &fileHooksReader{read: func(context.Context, string) ([]byte, bool, error) {
		t.Error("reader called for non-regular path")
		return []byte("hook\n"), true, nil
	}}
	toolDef := newFileHookReadTool(root, reader)

	t.Run("directory", func(t *testing.T) {
		if err := os.Mkdir(filepath.Join(root, "sub"), 0o755); err != nil {
			t.Fatalf("mkdir: %v", err)
		}
		_, _ = toolDef.Handler(context.Background(), map[string]any{"path": "sub"})
	})
	t.Run("missing path", func(t *testing.T) {
		_, _ = toolDef.Handler(context.Background(), map[string]any{"path": "missing.txt"})
	})
	t.Run("special file", func(t *testing.T) {
		mustMkfifo(t, filepath.Join(root, "pipe.txt"))
		_, err := toolDef.Handler(context.Background(), map[string]any{"path": "pipe.txt"})
		if err == nil {
			t.Error("special file accepted, want rejection")
		}
	})
	if len(reader.calls) != 0 {
		t.Errorf("reader calls = %v, want none", reader.calls)
	}
}

func TestMutatePlansAgainstWorkspaceFileReader(t *testing.T) {
	root := t.TempDir()
	notePath := filepath.Join(root, "note.txt")
	if err := os.WriteFile(notePath, []byte("disk one\ndisk two\n"), 0o600); err != nil {
		t.Fatalf("write fixture: %v", err)
	}
	hookContent := []byte("hook one\nhook two\n")
	reader := &fileHooksReader{read: func(ctx context.Context, path string) ([]byte, bool, error) {
		if ctx == nil {
			t.Error("reader ctx is nil")
		}
		if path != notePath {
			t.Errorf("reader path = %q, want %q", path, notePath)
		}
		return hookContent, true, nil
	}}
	toolDef := newFileHookMutateTool(root, reader)

	got := runMutate(t, toolDef, map[string]any{
		"operations": []any{
			map[string]any{"type": "replace", "path": "note.txt", "old_string": "hook one", "new_string": "HOOK ONE"},
		},
	})
	if got.OperationsFailed != 0 || got.OperationsApplied != 1 {
		t.Fatalf("mutate result = %#v", got)
	}
	wantContent := "HOOK ONE\nhook two\n"
	if want := FileContentHash([]byte(wantContent)); got.FileHashes["note.txt"] != want {
		t.Errorf("FileHashes[note.txt] = %q, want %q", got.FileHashes["note.txt"], want)
	}
	assertFile(t, notePath, wantContent)
	if len(reader.calls) != 1 {
		t.Errorf("reader calls = %d, want 1", len(reader.calls))
	}
}

func TestMutateWorkspaceReaderUnhandledUsesLocalDisk(t *testing.T) {
	root := t.TempDir()
	notePath := filepath.Join(root, "note.txt")
	if err := os.WriteFile(notePath, []byte("local one\n"), 0o600); err != nil {
		t.Fatalf("write fixture: %v", err)
	}
	reader := &fileHooksReader{}
	toolDef := newFileHookMutateTool(root, reader)

	got := runMutate(t, toolDef, map[string]any{
		"operations": []any{
			map[string]any{"type": "replace", "path": "note.txt", "old_string": "local one", "new_string": "LOCAL ONE"},
		},
	})
	if got.OperationsFailed != 0 || got.OperationsApplied != 1 {
		t.Fatalf("mutate result = %#v", got)
	}
	assertFile(t, notePath, "LOCAL ONE\n")
	if len(reader.calls) != 1 || reader.calls[0] != notePath {
		t.Errorf("reader calls = %v, want [%s]", reader.calls, notePath)
	}
}

func TestMutateWorkspaceReaderErrorAbortsCall(t *testing.T) {
	errHook := errors.New("editor unavailable")
	for _, handled := range []bool{true, false} {
		name := "unhandled"
		if handled {
			name = "handled"
		}
		t.Run(name, func(t *testing.T) {
			root := t.TempDir()
			notePath := filepath.Join(root, "note.txt")
			if err := os.WriteFile(notePath, []byte("disk one\n"), 0o600); err != nil {
				t.Fatalf("write fixture: %v", err)
			}
			reader := &fileHooksReader{read: func(context.Context, string) ([]byte, bool, error) {
				return nil, handled, errHook
			}}
			toolDef := newFileHookMutateTool(root, reader)

			got := runMutate(t, toolDef, map[string]any{
				"operations": []any{
					map[string]any{"type": "replace", "path": "note.txt", "old_string": "disk one", "new_string": "DISK ONE"},
					map[string]any{"type": "create", "path": "second.txt", "content": "second\n"},
				},
			})
			if got.OperationsFailed != 1 || got.OperationsApplied != 0 {
				t.Fatalf("mutate result = %#v, want one fatal failure and nothing applied", got)
			}
			if !strings.Contains(got.Output, errHook.Error()) {
				t.Errorf("Output = %q, want reader error %q", got.Output, errHook.Error())
			}
			if len(reader.calls) != 1 {
				t.Errorf("reader calls = %v, want only the first operation", reader.calls)
			}
			assertFile(t, notePath, "disk one\n")
			if _, err := os.Stat(filepath.Join(root, "second.txt")); !os.IsNotExist(err) {
				t.Fatalf("second.txt exists, want later operation never reached, err=%v", err)
			}
		})
	}
}

func TestMutateWorkspaceReaderSkipsNonRegularPaths(t *testing.T) {
	t.Run("new file", func(t *testing.T) {
		root := t.TempDir()
		reader := &fileHooksReader{read: func(context.Context, string) ([]byte, bool, error) {
			t.Error("reader called for missing file")
			return []byte("hook\n"), true, nil
		}}
		toolDef := newFileHookMutateTool(root, reader)

		got := runMutate(t, toolDef, map[string]any{
			"operations": []any{
				map[string]any{"type": "create", "path": "new.txt", "content": "new\n"},
			},
		})
		if got.OperationsFailed != 0 || got.OperationsApplied != 1 {
			t.Fatalf("mutate result = %#v", got)
		}
		assertFile(t, filepath.Join(root, "new.txt"), "new\n")
		if len(reader.calls) != 0 {
			t.Errorf("reader calls = %v, want none", reader.calls)
		}
	})

	t.Run("directory", func(t *testing.T) {
		root := t.TempDir()
		if err := os.Mkdir(filepath.Join(root, "sub"), 0o755); err != nil {
			t.Fatalf("mkdir: %v", err)
		}
		reader := &fileHooksReader{read: func(context.Context, string) ([]byte, bool, error) {
			t.Error("reader called for directory")
			return []byte("hook\n"), true, nil
		}}
		toolDef := newFileHookMutateTool(root, reader)

		got := runMutate(t, toolDef, map[string]any{
			"operations": []any{
				map[string]any{"type": "write", "path": "sub", "content": "x\n"},
			},
		})
		if got.OperationsFailed != 1 {
			t.Fatalf("OperationsFailed = %d, want 1", got.OperationsFailed)
		}
		if len(reader.calls) != 0 {
			t.Errorf("reader calls = %v, want none", reader.calls)
		}
	})
}

func TestErrFileChangedMessage(t *testing.T) {
	if ErrFileChanged == nil {
		t.Fatal("ErrFileChanged is nil")
	}
	if want := "file changed since it was read; retry"; ErrFileChanged.Error() != want {
		t.Errorf("ErrFileChanged = %q, want %q", ErrFileChanged, want)
	}
}
