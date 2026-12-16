package builtin

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/luispabon/steiner/internal/config"
	"github.com/luispabon/steiner/internal/output"
	"github.com/luispabon/steiner/internal/tool"
)

func TestWorkflowHandoffSchema(t *testing.T) {
	schema := WorkflowHandoffSchema()

	if got := schemaType(schema); got != "object" {
		t.Fatalf("type = %q, want object", got)
	}
	if schemaAdditionalProperties(schema) {
		t.Fatal("additionalProperties = true, want false")
	}

	req := schemaRequired(schema)
	if len(req) != 2 || req[0] != "next" || req[1] != "target" {
		t.Fatalf("required = %v, want [next target]", req)
	}

	props := schemaProperties(schema)
	if props == nil {
		t.Fatal("properties is nil")
	}
	if _, ok := props["clear_context"]; ok {
		t.Fatal("schema unexpectedly exposes clear_context")
	}

	nextProp, ok := props["next"].(map[string]any)
	if !ok {
		t.Fatal("next property missing or malformed")
	}
	enum, ok := nextProp["enum"].([]string)
	if !ok {
		t.Fatalf("next.enum type = %T, want []string", nextProp["enum"])
	}
	if len(enum) != 3 || enum[0] != "implement" || enum[1] != "review" || enum[2] != "build" {
		t.Fatalf("next.enum = %v, want [implement review build]", enum)
	}
	nextDesc := toString(nextProp["description"])
	for _, want := range []string{
		"implement: structured `/implement` workflow using overview.md and plan.yaml",
		"review: structured `/review` workflow using overview.md and plan.yaml",
		"build: direct execution of standalone plan.md in build mode, without skill discovery",
	} {
		if !strings.Contains(nextDesc, want) {
			t.Fatalf("next.description missing %q in %q", want, nextDesc)
		}
	}

	targetProp, ok := props["target"].(map[string]any)
	if !ok {
		t.Fatal("target property missing or malformed")
	}
	if desc := targetProp["description"]; !strings.Contains(toString(desc), "directory") {
		t.Fatalf("target description = %q, want mention of directory", desc)
	}

	messageProp, ok := props["message"].(map[string]any)
	if !ok {
		t.Fatal("message property missing or malformed")
	}
	if got, ok := messageProp["maxLength"].(int); !ok || got != workflowHandoffMessageMaxRunes {
		t.Fatalf("message.maxLength = %v, want %d", messageProp["maxLength"], workflowHandoffMessageMaxRunes)
	}
}

func TestWorkflowHandoffToolCreatesPendingRequest(t *testing.T) {
	env, events := workflowHandoffTestEnv(t, true, nil)
	env.WorkflowHandoffResponder = workflowHandoffDecisionResponder{
		response: tool.WorkflowHandoffResponse{Accepted: false},
		onRequest: func(req tool.WorkflowHandoffRequest) {
			env.EventSink.Emit(output.NewWorkflowHandoffRequestedEvent(req.Next, req.Target, req.Message, req.Submission))
		},
	}
	toolDef := NewWorkflowHandoffTool(env)

	msg := "  " + strings.Repeat("handoff note ", 60) + "  "
	resultI, err := toolDef.Handler(context.Background(), map[string]any{
		"next":    "implement",
		"target":  ".steiner/plans/step-1",
		"message": msg,
	})
	if err != nil {
		t.Fatalf("handler error = %v", err)
	}

	result, ok := resultI.(struct {
		Status string `json:"status"`
	})
	if !ok {
		t.Fatalf("result type = %T, want minimal declined struct", resultI)
	}
	if result.Status != "declined" {
		t.Fatalf("Status = %q, want declined", result.Status)
	}

	if len(*events) != 1 {
		t.Fatalf("events len = %d, want 1", len(*events))
	}
	payload, ok := (*events)[0].Payload.(output.WorkflowHandoffEvent)
	if !ok {
		t.Fatalf("event payload type = %T, want output.WorkflowHandoffEvent", (*events)[0].Payload)
	}
	if payload.Next != "implement" {
		t.Fatalf("event payload next = %q, want implement", payload.Next)
	}
	if payload.Target != ".steiner/plans/step-1" {
		t.Fatalf("event payload target = %q, want .steiner/plans/step-1", payload.Target)
	}
	trimmed := []rune(strings.TrimSpace(msg))
	wantMessage := string(trimmed[:workflowHandoffMessageMaxRunes])
	if payload.Message != wantMessage {
		t.Fatalf("event payload message = %q, want %q", payload.Message, wantMessage)
	}
}

func TestWorkflowHandoffToolReturnsAcceptedControlResult(t *testing.T) {
	env, events := workflowHandoffTestEnv(t, true, nil)
	env.WorkflowHandoffResponder = workflowHandoffDecisionResponder{
		response: tool.WorkflowHandoffResponse{Accepted: true},
		onRequest: func(req tool.WorkflowHandoffRequest) {
			env.EventSink.Emit(output.NewWorkflowHandoffRequestedEvent(req.Next, req.Target, req.Message, req.Submission))
		},
	}
	toolDef := NewWorkflowHandoffTool(env)

	resultI, err := toolDef.Handler(context.Background(), map[string]any{
		"next":   "implement",
		"target": ".steiner/plans/step-1",
	})
	if err != nil {
		t.Fatalf("handler error = %v", err)
	}

	result, ok := resultI.(tool.WorkflowHandoffAccepted)
	if !ok {
		t.Fatalf("result type = %T, want tool.WorkflowHandoffAccepted", resultI)
	}
	if got, want := result.Transition.Next, "implement"; got != want {
		t.Fatalf("Transition.Next = %q, want implement", got)
	}
	if got, want := result.Transition.Target, ".steiner/plans/step-1"; got != want {
		t.Fatalf("Transition.Target = %q, want %q", got, want)
	}
	if len(*events) != 1 {
		t.Fatalf("events len = %d, want 1", len(*events))
	}
}

