package acp

import (
	"encoding/json"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"unicode/utf8"

	sdk "github.com/caelis-labs/acp-go-sdk"

	"github.com/luispabon/steiner/internal/output"
)

func TestToolKindTable(t *testing.T) {
	tests := []struct {
		name string
		tool string
		args map[string]any
		want sdk.ToolKind
	}{
		{name: "read", tool: "read", want: sdk.ToolKindRead},
		{name: "read normalized", tool: "  Read  ", want: sdk.ToolKindRead},
		{name: "glob", tool: "glob", want: sdk.ToolKindSearch},
		{name: "grep", tool: "grep", want: sdk.ToolKindSearch},
		{name: "lsp prefix", tool: "lsp_definition", want: sdk.ToolKindSearch},
		{name: "lsp normalized", tool: " LSP_Symbols ", want: sdk.ToolKindSearch},
		{name: "mutate replace", tool: "mutate", args: map[string]any{"operations": []any{map[string]any{"type": "replace", "path": "a.go"}}}, want: sdk.ToolKindEdit},
		{name: "mutate create", tool: "mutate", args: map[string]any{"operations": []any{map[string]any{"type": "create", "path": "a.go"}}}, want: sdk.ToolKindEdit},
		{name: "mutate delete only", tool: "mutate", args: map[string]any{"operations": []any{map[string]any{"type": "delete_file", "path": "a.go"}}}, want: sdk.ToolKindDelete},
		{name: "mutate move only", tool: "mutate", args: map[string]any{"operations": []any{map[string]any{"type": "move", "from": "a.go", "to": "b.go"}}}, want: sdk.ToolKindMove},
		{name: "mutate delete batch", tool: "mutate", args: map[string]any{"operations": []any{
			map[string]any{"type": "delete_file", "path": "a.go"},
			map[string]any{"type": "delete_file", "path": "b.go"},
		}}, want: sdk.ToolKindDelete},
		{name: "mutate move batch", tool: "mutate", args: map[string]any{"operations": []any{
			map[string]any{"type": "move", "from": "a.go", "to": "b.go"},
			map[string]any{"type": "move", "from": "b.go", "to": "c.go"},
		}}, want: sdk.ToolKindMove},
		{name: "mutate mixed delete and move", tool: "mutate", args: map[string]any{"operations": []any{
			map[string]any{"type": "delete_file", "path": "a.go"},
			map[string]any{"type": "move", "from": "b.go", "to": "c.go"},
		}}, want: sdk.ToolKindEdit},
		{name: "mutate typed operation slice", tool: "mutate", args: map[string]any{"operations": []map[string]any{{"type": "delete_file", "path": "a.go"}}}, want: sdk.ToolKindDelete},
		{name: "mutate malformed operations", tool: "mutate", args: map[string]any{"operations": "delete_file"}, want: sdk.ToolKindEdit},
		{name: "mutate malformed operation item", tool: "mutate", args: map[string]any{"operations": []any{"delete_file"}}, want: sdk.ToolKindEdit},
		{name: "mutate empty operations", tool: "mutate", args: map[string]any{"operations": []any{}}, want: sdk.ToolKindEdit},
		{name: "mutate no args", tool: "mutate", want: sdk.ToolKindEdit},
		{name: "bash", tool: "bash", want: sdk.ToolKindExecute},
		{name: "fetch_url", tool: "fetch_url", want: sdk.ToolKindFetch},
		{name: "web_search", tool: "web_search", want: sdk.ToolKindFetch},
		{name: "advisor", tool: "advisor", want: sdk.ToolKindThink},
		{name: "workflow_handoff", tool: "workflow_handoff", want: sdk.ToolKindSwitchMode},
		{name: "sub_agent", tool: "sub_agent", want: sdk.ToolKindOther},
		{name: "follow_up", tool: "follow_up", want: sdk.ToolKindOther},
		{name: "unknown", tool: "mcp__server__tool", want: sdk.ToolKindOther},
		{name: "empty", tool: "", want: sdk.ToolKindOther},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := toolKind(tt.tool, tt.args); got != tt.want {
				t.Errorf("toolKind(%q, %v) = %q, want %q", tt.tool, tt.args, got, tt.want)
			}
		})
	}
}

