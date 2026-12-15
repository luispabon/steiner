package acp

import (
	"encoding/json"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"unicode/utf8"

	sdk "github.com/caelis-labs/acp-go-sdk"

	"github.com/luispabon/steiner/internal/output"
)

const (
	maxToolResultBytes        = 16 * 1024
	maxToolCallTitleBytes     = 256
	maxToolLocations          = 8
	maxToolLocationPathBytes  = 1024
	toolResultTruncationNote  = "\n\n[output truncated: exceeded 16 KiB limit]"
	toolTitleTruncationSuffix = "…"
)

var defaultPrimaryArgumentKeys = []string{
	"command", "path", "file_path", "file", "pattern", "query", "url",
	"objective", "task", "question", "message", "prompt", "description",
	"next", "target",
}

var toolPathArgumentKeys = []string{"path", "file_path", "file"}

// translateToolEvent converts tool-call runtime events into ACP session
// updates. It is pure and stateless: arguments are inspected as data only and
// no client, filesystem or tool code runs here.
func translateToolEvent(ev output.Event) (sdk.SessionUpdate, bool) {
	switch ev.Type {
	case output.EventTypeToolCallStarted:
		payload, ok := ev.Payload.(output.ToolCallStartedEvent)
		if !ok {
			return sdk.SessionUpdate{}, false
		}
		return translateToolCallStarted(payload)
	case output.EventTypeToolCallFinished:
		payload, ok := ev.Payload.(output.ToolCallFinishedEvent)
		if !ok {
			return sdk.SessionUpdate{}, false
		}
		return translateToolCallFinished(payload)
	default:
		return sdk.SessionUpdate{}, false
	}
}

func translateToolCallStarted(payload output.ToolCallStartedEvent) (sdk.SessionUpdate, bool) {
	if strings.TrimSpace(payload.CallID) == "" {
		return sdk.SessionUpdate{}, false
	}
	tool := strings.TrimSpace(payload.Tool)
	update := &sdk.SessionUpdateToolCall{
		SessionUpdate: "tool_call",
		ToolCallId:    sdk.ToolCallId(payload.CallID),
		Title:         toolCallTitle(tool, payload.Arguments),
		Kind:          toolKind(tool, payload.Arguments),
		Status:        sdk.ToolCallStatusInProgress,
		Locations:     toolLocations(tool, payload.Arguments),
	}
	if tool != "" {
		update.Name = &tool
	}
	if payload.Arguments != nil {
		update.RawInput = boundRawInput(payload.Arguments)
	}
	return sdk.SessionUpdate{ToolCall: update}, true
}

func translateToolCallFinished(payload output.ToolCallFinishedEvent) (sdk.SessionUpdate, bool) {
	if strings.TrimSpace(payload.CallID) == "" {
		return sdk.SessionUpdate{}, false
	}
	status := sdk.ToolCallStatusCompleted
	text := payload.Result
	if payload.Error != "" {
		status = sdk.ToolCallStatusFailed
		text = payload.Error
	}
	update := &sdk.SessionToolCallUpdate{
		SessionUpdate: "tool_call_update",
		ToolCallId:    sdk.ToolCallId(payload.CallID),
		Status:        &status,
	}
	if bounded := boundToolResultText(text); bounded != "" {
		update.Content = []sdk.ToolCallContent{sdk.ToolContent(sdk.TextBlock(bounded))}
	}
	return sdk.SessionUpdate{ToolCallUpdate: update}, true
}

func boundToolResultText(text string) string {
	if text == "" {
		return ""
	}
	text = strings.ToValidUTF8(text, "\uFFFD")
	if len(text) <= maxToolResultBytes {
		return text
	}
	budget := maxToolResultBytes - len(toolResultTruncationNote)
	if budget < 0 {
		budget = 0
	}
	cut := budget
	for cut > 0 && !utf8.RuneStart(text[cut]) {
		cut--
	}
	return text[:cut] + toolResultTruncationNote
}

