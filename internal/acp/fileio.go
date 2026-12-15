package acp

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	sdk "github.com/caelis-labs/acp-go-sdk"

	"github.com/luispabon/steiner/internal/tool"
	"github.com/luispabon/steiner/internal/tool/builtin"
)

// editorResourceNotFoundCode is the JSON-RPC error code ACP defines for a
// missing resource such as a file (sdk.ErrorCodeResourceNotFound). Clients that
// report a missing file with another code, or only in the message text, are
// not recognized: an expected-absent file then fails the commit revalidation
// instead of being created. Manual checklist item for each new client.
const editorResourceNotFoundCode = -32002

// editorFileIOEnabled reports whether the client advertised both file-system
// methods the editor file I/O adapter needs. The wiring installs the adapter
// only when it returns true.
func editorFileIOEnabled(caps clientCapabilities) bool {
	return caps.readTextFile && caps.writeTextFile
}

// editorFileIOOptions configures the editor file I/O adapter for one session.
// roots is the session's project root followed by any extra roots, each an
// absolute path to an existing directory.
type editorFileIOOptions struct {
	conn      clientConn
	sessionID string
	roots     []string
}

// editorFileIO serves the builtin file hooks over the ACP client's
// fs/read_text_file and fs/write_text_file calls, so the read and mutate tools
// operate on the editor's buffers instead of the workspace on disk. Only paths
// inside a session root and outside the root's .steiner state directory are
// served; everything else stays on local disk.
type editorFileIO struct {
	conn      clientConn
	sessionID string
	roots     []string
}

var (
	_ builtin.WorkspaceFileReader = (*editorFileIO)(nil)
	_ builtin.FileCommitter       = (*editorFileIO)(nil)
)

// newEditorFileIO builds the editor file I/O adapter from validated session
// inputs. It returns an error for a nil connection, an empty session id, or a
// root that is not an absolute existing directory.
func newEditorFileIO(opts editorFileIOOptions) (*editorFileIO, error) {
	if opts.conn == nil {
		return nil, errors.New("editor file io: client connection is required")
	}
	if opts.sessionID == "" {
		return nil, errors.New("editor file io: session id is required")
	}
	roots, err := canonicalEditorRoots(opts.roots)
	if err != nil {
		return nil, err
	}
	return &editorFileIO{conn: opts.conn, sessionID: opts.sessionID, roots: roots}, nil
}

// canonicalEditorRoots resolves each root to its canonical directory path so
// routing compares resolved file paths against the same form.
func canonicalEditorRoots(rawRoots []string) ([]string, error) {
	roots := make([]string, 0, len(rawRoots))
	seen := make(map[string]struct{}, len(rawRoots))
	for _, raw := range rawRoots {
		if strings.TrimSpace(raw) == "" || !filepath.IsAbs(raw) {
			return nil, fmt.Errorf("editor file io: root %q must be an absolute path", raw)
		}
		resolved, err := filepath.EvalSymlinks(filepath.Clean(raw))
		if err != nil {
			return nil, fmt.Errorf("editor file io: resolve root %q: %w", raw, err)
		}
		info, err := os.Stat(resolved)
		if err != nil {
			return nil, fmt.Errorf("editor file io: stat root %q: %w", raw, err)
		}
		if !info.IsDir() {
			return nil, fmt.Errorf("editor file io: root %q is not a directory", raw)
		}
		resolved = filepath.Clean(resolved)
		if _, ok := seen[resolved]; ok {
			continue
		}
		seen[resolved] = struct{}{}
		roots = append(roots, resolved)
	}
	if len(roots) == 0 {
		return nil, errors.New("editor file io: at least one root is required")
	}
	return roots, nil
}

// route resolves path to the canonical editor identity and reports whether the
// adapter serves it. The decision is local filesystem resolution only; it
// makes no client call, so an unserved path stays on local disk. Existing
// directories, special files, dangling symlinks, symlinks that resolve outside
// every root, and paths under any root's .steiner state directory stay local.
func (e *editorFileIO) route(path string) (string, bool) {
	if !filepath.IsAbs(path) {
		return "", false
	}
	canonical, err := tool.ResolvePathWithMissing(path)
	if err != nil {
		return "", false
	}
	if info, statErr := os.Stat(canonical); statErr == nil {
		if !info.Mode().IsRegular() {
			return "", false
		}
	} else if !errors.Is(statErr, os.ErrNotExist) {
		return "", false
	}
	// A path under any configured root's .steiner directory stays local, even
	// when another root also contains it (for example a nested extra root).
	for _, root := range e.roots {
		if !tool.PathWithinRoot(root, canonical) {
			continue
		}
		rel, relErr := filepath.Rel(root, canonical)
		if relErr != nil {
			continue
		}
		if rel == ".steiner" || strings.HasPrefix(rel, ".steiner"+string(filepath.Separator)) {
			return "", false
		}
	}
	for _, root := range e.roots {
		if !tool.PathWithinRoot(root, canonical) {
			continue
		}
		rel, relErr := filepath.Rel(root, canonical)
		if relErr != nil || rel == "." {
			continue
		}
		return canonical, true
	}
	return "", false
}

// Handles reports whether the adapter serves path. It performs only local
// filesystem resolution, never a client call.
func (e *editorFileIO) Handles(path string) bool {
	_, ok := e.route(path)
	return ok
}

