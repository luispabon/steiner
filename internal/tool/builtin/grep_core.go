// This file incorporates work from Dive (https://github.com/deepnoodle-ai/dive)
// which is licensed under Apache 2.0. The original work has been modified.
//
// Copyright 2024 DeepNoodle Inc.
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//	http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing, software
// distributed under the License is distributed on an "AS IS" BASIS,
// WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
// See the License for the specific language governing permissions and
// limitations under the License.

package builtin

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"github.com/gobwas/glob"

	"github.com/luispabon/steiner/internal/tool"
)

// grepFileResult is one file with at least one match. A compacted result
// keeps file and matchCount but drops lines and matches (see keepGrepFile).
// matchCount is len(matches) before compaction.
type grepFileResult struct {
	file       string
	lines      []string
	matches    []grepMatch
	matchCount int
}

type grepContentSelection struct {
	file       string
	lineNumber int
}

func grepSearch(ctx context.Context, p grepSearchParams) ([]grepFileResult, grepSearchStats, error) {
	var stats grepSearchStats

	re, err := compileGrepPattern(p.pattern, p.caseInsens, p.multiline)
	if err != nil {
		return nil, stats, err
	}

	filterGlob, err := compileGrepFileGlob(p.fileGlob)
	if err != nil {
		return nil, stats, err
	}
	exts := grepExtensions(p.fileType)

	rootInfo, err := os.Stat(p.root)
	if err != nil {
		return nil, stats, fmt.Errorf("stat root: %w", err)
	}

	if !rootInfo.IsDir() {
		// The root may be a symlinked file that grep reads through the link:
		// validate exclusions for both the lexical name and, through policy, the
		// resolved target before searching.
		resolvedRoot, err := resolveSearchRoot(p.root, p.policy)
		if err != nil {
			return nil, stats, err
		}
		if grepRootExcluded(p.root, p.root, false, p.excluder, p.policy) {
			return nil, stats, nil
		}
		if resolvedRoot != p.root && grepRootExcluded(resolvedRoot, resolvedRoot, false, p.excluder, p.policy) {
			return nil, stats, nil
		}
		dp := p.displayPath
		if p.policy != nil && p.policy.IsSandboxTmpPath(p.root) {
			dp = p.policy.DisplayPath(p.root)
		}
		// Read the policy-resolved path so a sandbox /tmp rewrite is honoured
		// instead of reading the host target behind the link; the lexical name
		// keeps driving file filters and the displayed path.
		return grepSearchPath(ctx, p.root, resolvedRoot, normalizedDisplayPath(p.root, dp), re, p.multiline, filterGlob, exts, p.excluder, p.policy, p.window)
	}

	walkRoot, err := resolveSearchRoot(p.root, p.policy)
	if err != nil {
		return nil, stats, err
	}

	// The root may be a symlink: validate exclusions against both the path the
	// caller named and the resolved walk root it points at.
	if grepRootExcluded(walkRoot, p.root, true, p.excluder, p.policy) {
		return nil, stats, nil
	}

	return grepWalkDir(ctx, walkRoot, p.root, re, p.multiline, filterGlob, exts, p.excluder, p.policy, p.window)
}

// grepWalkState carries the walk inputs and the results accumulated across
// entries.
type grepWalkState struct {
	root        string
	lexicalRoot string
	re          *regexp.Regexp
	multiline   bool
	filterGlob  glob.Glob
	exts        []string
	excluder    *tool.WorkspaceExcluder
	policy      *tool.PathPolicy
	window      *grepPageWindow
	links       searchSymlinkScope
	results     []grepFileResult
	stats       grepSearchStats
	matchedRows int
}

