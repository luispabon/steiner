package acp

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	sdk "github.com/caelis-labs/acp-go-sdk"

	"github.com/luispabon/steiner/internal/tool/builtin"
)

// selfLinkPath creates a symlink that points at itself. Path resolution cannot
// follow it, so the editor route is unknown.
func selfLinkPath(t *testing.T, root string) string {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("symlink loops need symlink support")
	}
	link := filepath.Join(root, "loop.txt")
	if err := os.Symlink(link, link); err != nil {
		t.Fatalf("symlink loop: %v", err)
	}
	return link
}

func TestEditorFileIORouteErrorNeverFallsBack(t *testing.T) {
	root := mustEvalSymlinks(t, t.TempDir())
	loop := selfLinkPath(t, root)
	client := newEditorTestClient(nil)
	fio := newEditorTestIO(t, client, root)
	ctx := context.Background()

	if _, err := fio.RouteFile(loop); err == nil {
		t.Error("RouteFile() error = nil, want routing error")
	}
	if fio.Handles(loop) {
		t.Error("Handles() = true, want false on routing error")
	}
	content, handled, err := fio.ReadFile(ctx, loop)
	if !handled || err == nil || content != nil {
		t.Errorf("ReadFile() = (%q, %v, %v), want handled routing error", content, handled, err)
	}
	err = fio.WriteFile(ctx, builtin.FileWrite{Path: loop, Expected: []byte("x"), ExpectedExists: true, Content: []byte("y")})
	if !errors.Is(err, builtin.ErrFileNotWritten) {
		t.Errorf("WriteFile() error = %v, want ErrFileNotWritten", err)
	}
	if len(client.reads) != 0 || len(client.writes) != 0 {
		t.Errorf("client calls reads=%d writes=%d, want none", len(client.reads), len(client.writes))
	}
}

// absentThenError reports the file absent on the first read, the commit
// revalidation, and returns err on every later read.
func absentThenError(err error) func(int, sdk.ReadTextFileRequest) (sdk.ReadTextFileResponse, error) {
	return func(call int, _ sdk.ReadTextFileRequest) (sdk.ReadTextFileResponse, error) {
		if call == 1 {
			return sdk.ReadTextFileResponse{}, editorFileNotFoundError()
		}
		return sdk.ReadTextFileResponse{}, err
	}
}

func TestEditorFileIOFailedCreateOutcome(t *testing.T) {
	rejected := &sdk.RequestError{Code: -32603, Message: "internal error"}
	offline := errors.New("editor offline")
	tests := []struct {
		name           string
		write          func(c *editorTestClient, req sdk.WriteTextFileRequest) error
		readBackErr    error
		wantNotWritten bool
		wantReads      int
	}{
		{
			name:           "rejected and absent on read-back",
			write:          func(*editorTestClient, sdk.WriteTextFileRequest) error { return rejected },
			wantNotWritten: true,
			wantReads:      2,
		},
		{
			name: "rejected after the editor applied it",
			write: func(c *editorTestClient, req sdk.WriteTextFileRequest) error {
				c.applyWrite(req)
				return rejected
			},
			wantReads: 2,
		},
		{
			name:        "rejected and read-back transport error",
			write:       func(*editorTestClient, sdk.WriteTextFileRequest) error { return rejected },
			readBackErr: offline,
			wantReads:   2,
		},
		{
			name:        "rejected and read-back other rpc error",
			write:       func(*editorTestClient, sdk.WriteTextFileRequest) error { return rejected },
			readBackErr: rejected,
			wantReads:   2,
		},
		{
			name:      "transport error skips read-back",
			write:     func(*editorTestClient, sdk.WriteTextFileRequest) error { return offline },
			wantReads: 1,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			root := mustEvalSymlinks(t, t.TempDir())
			newPath := filepath.Join(root, "new.txt")
			client := newEditorTestClient(nil)
			client.writeFn = func(_ int, req sdk.WriteTextFileRequest) error {
				return tt.write(client, req)
			}
			if tt.readBackErr != nil {
				client.readFn = absentThenError(tt.readBackErr)
			}
			fio := newEditorTestIO(t, client, root)

			err := fio.WriteFile(context.Background(), builtin.FileWrite{
				Path:    newPath,
				Content: []byte("created\n"),
				Mode:    0o600,
			})
			if err == nil {
				t.Fatal("WriteFile() error = nil, want create failure")
			}
			if got := errors.Is(err, builtin.ErrFileNotWritten); got != tt.wantNotWritten {
				t.Errorf("errors.Is(err, ErrFileNotWritten) = %v, want %v (err = %v)", got, tt.wantNotWritten, err)
			}
			if !strings.Contains(err.Error(), "create it manually") {
				t.Errorf("error %q lacks the manual-create hint", err)
			}
			if len(client.reads) != tt.wantReads {
				t.Errorf("client reads = %d, want %d", len(client.reads), tt.wantReads)
			}
		})
	}
}