// ReadFile returns the editor's current content for path, which can differ
// from disk when the buffer has unsaved edits. Unserved paths return
// handled=false; any editor error propagates with handled=true and never falls
// back to local disk.
func (e *editorFileIO) ReadFile(ctx context.Context, path string) ([]byte, bool, error) {
	canonical, ok := e.route(path)
	if !ok {
		return nil, false, nil
	}
	resp, err := e.conn.ReadTextFile(ctx, sdk.ReadTextFileRequest{
		SessionId: sdk.SessionId(e.sessionID),
		Path:      canonical,
	})
	if err != nil {
		if isEditorResourceNotFound(err) {
			// The tools only consult the reader for files that exist on disk, so
			// a file missing from the editor is a read failure, not an absent file.
			return nil, true, fmt.Errorf("editor read %q: %w: %w", path, fs.ErrNotExist, err)
		}
		return nil, true, fmt.Errorf("editor read %q: %w", path, err)
	}
	return []byte(resp.Content), true, nil
}

// editorFileState is the current editor content observed by a commit
// revalidation read.
type editorFileState struct {
	exists  bool
	content []byte
}

// WriteFile revalidates the editor buffer against w.Expected before writing
// w.Content through fs/write_text_file. A mismatch returns an error whose
// message is "file changed in editor; retry" and that wraps
// builtin.ErrFileChanged, which the mutate commit treats as a known no-write.
// A routing failure, revalidation read failure, or create rejected by a
// JSON-RPC error response while the context is live has no editor write effect
// and wraps builtin.ErrFileNotWritten. A failed write request for an existing
// file, and a create that failed with a transport or context error, stays
// uncertain because the editor may have applied it before reporting the error.
// The ACP client protocol carries no file mode, so w.Mode is not applied and
// the editor decides permissions. Any client error is returned wrapped and
// never falls back to local disk.
func (e *editorFileIO) WriteFile(ctx context.Context, w builtin.FileWrite) error {
	canonical, ok := e.route(w.Path)
	if !ok {
		return fmt.Errorf("editor write %q: path is not served by the editor: %w", w.Path, builtin.ErrFileNotWritten)
	}
	current, err := e.readForCommit(ctx, canonical)
	if err != nil {
		return err
	}
	if err := verifyEditorExpected(w, current); err != nil {
		return err
	}
	if _, err := e.conn.WriteTextFile(ctx, sdk.WriteTextFileRequest{
		SessionId: sdk.SessionId(e.sessionID),
		Path:      canonical,
		Content:   string(w.Content),
	}); err != nil {
		if !w.ExpectedExists {
			// Only a JSON-RPC error response rejecting the create proves no
			// write happened; a transport or context failure may have landed on
			// the client. Manual checklist item: confirm with the user that
			// creating the file themselves and retrying works.
			if isEditorRequestRejected(ctx, err) {
				return fmt.Errorf("editor create %q: %w: %w (if the editor cannot create new files, create it manually and retry)", w.Path, err, builtin.ErrFileNotWritten)
			}
			return fmt.Errorf("editor create %q: %w", w.Path, err)
		}
		return fmt.Errorf("editor write %q: %w", w.Path, err)
	}
	return nil
}

// readForCommit reads the editor's current content for a commit revalidation.
// A missing file is reported as absent; any other client error propagates.
func (e *editorFileIO) readForCommit(ctx context.Context, canonical string) (editorFileState, error) {
	resp, err := e.conn.ReadTextFile(ctx, sdk.ReadTextFileRequest{
		SessionId: sdk.SessionId(e.sessionID),
		Path:      canonical,
	})
	if err != nil {
		if isEditorResourceNotFound(err) {
			return editorFileState{}, nil
		}
		return editorFileState{}, fmt.Errorf("editor re-read %q: %w: %w", canonical, err, builtin.ErrFileNotWritten)
	}
	return editorFileState{exists: true, content: []byte(resp.Content)}, nil
}

// editorFileChangedError reports a commit revalidation conflict with the
// client-facing wording while still matching builtin.ErrFileChanged.
type editorFileChangedError struct{}

func (editorFileChangedError) Error() string { return "file changed in editor; retry" }

func (editorFileChangedError) Unwrap() error { return builtin.ErrFileChanged }

// verifyEditorExpected checks the observed editor state against the content
// the caller planned against. When the caller expected no file, any existing
// file is a conflict even when its content is empty.
func verifyEditorExpected(w builtin.FileWrite, current editorFileState) error {
	if current.exists != w.ExpectedExists {
		return editorFileChangedError{}
	}
	if current.exists && !bytes.Equal(current.content, w.Expected) {
		return editorFileChangedError{}
	}
	return nil
}

// isEditorResourceNotFound reports whether err is the client's JSON-RPC
// resource-not-found response for a missing file.
func isEditorResourceNotFound(err error) bool {
	var reqErr *sdk.RequestError
	return errors.As(err, &reqErr) && reqErr.Code == editorResourceNotFoundCode
}

// isEditorRequestRejected reports whether err is a JSON-RPC error response
// from the client rejecting the request. A cancelled or expired context, a
// transport error, or an unknown error leaves the write outcome uncertain
// because the client may have applied it before failing.
func isEditorRequestRejected(ctx context.Context, err error) bool {
	if ctx.Err() != nil {
		return false
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return false
	}
	var reqErr *sdk.RequestError
	return errors.As(err, &reqErr)
}
