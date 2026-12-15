package acp

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	sdk "github.com/caelis-labs/acp-go-sdk"
)

const editorTestSessionID = "sess-editor-test"

func editorFileNotFoundError() error {
	return &sdk.RequestError{Code: editorResourceNotFoundCode, Message: "file not found"}
}

// editorTestClient is an in-memory ACP client whose buffers can differ from
// the workspace on disk. readFn, writeFn, and writeCtxFn override the buffer
// behavior for one call when set.
type editorTestClient struct {
	buffers     map[string]string
	readFn      func(call int, req sdk.ReadTextFileRequest) (sdk.ReadTextFileResponse, error)
	writeFn     func(call int, req sdk.WriteTextFileRequest) error
	writeCtxFn  func(ctx context.Context, call int, req sdk.WriteTextFileRequest) error
	reads       []sdk.ReadTextFileRequest
	writes      []sdk.WriteTextFileRequest
	updates     []sdk.SessionNotification
	permissions []sdk.RequestPermissionRequest
}

func newEditorTestClient(buffers map[string]string) *editorTestClient {
	if buffers == nil {
		buffers = map[string]string{}
	}
	return &editorTestClient{buffers: buffers}
}

func (c *editorTestClient) SessionUpdate(_ context.Context, params sdk.SessionNotification) error {
	c.updates = append(c.updates, params)
	return nil
}

func (c *editorTestClient) RequestPermission(_ context.Context, params sdk.RequestPermissionRequest) (sdk.RequestPermissionResponse, error) {
	c.permissions = append(c.permissions, params)
	return sdk.RequestPermissionResponse{}, errors.New("unexpected permission request")
}

func (c *editorTestClient) ReadTextFile(_ context.Context, req sdk.ReadTextFileRequest) (sdk.ReadTextFileResponse, error) {
	c.reads = append(c.reads, req)
	if c.readFn != nil {
		return c.readFn(len(c.reads), req)
	}
	return c.readBuffer(req.Path)
}

func (c *editorTestClient) readBuffer(path string) (sdk.ReadTextFileResponse, error) {
	content, ok := c.buffers[path]
	if !ok {
		return sdk.ReadTextFileResponse{}, editorFileNotFoundError()
	}
	return sdk.ReadTextFileResponse{Content: content}, nil
}

func (c *editorTestClient) WriteTextFile(ctx context.Context, req sdk.WriteTextFileRequest) (sdk.WriteTextFileResponse, error) {
	c.writes = append(c.writes, req)
	if c.writeCtxFn != nil {
		return sdk.WriteTextFileResponse{}, c.writeCtxFn(ctx, len(c.writes), req)
	}
	if c.writeFn != nil {
		return sdk.WriteTextFileResponse{}, c.writeFn(len(c.writes), req)
	}
	c.applyWrite(req)
	return sdk.WriteTextFileResponse{}, nil
}

func (c *editorTestClient) applyWrite(req sdk.WriteTextFileRequest) {
	c.buffers[req.Path] = req.Content
}

func (c *editorTestClient) setBuffer(path, content string) {
	c.buffers[path] = content
}

func newEditorTestIO(t *testing.T, client clientConn, roots ...string) *editorFileIO {
	t.Helper()
	fio, err := newEditorFileIO(editorFileIOOptions{
		conn:      client,
		sessionID: editorTestSessionID,
		roots:     roots,
	})
	if err != nil {
		t.Fatalf("newEditorFileIO() error = %v", err)
	}
	return fio
}