func TestWorkflowHandoffToolReturnsUnsupportedInNonInteractiveMode(t *testing.T) {
	env, events := workflowHandoffTestEnv(t, false, nil)
	toolDef := NewWorkflowHandoffTool(env)

	resultI, err := toolDef.Handler(context.Background(), map[string]any{
		"next":   "review",
		"target": ".steiner/plans/step-1",
	})
	if err != nil {
		t.Fatalf("handler error = %v", err)
	}

	result, ok := resultI.(struct {
		Status string `json:"status"`
		Reason string `json:"reason"`
	})
	if !ok {
		t.Fatalf("result type = %T, want unsupported status/reason struct", resultI)
	}
	if result.Status != "unsupported" {
		t.Fatalf("Status = %q, want unsupported", result.Status)
	}
	if result.Reason == "" {
		t.Fatal("Reason = empty, want bounded unsupported explanation")
	}
	data, err := json.Marshal(result)
	if err != nil {
		t.Fatalf("unsupported result marshal error = %v", err)
	}
	wantJSON := `{"status":"unsupported","reason":"workflow handoff decision handling is unavailable in non-interactive mode"}`
	if string(data) != wantJSON {
		t.Fatalf("unsupported result JSON = %s, want %s", data, wantJSON)
	}
	if len(*events) != 0 {
		t.Fatalf("events len = %d, want 0", len(*events))
	}
}

func TestWorkflowHandoffToolRejectsInvalidInputWithoutEvents(t *testing.T) {
	tests := []struct {
		name        string
		input       map[string]any
		want        string
		unixOnly    bool
		windowsOnly bool
	}{
		{
			name: "invalid next",
			input: map[string]any{
				"next":   "plan",
				"target": ".steiner/plans/step-1",
			},
			want: "next must be one of",
		},
		{
			name: "unsafe absolute target",
			input: map[string]any{
				"next":   "review",
				"target": filepath.Join(os.TempDir(), "plans", "step-1"),
			},
			want: "relative .steiner/plans",
		},
		{
			name: "target with newline",
			input: map[string]any{
				"next":   "review",
				"target": ".steiner/plans/step-1\nchild",
			},
			want: "control characters",
		},
		{
			name: "target with in-tree traversal",
			input: map[string]any{
				"next":   "review",
				"target": ".steiner/plans/step-1/../step-1",
			},
			want: "traversal",
		},
		{
			name: "target with slash traversal",
			input: map[string]any{
				"next":   "review",
				"target": ".steiner/plans/../../escape",
			},
			want: "traversal",
		},
		{
			name: "target with backslash traversal",
			input: map[string]any{
				"next":   "review",
				"target": `.steiner\plans\..\..\escape`,
			},
			want:        "traversal",
			windowsOnly: true,
		},
		{
			name: "target with backslash stays a metacharacter on unix",
			input: map[string]any{
				"next":   "review",
				"target": `.steiner\plans\..\..\escape`,
			},
			want:     "shell metacharacters",
			unixOnly: true,
		},
		{
			name: "target with mixed separator traversal",
			input: map[string]any{
				"next":   "review",
				"target": `.steiner/plans\../..\escape`,
			},
			want:        "traversal",
			windowsOnly: true,
		},
		{
			name: "target with mixed separators stays a metacharacter on unix",
			input: map[string]any{
				"next":   "review",
				"target": `.steiner/plans\../..\escape`,
			},
			want:     "shell metacharacters",
			unixOnly: true,
		},
		{
			name: "target with trailing dot component",
			input: map[string]any{
				"next":   "review",
				"target": `.steiner\plans\step-1.`,
			},
			want:        "ending in a dot or space",
			windowsOnly: true,
		},
		{
			name: "target with dot-dot space component",
			input: map[string]any{
				"next":   "review",
				"target": `.steiner\plans\.. \step-1`,
			},
			want:        "ending in a dot or space",
			windowsOnly: true,
		},
		{
			name: "target with dot-dot trailing space",
			input: map[string]any{
				"next":   "review",
				"target": `.steiner\plans\.. `,
			},
			want:        "traversal",
			windowsOnly: true,
		},
		{
			name: "drive-relative target",
			input: map[string]any{
				"next":   "review",
				"target": `C:.steiner\plans\step-1`,
			},
			want:        "must be under",
			windowsOnly: true,
		},
		{
			name: "target with NTFS stream colon",
			input: map[string]any{
				"next":   "review",
				"target": `.steiner\plans\x:y`,
			},
			want:        "NTFS alternate data stream",
			windowsOnly: true,
		},
		{
			name: "forward slash UNC target",
			input: map[string]any{
				"next":   "review",
				"target": `//server/share/step-1`,
			},
			want:        "relative",
			windowsOnly: true,
		},
		{
			name: "target with control character",
			input: map[string]any{
				"next":   "review",
				"target": ".steiner/plans/step-1\x07child",
			},
			want: "control characters",
		},
		{
			name: "target with shell metacharacter semicolon",
			input: map[string]any{
				"next":   "review",
				"target": ".steiner/plans/step-1;child",
			},
			want: "shell metacharacters",
		},
		{
			name: "target with shell metacharacter ampersand",
			input: map[string]any{
				"next":   "review",
				"target": ".steiner/plans/step-1&child",
			},
			want: "shell metacharacters",
		},
		{
			name: "target with shell metacharacter backtick",
			input: map[string]any{
				"next":   "review",
				"target": ".steiner/plans/step-1`child",
			},
			want: "shell metacharacters",
		},
		{
			name: "target with shell metacharacter backslash",
			input: map[string]any{
				"next":   "review",
				"target": ".steiner/plans/step-1\\child",
			},
			want:     "shell metacharacters",
			unixOnly: true,
		},
		{
			name: "missing target directory",
			input: map[string]any{
				"next":   "review",
				"target": ".steiner/plans/missing",
			},
			want: "does not exist",
		},
		{
			name: "missing target directory with backslash separators",
			input: map[string]any{
				"next":   "review",
				"target": `.steiner\plans\missing`,
			},
			want:        "does not exist",
			windowsOnly: true,
		},
		{
			name: "missing plan artifacts",
			input: map[string]any{
				"next":   "review",
				"target": ".steiner/plans/incomplete",
			},
			want: "missing plan.yaml",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if tt.unixOnly && runtime.GOOS == "windows" {
				t.Skip("case asserts Unix-only backslash rejection")
			}
			if tt.windowsOnly && runtime.GOOS != "windows" {
				t.Skip("case requires Windows path separators")
			}
			env, events := workflowHandoffTestEnv(t, true, workflowHandoffDecisionResponder{
				response: tool.WorkflowHandoffResponse{Accepted: false},
			})
			toolDef := NewWorkflowHandoffTool(env)

			_, err := toolDef.Handler(context.Background(), tt.input)
			if err == nil {
				t.Fatal("expected error, got nil")
			}
			if !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("error = %v, want substring %q", err, tt.want)
			}
			if len(*events) != 0 {
				t.Fatalf("events len = %d, want 0", len(*events))
			}
		})
	}
}