func grepWalkDir(ctx context.Context, root, lexicalRoot string, re *regexp.Regexp, multiline bool, filterGlob glob.Glob, exts []string, excluder *tool.WorkspaceExcluder, policy *tool.PathPolicy, window *grepPageWindow) ([]grepFileResult, grepSearchStats, error) {
	s := &grepWalkState{
		root:        root,
		lexicalRoot: lexicalRoot,
		re:          re,
		multiline:   multiline,
		filterGlob:  filterGlob,
		exts:        exts,
		excluder:    excluder,
		policy:      policy,
		window:      window,
		links:       newSearchSymlinkScope(policy, excluder, root, lexicalRoot),
	}

	walkErr := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		return grepVisitEntry(ctx, s, path, d, err)
	})

	if walkErr != nil {
		if errors.Is(walkErr, context.Canceled) || errors.Is(walkErr, context.DeadlineExceeded) {
			return nil, s.stats, walkErr
		}
		return nil, s.stats, fmt.Errorf("walk: %w", walkErr)
	}

	return s.results, s.stats, nil
}

// grepVisitEntry handles one walk entry: error accounting, policy and skip
// rules, and the scan and counter updates for searched files.
func grepVisitEntry(ctx context.Context, s *grepWalkState, path string, d fs.DirEntry, walkErr error) error {
	if handled, entryErr := grepWalkEntryError(&s.stats, path, s.root, d, walkErr); handled {
		return entryErr
	}

	if err := ctx.Err(); err != nil {
		return err
	}

	if searchPathDenied(s.policy, path) {
		if d.IsDir() {
			return filepath.SkipDir
		}
		return nil
	}

	relPath, relErr := filepath.Rel(s.root, path)
	if relErr != nil {
		return fmt.Errorf("rel path: %w", relErr)
	}
	relPath = filepath.ToSlash(relPath)

	skipDir, skipFile, readPath := grepShouldSkipEntry(s.root, s.lexicalRoot, path, relPath, d, s.excluder, s.policy, s.filterGlob, s.exts, s.links)
	if skipDir {
		return filepath.SkipDir
	}
	if skipFile {
		return nil
	}

	// A symlink entry is read through its policy-resolved target while the
	// lexical link name stays the displayed path.
	scan, err := grepSearchFile(ctx, readPath, relPath, s.re, s.multiline)
	if err != nil {
		if skippedEntryError(err) {
			s.stats.skippedUnreadable++
			return nil
		}
		return err
	}
	if scan.binary {
		s.stats.skippedBinary++
		return nil
	}
	s.stats.filesSearched++
	if scan.hasMatches {
		s.results = append(s.results, keepGrepFile(scan.file, s.matchedRows, s.window))
		s.matchedRows += scan.file.matchCount
	}
	return nil
}

func walkDirEntryError(path, root string, d fs.DirEntry, err error) (bool, error) {
	if err == nil {
		return false, nil
	}
	if path == root {
		return true, err
	}
	switch {
	case walkEntryError(d, err):
		return true, filepath.SkipDir
	case skippedEntryError(err):
		return true, nil
	default:
		return true, err
	}
}

// grepWalkEntryError counts an unreadable entry before deferring to
// walkDirEntryError for the walk outcome. An unreadable search root stays a
// search error; a descendant is skipped and counted so the partial result is
// not reported as complete.
func grepWalkEntryError(stats *grepSearchStats, path, root string, d fs.DirEntry, err error) (bool, error) {
	if path != root && skippedEntryError(err) {
		if d != nil && d.IsDir() {
			stats.skippedDirectories++
		} else {
			stats.skippedUnreadable++
		}
	}
	return walkDirEntryError(path, root, d, err)
}

func walkEntryError(d fs.DirEntry, err error) bool {
	return d != nil && d.IsDir() && skippedEntryError(err)
}

func skippedEntryError(err error) bool {
	return errors.Is(err, fs.ErrPermission) || errors.Is(err, fs.ErrNotExist)
}