func TestTranslateToolEventRejectsMalformedInput(t *testing.T) {
	tests := []struct {
		name  string
		event output.Event
	}{
		{name: "unrelated type", event: output.Event{Type: output.EventTypeAssistantChunk, Payload: output.AssistantChunkEvent{Content: "hi"}}},
		{name: "nil payload", event: output.Event{Type: output.EventTypeToolCallStarted}},
		{name: "wrong started payload", event: output.Event{
			Type:    output.EventTypeToolCallStarted,
			Payload: output.NewToolCallFinishedEvent(1, "read", "call-1", "ok", nil).Payload,
		}},
		{name: "wrong finished payload", event: output.Event{
			Type:    output.EventTypeToolCallFinished,
			Payload: output.NewToolCallStartedEvent(1, "read", "call-1", nil).Payload,
		}},
		{name: "started missing call id", event: output.NewToolCallStartedEvent(1, "read", "", map[string]any{"path": "a.go"})},
		{name: "started whitespace call id", event: output.NewToolCallStartedEvent(1, "read", "   ", nil)},
		{name: "finished missing call id", event: output.NewToolCallFinishedEvent(1, "read", "", "ok", nil)},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, ok := translateToolEvent(tt.event)
			if ok {
				t.Fatalf("translateToolEvent() = (%+v, true), want false", got)
			}
			if !reflect.DeepEqual(got, sdk.SessionUpdate{}) {
				t.Errorf("translateToolEvent() update = %+v, want zero", got)
			}
		})
	}
}

