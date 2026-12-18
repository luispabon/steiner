package delegation

import (
	"fmt"
	"sort"
	"strings"
)

// specializedToolSet holds the lowercased, trimmed names from
// AllSpecializedDelegateTools. SummarizeToolArgs uses it to render these tools
// through DelegateArgText.
var specializedToolSet = specializedToolNameSet()

func specializedToolNameSet() map[string]bool {
	names := AllSpecializedDelegateTools()
	tools := make(map[string]bool, len(names))
	for _, tool := range names {
		tools[strings.ToLower(strings.TrimSpace(tool))] = true
	}
	return tools
}

// IsSpecializedDelegateTool reports whether tool is a specialized delegate tool.
// Matching ignores case and surrounding whitespace.
func IsSpecializedDelegateTool(tool string) bool {
	return specializedToolSet[strings.ToLower(strings.TrimSpace(tool))]
}

// SummarizeToolArgs returns a human-readable summary of a tool call's
// arguments, as shown in sub-agent boxes and the compacted history archive.
// The summary is not guaranteed to be one line: argument values such as a
// multi-line delegate objective can contain embedded newlines. Callers that
// need a single line normalize it themselves (the history archive does).
// It returns "" when args is empty.
func SummarizeToolArgs(tool string, args map[string]any) string {
	tool = strings.ToLower(strings.TrimSpace(tool))
	if len(args) == 0 {
		return ""
	}
	if tool == "follow_up" {
		return SummarizeFollowUpArgs(args)
	}
	if specializedToolSet[tool] {
		return DelegateArgText(args)
	}
	if tool == "mutate" {
		return summarizeMutateArgs(args)
	}
	if tool == "grep" {
		return summarizeGrepArgs(args)
	}
	if tool == "glob" {
		return summarizeGlobArgs(args)
	}
	if tool == "read" || tool == "read_file" {
		return summarizeReadArgs(args)
	}
	// Try common arg keys in order
	for _, key := range []string{"command", "path", "file_path", "pattern", "query", "description", "url"} {
		if v, ok := args[key]; ok {
			return fmt.Sprintf("%v", v)
		}
	}
	// Fallback: value for the lexicographically first key, for deterministic output.
	keys := sortedKeys(args)
	return fmt.Sprintf("%v", args[keys[0]])
}

// DelegateArgText returns the flat text of a delegate call's arguments: the
// value of the first of objective, task, prompt, description, instructions, or
// goal that is present, otherwise the value of the lexically first key.
func DelegateArgText(args map[string]any) string {
	if len(args) == 0 {
		return ""
	}
	for _, key := range []string{"objective", "task", "prompt", "description", "instructions", "goal"} {
		if v, ok := args[key]; ok {
			return fmt.Sprintf("%v", v)
		}
	}
	keys := sortedKeys(args)
	return fmt.Sprintf("%v", args[keys[0]])
}

// StructuredDelegateBrief holds the fields a specialized delegate tool call
// sends as its structured brief. ContextFrom holds the child IDs named in the
// optional context_from list, in the order the caller sent them with
// surrounding whitespace trimmed. A malformed list leaves it nil, matching the
// backend, which rejects the whole call before dispatch. WorktreeFrom holds the
// trimmed source agent ID from the optional worktree_from value, and stays
// empty when it is absent or malformed.
type StructuredDelegateBrief struct {
	Objective, Context, Deliverable      string
	Constraints, SuccessCriteria, Checks []string
	ContextFrom                          []string
	WorktreeFrom                         string
}

// ParseStructuredDelegateBrief extracts the objective/context/deliverable/
// constraints/success_criteria/checks fields a specialized delegate tool
// call sends (schema: internal/delegation/specialized_tools.go:82-113), plus
// the optional context_from child IDs and worktree_from source ID.
// ok is false when objective is missing/blank, signalling the caller
// should fall back to DelegateArgText's flat-text behavior instead.
func ParseStructuredDelegateBrief(args map[string]any) (StructuredDelegateBrief, bool) {
	objective, _ := args["objective"].(string)
	objective = strings.TrimSpace(objective)
	if objective == "" {
		return StructuredDelegateBrief{}, false
	}
	b := StructuredDelegateBrief{Objective: objective}
	if v, ok := args["context"].(string); ok {
		b.Context = strings.TrimSpace(v)
	}
	if v, ok := args["deliverable"].(string); ok {
		b.Deliverable = strings.TrimSpace(v)
	}
	b.Constraints = stringSliceArg(args["constraints"])
	b.SuccessCriteria = stringSliceArg(args["success_criteria"])
	b.Checks = stringSliceArg(args["checks"])
	// context_from drives the display only; the backend parser decides whether the
	// call is valid, and a malformed list yields no section. The tool name only
	// shapes the rejection text, which this path discards.
	if ids, err := parseContextFrom("", args); err == nil {
		b.ContextFrom = ids
	}
	// worktree_from drives the display only, like context_from; the backend
	// rejects a malformed value before dispatch.
	if sourceID, ok := parseWorktreeFromValue(args["worktree_from"]); ok {
		b.WorktreeFrom = sourceID
	}
	return b, true
}