func TestWorkflowHandoffRegisteredTargetsHaveValidKeys(t *testing.T) {
	schema := WorkflowHandoffSchema()
	props := schemaProperties(schema)
	nextProp := props["next"].(map[string]any)
	enum := nextProp["enum"].([]string)

	enumMap := make(map[string]struct{})
	for _, k := range enum {
		enumMap[k] = struct{}{}
	}

	if len(enumMap) != len(enum) {
		t.Fatal("schema enum has duplicate keys")
	}

	for _, k := range enum {
		if lookupWorkflowTarget(k) == nil {
			t.Fatalf("schema enum %q not found in registered targets", k)
		}
	}
}

func TestWorkflowHandoffValidateUnknownTarget(t *testing.T) {
	env, _ := workflowHandoffTestEnv(t, true, workflowHandoffDecisionResponder{
		response: tool.WorkflowHandoffResponse{Accepted: false},
	})
	toolDef := NewWorkflowHandoffTool(env)

	_, err := toolDef.Handler(context.Background(), map[string]any{
		"next":   "unknown",
		"target": ".steiner/plans/step-1",
	})
	if err == nil {
		t.Fatal("expected error for unknown target, got nil")
	}
	if !strings.Contains(err.Error(), "next must be one of") {
		t.Fatalf("error = %v, want substring 'next must be one of'", err)
	}
}

// TestWorkflowHandoffGenericTargetSeam proves the generic validate path works for
// a synthetic target with a non-plan path prefix and different required files,
// without touching the registered plan target. This guards the #188 genericisation
// seam against regressing back to hardcoded plan-loop assumptions.
func TestWorkflowHandoffGenericTargetSeam(t *testing.T) {
	const prefix = "custom/specs"
	requiredFiles := []string{"spec.md", "design.md"}

	root := t.TempDir()
	abs := filepath.Join(root, prefix, "feature")
	if err := os.MkdirAll(abs, 0o755); err != nil {
		t.Fatalf("MkdirAll(%q) error = %v", abs, err)
	}
	for _, name := range requiredFiles {
		if err := os.WriteFile(filepath.Join(abs, name), []byte("x\n"), 0o644); err != nil {
			t.Fatalf("WriteFile(%q) error = %v", name, err)
		}
	}

	tests := []struct {
		name          string
		target        string
		prefix        string
		requiredFiles []string
		wantErr       string
	}{
		{
			name:          "valid synthetic target",
			target:        filepath.Join(prefix, "feature"),
			prefix:        prefix,
			requiredFiles: requiredFiles,
		},
		{
			name:          "prefix mismatch rejected",
			target:        ".steiner/plans/feature",
			prefix:        prefix,
			requiredFiles: requiredFiles,
			wantErr:       "must be under " + prefix,
		},
		{
			name:          "missing required file rejected",
			target:        filepath.Join(prefix, "feature"),
			prefix:        prefix,
			requiredFiles: []string{"spec.md", "missing.md"},
			wantErr:       "missing missing.md",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			_, absTarget, err := normalizeWorkflowHandoffTarget(root, tc.target, tc.prefix)
			if err == nil {
				err = validateWorkflowHandoffArtifacts(absTarget, tc.requiredFiles)
			}
			if tc.wantErr == "" {
				if err != nil {
					t.Fatalf("unexpected error = %v", err)
				}
				return
			}
			if err == nil {
				t.Fatalf("expected error containing %q, got nil", tc.wantErr)
			}
			if !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("error = %v, want substring %q", err, tc.wantErr)
			}
		})
	}
}