func TestTranslateToolCallStarted(t *testing.T) {
	lspPath := filepath.FromSlash("internal/acp/sdk.go")
	tests := []struct {
		name          string
		tool          string
		callID        string
		args          map[string]any
		wantTitle     string
		wantName      string
		wantKind      sdk.ToolKind
		wantLocations []string
	}{
		{
			name:          "read single file normalized",
			tool:          "read",
			callID:        "call-1",
			args:          map[string]any{"path": "  ./internal/../foo.go  "},
			wantTitle:     "read foo.go",
			wantName:      "read",
			wantKind:      sdk.ToolKindRead,
			wantLocations: []string{"foo.go"},
		},
		{
			name:          "read single file deduplicated",
			tool:          "read",
			callID:        "call-2",
			args:          map[string]any{"path": "foo.go", "file_path": "./foo.go", "file": "foo.go"},
			wantTitle:     "read foo.go",
			wantName:      "read",
			wantKind:      sdk.ToolKindRead,
			wantLocations: []string{"foo.go"},
		},
		{
			name:          "lsp uses file location",
			tool:          "lsp_definition",
			callID:        "call-3",
			args:          map[string]any{"file": " internal/acp/sdk.go ", "line": 10},
			wantTitle:     "lsp_definition " + lspPath,
			wantName:      "lsp_definition",
			wantKind:      sdk.ToolKindSearch,
			wantLocations: []string{lspPath},
		},
		{
			name:      "bash uses command in title",
			tool:      "bash",
			callID:    "call-4",
			args:      map[string]any{"command": "go test ./internal/acp/..."},
			wantTitle: "bash go test ./internal/acp/...",
			wantName:  "bash",
			wantKind:  sdk.ToolKindExecute,
		},
		{
			name:          "grep pattern and path",
			tool:          "grep",
			callID:        "call-5",
			args:          map[string]any{"pattern": "  func main  ", "path": "internal/"},
			wantTitle:     "grep func main",
			wantName:      "grep",
			wantKind:      sdk.ToolKindSearch,
			wantLocations: []string{"internal"},
		},
		{
			name:   "mutate replace",
			tool:   "mutate",
			callID: "call-6",
			args: map[string]any{"operations": []any{
				map[string]any{"type": "replace", "path": "./a.go", "old_string": "x", "new_string": "y"},
			}},
			wantTitle:     "mutate replace a.go",
			wantName:      "mutate",
			wantKind:      sdk.ToolKindEdit,
			wantLocations: []string{"a.go"},
		},
		{
			name:   "mutate move",
			tool:   "mutate",
			callID: "call-7",
			args: map[string]any{"operations": []any{
				map[string]any{"type": "move", "from": "a.go", "to": "sub/../b.go"},
			}},
			wantTitle:     "mutate a.go -> b.go",
			wantName:      "mutate",
			wantKind:      sdk.ToolKindMove,
			wantLocations: []string{"a.go", "b.go"},
		},
		{
			name:   "mutate batch deduplicates locations",
			tool:   "mutate",
			callID: "call-8",
			args: map[string]any{"operations": []any{
				map[string]any{"type": "replace", "path": "a.go"},
				map[string]any{"type": "create", "path": "b.go"},
				map[string]any{"type": "delete_file", "path": "./a.go"},
			}},
			wantTitle:     "mutate replace a.go (+2 more)",
			wantName:      "mutate",
			wantKind:      sdk.ToolKindEdit,
			wantLocations: []string{"a.go", "b.go"},
		},
		{
			name:          "advisor files array locations",
			tool:          "advisor",
			callID:        "call-9",
			args:          map[string]any{"question": "  which option?  ", "files": []any{"a.go", "./a.go", "b.go", 42}},
			wantTitle:     "advisor which option?",
			wantName:      "advisor",
			wantKind:      sdk.ToolKindThink,
			wantLocations: []string{"a.go", "b.go"},
		},
		{
			name:      "unknown tool deterministic fallback",
			tool:      "mystery",
			callID:    "call-10",
			args:      map[string]any{"z": "last", "a": "first"},
			wantTitle: "mystery first",
			wantName:  "mystery",
			wantKind:  sdk.ToolKindOther,
		},
		{
			name:      "empty tool and nil args",
			tool:      "",
			callID:    "call-11",
			wantTitle: "tool call",
			wantKind:  sdk.ToolKindOther,
		},
		{
			name:      "malformed path value ignored",
			tool:      "read",
			callID:    "call-12",
			args:      map[string]any{"path": 42, "file_path": []any{"nested.go"}},
			wantTitle: "read",
			wantName:  "read",
			wantKind:  sdk.ToolKindRead,
		},
		{
			name:          "workflow handoff",
			tool:          "workflow_handoff",
			callID:        "call-13",
			args:          map[string]any{"next": "implement", "target": ".steiner/plans/x"},
			wantTitle:     "workflow_handoff implement",
			wantName:      "workflow_handoff",
			wantKind:      sdk.ToolKindSwitchMode,
			wantLocations: nil,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			original := cloneAnyMap(tt.args)
			ev := output.NewToolCallStartedEvent(1, tt.tool, tt.callID, tt.args)
			update, ok := translateToolEvent(ev)
			if !ok {
				t.Fatal("translateToolEvent() ok = false, want true")
			}
			if update.ToolCall == nil {
				t.Fatalf("update.ToolCall = nil, want tool_call update: %+v", update)
			}
			got := update.ToolCall
			if got.SessionUpdate != "tool_call" {
				t.Errorf("SessionUpdate = %q, want %q", got.SessionUpdate, "tool_call")
			}
			if string(got.ToolCallId) != tt.callID {
				t.Errorf("ToolCallId = %q, want %q", got.ToolCallId, tt.callID)
			}
			if got.Title != tt.wantTitle {
				t.Errorf("Title = %q, want %q", got.Title, tt.wantTitle)
			}
			if tt.wantName == "" {
				if got.Name != nil {
					t.Errorf("Name = %q, want nil", *got.Name)
				}
			} else if got.Name == nil || *got.Name != tt.wantName {
				t.Errorf("Name = %v, want %q", got.Name, tt.wantName)
			}
			if got.Kind != tt.wantKind {
				t.Errorf("Kind = %q, want %q", got.Kind, tt.wantKind)
			}
			if got.Status != sdk.ToolCallStatusInProgress {
				t.Errorf("Status = %q, want %q", got.Status, sdk.ToolCallStatusInProgress)
			}
			gotLocations := locationPaths(got.Locations)
			if !reflect.DeepEqual(gotLocations, tt.wantLocations) {
				t.Errorf("Locations = %v, want %v", gotLocations, tt.wantLocations)
			}
			if tt.args == nil {
				if got.RawInput != nil {
					t.Errorf("RawInput = %#v, want nil", got.RawInput)
				}
			} else if !reflect.DeepEqual(got.RawInput, tt.args) {
				t.Errorf("RawInput = %#v, want %#v", got.RawInput, tt.args)
			}
			if !reflect.DeepEqual(tt.args, original) {
				t.Errorf("arguments mutated: got %#v, want %#v", tt.args, original)
			}
		})
	}
}

