package tool

import (
	"path/filepath"
	"runtime"

	"github.com/gobwas/glob"
)

// builtinExcludeComponents is the lookup form of builtinExcludeEntries used by
// WorkspaceExcluder. Deriving it keeps the two views in sync.
var builtinExcludeComponents = func() map[string]struct{} {
	set := make(map[string]struct{}, len(builtinExcludeEntries))
	for _, name := range builtinExcludeEntries {
		set[name] = struct{}{}
	}
	return set
}()

// WorkspaceExcluder excludes walk entries using rules anchored to a workspace
// root. It accepts absolute native paths plus the root the walk started from.
// Built-in directory exclusions match only walk-relative components, so a walk
// that explicitly targets a path below an excluded ancestor (for example
// .steiner/worktrees/x) stays searchable. Configured slashless patterns stay
// workspace-relative inside the workspace, so an explicit root below a
// configured component pattern is still excluded.
//
// Paths are compared lexically: symlinks are neither followed nor resolved.
// On Windows, 8.3 short names in the workspace root, configured exclusions and
// walk entries are treated as aliases of their long form, so exclusions cannot
// be bypassed by spelling a path through a short name.
// Callers must pass absPath and walkRoot in the same form (lexically cleaned or
// symlink-resolved) as workspaceRoot and the configured exclude paths.
//
// Rule precedence, highest first:
//
//   - exact configured paths (relative entries are anchored to the workspace
//     root, "." excludes the workspace, a filesystem or volume root excludes
//     everything beneath it, and absolute entries are used as given) always
//     exclude;
//   - force-include components never override exact paths but override every
//     pattern and built-in below;
//   - slash patterns match the workspace-relative slash path and any of its
//     ancestor directory prefixes; they do not apply outside the workspace;
//   - slashless patterns match individual path components (workspace-relative
//     inside the workspace, walk-relative outside);
//   - built-in directory names match walk-relative directory components only.
//
// Patterns may be prefixed with "./" or "/" and may end with separators;
// these forms are normalised, and empty path segments left by a brace
// alternative or a repeated separator are dropped. Brace alternations are
// expanded before matching,
// so "src/{gen,out}" matches "src/gen" and "src/out", and a slash-free
// alternative of a slash pattern keeps the whole entry's workspace anchoring.
// An empty alternative adds no segment, so "a/{b,}/c" matches "a/b/c" and
// "a/c". A path segment that is exactly "**" matches zero or more path
// segments, so "**/fixtures" matches both "fixtures" and "a/fixtures".
// Character classes do not match separators, so "a[!x]b" matches a single path
// segment. Malformed patterns are ignored and reported by
// InvalidExcludePatterns.
//
// The zero value excludes nothing.
type WorkspaceExcluder struct {
	workspaceRoot       string
	workspaceRootLong   string
	excludePaths        []string
	excludePathsLong    []string
	slashPatterns       []workspacePattern
	componentPatterns   []glob.Glob
	forceInclude        map[string]struct{}
	builtins            bool
	caseInsensitive     bool
	invalidPatterns     []InvalidExcludePattern
	invalidPatternCount int
}

// NewWorkspaceExcluder creates a WorkspaceExcluder with always-active built-in
// directory exclusions plus user-configured exclusions anchored to
// workspaceRoot.
func NewWorkspaceExcluder(workspaceRoot string, excludePaths, excludePatterns []string) WorkspaceExcluder {
	return NewWorkspaceExcluderWithIncludes(workspaceRoot, excludePaths, excludePatterns, nil)
}

// NewWorkspaceExcluderWithIncludes creates a WorkspaceExcluder with
// always-active built-in directory exclusions, user-configured exclusions, and
// an optional set of component names that override patterns and built-ins.
// Exact configured paths still win over the force-include set. Pass nil for
// includeComponents to disable the override (equivalent to
// NewWorkspaceExcluder).
func NewWorkspaceExcluderWithIncludes(workspaceRoot string, excludePaths, excludePatterns, includeComponents []string) WorkspaceExcluder {
	return newWorkspaceExcluder(workspaceRoot, excludePaths, excludePatterns, includeComponents, runtime.GOOS == "windows")
}

// newWorkspaceExcluder builds a WorkspaceExcluder. windows selects platform
// path handling: separator normalisation and case-insensitive matching. It is
// separated from the exported constructor so tests can exercise both
// behaviours on any host. A failed 8.3 expansion leaves workspaceRootLong equal
// to the raw root spelling, so only that spelling is matched.
func newWorkspaceExcluder(workspaceRoot string, excludePaths, excludePatterns, includeComponents []string, windows bool) WorkspaceExcluder {
	e := WorkspaceExcluder{
		builtins:        true,
		caseInsensitive: windows,
	}
	if workspaceRoot != "" {
		e.workspaceRoot = normalizeWorkspacePath(workspaceRoot, windows)
		e.workspaceRootLong = normalizeWorkspacePath(expandShortNames(workspaceRoot), windows)
	}
	e.excludePaths = workspaceExcludePaths(e.workspaceRoot, excludePaths, windows)
	e.excludePathsLong = expandWorkspaceExcludePaths(e.excludePaths, windows)
	var invalid invalidExcludeReport
	e.slashPatterns, e.componentPatterns, invalid = compileWorkspaceExcludePatterns(excludePatterns, windows)
	e.invalidPatterns = invalid.entries
	e.invalidPatternCount = invalid.count
	if len(includeComponents) > 0 {
		e.forceInclude = make(map[string]struct{}, len(includeComponents))
		for _, component := range includeComponents {
			if component == "" {
				continue
			}
			e.forceInclude[foldWorkspacePath(component, windows)] = struct{}{}
		}
	}
	return e
}