// TestNormalizeWorkflowHandoffTargetResolvesSymlinks guards F479: a target
// under the allowed prefix that resolves (through a symlink, or a symlinked
// ancestor) outside the resolved prefix must be rejected, even though its
// artifacts would otherwise pass validation.
func TestNormalizeWorkflowHandoffTargetResolvesSymlinks(t *testing.T) {
	tests := []struct {
		name       string
		setup      func(t *testing.T, root string) string
		wantErr    string
		wantAbsFor func(root string) string
	}{
		{
			name: "plain target within prefix accepted",
			setup: func(t *testing.T, root string) string {
				abs := filepath.Join(root, ".steiner", "plans", "step-1")
				if err := os.MkdirAll(abs, 0o755); err != nil {
					t.Fatalf("MkdirAll(%q) error = %v", abs, err)
				}
				return ".steiner/plans/step-1"
			},
			wantAbsFor: func(root string) string {
				return filepath.Join(root, ".steiner", "plans", "step-1")
			},
		},
		{
			name: "symlink resolving within prefix accepted",
			setup: func(t *testing.T, root string) string {
				prefixDir := filepath.Join(root, ".steiner", "plans")
				realDir := filepath.Join(prefixDir, "real-step")
				if err := os.MkdirAll(realDir, 0o755); err != nil {
					t.Fatalf("MkdirAll(%q) error = %v", realDir, err)
				}
				link := filepath.Join(prefixDir, "linked-step")
				mustSymlink(t, realDir, link)
				return ".steiner/plans/linked-step"
			},
			wantAbsFor: func(root string) string {
				return filepath.Join(root, ".steiner", "plans", "linked-step")
			},
		},
		{
			name: "symlink resolving outside prefix rejected",
			setup: func(t *testing.T, root string) string {
				prefixDir := filepath.Join(root, ".steiner", "plans")
				if err := os.MkdirAll(prefixDir, 0o755); err != nil {
					t.Fatalf("MkdirAll(%q) error = %v", prefixDir, err)
				}

				outside := t.TempDir()
				if err := os.WriteFile(filepath.Join(outside, "overview.md"), []byte("# overview\n"), 0o644); err != nil {
					t.Fatalf("WriteFile(overview.md) error = %v", err)
				}
				if err := os.WriteFile(filepath.Join(outside, "plan.yaml"), []byte("steps: []\n"), 0o644); err != nil {
					t.Fatalf("WriteFile(plan.yaml) error = %v", err)
				}

				link := filepath.Join(prefixDir, "escape")
				mustSymlink(t, outside, link)

				// Prove the escape is real: without resolved containment,
				// artifact validation through the symlink would succeed and
				// the handoff would consume files outside the prefix.
				if err := validateWorkflowHandoffArtifacts(link, []string{"overview.md", "plan.yaml"}); err != nil {
					t.Fatalf("artifact validation through symlink = %v, want nil (setup must be otherwise valid)", err)
				}

				return ".steiner/plans/escape"
			},
			wantErr: "must stay under .steiner/plans",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			target := tc.setup(t, root)

			gotTarget, absTarget, err := normalizeWorkflowHandoffTarget(root, target, ".steiner/plans")
			if tc.wantErr != "" {
				if err == nil {
					t.Fatalf("expected error containing %q, got nil", tc.wantErr)
				}
				if !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("error = %v, want substring %q", err, tc.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error = %v", err)
			}
			if gotTarget != target {
				t.Fatalf("target = %q, want %q", gotTarget, target)
			}
			if want := tc.wantAbsFor(root); absTarget != want {
				t.Fatalf("absTarget = %q, want %q", absTarget, want)
			}
		})
	}
}