// boundRawInput sends arguments unchanged while their JSON form fits
// maxToolResultBytes. Larger arguments are sent as the truncated JSON text, a
// string, so the payload stays bounded and valid JSON.
func boundRawInput(args map[string]any) any {
	data, err := json.Marshal(args)
	if err != nil {
		// Decoded tool arguments always re-encode; omit rather than send unbounded data.
		return nil
	}
	if len(data) <= maxToolResultBytes {
		return args
	}

	text := string(data)
	runes := []rune(text)
	// One byte per rune is the minimum, so the bounded search preserves its result.
	low, high := 0, min(len(runes), maxToolResultBytes)
	for low < high {
		middle := low + (high-low+1)/2
		candidate, err := json.Marshal(string(runes[:middle]) + toolResultTruncationNote)
		if err == nil && len(candidate) <= maxToolResultBytes {
			low = middle
		} else {
			high = middle - 1
		}
	}
	return string(runes[:low]) + toolResultTruncationNote
}

func toolKind(tool string, args map[string]any) sdk.ToolKind {
	name := normalizeToolName(tool)
	switch {
	case name == "read":
		return sdk.ToolKindRead
	case name == "glob" || name == "grep" || strings.HasPrefix(name, "lsp_"):
		return sdk.ToolKindSearch
	case name == "mutate":
		return mutateToolKind(args)
	case name == "bash":
		return sdk.ToolKindExecute
	case name == "fetch_url" || name == "web_search":
		return sdk.ToolKindFetch
	case name == "advisor":
		return sdk.ToolKindThink
	case name == "workflow_handoff":
		return sdk.ToolKindSwitchMode
	case name == "sub_agent" || name == "follow_up":
		return sdk.ToolKindOther
	default:
		return sdk.ToolKindOther
	}
}

func mutateToolKind(args map[string]any) sdk.ToolKind {
	ops, ok := mutationOperations(args)
	if !ok || len(ops) == 0 {
		return sdk.ToolKindEdit
	}
	allDelete, allMove := true, true
	for _, op := range ops {
		opType := strings.ToLower(strings.TrimSpace(stringValue(op, "type")))
		if opType != "delete_file" {
			allDelete = false
		}
		if opType != "move" {
			allMove = false
		}
	}
	switch {
	case allDelete:
		return sdk.ToolKindDelete
	case allMove:
		return sdk.ToolKindMove
	default:
		return sdk.ToolKindEdit
	}
}

func toolCallTitle(tool string, args map[string]any) string {
	name := strings.TrimSpace(tool)
	if name == "" {
		name = "tool call"
	}
	primary := primaryToolArgument(tool, args)
	if primary == "" {
		return boundToolCallTitle(name, 0)
	}
	return boundToolCallTitle(name+" "+primary, len(name)+1)
}

func boundToolCallTitle(title string, requiredPrefixBytes int) string {
	if len(title) <= maxToolCallTitleBytes {
		return title
	}
	budget := maxToolCallTitleBytes - len(toolTitleTruncationSuffix)
	if requiredPrefixBytes > budget {
		requiredPrefixBytes = budget
	}
	cut := budget
	for cut > requiredPrefixBytes && !utf8.RuneStart(title[cut]) {
		cut--
	}
	return title[:cut] + toolTitleTruncationSuffix
}

func primaryToolArgument(tool string, args map[string]any) string {
	if len(args) == 0 {
		return ""
	}
	name := normalizeToolName(tool)
	if name == "mutate" {
		if summary := mutatePrimaryArgument(args); summary != "" {
			return summary
		}
	}
	for _, key := range primaryArgumentKeys(name) {
		if text := titleArgument(args, key); text != "" {
			return text
		}
	}
	for _, key := range sortedKeys(args) {
		if text := titleArgument(args, key); text != "" {
			return text
		}
	}
	return ""
}

func primaryArgumentKeys(tool string) []string {
	switch tool {
	case "read":
		return []string{"path", "file_path", "file"}
	case "glob", "grep":
		return []string{"pattern", "path"}
	case "mutate":
		return []string{"path", "file_path", "file"}
	case "bash":
		return []string{"command"}
	case "fetch_url":
		return []string{"url"}
	case "web_search":
		return []string{"query"}
	case "advisor":
		return []string{"question"}
	case "workflow_handoff":
		return []string{"next", "target"}
	case "follow_up":
		return []string{"message"}
	case "sub_agent":
		return []string{"objective", "task", "prompt", "description", "goal"}
	default:
		if strings.HasPrefix(tool, "lsp_") {
			return []string{"file", "path", "symbol", "query"}
		}
		return defaultPrimaryArgumentKeys
	}
}