// ExcludeEntry reports whether the walk entry at absPath should be skipped.
// walkRoot is the absolute directory the walk started from, absPath is the
// entry's absolute native path, and isDir reports whether the entry is a
// directory. Paths are matched lexically with the platform's separator and
// case rules: symlinks are not resolved, so callers must pass both arguments in
// the same form (lexically cleaned or resolved) as the workspace root and
// configured exclusions.
func (e WorkspaceExcluder) ExcludeEntry(walkRoot, absPath string, isDir bool) bool {
	if !e.active() {
		return false
	}
	path := normalizeWorkspacePath(absPath, e.caseInsensitive)
	// The same entry reached through an 8.3 short name is the same exclusion, so
	// match both spellings against both spellings of each rule.
	// expandShortNames skips the lookup for paths without "~", so most entries
	// expand to their own spelling and need no normalisation or second match.
	var alias string
	if e.caseInsensitive {
		if expanded := expandShortNames(absPath); expanded != absPath {
			alias = normalizeWorkspacePath(expanded, e.caseInsensitive)
		}
		if alias == path {
			alias = ""
		}
	}
	if exactExclusionMatch(path, e.excludePaths, e.excludePathsLong) {
		return true
	}
	if alias != "" && exactExclusionMatch(alias, e.excludePaths, e.excludePathsLong) {
		return true
	}

	workspaceRel, inWorkspace := e.workspaceRel(path, alias)
	walkRel := e.walkRel(walkRoot, path, workspaceRel)

	patternRel := walkRel
	if inWorkspace {
		patternRel = workspaceRel
	}
	components := relComponents(patternRel)
	walkComponents := relComponents(walkRel)
	// Force-includes may be expressed against either basis: a name in an
	// ancestor above the walk root still overrides a workspace-relative
	// pattern, while a name inside the walk root overrides built-ins.
	if e.forceIncluded(components) || e.forceIncluded(walkComponents) {
		return false
	}
	if inWorkspace && matchSlashPatterns(e.slashPatterns, patternRel) {
		return true
	}
	if matchComponentPatterns(e.componentPatterns, components) {
		return true
	}
	return e.builtins && matchBuiltinDirectories(walkComponents, isDir)
}

// active reports whether the excluder carries any rule at all. The zero value
// is inactive.
func (e WorkspaceExcluder) active() bool {
	return e.builtins || e.workspaceRoot != "" || len(e.excludePaths) > 0 || len(e.slashPatterns) > 0 || len(e.componentPatterns) > 0
}

// workspaceRel returns path relative to the workspace root as a slash path. It
// tries every spelling of the root against every spelling of the entry, so an
// 8.3 short-name alias cannot hide an entry from the workspace rules. The
// second result is false when path is not inside the workspace.
func (e WorkspaceExcluder) workspaceRel(path, alias string) (string, bool) {
	for _, root := range pathSpellings(e.workspaceRoot, e.workspaceRootLong) {
		for _, candidate := range pathSpellings(path, alias) {
			rel, err := filepath.Rel(root, candidate)
			if err != nil {
				continue
			}
			if slash, ok := relativeSlash(rel); ok {
				return slash, true
			}
		}
	}
	return "", false
}

// forceIncluded reports whether any component is listed in the force-include
// set. Components arrive already normalised for the platform.
func (e WorkspaceExcluder) forceIncluded(components []string) bool {
	if len(e.forceInclude) == 0 {
		return false
	}
	for _, component := range components {
		if _, ok := e.forceInclude[component]; ok {
			return true
		}
	}
	return false
}

// matchSlashPatterns reports whether any pattern matches relSlash or one of its
// ancestor directory prefixes, so a pattern for a directory also excludes the
// entries beneath it.
func matchSlashPatterns(patterns []workspacePattern, relSlash string) bool {
	for _, pattern := range patterns {
		if pattern.matchesPrefix(relSlash) {
			return true
		}
	}
	return false
}

// matchComponentPatterns reports whether any slashless pattern matches any
// component.
func matchComponentPatterns(patterns []glob.Glob, components []string) bool {
	for _, pattern := range patterns {
		for _, component := range components {
			if pattern.Match(component) {
				return true
			}
		}
	}
	return false
}

// matchBuiltinDirectories reports whether any directory component of the
// walk-relative path is a built-in exclusion name. The final component of a
// file entry is not a directory, so a file named after a built-in stays
// visible while entries inside such a directory are excluded.
func matchBuiltinDirectories(components []string, isDir bool) bool {
	if !isDir && len(components) > 0 {
		components = components[:len(components)-1]
	}
	for _, component := range components {
		if _, ok := builtinExcludeComponents[component]; ok {
			return true
		}
	}
	return false
}