func TestWorkflowHandoffTargetSafetySeparators(t *testing.T) {
	if strings.Contains(workflowHandoffTargetUnsafeChars("windows"), `\`) {
		t.Fatal("windows unsafe characters must allow backslash path separators")
	}
	if !strings.Contains(workflowHandoffTargetUnsafeChars("linux"), `\`) {
		t.Fatal("unix unsafe characters must reject backslash")
	}

	tests := []struct {
		name    string
		goos    string
		target  string
		wantErr string
	}{
		{name: "windows backslash separators", goos: "windows", target: `.steiner\plans\step-1`},
		{name: "windows mixed separators", goos: "windows", target: `.steiner\plans/step-1`},
		{name: "unix backslash rejected", goos: "linux", target: `.steiner\plans\step-1`, wantErr: "shell metacharacters"},
		{name: "windows slash traversal rejected", goos: "windows", target: ".steiner/plans/../step-1", wantErr: "traversal"},
		{name: "windows backslash traversal rejected", goos: "windows", target: `.steiner\plans\..\step-1`, wantErr: "traversal"},
		{name: "windows mixed traversal rejected", goos: "windows", target: `.steiner/plans\../step-1`, wantErr: "traversal"},
		{name: "unix slash traversal rejected", goos: "linux", target: ".steiner/plans/../step-1", wantErr: "traversal"},
		{name: "unix mixed backslash target stays a metacharacter", goos: "linux", target: `.steiner/plans\..\..\escape`, wantErr: "shell metacharacters"},
		{name: "unix backslash traversal stays a metacharacter", goos: "linux", target: `.steiner\plans\..\..\escape`, wantErr: "shell metacharacters"},
		{name: "unix trailing dot accepted", goos: "linux", target: ".steiner/plans/step-1."},
		{name: "windows trailing dot component rejected", goos: "windows", target: `.steiner\plans\step-1.`, wantErr: "ending in a dot or space"},
		{name: "windows dot-dot space component rejected", goos: "windows", target: `.steiner\plans\.. \escape`, wantErr: "ending in a dot or space"},
		{name: "windows triple dot component rejected", goos: "windows", target: `.steiner\plans\... \escape`, wantErr: "ending in a dot or space"},
		{name: "windows dot-dot trailing space is traversal", goos: "windows", target: `.steiner\plans\.. `, wantErr: "traversal"},
		{name: "windows outer trailing space trimmed", goos: "windows", target: `.steiner\plans\step-1 `},
		{name: "windows dot prefix accepted", goos: "windows", target: `.\.steiner\plans\step-1`},
		{name: "windows forward slash dot prefix accepted", goos: "windows", target: "./.steiner/plans/step-1"},
		{name: "windows middle dot component accepted", goos: "windows", target: `.steiner\.\plans\step-1`},
		{name: "windows terminal dot component accepted", goos: "windows", target: `.steiner\plans\step-1\.`},
		{name: "windows dot dot traversal rejected", goos: "windows", target: `.\..\escape`, wantErr: "traversal"},
		{name: "windows isolated dot dot traversal rejected", goos: "windows", target: `.steiner\.\..\escape`, wantErr: "traversal"},
		{name: "windows shell metacharacter rejected", goos: "windows", target: `.steiner\plans\step-1;x`, wantErr: "shell metacharacters"},
		{name: "windows control characters rejected", goos: "windows", target: ".steiner\\plans\\step-1\nchild", wantErr: "control characters"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			err := validateWorkflowHandoffTargetSafetyFor(tc.goos, tc.target)
			if tc.wantErr == "" {
				if err != nil {
					t.Fatalf("validateWorkflowHandoffTargetSafetyFor(%q, %q) error = %v, want nil", tc.goos, tc.target, err)
				}
				return
			}
			if err == nil {
				t.Fatalf("validateWorkflowHandoffTargetSafetyFor(%q, %q) = nil error, want substring %q", tc.goos, tc.target, tc.wantErr)
			}
			if !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("error = %v, want substring %q", err, tc.wantErr)
			}
		})
	}
}

func TestValidateWorkflowHandoffTargetColonFor(t *testing.T) {
	tests := []struct {
		name    string
		goos    string
		target  string
		wantErr string
	}{
		{name: "windows colon in target component", goos: "windows", target: ".steiner/plans/x:y", wantErr: "NTFS alternate data stream"},
		{name: "windows colon in default stream component", goos: "windows", target: `.steiner\plans\x::$DATA`, wantErr: "NTFS alternate data stream"},
		{name: "windows colon in unqualified component", goos: "windows", target: "step-1:stream", wantErr: "NTFS alternate data stream"},
		{name: "windows colon in middle component", goos: "windows", target: ".steiner/x:y/plans/step-1", wantErr: "NTFS alternate data stream"},
		{name: "windows target without colon", goos: "windows", target: `.steiner\plans\step-1`},
		{name: "unix colon accepted", goos: "linux", target: ".steiner/plans/x:y"},
		{name: "unix default stream component accepted", goos: "linux", target: ".steiner/plans/x::$DATA"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			err := validateWorkflowHandoffTargetColonFor(tc.goos, tc.target)
			if tc.wantErr == "" {
				if err != nil {
					t.Fatalf("validateWorkflowHandoffTargetColonFor(%q, %q) error = %v, want nil", tc.goos, tc.target, err)
				}
				return
			}
			if err == nil {
				t.Fatalf("validateWorkflowHandoffTargetColonFor(%q, %q) = nil error, want substring %q", tc.goos, tc.target, tc.wantErr)
			}
			if !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("error = %v, want substring %q", err, tc.wantErr)
			}
		})
	}
}

func TestNormalizeWorkflowHandoffTargetWindowsSeparators(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("asserts Windows path separator handling")
	}

	const (
		prefix        = ".steiner/plans"
		wantCanonical = ".steiner/plans/step-1"
	)

	tests := []struct {
		name    string
		target  string
		wantErr string
	}{
		{name: "backslash separators", target: `.steiner\plans\step-1`},
		{name: "slash separators", target: ".steiner/plans/step-1"},
		{name: "mixed separators", target: `.steiner\plans/step-1`},
		{name: "trailing backslash", target: `.steiner\plans\step-1\`},
		{name: "dot backslash prefix", target: `.\.steiner\plans\step-1`},
		{name: "dot forward slash prefix", target: "./.steiner/plans/step-1"},
		{name: "middle dot component", target: `.steiner\.\plans\step-1`},
		{name: "terminal dot component", target: `.steiner\plans\step-1\.`},
		{name: "drive absolute rejected", target: `C:\plans\step-1`, wantErr: "relative"},
		{name: "unc absolute rejected", target: `\\server\share\step-1`, wantErr: "relative"},
		{name: "rooted slash rejected", target: `/plans/step-1`, wantErr: "must be under"},
		{name: "backslash traversal rejected", target: `.steiner\plans\..\step-1`, wantErr: "traversal"},
		{name: "mixed traversal rejected", target: `.steiner\plans/..\step-1`, wantErr: "traversal"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			absStep := filepath.Join(root, ".steiner", "plans", "step-1")
			if err := os.MkdirAll(absStep, 0o755); err != nil {
				t.Fatalf("MkdirAll(%q) error = %v", absStep, err)
			}

			gotTarget, absTarget, err := normalizeWorkflowHandoffTarget(root, tc.target, prefix)
			if tc.wantErr != "" {
				if err == nil {
					t.Fatalf("normalizeWorkflowHandoffTarget(%q) = nil error, want substring %q", tc.target, tc.wantErr)
				}
				if !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("error = %v, want substring %q", err, tc.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error = %v", err)
			}
			if gotTarget != wantCanonical {
				t.Fatalf("target = %q, want %q", gotTarget, wantCanonical)
			}
			if absTarget != absStep {
				t.Fatalf("absTarget = %q, want %q", absTarget, absStep)
			}
		})
	}
}

func TestWorkflowHandoffToolAcceptsWindowsDotPrefixTarget(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("asserts Windows path separator handling")
	}

	env, events := workflowHandoffTestEnv(t, true, nil)
	env.WorkflowHandoffResponder = workflowHandoffDecisionResponder{
		response: tool.WorkflowHandoffResponse{Accepted: true},
		onRequest: func(req tool.WorkflowHandoffRequest) {
			env.EventSink.Emit(output.NewWorkflowHandoffRequestedEvent(req.Next, req.Target, req.Message, req.Submission))
		},
	}

	resultI, err := NewWorkflowHandoffTool(env).Handler(context.Background(), map[string]any{
		"next":   "implement",
		"target": `.\.steiner\plans\step-1`,
	})
	if err != nil {
		t.Fatalf("handler error = %v", err)
	}

	result, ok := resultI.(tool.WorkflowHandoffAccepted)
	if !ok {
		t.Fatalf("result type = %T, want tool.WorkflowHandoffAccepted", resultI)
	}
	if got, want := result.Transition.Target, ".steiner/plans/step-1"; got != want {
		t.Fatalf("Transition.Target = %q, want %q", got, want)
	}
	if len(*events) != 1 {
		t.Fatalf("events len = %d, want 1", len(*events))
	}
	payload, ok := (*events)[0].Payload.(output.WorkflowHandoffEvent)
	if !ok {
		t.Fatalf("event payload type = %T, want output.WorkflowHandoffEvent", (*events)[0].Payload)
	}
	if got, want := payload.Target, ".steiner/plans/step-1"; got != want {
		t.Fatalf("event payload target = %q, want %q", got, want)
	}
}

func TestNormalizeWorkflowHandoffTargetWindowsSymlinkContainment(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("asserts Windows path separator handling")
	}

	tests := []struct {
		name       string
		setup      func(t *testing.T, root string) string
		wantErr    string
		wantTarget string
	}{
		{
			name: "backslash symlink escaping prefix rejected",
			setup: func(t *testing.T, root string) string {
				writeWorkflowHandoffEscapeLink(t, root)
				return `.steiner\plans\escape`
			},
			wantErr: "must stay under .steiner/plans",
		},
		{
			name: "mixed separator symlink escaping prefix rejected",
			setup: func(t *testing.T, root string) string {
				writeWorkflowHandoffEscapeLink(t, root)
				return `.steiner\plans/escape`
			},
			wantErr: "must stay under .steiner/plans",
		},
		{
			name: "backslash symlink inside prefix accepted",
			setup: func(t *testing.T, root string) string {
				prefixDir := filepath.Join(root, ".steiner", "plans")
				realDir := filepath.Join(prefixDir, "real-step")
				if err := os.MkdirAll(realDir, 0o755); err != nil {
					t.Fatalf("MkdirAll(%q) error = %v", realDir, err)
				}
				mustSymlink(t, realDir, filepath.Join(prefixDir, "linked-step"))
				return `.steiner\plans\linked-step`
			},
			wantTarget: ".steiner/plans/linked-step",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			target := tc.setup(t, root)

			gotTarget, absTarget, err := normalizeWorkflowHandoffTarget(root, target, ".steiner/plans")
			if tc.wantErr != "" {
				if err == nil {
					t.Fatalf("normalizeWorkflowHandoffTarget(%q) = %q, %q, nil error, want substring %q", target, gotTarget, absTarget, tc.wantErr)
				}
				if !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("error = %v, want substring %q", err, tc.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error = %v", err)
			}
			if gotTarget != tc.wantTarget {
				t.Fatalf("target = %q, want %q", gotTarget, tc.wantTarget)
			}
			if want := filepath.Join(root, ".steiner", "plans", "linked-step"); absTarget != want {
				t.Fatalf("absTarget = %q, want %q", absTarget, want)
			}
		})
	}
}

// writeWorkflowHandoffEscapeLink creates .steiner\plans\escape as a symlink to
// a populated directory outside the plans prefix and proves the escape is real.
func writeWorkflowHandoffEscapeLink(t *testing.T, root string) {
	t.Helper()

	prefixDir := filepath.Join(root, ".steiner", "plans")
	if err := os.MkdirAll(prefixDir, 0o755); err != nil {
		t.Fatalf("MkdirAll(%q) error = %v", prefixDir, err)
	}

	outside := t.TempDir()
	if err := os.WriteFile(filepath.Join(outside, "overview.md"), []byte("# overview\n"), 0o644); err != nil {
		t.Fatalf("WriteFile(overview.md) error = %v", err)
	}
	if err := os.WriteFile(filepath.Join(outside, "plan.yaml"), []byte("steps: []\n"), 0o644); err != nil {
		t.Fatalf("WriteFile(plan.yaml) error = %v", err)
	}

	link := filepath.Join(prefixDir, "escape")
	mustSymlink(t, outside, link)
	if err := validateWorkflowHandoffArtifacts(link, []string{"overview.md", "plan.yaml"}); err != nil {
		t.Fatalf("artifact validation through symlink = %v, want nil (setup must be otherwise valid)", err)
	}
}

func TestBuildTargetSubmissionUsesSlashSeparators(t *testing.T) {
	env, events := workflowHandoffTestEnv(t, true, nil)
	submission := ""
	env.WorkflowHandoffResponder = workflowHandoffDecisionResponder{
		response: tool.WorkflowHandoffResponse{Accepted: true},
		onRequest: func(req tool.WorkflowHandoffRequest) {
			submission = req.Submission
			env.EventSink.Emit(output.NewWorkflowHandoffRequestedEvent(req.Next, req.Target, req.Message, req.Submission))
		},
	}

	target := ".steiner/plans/build-plan"
	if runtime.GOOS == "windows" {
		target = `.steiner\plans\build-plan`
	}

	resultI, err := NewWorkflowHandoffTool(env).Handler(context.Background(), map[string]any{
		"next":   "build",
		"target": target,
	})
	if err != nil {
		t.Fatalf("handler error = %v", err)
	}
	if !strings.Contains(submission, ".steiner/plans/build-plan/plan.md") {
		t.Fatalf("submission = %q, want slash-form plan path", submission)
	}
	if strings.Contains(submission, `\`) {
		t.Fatalf("submission = %q, want slash separators only", submission)
	}

	result, ok := resultI.(tool.WorkflowHandoffAccepted)
	if !ok {
		t.Fatalf("result type = %T, want tool.WorkflowHandoffAccepted", resultI)
	}
	if got, want := result.Transition.Target, ".steiner/plans/build-plan"; got != want {
		t.Fatalf("Transition.Target = %q, want %q", got, want)
	}
	if len(*events) != 1 {
		t.Fatalf("events len = %d, want 1", len(*events))
	}
	payload, ok := (*events)[0].Payload.(output.WorkflowHandoffEvent)
	if !ok {
		t.Fatalf("event payload type = %T, want output.WorkflowHandoffEvent", (*events)[0].Payload)
	}
	if got, want := payload.Target, ".steiner/plans/build-plan"; got != want {
		t.Fatalf("event payload target = %q, want %q", got, want)
	}
}

func TestWorkflowHandoffInputDecodeRejectsUnknownFields(t *testing.T) {
	_, err := decodeInput[WorkflowHandoffInput](map[string]any{
		"next":          "implement",
		"target":        ".steiner/plans/step-1",
		"clear_context": true,
	})
	if err == nil {
		t.Fatal("decodeInput(workflow_handoff) = nil error, want unknown field error")
	}
	if !strings.Contains(err.Error(), "unknown field \"clear_context\"") {
		t.Fatalf("decodeInput(workflow_handoff) error = %v, want unknown field clear_context", err)
	}
}

func TestBuildTargetAcceptsWithPlanMd(t *testing.T) {
	env, events := workflowHandoffTestEnv(t, true, nil)
	submissionCaptured := ""
	env.WorkflowHandoffResponder = workflowHandoffDecisionResponder{
		response: tool.WorkflowHandoffResponse{Accepted: true},
		onRequest: func(req tool.WorkflowHandoffRequest) {
			submissionCaptured = req.Submission
			env.EventSink.Emit(output.NewWorkflowHandoffRequestedEvent(req.Next, req.Target, req.Message, req.Submission))
		},
	}
	toolDef := NewWorkflowHandoffTool(env)

	resultI, err := toolDef.Handler(context.Background(), map[string]any{
		"next":   "build",
		"target": ".steiner/plans/build-plan",
	})
	if err != nil {
		t.Fatalf("handler error = %v", err)
	}

	if submissionCaptured == "" {
		t.Errorf("build target submission = %q, want non-empty submission", submissionCaptured)
	}
	if !strings.Contains(submissionCaptured, ".steiner/plans/build-plan") {
		t.Errorf("submission = %q, want to contain target path", submissionCaptured)
	}

	result, ok := resultI.(tool.WorkflowHandoffAccepted)
	if !ok {
		t.Fatalf("result type = %T, want tool.WorkflowHandoffAccepted", resultI)
	}
	if got, want := result.Transition.Next, "build"; got != want {
		t.Fatalf("Transition.Next = %q, want build", got)
	}
	if len(*events) != 1 {
		t.Fatalf("events len = %d, want 1", len(*events))
	}
	payload, ok := (*events)[0].Payload.(output.WorkflowHandoffEvent)
	if !ok {
		t.Fatalf("event payload type = %T, want output.WorkflowHandoffEvent", (*events)[0].Payload)
	}
	if payload.Submission == "" {
		t.Errorf("event payload submission = %q, want non-empty", payload.Submission)
	}
}

func TestBuildTargetRejectsWithoutPlanMd(t *testing.T) {
	env, _ := workflowHandoffTestEnv(t, true, nil)
	env.WorkflowHandoffResponder = workflowHandoffDecisionResponder{
		response: tool.WorkflowHandoffResponse{Accepted: false},
	}
	toolDef := NewWorkflowHandoffTool(env)

	_, err := toolDef.Handler(context.Background(), map[string]any{
		"next":   "build",
		"target": ".steiner/plans/incomplete",
	})
	if err == nil {
		t.Fatal("expected error for missing plan.md, got nil")
	}
	if !strings.Contains(err.Error(), "missing plan.md") {
		t.Fatalf("error = %v, want substring 'missing plan.md'", err)
	}
}

func TestExistingTargetsUnaffectedByBuildTarget(t *testing.T) {
	env, events := workflowHandoffTestEnv(t, true, nil)
	env.WorkflowHandoffResponder = workflowHandoffDecisionResponder{
		response: tool.WorkflowHandoffResponse{Accepted: true},
		onRequest: func(req tool.WorkflowHandoffRequest) {
			if req.Next == "build" {
				t.Fatalf("unexpected build target in existing target test")
			}
			if req.Submission != "" {
				t.Errorf("implement/review targets should have empty submission, got %q", req.Submission)
			}
			env.EventSink.Emit(output.NewWorkflowHandoffRequestedEvent(req.Next, req.Target, req.Message, req.Submission))
		},
	}
	toolDef := NewWorkflowHandoffTool(env)

	for _, target := range []string{"implement", "review"} {
		*events = (*events)[:0]
		_, err := toolDef.Handler(context.Background(), map[string]any{
			"next":   target,
			"target": ".steiner/plans/step-1",
		})
		if err != nil {
			t.Fatalf("handler error for %q = %v", target, err)
		}
		if len(*events) != 1 {
			t.Fatalf("events len for %q = %d, want 1", target, len(*events))
		}
		payload, ok := (*events)[0].Payload.(output.WorkflowHandoffEvent)
		if !ok {
			t.Fatalf("event payload type for %q = %T, want output.WorkflowHandoffEvent", target, (*events)[0].Payload)
		}
		if payload.Submission != "" {
			t.Errorf("%q target submission = %q, want empty", target, payload.Submission)
		}
	}
}

func workflowHandoffTestEnv(t *testing.T, interactive bool, responder tool.WorkflowHandoffResponder) (Env, *[]output.Event) {
	t.Helper()

	root := t.TempDir()
	mustWriteWorkflowHandoffTarget(t, root, ".steiner/plans/step-1", true, true)
	mustWriteWorkflowHandoffTarget(t, root, ".steiner/plans/incomplete", true, false)
	mustWriteBuildPlanTarget(t, root, ".steiner/plans/build-plan", true)

	policy := tool.NewPathPolicy(root, config.PathsConfig{})
	events := &[]output.Event{}
	env := Env{
		WorkDir:                  root,
		PathPolicy:               &policy,
		Interactive:              interactive,
		WorkflowHandoffResponder: responder,
		EventSink: output.SinkFunc(func(event output.Event) {
			*events = append(*events, event)
		}),
	}

	if !interactive {
		env.EventSink = nil
	}

	return env, events
}

type workflowHandoffDecisionResponder struct {
	response  tool.WorkflowHandoffResponse
	err       error
	onRequest func(tool.WorkflowHandoffRequest)
}

func (r workflowHandoffDecisionResponder) RequestWorkflowHandoff(_ context.Context, req tool.WorkflowHandoffRequest) (tool.WorkflowHandoffResponse, error) {
	if r.onRequest != nil {
		r.onRequest(req)
	}
	if r.err != nil {
		return tool.WorkflowHandoffResponse{}, fmt.Errorf("request workflow handoff: %w", r.err)
	}
	return r.response, nil
}

func mustWriteWorkflowHandoffTarget(t *testing.T, root, rel string, overview, plan bool) {
	t.Helper()

	abs := filepath.Join(root, rel)
	if err := os.MkdirAll(abs, 0o755); err != nil {
		t.Fatalf("MkdirAll(%q) error = %v", abs, err)
	}
	if overview {
		if err := os.WriteFile(filepath.Join(abs, "overview.md"), []byte("# overview\n"), 0o644); err != nil {
			t.Fatalf("WriteFile(overview.md) error = %v", err)
		}
	}
	if plan {
		if err := os.WriteFile(filepath.Join(abs, "plan.yaml"), []byte("steps: []\n"), 0o644); err != nil {
			t.Fatalf("WriteFile(plan.yaml) error = %v", err)
		}
	}
}

func mustWriteBuildPlanTarget(t *testing.T, root, rel string, withPlanMd bool) {
	t.Helper()

	abs := filepath.Join(root, rel)
	if err := os.MkdirAll(abs, 0o755); err != nil {
		t.Fatalf("MkdirAll(%q) error = %v", abs, err)
	}
	if withPlanMd {
		if err := os.WriteFile(filepath.Join(abs, "plan.md"), []byte("# Build Plan\n"), 0o644); err != nil {
			t.Fatalf("WriteFile(plan.md) error = %v", err)
		}
	}
}

func toString(v any) string {
	if s, ok := v.(string); ok {
		return s
	}
	data, err := json.Marshal(v)
	if err != nil {
		return ""
	}
	return string(data)
}

func TestWorkflowHandoffToolRefusesWhileSubAgentsPending(t *testing.T) {
	validInput := map[string]any{
		"next":   "review",
		"target": ".steiner/plans/step-1",
	}
	malformedInput := map[string]any{
		"next":          "review",
		"target":        ".steiner/plans/step-1",
		"clear_context": true,
	}
	pendingErr := "workflow_handoff: 2 sub-agent(s) are still outstanding; wait for their results or cancel them before handing off"
	tests := []struct {
		name    string
		pending func() int
		input   map[string]any
		wantErr string
	}{
		{name: "nil counter", pending: nil, input: validInput},
		{name: "zero pending", pending: func() int { return 0 }, input: validInput},
		{name: "outstanding", pending: func() int { return 2 }, input: validInput, wantErr: pendingErr},
		{name: "outstanding refuses malformed input before decode", pending: func() int { return 2 }, input: malformedInput, wantErr: pendingErr},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			env, events := workflowHandoffTestEnv(t, false, nil)
			env.PendingSubAgents = tt.pending
			_, err := NewWorkflowHandoffTool(env).Handler(context.Background(), tt.input)
			if tt.wantErr == "" {
				if err != nil {
					t.Fatalf("error = %v, want nil", err)
				}
			} else if err == nil || err.Error() != tt.wantErr {
				t.Fatalf("error = %v, want %q", err, tt.wantErr)
			}
			if len(*events) != 0 {
				t.Fatalf("events len = %d, want 0", len(*events))
			}
		})
	}
}