// grepRootExcluded reports whether an explicit search root is hidden by
// configured exclusions. The root is its own walk root, so built-in directory
// names never hide an explicitly targeted directory; only workspace-anchored
// configured paths and patterns apply, checked against both the lexical root
// and the resolved target a symlink root points at.
func grepRootExcluded(walkRoot, lexicalRoot string, isDir bool, excluder *tool.WorkspaceExcluder, policy *tool.PathPolicy) bool {
	return excludeSearchEntry(excluder, policy, walkRoot, lexicalRoot, walkRoot, isDir)
}

// resolveSearchRoot resolves a search root to the path walkers must descend
// into. Every symlink component is resolved, not only the final one, so an
// intermediate alias cannot walk a target the canonical exclusion checks never
// see. Symlinks below the root are still not followed: filepath.WalkDir never
// descends into symlink entries. The resolved target is validated and
// normalized through policy, including the sandbox /tmp rewrite, so a symlink
// cannot redirect a search into a denied location or out of the sandbox. A
// missing root is returned unchanged so the calling tool reports its own
// missing-path error.
func resolveSearchRoot(root string, policy *tool.PathPolicy) (string, error) {
	info, err := os.Lstat(root)
	if err != nil {
		return root, nil
	}
	target, err := filepath.EvalSymlinks(root)
	if err != nil {
		if info.Mode()&fs.ModeSymlink != 0 {
			return "", fmt.Errorf("resolve symlink root: %w", err)
		}
		return root, nil
	}
	if target == root {
		return root, nil
	}
	if policy == nil {
		return target, nil
	}
	resolved, err := policy.ResolveReadPath(target)
	if err != nil {
		return "", err
	}
	return resolved, nil
}

// searchPathDenied reports whether policy denies path. Resolution errors deny
// the path so a search fails closed rather than leaking a denied entry.
func searchPathDenied(policy *tool.PathPolicy, path string) bool {
	if policy == nil {
		return false
	}
	_, err := policy.ResolveReadPath(path)
	return err != nil
}

// searchListingDenied reports whether policy hides a path discovered inside a
// listing walk. Unlike searchPathDenied it accepts special files, so devices,
// pipes, and sockets are listed by name without being opened. Blocked paths,
// including blocked symlink targets, and policy resolution errors still hide the
// entry.
func searchListingDenied(policy *tool.PathPolicy, path string) bool {
	if policy == nil {
		return false
	}
	_, err := policy.ResolveReadEntryPath(path)
	return err != nil
}

// searchListingSymlinkDenied reports whether policy hides the target of the
// symlink at path. A listing never opens or follows the link, so the target is
// resolved only to apply the same sandbox /tmp rewrite a search applies before
// the blocked_paths check; without it a link whose virtual /tmp target is
// blocked would be listed by name. A target that cannot be resolved is hidden,
// so a dangling link stays hidden whenever blocked_paths is set.
func searchListingSymlinkDenied(policy *tool.PathPolicy, path string) bool {
	if policy == nil {
		return false
	}
	_, ok := symlinkDestination(policy, path, true)
	return !ok
}

func compileGrepPattern(pattern string, caseInsens, multiline bool) (*regexp.Regexp, error) {
	p := pattern
	if caseInsens {
		p = "(?i)" + p
	}
	if multiline {
		p = "(?ms)" + p
	}
	re, err := regexp.Compile(p)
	if err != nil {
		return nil, fmt.Errorf("invalid regex: %w", err)
	}
	return re, nil
}

func grepExtensions(fileType string) []string {
	if fileType == "" {
		return nil
	}
	canonical, ok := canonicalGrepType(fileType)
	if !ok {
		return nil
	}
	return grepTypeToExt[canonical]
}

func canonicalGrepType(fileType string) (string, bool) {
	name := strings.ToLower(strings.TrimSpace(fileType))
	if name == "" {
		return "", true
	}
	if canonical, ok := grepTypeAliases[name]; ok {
		name = canonical
	}
	if _, ok := grepTypeToExt[name]; !ok {
		return "", false
	}
	return name, true
}