func TestTranslateToolCallFinishedStatusAndContent(t *testing.T) {
	tests := []struct {
		name        string
		payload     output.ToolCallFinishedEvent
		wantStatus  sdk.ToolCallStatus
		wantContent string
	}{
		{
			name:        "completed",
			payload:     output.ToolCallFinishedEvent{Turn: 1, Tool: "read", CallID: "call-1", Result: "file contents"},
			wantStatus:  sdk.ToolCallStatusCompleted,
			wantContent: "file contents",
		},
		{
			name:        "failed error wins over result",
			payload:     output.ToolCallFinishedEvent{Turn: 1, Tool: "bash", CallID: "call-2", Result: "partial", Error: "command failed"},
			wantStatus:  sdk.ToolCallStatusFailed,
			wantContent: "command failed",
		},
		{
			name:       "empty result has no content",
			payload:    output.ToolCallFinishedEvent{Turn: 1, Tool: "read", CallID: "call-3"},
			wantStatus: sdk.ToolCallStatusCompleted,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ev := output.Event{Type: output.EventTypeToolCallFinished, Payload: tt.payload}
			update, ok := translateToolEvent(ev)
			if !ok {
				t.Fatal("translateToolEvent() ok = false, want true")
			}
			if update.ToolCallUpdate == nil {
				t.Fatalf("update.ToolCallUpdate = nil, want tool_call_update: %+v", update)
			}
			got := update.ToolCallUpdate
			if got.SessionUpdate != "tool_call_update" {
				t.Errorf("SessionUpdate = %q, want %q", got.SessionUpdate, "tool_call_update")
			}
			if string(got.ToolCallId) != tt.payload.CallID {
				t.Errorf("ToolCallId = %q, want %q", got.ToolCallId, tt.payload.CallID)
			}
			if got.Status == nil || *got.Status != tt.wantStatus {
				t.Errorf("Status = %v, want %q", got.Status, tt.wantStatus)
			}
			if tt.wantContent == "" {
				if len(got.Content) != 0 {
					t.Errorf("Content = %+v, want none", got.Content)
				}
				return
			}
			if text := toolContentText(t, got.Content); text != tt.wantContent {
				t.Errorf("content text = %q, want %q", text, tt.wantContent)
			}
		})
	}
}

func TestTranslateToolCallFinishedBoundsPayload(t *testing.T) {
	longASCII := strings.Repeat("a", maxToolResultBytes+500)
	longMultibyte := strings.Repeat("é", maxToolResultBytes)
	longInvalid := strings.Repeat("\xffa", maxToolResultBytes/2)
	tests := []struct {
		name       string
		text       string
		wantNote   bool
		wantPrefix string
	}{
		{name: "under bound", text: "short result"},
		{name: "exact bound", text: strings.Repeat("b", maxToolResultBytes)},
		{name: "over bound ascii", text: longASCII, wantNote: true, wantPrefix: "aaa"},
		{name: "over bound multibyte", text: longMultibyte, wantNote: true, wantPrefix: "é"},
		{name: "invalid utf8 normalized", text: string([]byte{0xff, 'a'})},
		{name: "over bound invalid utf8 normalized", text: longInvalid, wantNote: true, wantPrefix: "\uFFFD"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ev := output.Event{
				Type: output.EventTypeToolCallFinished,
				Payload: output.ToolCallFinishedEvent{
					Turn: 1, Tool: "bash", CallID: "call-1", Result: tt.text,
				},
			}
			update, ok := translateToolEvent(ev)
			if !ok {
				t.Fatal("translateToolEvent() ok = false, want true")
			}
			text := toolContentText(t, update.ToolCallUpdate.Content)
			if len(text) > maxToolResultBytes {
				t.Errorf("content length = %d, want <= %d", len(text), maxToolResultBytes)
			}
			if !utf8.ValidString(text) {
				t.Errorf("content is not valid UTF-8: %q", text)
			}
			gotNote := strings.Contains(text, "truncated")
			if gotNote != tt.wantNote {
				t.Errorf("truncated note present = %v, want %v (tail %q)", gotNote, tt.wantNote, tail(text, 80))
			}
			if tt.wantNote && !strings.Contains(text, toolResultTruncationNote) {
				t.Errorf("content missing exact truncation note: tail %q", tail(text, 100))
			}
			if tt.wantPrefix != "" && !strings.HasPrefix(text, tt.wantPrefix) {
				t.Errorf("content prefix = %q, want %q", text[:min(len(text), 10)], tt.wantPrefix)
			}
			if tt.name == "under bound" && text != tt.text {
				t.Errorf("content = %q, want unchanged %q", text, tt.text)
			}
			if tt.name == "exact bound" && text != tt.text {
				t.Errorf("exact-bound content changed (len %d)", len(text))
			}
		})
	}
}