func stringSliceArg(v any) []string {
	raw, ok := v.([]any)
	if !ok {
		return nil
	}
	out := make([]string, 0, len(raw))
	for _, item := range raw {
		if s, ok := item.(string); ok && strings.TrimSpace(s) != "" {
			out = append(out, s)
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// ExtractFollowUpMessage returns the trimmed message from follow_up tool arguments.
func ExtractFollowUpMessage(args map[string]any) string {
	if args == nil {
		return ""
	}
	msg, ok := args["message"].(string)
	if !ok {
		return ""
	}
	return strings.TrimSpace(msg)
}

// FollowUpDisplay holds the fields a follow_up card displays: the trimmed
// message and the context_from child IDs in the order the caller sent them.
// ContextFrom is nil when the parameter is absent or malformed; the backend
// rejects a malformed list before dispatch, so the card shows the message only.
// The target agent_id and group are deliberately not part of this display.
type FollowUpDisplay struct {
	Message     string
	ContextFrom []string
}

// ParseFollowUpDisplay extracts the display fields of a follow_up call, reusing
// the same context_from parser and trimming rules as the backend.
func ParseFollowUpDisplay(args map[string]any) FollowUpDisplay {
	display := FollowUpDisplay{Message: ExtractFollowUpMessage(args)}
	if ids, err := parseContextFrom("", args); err == nil {
		display.ContextFrom = ids
	}
	return display
}

// SummarizeFollowUpArgs returns a human-readable summary of follow_up arguments.
func SummarizeFollowUpArgs(args map[string]any) string {
	msg := ExtractFollowUpMessage(args)
	if msg != "" {
		return msg
	}
	return "follow up"
}

func summarizeMutateArgs(args map[string]any) string {
	ops, _ := args["operations"].([]any)
	if len(ops) == 0 {
		return "mutate"
	}
	firstOp, _ := ops[0].(map[string]any)
	opType, _ := firstOp["type"].(string)

	var summary string
	if opType == "move" {
		from, _ := firstOp["from"].(string)
		to, _ := firstOp["to"].(string)
		summary = fmt.Sprintf("move %s → %s", from, to)
	} else {
		path, _ := firstOp["path"].(string)
		switch {
		case opType != "" && path != "":
			summary = opType + " " + path
		case path != "":
			summary = path
		case opType != "":
			summary = opType
		default:
			summary = "mutate"
		}
	}

	if len(ops) > 1 {
		return fmt.Sprintf("%s (+%d more)", summary, len(ops)-1)
	}
	return summary
}

func summarizeReadArgs(args map[string]any) string {
	path, _ := args["path"].(string)
	if path == "" {
		path, _ = args["file_path"].(string)
	}
	if path == "" {
		return "read"
	}

	offset := 1
	if v, ok := args["offset"].(float64); ok {
		offset = int(v)
	}

	limit := 200
	if v, ok := args["limit"].(float64); ok {
		limit = int(v)
	}

	end := offset + limit - 1
	return fmt.Sprintf("%s:%d–%d", path, offset, end)
}

func summarizeGrepArgs(args map[string]any) string {
	pattern, _ := args["pattern"].(string)
	if pattern == "" {
		return "grep"
	}

	result := fmt.Sprintf("'%s'", pattern)

	path, pathOk := args["path"].(string)
	glob, globOk := args["glob"].(string)

	if pathOk && path != "" {
		if !strings.HasPrefix(path, "./") && !strings.HasPrefix(path, "/") {
			path = "./" + path
		}

		if globOk && glob != "" {
			if strings.HasSuffix(path, "/") {
				result = fmt.Sprintf("%s in %s%s", result, path, glob)
			} else {
				result = fmt.Sprintf("%s in %s/%s", result, path, glob)
			}
		} else {
			result = fmt.Sprintf("%s in %s", result, path)
		}
	}

	return result
}

func summarizeGlobArgs(args map[string]any) string {
	pattern, _ := args["pattern"].(string)
	path, _ := args["path"].(string)

	display, ok := displayGlobPath(path)
	if !ok {
		if pattern != "" {
			return pattern
		}
		return "glob"
	}

	if pattern != "" {
		return strings.TrimSuffix(display, "/") + "/" + pattern
	}

	return display
}

// displayGlobPath normalizes a glob path argument for display. It trims a
// trailing "/" (keeping "/" itself) and prefixes relative paths with "./" so
// they read as project-relative; absolute, "~" and parent-relative (".."/"../")
// paths stay as given. ok is false when the path refers to the project root
// ("", ".", or "./"), so the caller renders the pattern on its own.
func displayGlobPath(path string) (string, bool) {
	if path != "/" {
		path = strings.TrimRight(path, "/")
	}
	if path == "" || path == "." {
		return "", false
	}
	if strings.HasPrefix(path, "/") || strings.HasPrefix(path, "~") {
		return path, true
	}
	if path == ".." || strings.HasPrefix(path, "./") || strings.HasPrefix(path, "../") {
		return path, true
	}
	return "./" + path, true
}

// sortedKeys returns the keys of m in ascending lexicographic order.
func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}
