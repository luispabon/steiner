package lsp

import (
	"runtime"

	"go.lsp.dev/uri"
)

// uriToPath converts a protocol URI to a filesystem path that compares equal to
// paths built with path/filepath.
//
// uri.URI.FsPath lower-cases Windows drive letters, while filepath keeps the
// casing it was given (normally upper case), so Windows paths are normalized
// through normalizeURIPath. UNC paths and Unix paths pass through unchanged.
func uriToPath(u uri.URI) string {
	return normalizeURIPath(u.FsPath(), runtime.GOOS == "windows")
}

// normalizeURIPath upper-cases an ASCII drive letter on Windows only. A UNC
// path (\\server\share) and any path without a drive letter are returned as is.
func normalizeURIPath(path string, windows bool) string {
	if !windows || len(path) < 2 || path[1] != ':' {
		return path
	}
	c := path[0]
	if c < 'a' || c > 'z' {
		return path
	}
	return string(c-'a'+'A') + path[1:]
}
