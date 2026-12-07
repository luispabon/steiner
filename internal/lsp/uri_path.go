package lsp

import (
	"runtime"

	"go.lsp.dev/uri"
)

// uriToPath converts a protocol URI to a filesystem path. On Windows it
// upper-cases the ASCII drive letter so URI-derived paths match paths built
// with path/filepath. UNC paths and Unix paths are unchanged.
func uriToPath(u uri.URI) string {
	return normalizeDriveCase(u.FsPath(), runtime.GOOS == "windows")
}