func TestEditorFileIOEnabled(t *testing.T) {
	tests := []struct {
		name string
		caps clientCapabilities
		want bool
	}{
		{name: "both advertised", caps: clientCapabilities{readTextFile: true, writeTextFile: true}, want: true},
		{name: "read only", caps: clientCapabilities{readTextFile: true}, want: false},
		{name: "write only", caps: clientCapabilities{writeTextFile: true}, want: false},
		{name: "neither", caps: clientCapabilities{subagents: true}, want: false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := editorFileIOEnabled(tt.caps); got != tt.want {
				t.Errorf("editorFileIOEnabled() = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestEditorFileIORouting(t *testing.T) {
	base := mustEvalSymlinks(t, t.TempDir())
	root := mustMkdir(t, filepath.Join(base, "project"))
	extra := mustMkdir(t, filepath.Join(base, "extra"))
	outside := mustMkdir(t, filepath.Join(base, "outside"))
	sub := mustMkdir(t, filepath.Join(root, "sub"))
	mustWriteFile(t, filepath.Join(root, "note.txt"), "disk\n")
	mustWriteFile(t, filepath.Join(extra, "extra.txt"), "extra disk\n")
	mustWriteFile(t, filepath.Join(outside, "secret.txt"), "secret\n")
	mustWriteFile(t, filepath.Join(root, ".steiner", "plans", "plan.md"), "plan\n")
	mustWriteFile(t, filepath.Join(extra, ".steiner", "state.txt"), "state\n")
	mustSymlink(t, filepath.Join(outside, "secret.txt"), filepath.Join(root, "escape.txt"))
	mustSymlink(t, "note.txt", filepath.Join(root, "alias.txt"))
	mustSymlink(t, "missing.txt", filepath.Join(root, "dangling.txt"))
	mustSymlink(t, outside, filepath.Join(root, "outdir"))

	client := newEditorTestClient(nil)
	fio := newEditorTestIO(t, client, root, extra)
	tests := []struct {
		name string
		path string
		want bool
	}{
		{name: "in root", path: filepath.Join(root, "note.txt"), want: true},
		{name: "in extra root", path: filepath.Join(extra, "extra.txt"), want: true},
		{name: "new file in existing dir", path: filepath.Join(sub, "new.txt"), want: true},
		{name: "new file in missing dir", path: filepath.Join(root, "missing", "new.txt"), want: true},
		{name: "symlink resolving inside root", path: filepath.Join(root, "alias.txt"), want: true},
		{name: "outside root", path: filepath.Join(outside, "secret.txt"), want: false},
		{name: "under root steiner", path: filepath.Join(root, ".steiner", "plans", "plan.md"), want: false},
		{name: "under extra steiner", path: filepath.Join(extra, ".steiner", "state.txt"), want: false},
		{name: "steiner dir itself", path: filepath.Join(root, ".steiner"), want: false},
		{name: "directory in root", path: sub, want: false},
		{name: "root itself", path: root, want: false},
		{name: "symlink escaping root", path: filepath.Join(root, "escape.txt"), want: false},
		{name: "path through escaping dir symlink", path: filepath.Join(root, "outdir", "secret.txt"), want: false},
		{name: "dangling symlink", path: filepath.Join(root, "dangling.txt"), want: false},
		{name: "relative path", path: "note.txt", want: false},
		{name: "sibling prefix", path: filepath.Join(base, "project-other", "x.txt"), want: false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := fio.Handles(tt.path); got != tt.want {
				t.Errorf("Handles(%q) = %v, want %v", tt.path, got, tt.want)
			}
		})
	}
	if len(client.reads) != 0 || len(client.writes) != 0 {
		t.Errorf("routing made client calls: reads=%d writes=%d", len(client.reads), len(client.writes))
	}
}

func TestEditorFileIORoutingNestedRootSteinerExclusion(t *testing.T) {
	root := mustEvalSymlinks(t, t.TempDir())
	sub := mustMkdir(t, filepath.Join(root, "sub"))
	mustWriteFile(t, filepath.Join(root, "note.txt"), "root\n")
	mustWriteFile(t, filepath.Join(sub, "note.txt"), "sub\n")
	mustWriteFile(t, filepath.Join(root, ".steiner", "state.txt"), "root state\n")
	mustWriteFile(t, filepath.Join(sub, ".steiner", "state.txt"), "sub state\n")
	mustWriteFile(t, filepath.Join(sub, ".steiner", "plans", "plan.md"), "plan\n")
	client := newEditorTestClient(nil)
	fio := newEditorTestIO(t, client, root, sub)

	tests := []struct {
		name string
		path string
		want bool
	}{
		{name: "root file", path: filepath.Join(root, "note.txt"), want: true},
		{name: "nested root file", path: filepath.Join(sub, "note.txt"), want: true},
		{name: "root steiner", path: filepath.Join(root, ".steiner", "state.txt"), want: false},
		{name: "nested root steiner", path: filepath.Join(sub, ".steiner", "state.txt"), want: false},
		{name: "nested root steiner subtree", path: filepath.Join(sub, ".steiner", "plans", "plan.md"), want: false},
		{name: "nested steiner dir itself", path: filepath.Join(sub, ".steiner"), want: false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := fio.Handles(tt.path); got != tt.want {
				t.Errorf("Handles(%q) = %v, want %v", tt.path, got, tt.want)
			}
		})
	}
	if len(client.reads) != 0 || len(client.writes) != 0 {
		t.Errorf("routing made client calls: reads=%d writes=%d", len(client.reads), len(client.writes))
	}
}

func TestEditorFileIOReadFileReturnsEditorBuffer(t *testing.T) {
	root := mustEvalSymlinks(t, t.TempDir())
	notePath := mustWriteFile(t, filepath.Join(root, "note.txt"), "disk one\n")
	client := newEditorTestClient(map[string]string{notePath: "dirty one\n"})
	fio := newEditorTestIO(t, client, root)

	content, handled, err := fio.ReadFile(context.Background(), notePath)
	if err != nil {
		t.Fatalf("ReadFile() error = %v", err)
	}
	if !handled {
		t.Fatal("ReadFile() handled = false, want true")
	}
	if string(content) != "dirty one\n" {
		t.Errorf("ReadFile() content = %q, want the editor buffer", content)
	}
	if len(client.reads) != 1 {
		t.Fatalf("client reads = %d, want 1", len(client.reads))
	}
	if client.reads[0].Path != notePath || string(client.reads[0].SessionId) != editorTestSessionID {
		t.Errorf("client read request = %+v, want path %q session %q", client.reads[0], notePath, editorTestSessionID)
	}
	if disk := readEditorDiskFile(t, notePath); disk != "disk one\n" {
		t.Errorf("disk content = %q, want it unchanged", disk)
	}
}

func TestEditorFileIOReadFileUnhandledStaysLocal(t *testing.T) {
	base := mustEvalSymlinks(t, t.TempDir())
	root := mustMkdir(t, filepath.Join(base, "project"))
	outside := mustWriteFile(t, filepath.Join(base, "outside.txt"), "outside\n")
	steiner := mustWriteFile(t, filepath.Join(root, ".steiner", "note.txt"), "state\n")
	client := newEditorTestClient(nil)
	fio := newEditorTestIO(t, client, root)

	for _, path := range []string{outside, steiner} {
		content, handled, err := fio.ReadFile(context.Background(), path)
		if err != nil || handled || content != nil {
			t.Errorf("ReadFile(%q) = (%q, %v, %v), want (nil, false, nil)", path, content, handled, err)
		}
	}
	if len(client.reads) != 0 {
		t.Errorf("client reads = %d, want none", len(client.reads))
	}
}

func TestEditorFileIOReadFileMissingIsError(t *testing.T) {
	tests := []struct {
		name       string
		readErr    error
		wantNotFnd bool
		wantSubstr string
	}{
		{
			name:       "resource not found",
			readErr:    editorFileNotFoundError(),
			wantNotFnd: true,
			wantSubstr: "editor read",
		},
		{
			name:       "wrapped resource not found",
			readErr:    fmt.Errorf("rpc: %w", editorFileNotFoundError()),
			wantNotFnd: true,
			wantSubstr: "editor read",
		},
		{
			name:       "other client error",
			readErr:    errors.New("editor offline"),
			wantSubstr: "editor offline",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			root := mustEvalSymlinks(t, t.TempDir())
			notePath := mustWriteFile(t, filepath.Join(root, "note.txt"), "disk\n")
			client := newEditorTestClient(nil)
			client.readFn = func(int, sdk.ReadTextFileRequest) (sdk.ReadTextFileResponse, error) {
				return sdk.ReadTextFileResponse{}, tt.readErr
			}
			fio := newEditorTestIO(t, client, root)

			content, handled, err := fio.ReadFile(context.Background(), notePath)
			if err == nil {
				t.Fatal("ReadFile() error = nil, want error")
			}
			if !handled {
				t.Errorf("ReadFile() handled = false, want true on error")
			}
			if content != nil {
				t.Errorf("ReadFile() content = %q, want nil", content)
			}
			if got := errors.Is(err, fs.ErrNotExist); got != tt.wantNotFnd {
				t.Errorf("errors.Is(err, fs.ErrNotExist) = %v, want %v (err = %v)", got, tt.wantNotFnd, err)
			}
			if !strings.Contains(err.Error(), tt.wantSubstr) {
				t.Errorf("ReadFile() error = %v, want %q", err, tt.wantSubstr)
			}
		})
	}
}

func TestEditorFileIOOptionsValidation(t *testing.T) {
	base := mustEvalSymlinks(t, t.TempDir())
	root := mustMkdir(t, filepath.Join(base, "project"))
	file := mustWriteFile(t, filepath.Join(base, "file.txt"), "x\n")
	client := newEditorTestClient(nil)

	tests := []struct {
		name    string
		opts    editorFileIOOptions
		wantErr string
	}{
		{name: "nil conn", opts: editorFileIOOptions{sessionID: "s", roots: []string{root}}, wantErr: "client connection"},
		{name: "empty session id", opts: editorFileIOOptions{conn: client, roots: []string{root}}, wantErr: "session id"},
		{name: "no roots", opts: editorFileIOOptions{conn: client, sessionID: "s"}, wantErr: "at least one root"},
		{name: "relative root", opts: editorFileIOOptions{conn: client, sessionID: "s", roots: []string{"project"}}, wantErr: "absolute path"},
		{name: "missing root", opts: editorFileIOOptions{conn: client, sessionID: "s", roots: []string{filepath.Join(base, "missing")}}, wantErr: "resolve root"},
		{name: "root is a file", opts: editorFileIOOptions{conn: client, sessionID: "s", roots: []string{file}}, wantErr: "not a directory"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := newEditorFileIO(tt.opts)
			if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Fatalf("newEditorFileIO() = (%v, %v), want error containing %q", got, err, tt.wantErr)
			}
		})
	}

	t.Run("canonicalizes and deduplicates roots", func(t *testing.T) {
		alias := filepath.Join(base, "project-link")
		mustSymlink(t, root, alias)
		fio := newEditorTestIO(t, client, root, alias)
		if len(fio.roots) != 1 || fio.roots[0] != root {
			t.Errorf("roots = %v, want [%s]", fio.roots, root)
		}
	})
}

func readEditorDiskFile(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read disk file %s: %v", path, err)
	}
	return string(data)
}

func stringPtr(s string) *string { return &s }
