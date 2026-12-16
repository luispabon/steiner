package tool

import (
	"path/filepath"
	"strings"
)

// pathSpellings returns the distinct non-empty spellings of a path.
func pathSpellings(primary, alias string) []string {
	if primary == "" {
		return nil
	}
	if alias == "" || alias == primary {
		return []string{primary}
	}
	return []string{primary, alias}
}

// exactExclusionMatch reports whether path matches any configured exclusion
// path or its 8.3-expanded form.
func exactExclusionMatch(path string, excludePaths, excludePathsLong []string) bool {
	for i, prefix := range excludePaths {
		if exactPathMatch(path, prefix) {
			return true
		}
		// An exclusion without a short-name spelling expands to itself; matching
		// the same prefix twice cannot change the outcome.
		if long := excludePathsLong[i]; long != prefix && exactPathMatch(path, long) {
			return true
		}
	}
	return false
}

// walkRel returns path relative to the walk root as a slash path, falling back
// to fallback when the walk root is unusable. Entries at or above the walk root
// yield an empty relative path so no component rule matches them. Both arguments
// are long-form (resolved walk roots and directory entry names), so no 8.3
// alias expansion is needed here.
func (e WorkspaceExcluder) walkRel(walkRoot, path, fallback string) string {
	if walkRoot == "" {
		return fallback
	}
	rel, err := filepath.Rel(normalizeWorkspacePath(walkRoot, e.caseInsensitive), path)
	if err != nil {
		return fallback
	}
	slash, ok := relativeSlash(rel)
	if !ok {
		return ""
	}
	return slash
}

// relativeSlash converts a filepath.Rel result into a slash path and reports
// whether it stays inside the base directory.
func relativeSlash(rel string) (string, bool) {
	switch {
	case rel == ".":
		return "", true
	case filepath.IsAbs(rel), rel == "..", strings.HasPrefix(rel, ".."+string(filepath.Separator)):
		return "", false
	}
	return filepath.ToSlash(rel), true
}

// relComponents splits a slash path into components.
func relComponents(relSlash string) []string {
	if relSlash == "" || relSlash == "." {
		return nil
	}
	return strings.Split(relSlash, "/")
}

// normalizeWorkspacePath cleans an absolute native path and, on Windows,
// normalises separators and case for comparison.
func normalizeWorkspacePath(path string, windows bool) string {
	if windows {
		path = strings.ReplaceAll(path, "\\", "/")
	}
	path = filepath.Clean(path)
	if windows && len(path) == 2 && path[1] == ':' {
		// Keep a drive designator in volume-root form on every host; Windows
		// itself cleans a bare "C:" as "C:." instead.
		path += "/"
	}
	return foldWorkspacePath(path, windows)
}

// foldWorkspacePath lowercases paths on case-insensitive filesystems. It is
// used for whole paths and for single components.
func foldWorkspacePath(path string, windows bool) string {
	if windows {
		return strings.ToLower(path)
	}
	return path
}

// workspaceExcludePaths anchors relative configured paths to the workspace root
// and keeps absolute paths as given. Entries that cannot be anchored are
// dropped.
func workspaceExcludePaths(workspaceRoot string, excludePaths []string, windows bool) []string {
	cleaned := make([]string, 0, len(excludePaths))
	for _, path := range excludePaths {
		if path == "" {
			continue
		}
		path = normalizeWorkspacePath(path, windows)
		if !workspacePathIsAbs(path, windows) {
			if workspaceRoot == "" {
				continue
			}
			path = filepath.Join(workspaceRoot, path)
		}
		cleaned = append(cleaned, path)
	}
	return cleaned
}

// expandWorkspaceExcludePaths returns each normalised exclusion path with 8.3
// short names expanded, in the same order, so matching can try both spellings.
func expandWorkspaceExcludePaths(paths []string, windows bool) []string {
	long := make([]string, len(paths))
	for i, path := range paths {
		long[i] = normalizeWorkspacePath(expandShortNames(path), windows)
	}
	return long
}

// workspacePathIsAbs reports whether path is absolute, including Windows drive
// paths when the windows flag is set. The explicit drive check keeps Windows
// path handling observable on hosts whose filepath.IsAbs does not know drive
// letters.
func workspacePathIsAbs(path string, windows bool) bool {
	if filepath.IsAbs(path) {
		return true
	}
	if !windows || len(path) < 3 || path[1] != ':' {
		return false
	}
	return path[2] == '/' || path[2] == '\\'
}

// exactPathMatch reports whether path equals prefix or sits beneath it. A
// prefix that already ends in a separator (a filesystem or volume root) is used
// as is, so "/" and "C:\" match their descendants instead of forming a doubled
// separator that matches nothing.
func exactPathMatch(path, prefix string) bool {
	if path == prefix {
		return true
	}
	separator := string(filepath.Separator)
	if strings.HasSuffix(prefix, separator) {
		return strings.HasPrefix(path, prefix)
	}
	return strings.HasPrefix(path, prefix+separator)
}
