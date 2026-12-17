package toolpreview

import "strings"

const (
	// KindReadFile is a read-file preview.
	KindReadFile = "read_file"
	// KindGlobList is a glob results preview.
	KindGlobList = "glob_list"
	// KindGrep is a grep results preview.
	KindGrep = "grep"
	// KindBash is a shell command preview.
	KindBash = "bash"
	// KindMutate is a mutate tool result preview.
	KindMutate = "mutate"
	// KindPlain is a fallback preview with no structured rendering.
	KindPlain = "plain"
	// KindFetchURL is a fetch_url tool result preview.
	KindFetchURL = "fetch_url"
	// KindWebSearch is a web_search tool result preview.
	KindWebSearch = "web_search"
)

// ListEntry is one filesystem entry in a list-style preview.
type ListEntry struct {
	Path  string
	IsDir bool
}

// PatchMove describes a renamed file in a patch result.
type PatchMove struct {
	From string
	To   string
}

// MutateOperation carries one operation for mutate rendering.
// StartLine is the 1-based line where a replace's new text begins; zero is
// unknown. MatchCount is the replace_all match total, with zero or one
// meaning a single match.
type MutateOperation struct {
	Type       string
	Path       string
	From       string
	To         string
	Content    string
	OldString  string
	NewString  string
	StartLine  int
	MatchCount int
}

// GrepMatch is one matching line in a grep preview.
type GrepMatch struct {
	LineNumber int
	Text       string
}

// GrepFile groups grep matches by file.
type GrepFile struct {
	Path    string
	Count   int
	Matches []GrepMatch
}

// GrepScan reports what a grep search traversed. FilesSearched
// counts readable files matched against; the skipped counts hold binary,
// unreadable and untraversable entries, so a preview can mark a partial result
// or an empty candidate set. A nil scan on a preview marks a result saved
// before the counters existed.
type GrepScan struct {
	FilesSearched      int
	SkippedBinary      int
	SkippedUnreadable  int
	SkippedDirectories int
}

// Preview is the normalized preview payload for tool results.
type Preview struct {
	Kind      string
	Path      string
	Language  string
	Before    string
	After     string
	Contents  string
	Created   bool
	Command   string
	Output    string
	ExitCode  int
	Truncated bool
	HasMore   bool
	Returned  int
	// Matches counts grep matching lines. Content uses the tool's shown count
	// because context lines are not matches; zero when not reported.
	Matches int
	// TotalMatches is the tool-reported match total for the whole search when
	// the result is a page (grep's matches field); zero when not reported.
	TotalMatches     int
	NextOffset       int
	OutputMode       string
	StartLine        int
	StatusCode       int
	ContentLength    int
	FetchTitle       string
	FetchDescription string
	Entries          []ListEntry
	GrepFiles        []GrepFile
	GrepScan         *GrepScan
	PatchAdded       []string
	PatchModified    []string
	PatchDeleted     []string
	PatchMoved       []PatchMove
	HunksApplied     int
	HunksFailed      int
	MutateOperations []MutateOperation
}

// Build builds a structured preview for a tool result when supported.
// Display strings are sanitized with SanitizeDisplayText; the preview is for
// rendering only and must not replace the model-facing result.
func Build(tool string, arguments map[string]any, result string) Preview {
	return sanitizeToolPreview(buildToolPreview(tool, arguments, result))
}

func buildToolPreview(tool string, arguments map[string]any, result string) Preview {
	switch strings.ToLower(strings.TrimSpace(tool)) {
	case "read", "read_file":
		return buildReadPreview(arguments, result)
	case "glob":
		return buildGlobPreview(arguments, result)
	case "grep":
		return buildGrepPreview(arguments, result)
	case "bash":
		return buildBashPreview(arguments, result)
	case "mutate":
		return buildMutatePreview(arguments, result)
	case "fetch_url":
		return buildFetchURLPreview(result)
	case "web_search":
		return buildWebSearchPreview(result)
	default:
		return plainToolPreview()
	}
}