func TestTranslateToolCallErrorUsesSameBound(t *testing.T) {
	longErr := strings.Repeat("e", maxToolResultBytes+100)
	ev := output.NewToolCallFinishedEvent(1, "bash", "call-err", "ignored", errFromString(longErr))
	update, ok := translateToolEvent(ev)
	if !ok {
		t.Fatal("translateToolEvent() ok = false, want true")
	}
	got := update.ToolCallUpdate
	if got.Status == nil || *got.Status != sdk.ToolCallStatusFailed {
		t.Fatalf("Status = %v, want failed", got.Status)
	}
	text := toolContentText(t, got.Content)
	if len(text) > maxToolResultBytes {
		t.Errorf("error content length = %d, want <= %d", len(text), maxToolResultBytes)
	}
	if !strings.Contains(text, toolResultTruncationNote) {
		t.Errorf("error content missing truncation note: tail %q", tail(text, 100))
	}
}

func TestTranslateToolCallStartedBoundsRawInput(t *testing.T) {
	overhead := len(`{"s":""}`)
	tests := []struct {
		name        string
		value       string
		wantBounded bool
	}{
		{name: "under bound", value: "ls -la"},
		{name: "exact bound", value: strings.Repeat("b", maxToolResultBytes-overhead)},
		{name: "over bound ascii", value: strings.Repeat("a", maxToolResultBytes), wantBounded: true},
		{name: "over bound escaped quotes", value: strings.Repeat(`"`, maxToolResultBytes/2), wantBounded: true},
		{name: "over bound control characters", value: strings.Repeat("\x01", maxToolResultBytes/2), wantBounded: true},
		// The truncation budget is odd, so the cut lands inside a 2-byte rune.
		{name: "over bound multibyte", value: strings.Repeat("é", maxToolResultBytes), wantBounded: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			args := map[string]any{"s": tt.value}
			data, err := json.Marshal(args)
			if err != nil {
				t.Fatalf("json.Marshal() error = %v", err)
			}
			if (len(data) > maxToolResultBytes) != tt.wantBounded {
				t.Fatalf("encoded length = %d, wantBounded = %v: fixture out of step with maxToolResultBytes", len(data), tt.wantBounded)
			}
			update, ok := translateToolEvent(output.NewToolCallStartedEvent(1, "bash", "call-1", args))
			if !ok {
				t.Fatal("translateToolEvent() ok = false, want true")
			}
			raw := update.ToolCall.RawInput
			encoded, err := json.Marshal(raw)
			if err != nil {
				t.Fatalf("json.Marshal(RawInput) error = %v", err)
			}
			if len(encoded) > maxToolResultBytes {
				t.Errorf("marshaled RawInput length = %d, want <= %d", len(encoded), maxToolResultBytes)
			}
			if !json.Valid(encoded) {
				t.Errorf("RawInput marshals to invalid JSON %q", encoded)
			}
			if !tt.wantBounded {
				if !reflect.DeepEqual(raw, args) {
					t.Errorf("RawInput = %#v, want the arguments unchanged", raw)
				}
				return
			}
			text, ok := raw.(string)
			if !ok {
				t.Fatalf("RawInput type = %T, want the truncated JSON string", raw)
			}
			if len(text) > maxToolResultBytes {
				t.Errorf("RawInput length = %d, want <= %d", len(text), maxToolResultBytes)
			}
			if !utf8.ValidString(text) {
				t.Errorf("RawInput is not valid UTF-8: tail %q", tail(text, 20))
			}
			if !strings.HasSuffix(text, toolResultTruncationNote) {
				t.Errorf("RawInput missing truncation note: tail %q", tail(text, 100))
			}
			if kept := strings.TrimSuffix(text, toolResultTruncationNote); !strings.HasPrefix(string(data), kept) {
				t.Errorf("RawInput is not a prefix of the encoded arguments")
			}
		})
	}
}

