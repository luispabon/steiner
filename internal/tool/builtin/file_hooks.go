package builtin

import (
	"context"
	"errors"
	"io/fs"
)

// WorkspaceFileReader is an optional Env hook that supplies file content for
// workspace paths instead of local disk. The read and mutate tools consult it
// for existing regular files. Sub-agent tools reuse the parent tool handlers,
// so an installed reader applies to sub-agent calls too.
type WorkspaceFileReader interface {
	// ReadFile returns content for path. handled=true means the reader serves
	// path. handled=false is a deliberate routing decision that leaves the path
	// to local disk; it never means the read failed or is uncertain. An error is
	// a failed read and propagates without falling back to local disk, even when
	// handled is false.
	ReadFile(ctx context.Context, path string) (content []byte, handled bool, err error)
}

// FileWrite is one revalidating write requested from a FileCommitter.
type FileWrite struct {
	// Path is the absolute path to write.
	Path string
	// Expected is the content the caller planned against.
	Expected []byte
	// ExpectedExists reports whether Path existed when it was read. When false,
	// the committer must verify Path is absent before writing.
	ExpectedExists bool
	// Content is the new file content.
	Content []byte
	// Mode is the file permission to apply.
	Mode fs.FileMode
}

// FileCommitter is an optional Env hook that commits and rolls back writes for
// the paths it handles. Sub-agent tools reuse the parent tool handlers, so an
// installed committer applies to sub-agent calls too.
type FileCommitter interface {
	// Handles reports whether the committer serves path. It is a pure routing
	// decision and performs no I/O.
	Handles(path string) bool
	// WriteFile verifies the current content at w.Path equals w.Expected (or
	// that the file is absent when !w.ExpectedExists), returning an error that
	// wraps ErrFileChanged when it differs, then writes w.Content with w.Mode.
	// The check and the write are separate steps, so a change between them is
	// undetected unless the backing store has a compare-and-swap.
	// Handles and RouteFile answer at planning time only. WriteFile is the final
	// authority: it must refuse a path it no longer serves with an error wrapping
	// ErrFileNotWritten, and must not write that path through any other channel.
	// It may return an error wrapping ErrFileNotWritten only when it knows no
	// write happened, for example a failed revalidation read or a create the
	// client rejected and a read-back showed absent.
	// Any other error leaves the write outcome uncertain to the caller. Errors
	// are never swallowed.
	WriteFile(ctx context.Context, w FileWrite) error
}

// FileRouter is an optional FileCommitter extension whose routing decision can
// fail. The mutate planner uses it in place of Handles, so a routing error stops
// the call instead of reading as a local route. Committers without it are
// routed by Handles alone.
type FileRouter interface {
	// RouteFile reports whether the committer serves path. An error means the
	// route is unknown and the caller must not fall back to local disk.
	RouteFile(path string) (bool, error)
}

// ErrFileChanged is returned, possibly wrapped, by FileCommitter.WriteFile when
// the file differs from the content the caller planned against.
var ErrFileChanged = errors.New("file changed since it was read; retry")

// ErrFileNotWritten is returned, possibly wrapped, by FileCommitter.WriteFile
// when the committer knows the write did not happen. Mutate treats it like
// ErrFileChanged: the failed path is not rolled back or reported as uncertain.
var ErrFileNotWritten = errors.New("file not written")

// FileChangeOp identifies a file change kind: "create", "modify", "delete", or
// "move".
type FileChangeOp string

// FileChange describes one committed file change passed to a FileChangeObserver.
type FileChange struct {
	// Path is the changed path; for a move it is the destination.
	Path string
	// FromPath is the move source; empty for non-move operations.
	FromPath string
	// Op is the kind of change.
	Op FileChangeOp
	// OldText and NewText hold the before and after UTF-8 text; empty when the
	// file does not exist on that side or is not valid UTF-8.
	OldText string
	NewText string
	// OldBinary and NewBinary report that the side exists but is not valid
	// UTF-8. OldText or NewText is empty for such a side.
	OldBinary bool
	NewBinary bool
	// OldExists and NewExists report whether the file existed before and after.
	OldExists bool
	NewExists bool
}

// FileChangeObserver is an optional Env hook notified after each committed
// mutate call with its per-file changes. Sub-agent tools reuse the parent tool
// handlers, so an installed observer sees sub-agent calls too.
type FileChangeObserver interface {
	// FilesChanged receives the changes for one committed mutate call.
	FilesChanged(ctx context.Context, callID string, changes []FileChange)
}
