package lsp

import (
	"runtime"

	"go.lsp.dev/uri"
)

// uriToPath converts a protocol URI to a filesystem path for output, with the
// Windows drive letter upper-cased. The normalized output matches paths built
// with path/filepath; request-side matching still goes through pathCompareKey
// because absWorkspacePath keeps the caller's casing. UNC paths and Unix paths
// are unchanged.
func uriToPath(u uri.URI) string {
	return normalizeDriveCase(u.FsPath(), runtime.GOOS == "windows")
}