func TestBoundRawInputSearchBoundPreservesResult(t *testing.T) {
	values := []string{
		strings.Repeat("a", maxToolResultBytes),
		strings.Repeat(`\"`, maxToolResultBytes/2),
		strings.Repeat("\x01", maxToolResultBytes/2),
		strings.Repeat("é", maxToolResultBytes),
		strings.Repeat("界", maxToolResultBytes),
	}
	for _, value := range values {
		t.Run(value[:min(len(value), 8)], func(t *testing.T) {
			args := map[string]any{"s": value}
			data, err := json.Marshal(args)
			if err != nil {
				t.Fatal(err)
			}
			if len(data) <= maxToolResultBytes {
				return
			}
			text := string(data)
			runes := []rune(text)
			low, high := 0, len(runes)
			for low < high {
				middle := low + (high-low+1)/2
				candidate, err := json.Marshal(string(runes[:middle]) + toolResultTruncationNote)
				if err == nil && len(candidate) <= maxToolResultBytes {
					low = middle
				} else {
					high = middle - 1
				}
			}
			want := string(runes[:low]) + toolResultTruncationNote
			if got := boundRawInput(args); got != want {
				t.Errorf("boundRawInput() = %#v, want %q", got, want)
			}
		})
	}
}

func TestToolCallTitleAndLocationsAreBounded(t *testing.T) {
	longTitle := strings.Repeat("界", maxToolCallTitleBytes)
	paths := make([]any, maxToolLocations+2)
	for i := range paths {
		paths[i] = strings.Repeat("p", maxToolLocationPathBytes+1)
	}
	paths[1] = "ordinary.go"
	args := map[string]any{"command": longTitle, "files": paths}
	update, ok := translateToolEvent(output.NewToolCallStartedEvent(1, "bash", "call-bounds", args))
	if !ok {
		t.Fatal("translateToolEvent() ok = false, want true")
	}
	encoded, err := json.Marshal(update)
	if err != nil {
		t.Fatal(err)
	}
	if len(update.ToolCall.Title) > maxToolCallTitleBytes {
		t.Errorf("title bytes = %d, want <= %d", len(update.ToolCall.Title), maxToolCallTitleBytes)
	}
	if !strings.HasPrefix(update.ToolCall.Title, "bash ") || !strings.HasSuffix(update.ToolCall.Title, toolTitleTruncationSuffix) {
		t.Errorf("title = %q, want tool prefix and truncation suffix", update.ToolCall.Title)
	}
	if !utf8.ValidString(update.ToolCall.Title) {
		t.Errorf("title is not valid UTF-8")
	}
	if len(encoded) > maxToolResultBytes+2048+maxToolLocations*(maxToolLocationPathBytes+64) {
		t.Errorf("encoded update bytes = %d, title metadata was not bounded", len(encoded))
	}
	locations := update.ToolCall.Locations
	if len(locations) > maxToolLocations {
		t.Fatalf("locations = %d, want <= %d", len(locations), maxToolLocations)
	}
	if len(locations) != 1 || locations[0].Path != "ordinary.go" {
		t.Errorf("locations = %#v, want the ordinary path only", locations)
	}

	manyPaths := make([]any, maxToolLocations+3)
	for i := range manyPaths {
		manyPaths[i] = strings.Repeat("x", maxToolLocationPathBytes-1) + string(rune('a'+i))
	}
	many, ok := translateToolEvent(output.NewToolCallStartedEvent(1, "read", "call-many", map[string]any{"files": manyPaths}))
	if !ok {
		t.Fatal("translateToolEvent() ok = false, want true")
	}
	encoded, err = json.Marshal(many)
	if err != nil {
		t.Fatal(err)
	}
	if len(many.ToolCall.Locations) != maxToolLocations {
		t.Errorf("locations = %d, want %d", len(many.ToolCall.Locations), maxToolLocations)
	}
	if len(encoded) > maxToolResultBytes+2048+maxToolLocations*(maxToolLocationPathBytes+64) {
		t.Errorf("encoded update bytes = %d, location metadata was not bounded", len(encoded))
	}
	for i, location := range many.ToolCall.Locations {
		if location.Path != manyPaths[i] {
			t.Errorf("location %d path = %q, want %q", i, location.Path, manyPaths[i])
		}
	}
}

func TestTranslateToolCallStartedOmitsUnencodableRawInput(t *testing.T) {
	update, ok := translateToolEvent(output.NewToolCallStartedEvent(1, "bash", "call-1", map[string]any{"c": make(chan int)}))
	if !ok {
		t.Fatal("translateToolEvent() ok = false, want true")
	}
	if update.ToolCall.RawInput != nil {
		t.Errorf("RawInput = %#v, want omitted", update.ToolCall.RawInput)
	}
}

