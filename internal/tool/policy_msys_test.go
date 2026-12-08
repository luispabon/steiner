package tool

import (
	"context"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"

	"github.com/luispabon/steiner/internal/config"
)

func TestTranslateMSYSPath(t *testing.T) {
	tests := []struct {
		name    string
		raw     string
		windows bool
		want    string
	}{
		{name: "drive only", raw: "/c", windows: true, want: `C:\`},
		{name: "drive with trailing slash", raw: "/c/", windows: true, want: `C:\`},
		{name: "drive and path", raw: "/c/Users/x", windows: true, want: `C:\Users\x`},
		{name: "uppercase drive", raw: "/C/Users/x", windows: true, want: `C:\Users\x`},
		{name: "lowercase drive is uppercased and rest keeps case", raw: "/z/Projects/Steiner/main.go", windows: true, want: `Z:\Projects\Steiner\main.go`},
		{name: "mixed separators", raw: `/c/Users\x`, windows: true, want: `C:\Users\x`},
		{name: "already native", raw: `C:\Users\x`, windows: true, want: `C:\Users\x`},
		{name: "windows off leaves drive path unchanged", raw: "/c/Users/x", windows: false, want: "/c/Users/x"},
		{name: "windows off leaves drive only unchanged", raw: "/c", windows: false, want: "/c"},
		{name: "empty", raw: "", windows: true, want: ""},
		{name: "single slash", raw: "/", windows: true, want: "/"},
		{name: "unc path", raw: "//server/share", windows: true, want: "//server/share"},
		{name: "wsl mount", raw: "/mnt/c/Users/x", windows: true, want: "/mnt/c/Users/x"},
		{name: "two letter name", raw: "/cd", windows: true, want: "/cd"},
		{name: "drive colon", raw: "/c:", windows: true, want: "/c:"},
		{name: "digit instead of letter", raw: "/1/x", windows: true, want: "/1/x"},
		{name: "non ascii after slash", raw: "/\u00e9/x", windows: true, want: "/\u00e9/x"},
		{name: "relative path", raw: "relative/path", windows: true, want: "relative/path"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := translateMSYSPath(tc.raw, tc.windows); got != tc.want {
				t.Fatalf("translateMSYSPath(%q, %v) = %q, want %q", tc.raw, tc.windows, got, tc.want)
			}
		})
	}
}

func TestTranslateMSYSToolInput(t *testing.T) {
	tests := []struct {
		name    string
		tool    string
		windows bool
		input   map[string]any
		want    map[string]any
	}{
		{
			name:    "read translates path only",
			tool:    "read",
			windows: true,
			input:   map[string]any{"path": "/c/Users/x/file.txt", "offset": 10, "line_numbers": true},
			want:    map[string]any{"path": `C:\Users\x\file.txt`, "offset": 10, "line_numbers": true},
		},
		{
			name:    "glob translates path but not pattern",
			tool:    "glob",
			windows: true,
			input:   map[string]any{"path": "/d/work", "pattern": "/c/**/*.go"},
			want:    map[string]any{"path": `D:\work`, "pattern": "/c/**/*.go"},
		},
		{
			name:    "grep translates path but not pattern glob or type",
			tool:    "grep",
			windows: true,
			input:   map[string]any{"path": "/e/src", "pattern": "/c/x", "glob": "/c/*.go", "type": "go"},
			want:    map[string]any{"path": `E:\src`, "pattern": "/c/x", "glob": "/c/*.go", "type": "go"},
		},
		{
			name:    "mutate translates path from and to",
			tool:    "mutate",
			windows: true,
			input: map[string]any{"operations": []any{
				map[string]any{
					"type":           "move",
					"from":           "/c/a.txt",
					"to":             "/d/b.txt",
					"content":        "/c/keep",
					"old_string":     "/c/keep",
					"new_string":     "/c/keep",
					"assert_present": []any{"/c/keep"},
				},
				map[string]any{"type": "write", "path": "/e/new.txt"},
				"opaque",
				map[string]any{"type": "delete_file", "path": 7},
			}},
			want: map[string]any{"operations": []any{
				map[string]any{
					"type":           "move",
					"from":           `C:\a.txt`,
					"to":             `D:\b.txt`,
					"content":        "/c/keep",
					"old_string":     "/c/keep",
					"new_string":     "/c/keep",
					"assert_present": []any{"/c/keep"},
				},
				map[string]any{"type": "write", "path": `E:\new.txt`},
				"opaque",
				map[string]any{"type": "delete_file", "path": 7},
			}},
		},
		{
			name:    "bash is untouched",
			tool:    "bash",
			windows: true,
			input:   map[string]any{"command": "cat /c/foo", "cwd": "/c/Users"},
			want:    map[string]any{"command": "cat /c/foo", "cwd": "/c/Users"},
		},
		{
			name:    "unknown tool is untouched",
			tool:    "custom_tool",
			windows: true,
			input:   map[string]any{"path": "/c/foo"},
			want:    map[string]any{"path": "/c/foo"},
		},
		{
			name:    "read with non string path is untouched",
			tool:    "read",
			windows: true,
			input:   map[string]any{"path": true},
			want:    map[string]any{"path": true},
		},
		{
			name:    "mutate without operations list is untouched",
			tool:    "mutate",
			windows: true,
			input:   map[string]any{"operations": "nope"},
			want:    map[string]any{"operations": "nope"},
		},
		{
			name:    "windows off leaves read path unchanged",
			tool:    "read",
			windows: false,
			input:   map[string]any{"path": "/c/Users/x"},
			want:    map[string]any{"path": "/c/Users/x"},
		},
		{
			name:    "windows off leaves mutate paths unchanged",
			tool:    "mutate",
			windows: false,
			input: map[string]any{"operations": []any{
				map[string]any{"type": "move", "from": "/c/a.txt", "to": "/d/b.txt"},
			}},
			want: map[string]any{"operations": []any{
				map[string]any{"type": "move", "from": "/c/a.txt", "to": "/d/b.txt"},
			}},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			translateMSYSToolInput(tc.tool, tc.input, tc.windows)
			if !reflect.DeepEqual(tc.input, tc.want) {
				t.Fatalf("translateMSYSToolInput(%q) = %#v, want %#v", tc.tool, tc.input, tc.want)
			}
		})
	}
}

func requireWindows(t *testing.T) {
	t.Helper()
	if runtime.GOOS != "windows" {
		t.Skip("MSYS input translation applies only on Windows")
	}
}

// msysDrivePath encodes a native drive-letter path as the MSYS form a Windows
// shell user would type, for example C:\Users\x becomes /c/Users/x.
func msysDrivePath(t *testing.T, native string) string {
	t.Helper()
	if len(native) < 3 || native[1] != ':' {
		t.Fatalf("test path %q is not a drive-letter path", native)
	}
	return "/" + strings.ToLower(native[:1]) + filepath.ToSlash(native[2:])
}

// nativeUpperDrive returns the native path with an uppercased drive letter, the
// form translated MSYS input resolves to.
func nativeUpperDrive(t *testing.T, native string) string {
	t.Helper()
	if len(native) < 3 || native[1] != ':' {
		t.Fatalf("test path %q is not a drive-letter path", native)
	}
	return strings.ToUpper(native[:1]) + native[1:]
}

func TestValidateToolInput_MSYSWindowsFields(t *testing.T) {
	requireWindows(t)
	workDir := t.TempDir()
	policy := NewPathPolicy(workDir, config.PathsConfig{})
	first := filepath.Join(t.TempDir(), "first.txt")
	second := filepath.Join(t.TempDir(), "second.txt")
	wantFirst := nativeUpperDrive(t, first)
	wantSecond := nativeUpperDrive(t, second)
	rawFirst := msysDrivePath(t, first)
	rawSecond := msysDrivePath(t, second)

	for _, toolName := range []string{"read", "glob", "grep"} {
		t.Run(toolName, func(t *testing.T) {
			input := map[string]any{"path": rawFirst, "pattern": rawFirst, "glob": rawFirst}
			normalized, err := policy.ValidateToolInput(toolName, input)
			if err != nil {
				t.Fatalf("ValidateToolInput(%s) error = %v", toolName, err)
			}
			if got := normalized["path"]; got != wantFirst {
				t.Fatalf("path = %v, want %q", got, wantFirst)
			}
			if got := normalized["pattern"]; got != rawFirst {
				t.Fatalf("pattern = %v, want untouched %q", got, rawFirst)
			}
			if got := normalized["glob"]; got != rawFirst {
				t.Fatalf("glob = %v, want untouched %q", got, rawFirst)
			}
			if got := input["path"]; got != rawFirst {
				t.Fatalf("caller path = %v, want untouched %q", got, rawFirst)
			}
		})
	}

	t.Run("mutate", func(t *testing.T) {
		input := map[string]any{"operations": []any{
			map[string]any{"type": "write", "path": rawFirst, "content": rawFirst, "old_string": rawFirst},
			map[string]any{"type": "move", "from": rawFirst, "to": rawSecond},
			"opaque",
			map[string]any{"type": "delete_file", "path": 9},
		}}
		normalized, err := policy.ValidateToolInput("mutate", input)
		if err != nil {
			t.Fatalf("ValidateToolInput(mutate) error = %v", err)
		}
		ops, ok := normalized["operations"].([]any)
		if !ok || len(ops) != 4 {
			t.Fatalf("operations = %#v, want four entries", normalized["operations"])
		}
		write := ops[0].(map[string]any)
		if got := write["path"]; got != wantFirst {
			t.Fatalf("write path = %v, want %q", got, wantFirst)
		}
		if got := write["content"]; got != rawFirst {
			t.Fatalf("content = %v, want untouched %q", got, rawFirst)
		}
		if got := write["old_string"]; got != rawFirst {
			t.Fatalf("old_string = %v, want untouched %q", got, rawFirst)
		}
		move := ops[1].(map[string]any)
		if got := move["from"]; got != wantFirst {
			t.Fatalf("move from = %v, want %q", got, wantFirst)
		}
		if got := move["to"]; got != wantSecond {
			t.Fatalf("move to = %v, want %q", got, wantSecond)
		}
		if ops[2] != "opaque" {
			t.Fatalf("non-object operation = %#v, want untouched", ops[2])
		}
		if got := ops[3].(map[string]any)["path"]; got != 9 {
			t.Fatalf("non-string path = %v, want untouched 9", got)
		}
		origOps := input["operations"].([]any)
		if got := origOps[0].(map[string]any)["path"]; got != rawFirst {
			t.Fatalf("caller path = %v, want untouched %q", got, rawFirst)
		}
	})
}

func TestNormalizeExecutionInput_MSYSOutsideRootPromptsNativePath(t *testing.T) {
	requireWindows(t)
	workDir := t.TempDir()
	outside := filepath.Join(t.TempDir(), "created.txt")
	rawOutside := msysDrivePath(t, outside)
	wantOutside := nativeUpperDrive(t, outside)

	approver := &mockApprover{response: ApprovalResponse{Allow: true}}
	var handlerInput map[string]any
	reg := NewRegistry(ToolDef{
		Name: "mutate",
		Handler: func(_ context.Context, input map[string]any) (any, error) {
			handlerInput = input
			return nil, nil
		},
	})
	executor := NewExecutor(reg, rootOnlyConfig(), approver, workDir, "", &testSandbox{})
	input := map[string]any{"operations": []any{
		map[string]any{"type": "create", "path": rawOutside, "content": "x"},
	}}
	if _, err := executor.Execute(context.Background(), "mutate", "", input); err != nil {
		t.Fatalf("Execute() error = %v, want nil after approval", err)
	}
	if !approver.called {
		t.Fatal("approver.RequestApproval() was not called, want an outside-root prompt")
	}
	if got := approver.lastReq.Path.DeniedPath; got != wantOutside {
		t.Fatalf("req.DeniedPath = %q, want native %q", got, wantOutside)
	}
	if handlerInput == nil {
		t.Fatal("handler input = nil, want the approved call")
	}
	ops := handlerInput["operations"].([]any)
	if got := ops[0].(map[string]any)["path"]; got != wantOutside {
		t.Fatalf("handler path = %v, want native %q", got, wantOutside)
	}
	if got := input["operations"].([]any)[0].(map[string]any)["path"]; got != rawOutside {
		t.Fatalf("caller path = %v, want untouched %q", got, rawOutside)
	}
}