func mutatePrimaryArgument(args map[string]any) string {
	ops, ok := mutationOperations(args)
	if !ok || len(ops) == 0 {
		return ""
	}
	first := ops[0]
	opType := strings.ToLower(strings.TrimSpace(stringValue(first, "type")))
	var summary string
	if opType == "move" {
		from := titleArgument(first, "from")
		to := titleArgument(first, "to")
		switch {
		case from != "" && to != "":
			summary = from + " -> " + to
		case from != "":
			summary = from
		case to != "":
			summary = to
		}
	} else {
		path := titleArgument(first, "path")
		switch {
		case opType != "" && path != "":
			summary = opType + " " + path
		case path != "":
			summary = path
		case opType != "":
			summary = opType
		}
	}
	if summary == "" {
		return ""
	}
	if len(ops) > 1 {
		return summary + " (+" + strconv.Itoa(len(ops)-1) + " more)"
	}
	return summary
}

func toolLocations(tool string, args map[string]any) []sdk.ToolCallLocation {
	if len(args) == 0 {
		return nil
	}
	var paths toolPathSet
	for _, key := range toolPathArgumentKeys {
		paths.add(stringValue(args, key))
	}
	for _, key := range []string{"paths", "files"} {
		for _, path := range stringListValue(args, key) {
			paths.add(path)
		}
	}
	if normalizeToolName(tool) == "mutate" {
		if ops, ok := mutationOperations(args); ok {
			for _, op := range ops {
				for _, key := range []string{"path", "from", "to"} {
					paths.add(stringValue(op, key))
				}
			}
		}
	}
	if len(paths.values) == 0 {
		return nil
	}
	locations := make([]sdk.ToolCallLocation, 0, min(len(paths.values), maxToolLocations))
	for _, path := range paths.values {
		if len(path) > maxToolLocationPathBytes {
			continue
		}
		locations = append(locations, sdk.ToolCallLocation{Path: path})
		if len(locations) == maxToolLocations {
			break
		}
	}
	return locations
}

type toolPathSet struct {
	seen   map[string]struct{}
	values []string
}

func (p *toolPathSet) add(raw string) {
	path := normalizeToolPath(raw)
	if path == "" {
		return
	}
	if p.seen == nil {
		p.seen = make(map[string]struct{})
	}
	if _, ok := p.seen[path]; ok {
		return
	}
	p.seen[path] = struct{}{}
	p.values = append(p.values, path)
}

func normalizeToolPath(raw string) string {
	path := strings.TrimSpace(raw)
	if path == "" {
		return ""
	}
	if strings.Contains(path, "://") {
		return path
	}
	return filepath.Clean(path)
}

func normalizeToolName(tool string) string {
	return strings.ToLower(strings.TrimSpace(tool))
}

func titleArgument(args map[string]any, key string) string {
	text := stringValue(args, key)
	if text == "" {
		return ""
	}
	if isPathArgumentKey(key) {
		text = normalizeToolPath(text)
	}
	return strings.Join(strings.Fields(text), " ")
}

func isPathArgumentKey(key string) bool {
	switch key {
	case "path", "file_path", "file", "from", "to":
		return true
	default:
		return false
	}
}

func stringValue(args map[string]any, key string) string {
	if args == nil {
		return ""
	}
	value, ok := args[key].(string)
	if !ok {
		return ""
	}
	return value
}

func stringListValue(args map[string]any, key string) []string {
	if args == nil {
		return nil
	}
	switch values := args[key].(type) {
	case []string:
		return values
	case []any:
		out := make([]string, 0, len(values))
		for _, item := range values {
			if text, ok := item.(string); ok {
				out = append(out, text)
			}
		}
		return out
	default:
		return nil
	}
}

func mutationOperations(args map[string]any) ([]map[string]any, bool) {
	if args == nil {
		return nil, false
	}
	switch ops := args["operations"].(type) {
	case []map[string]any:
		return ops, true
	case []any:
		out := make([]map[string]any, 0, len(ops))
		for _, item := range ops {
			op, ok := item.(map[string]any)
			if !ok {
				return nil, false
			}
			out = append(out, op)
		}
		return out, true
	default:
		return nil, false
	}
}

func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for key := range m {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return keys
}
