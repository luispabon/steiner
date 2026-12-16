package acp

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"

	sdk "github.com/caelis-labs/acp-go-sdk"

	"github.com/luispabon/steiner/internal/tool/builtin"
)

func TestEditorFileIOWriteFileRevalidates(t *testing.T) {
	planned := []byte("planned\n")
	tests := []struct {
		name              string
		buffer            *string
		expectedExists    bool
		expected          []byte
		content           []byte
		readErr           error
		wantErrChanged    bool
		wantErrNotWritten bool
		wantErrSubstr     string
		wantWrites        int
		wantBuffer        *string
	}{
		{
			name:           "matching existing file writes",
			buffer:         stringPtr("planned\n"),
			expectedExists: true,
			expected:       planned,
			content:        []byte("new\n"),
			wantWrites:     1,
			wantBuffer:     stringPtr("new\n"),
		},
		{
			name:           "changed content is a conflict",
			buffer:         stringPtr("edited elsewhere\n"),
			expectedExists: true,
			expected:       planned,
			content:        []byte("new\n"),
			wantErrChanged: true,
			wantBuffer:     stringPtr("edited elsewhere\n"),
		},
		{
			name:           "expected absent but empty file exists",
			buffer:         stringPtr(""),
			expectedExists: false,
			content:        []byte("new\n"),
			wantErrChanged: true,
			wantBuffer:     stringPtr(""),
		},
		{
			name:           "expected present but file is missing",
			expectedExists: true,
			expected:       planned,
			content:        []byte("new\n"),
			wantErrChanged: true,
		},
		{
			name:           "new file writes through the client",
			expectedExists: false,
			content:        []byte("created\n"),
			wantWrites:     1,
			wantBuffer:     stringPtr("created\n"),
		},
		{
			name:              "revalidation client error",
			buffer:            stringPtr("planned\n"),
			expectedExists:    true,
			expected:          planned,
			content:           []byte("new\n"),
			readErr:           errors.New("editor offline"),
			wantErrNotWritten: true,
			wantErrSubstr:     "editor re-read",
			wantBuffer:        stringPtr("planned\n"),
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			root := mustEvalSymlinks(t, t.TempDir())
			notePath := mustWriteFile(t, filepath.Join(root, "note.txt"), "disk\n")
			buffers := map[string]string{}
			if tt.buffer != nil {
				buffers[notePath] = *tt.buffer
			}
			client := newEditorTestClient(buffers)
			if tt.readErr != nil {
				client.readFn = func(int, sdk.ReadTextFileRequest) (sdk.ReadTextFileResponse, error) {
					return sdk.ReadTextFileResponse{}, tt.readErr
				}
			}
			fio := newEditorTestIO(t, client, root)

			err := fio.WriteFile(context.Background(), builtin.FileWrite{
				Path:           notePath,
				Expected:       tt.expected,
				ExpectedExists: tt.expectedExists,
				Content:        tt.content,
				Mode:           0o600,
			})
			if got := errors.Is(err, builtin.ErrFileChanged); got != tt.wantErrChanged {
				t.Errorf("errors.Is(err, ErrFileChanged) = %v, want %v (err = %v)", got, tt.wantErrChanged, err)
			}
			if got := errors.Is(err, builtin.ErrFileNotWritten); got != tt.wantErrNotWritten {
				t.Errorf("errors.Is(err, ErrFileNotWritten) = %v, want %v (err = %v)", got, tt.wantErrNotWritten, err)
			}
			if tt.wantErrChanged && err != nil && err.Error() != "file changed in editor; retry" {
				t.Errorf("error = %q, want exact editor conflict message", err.Error())
			}
			if tt.wantErrSubstr != "" && (err == nil || !strings.Contains(err.Error(), tt.wantErrSubstr)) {
				t.Errorf("error = %v, want substring %q", err, tt.wantErrSubstr)
			}
			if !tt.wantErrChanged && tt.wantErrSubstr == "" && err != nil {
				t.Errorf("WriteFile() error = %v, want nil", err)
			}
			if len(client.writes) != tt.wantWrites {
				t.Fatalf("client writes = %d, want %d", len(client.writes), tt.wantWrites)
			}
			if tt.wantWrites == 1 {
				if client.writes[0].Path != notePath || string(client.writes[0].SessionId) != editorTestSessionID {
					t.Errorf("client write request = %+v", client.writes[0])
				}
				if client.writes[0].Content != string(tt.content) {
					t.Errorf("client write content = %q, want %q", client.writes[0].Content, tt.content)
				}
			}
			if tt.wantBuffer != nil {
				if got := client.buffers[notePath]; got != *tt.wantBuffer {
					t.Errorf("client buffer = %q, want %q", got, *tt.wantBuffer)
				}
			}
			if disk := readEditorDiskFile(t, notePath); disk != "disk\n" {
				t.Errorf("disk content = %q, want it unchanged", disk)
			}
		})
	}
}

