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

import "github.com/luispabon/steiner/internal/tool"

type grepCountRow struct {
	file  string
	count int
}

type grepWindow struct {
	start int
	end   int
}

// grepTypeAliases maps accepted type names to their canonical grepTypeToExt key.
var grepTypeAliases = map[string]string{
	"golang": "go",
}

var grepTypeToExt = map[string][]string{
	"go":     {".go"},
	"ts":     {".ts", ".tsx"},
	"js":     {".js", ".jsx"},
	"py":     {".py"},
	"rust":   {".rs"},
	"java":   {".java"},
	"c":      {".c", ".h"},
	"cpp":    {".cpp", ".cc", ".cxx", ".hpp", ".hh"},
	"rb":     {".rb"},
	"php":    {".php"},
	"swift":  {".swift"},
	"kotlin": {".kt", ".kts"},
	"scala":  {".scala"},
	"md":     {".md", ".markdown"},
	"json":   {".json"},
	"yaml":   {".yaml", ".yml"},
	"xml":    {".xml"},
	"html":   {".html", ".htm"},
	"css":    {".css", ".scss", ".sass", ".less"},
	"sql":    {".sql"},
	"sh":     {".sh", ".bash"},
}

// grepSearchStats counts what one search traversed, so an empty result can be
// told apart from a search that had no candidate files. A regular file lands
// in exactly one bucket: filesSearched when it was read and was not binary,
// whether or not it matched, skippedBinary when it was read and rejected as
// binary. Excluded, glob or type filtered, and policy-denied entries are
// intentional filters, so they count in neither bucket.
type grepSearchStats struct {
	filesSearched      int
	skippedBinary      int
	skippedUnreadable  int
	skippedDirectories int
}

// grepSearchParams holds the parameters for grepSearch.
type grepSearchParams struct {
	root        string
	displayPath string
	pattern     string
	caseInsens  bool
	multiline   bool
	fileGlob    string
	fileType    string
	excluder    *tool.WorkspaceExcluder
	policy      *tool.PathPolicy
	window      *grepPageWindow // nil keeps every matching file's lines and matches
}