func TestTranslateToolEventMarshalShape(t *testing.T) {
	started, ok := translateToolEvent(output.NewToolCallStartedEvent(1, "read", "call-1", map[string]any{"path": "a.go"}))
	if !ok {
		t.Fatal("started translate ok = false")
	}
	startedJSON := marshalUpdate(t, started)
	if startedJSON["sessionUpdate"] != "tool_call" {
		t.Errorf("started sessionUpdate = %v, want tool_call", startedJSON["sessionUpdate"])
	}
	if startedJSON["toolCallId"] != "call-1" {
		t.Errorf("started toolCallId = %v, want call-1", startedJSON["toolCallId"])
	}
	if startedJSON["title"] != "read a.go" {
		t.Errorf("started title = %v, want read a.go", startedJSON["title"])
	}
	if startedJSON["status"] != "in_progress" {
		t.Errorf("started status = %v, want in_progress", startedJSON["status"])
	}
	if startedJSON["kind"] != "read" {
		t.Errorf("started kind = %v, want read", startedJSON["kind"])
	}
	rawInput, ok := startedJSON["rawInput"].(map[string]any)
	if !ok || rawInput["path"] != "a.go" {
		t.Errorf("started rawInput = %#v, want path a.go", startedJSON["rawInput"])
	}
	locations, ok := startedJSON["locations"].([]any)
	if !ok || len(locations) != 1 {
		t.Fatalf("started locations = %#v, want one location", startedJSON["locations"])
	}
	loc, _ := locations[0].(map[string]any)
	if loc["path"] != "a.go" {
		t.Errorf("started location = %#v, want path a.go", loc)
	}

	finished, ok := translateToolEvent(output.NewToolCallFinishedEvent(1, "read", "call-1", "done", nil))
	if !ok {
		t.Fatal("finished translate ok = false")
	}
	finishedJSON := marshalUpdate(t, finished)
	if finishedJSON["sessionUpdate"] != "tool_call_update" {
		t.Errorf("finished sessionUpdate = %v, want tool_call_update", finishedJSON["sessionUpdate"])
	}
	if finishedJSON["toolCallId"] != "call-1" {
		t.Errorf("finished toolCallId = %v, want call-1", finishedJSON["toolCallId"])
	}
	if finishedJSON["status"] != "completed" {
		t.Errorf("finished status = %v, want completed", finishedJSON["status"])
	}
	content, ok := finishedJSON["content"].([]any)
	if !ok || len(content) != 1 {
		t.Fatalf("finished content = %#v, want one text block", finishedJSON["content"])
	}
	block, _ := content[0].(map[string]any)
	if block["type"] != "content" {
		t.Errorf("content block type = %v, want content", block["type"])
	}
	inner, _ := block["content"].(map[string]any)
	if inner["type"] != "text" || inner["text"] != "done" {
		t.Errorf("content block payload = %#v, want text done", inner)
	}
}

func cloneAnyMap(src map[string]any) map[string]any {
	if src == nil {
		return nil
	}
	out := make(map[string]any, len(src))
	for k, v := range src {
		out[k] = v
	}
	return out
}

func locationPaths(locations []sdk.ToolCallLocation) []string {
	if len(locations) == 0 {
		return nil
	}
	paths := make([]string, len(locations))
	for i, loc := range locations {
		paths[i] = loc.Path
	}
	return paths
}

func toolContentText(t *testing.T, content []sdk.ToolCallContent) string {
	t.Helper()
	if len(content) != 1 {
		t.Fatalf("content = %+v, want one block", content)
	}
	if content[0].Content == nil || content[0].Content.Content.Text == nil {
		t.Fatalf("content = %+v, want one text block", content)
	}
	return content[0].Content.Content.Text.Text
}

func marshalUpdate(t *testing.T, update sdk.SessionUpdate) map[string]any {
	t.Helper()
	raw, err := json.Marshal(update)
	if err != nil {
		t.Fatalf("json.Marshal(update) error = %v", err)
	}
	var out map[string]any
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatalf("json.Unmarshal(update) error = %v (raw %s)", err, raw)
	}
	return out
}

func tail(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[len(s)-n:]
}

type errFromString string

func (e errFromString) Error() string { return string(e) }