// grepTypeNames returns every accepted type name in deterministic order.
func grepTypeNames() []string {
	names := make([]string, 0, len(grepTypeToExt)+len(grepTypeAliases))
	for name := range grepTypeToExt {
		names = append(names, name)
	}
	for alias := range grepTypeAliases {
		names = append(names, alias)
	}
	sort.Strings(names)
	return names
}

func normalizedDisplayPath(root, displayPath string) string {
	relPath := filepath.ToSlash(filepath.Clean(displayPath))
	if relPath == "." || relPath == "" {
		return filepath.Base(root)
	}
	return relPath
}

// grepSearchPath searches a single explicit file. path is the path the caller
// named, used for exclusion checks, file filters, and the displayed path;
// readPath is the path opened on disk, which differs when policy rewrites a
// symlink root.
func grepSearchPath(ctx context.Context, path, readPath, relPath string, re *regexp.Regexp, multiline bool, filterGlob glob.Glob, exts []string, excluder *tool.WorkspaceExcluder, policy *tool.PathPolicy, window *grepPageWindow) ([]grepFileResult, grepSearchStats, error) {
	var stats grepSearchStats
	if grepPathExcluded(path, path, path, relPath, filterGlob, exts, excluder, policy) {
		return nil, stats, nil
	}
	scan, err := grepSearchFile(ctx, readPath, relPath, re, multiline)
	if err != nil {
		return nil, stats, err
	}
	if scan.binary {
		stats.skippedBinary = 1
		return nil, stats, nil
	}
	stats.filesSearched = 1
	if !scan.hasMatches {
		return nil, stats, nil
	}
	return []grepFileResult{keepGrepFile(scan.file, 0, window)}, stats, nil
}

// grepShouldSkipEntry decides whether the walk entry at path is searched. The
// returned read path is the file to open: the entry itself for a regular file,
// or the policy-resolved target for an eligible symlink. File filters always
// match the lexical entry path, so a link keeps the name the caller sees.
func grepShouldSkipEntry(walkRoot, lexicalRoot, path, relPath string, d fs.DirEntry, excluder *tool.WorkspaceExcluder, policy *tool.PathPolicy, filterGlob glob.Glob, exts []string, links searchSymlinkScope) (bool, bool, string) {
	if excludeSearchEntry(excluder, policy, walkRoot, lexicalRoot, path, d.IsDir()) {
		return d.IsDir(), true, ""
	}
	if d.IsDir() {
		return false, true, ""
	}
	if searchSymlinkEntry(d) {
		if grepPathExcluded(walkRoot, lexicalRoot, path, relPath, filterGlob, exts, excluder, policy) {
			return false, true, ""
		}
		target, ok := links.target(path)
		if !ok {
			return false, true, ""
		}
		return false, false, target
	}
	if !d.Type().IsRegular() {
		return false, true, ""
	}
	if grepPathExcluded(walkRoot, lexicalRoot, path, relPath, filterGlob, exts, excluder, policy) {
		return false, true, ""
	}
	return false, false, path
}

// grepPathExcluded reports whether an explicit file path is excluded by
// workspace exclusions or the grep file filters. walkRoot is the directory the
// search started from and lexicalRoot the path the caller named.
func grepPathExcluded(walkRoot, lexicalRoot, path, relPath string, filterGlob glob.Glob, exts []string, excluder *tool.WorkspaceExcluder, policy *tool.PathPolicy) bool {
	if excludeSearchEntry(excluder, policy, walkRoot, lexicalRoot, path, false) {
		return true
	}
	if filterGlob != nil && !filterGlob.Match(relPath) {
		return true
	}
	return !grepMatchesExtension(path, exts)
}

func grepMatchesExtension(path string, exts []string) bool {
	if exts == nil {
		return true
	}
	ext := filepath.Ext(path)
	for _, candidate := range exts {
		if strings.EqualFold(ext, candidate) {
			return true
		}
	}
	return false
}