func TestEditorFileIOWriteFileErrorsPropagate(t *testing.T) {
	t.Run("existing file write error", func(t *testing.T) {
		root := mustEvalSymlinks(t, t.TempDir())
		notePath := mustWriteFile(t, filepath.Join(root, "note.txt"), "disk\n")
		client := newEditorTestClient(map[string]string{notePath: "planned\n"})
		client.writeFn = func(int, sdk.WriteTextFileRequest) error {
			return errors.New("disk full")
		}
		fio := newEditorTestIO(t, client, root)

		err := fio.WriteFile(context.Background(), builtin.FileWrite{
			Path:           notePath,
			Expected:       []byte("planned\n"),
			ExpectedExists: true,
			Content:        []byte("new\n"),
		})
		if err == nil || !strings.Contains(err.Error(), "editor write") || !strings.Contains(err.Error(), "disk full") {
			t.Fatalf("WriteFile() error = %v, want wrapped write error", err)
		}
		if errors.Is(err, builtin.ErrFileChanged) {
			t.Errorf("WriteFile() error = %v, want no ErrFileChanged", err)
		}
		if errors.Is(err, builtin.ErrFileNotWritten) {
			t.Errorf("WriteFile() error = %v, want uncertain write with no ErrFileNotWritten", err)
		}
		if disk := readEditorDiskFile(t, notePath); disk != "disk\n" {
			t.Errorf("disk content = %q, want it unchanged", disk)
		}
	})

	t.Run("new file creation rejection guides the user", func(t *testing.T) {
		root := mustEvalSymlinks(t, t.TempDir())
		newPath := filepath.Join(root, "new.txt")
		client := newEditorTestClient(nil)
		client.writeFn = func(int, sdk.WriteTextFileRequest) error {
			return &sdk.RequestError{Code: -32603, Message: "cannot create new files"}
		}
		fio := newEditorTestIO(t, client, root)

		err := fio.WriteFile(context.Background(), builtin.FileWrite{
			Path:           newPath,
			ExpectedExists: false,
			Content:        []byte("created\n"),
		})
		if err == nil || !strings.Contains(err.Error(), "create it manually") {
			t.Fatalf("WriteFile() error = %v, want manual-create guidance", err)
		}
		if !strings.Contains(err.Error(), "cannot create new files") {
			t.Errorf("WriteFile() error = %v, want wrapped client error", err)
		}
		if !errors.Is(err, builtin.ErrFileNotWritten) {
			t.Errorf("WriteFile() error = %v, want ErrFileNotWritten for a rejected create", err)
		}
	})

	t.Run("new file creation transport error stays uncertain", func(t *testing.T) {
		root := mustEvalSymlinks(t, t.TempDir())
		newPath := filepath.Join(root, "new.txt")
		client := newEditorTestClient(nil)
		client.writeFn = func(_ int, req sdk.WriteTextFileRequest) error {
			client.applyWrite(req)
			return errors.New("editor write response lost")
		}
		fio := newEditorTestIO(t, client, root)

		err := fio.WriteFile(context.Background(), builtin.FileWrite{
			Path:           newPath,
			ExpectedExists: false,
			Content:        []byte("created\n"),
		})
		if err == nil || !strings.Contains(err.Error(), "editor write response lost") {
			t.Fatalf("WriteFile() error = %v, want wrapped client error", err)
		}
		if errors.Is(err, builtin.ErrFileNotWritten) {
			t.Errorf("WriteFile() error = %v, want uncertain create with no ErrFileNotWritten", err)
		}
		if got := client.buffers[newPath]; got != "created\n" {
			t.Errorf("client buffer = %q, want the applied create", got)
		}
	})

	t.Run("new file creation rejection with cancelled context stays uncertain", func(t *testing.T) {
		root := mustEvalSymlinks(t, t.TempDir())
		newPath := filepath.Join(root, "new.txt")
		client := newEditorTestClient(nil)
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		client.writeCtxFn = func(_ context.Context, _ int, req sdk.WriteTextFileRequest) error {
			client.applyWrite(req)
			cancel()
			return &sdk.RequestError{Code: -32603, Message: "create rejected"}
		}
		fio := newEditorTestIO(t, client, root)

		err := fio.WriteFile(ctx, builtin.FileWrite{
			Path:           newPath,
			ExpectedExists: false,
			Content:        []byte("created\n"),
		})
		if err == nil || !strings.Contains(err.Error(), "create rejected") {
			t.Fatalf("WriteFile() error = %v, want wrapped client error", err)
		}
		if errors.Is(err, builtin.ErrFileNotWritten) {
			t.Errorf("WriteFile() error = %v, want uncertain create with no ErrFileNotWritten", err)
		}
		if got := client.buffers[newPath]; got != "created\n" {
			t.Errorf("client buffer = %q, want the applied create", got)
		}
	})

	t.Run("unserved path errors without client calls", func(t *testing.T) {
		base := mustEvalSymlinks(t, t.TempDir())
		root := mustMkdir(t, filepath.Join(base, "project"))
		outside := mustWriteFile(t, filepath.Join(base, "outside.txt"), "disk\n")
		client := newEditorTestClient(nil)
		fio := newEditorTestIO(t, client, root)

		err := fio.WriteFile(context.Background(), builtin.FileWrite{
			Path:           outside,
			Expected:       []byte("disk\n"),
			ExpectedExists: true,
			Content:        []byte("new\n"),
		})
		if err == nil || !strings.Contains(err.Error(), "not served by the editor") {
			t.Fatalf("WriteFile() error = %v, want unserved path error", err)
		}
		if !errors.Is(err, builtin.ErrFileNotWritten) {
			t.Errorf("WriteFile() error = %v, want ErrFileNotWritten for an unserved path", err)
		}
		if len(client.reads) != 0 || len(client.writes) != 0 {
			t.Errorf("client calls = reads %d writes %d, want none", len(client.reads), len(client.writes))
		}
		if disk := readEditorDiskFile(t, outside); disk != "disk\n" {
			t.Errorf("disk content = %q, want it unchanged", disk)
		}
	})
}
