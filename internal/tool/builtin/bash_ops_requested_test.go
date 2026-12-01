package builtin

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/luispabon/steiner/internal/config"
	"github.com/luispabon/steiner/internal/diagnostics"
	"github.com/luispabon/steiner/internal/tool"
)

// bashTransferLabelSet is every label bashOpsRequested may return.
var bashTransferLabelSet = []string{"cp", "cp_recursive", "mv", "rm", "rm_recursive", "mkdir", "ln", "rsync", "git_mv"}

// TestBashOpsRequested pins the labels the splitter and classifier produce.
func TestBashOpsRequested(t *testing.T) {
	tests := []struct {
		name    string
		command string
		want    map[string]int
	}{
		{name: "plain cp", command: "cp a b", want: map[string]int{"cp": 1}},
		{name: "cp -r", command: "cp -r a b", want: map[string]int{"cp_recursive": 1}},
		{name: "cp -R", command: "cp -R a b", want: map[string]int{"cp_recursive": 1}},
		{name: "cp -a", command: "cp -a a b", want: map[string]int{"cp_recursive": 1}},
		{name: "cp -av cluster", command: "cp -av a b", want: map[string]int{"cp_recursive": 1}},
		{name: "cp --archive", command: "cp --archive a b", want: map[string]int{"cp_recursive": 1}},
		{name: "cp --recursive", command: "cp --recursive a b", want: map[string]int{"cp_recursive": 1}},
		{name: "cp -p is not recursive", command: "cp -p a b", want: map[string]int{"cp": 1}},
		{name: "cp -- stops flag scan", command: "cp -- -r x", want: map[string]int{"cp": 1}},
		{name: "rm -rf", command: "rm -rf d", want: map[string]int{"rm_recursive": 1}},
		{name: "rm file", command: "rm f", want: map[string]int{"rm": 1}},
		{name: "rm --recursive", command: "rm --recursive d", want: map[string]int{"rm_recursive": 1}},
		{name: "rm -- stops flag scan", command: "rm -- -r", want: map[string]int{"rm": 1}},
		{name: "and list", command: "mv a b && rm c", want: map[string]int{"mv": 1, "rm": 1}},
		{name: "semicolon list", command: "mkdir -p x; ln -s a b", want: map[string]int{"mkdir": 1, "ln": 1}},
		{name: "git -C mv", command: "cd x && git -C y mv a b", want: map[string]int{"git_mv": 1}},
		{name: "git -c mv", command: "git -c user.name=x mv a b", want: map[string]int{"git_mv": 1}},
		{name: "git status", command: "git status", want: map[string]int{}},
		{name: "rsync", command: "rsync -a src/ dst/", want: map[string]int{"rsync": 1}},
		{name: "pipe to xargs counts nothing", command: "ls | xargs rm", want: map[string]int{}},
		{name: "sudo prefix", command: "sudo cp a b", want: map[string]int{"cp": 1}},
		{name: "env with assignment", command: "env FOO=1 mv a b", want: map[string]int{"mv": 1}},
		{name: "leading assignment", command: "FOO=1 cp a b", want: map[string]int{"cp": 1}},
		{name: "absolute path", command: "/bin/cp a b", want: map[string]int{"cp": 1}},
		{name: "escaped name", command: `\cp a b`, want: map[string]int{"cp": 1}},
		{name: "quoted name", command: `"cp" a b`, want: map[string]int{"cp": 1}},
		{name: "subshell", command: "(cd x && mv a b)", want: map[string]int{"mv": 1}},
		{name: "if then", command: "if true; then mv a b; fi", want: map[string]int{"mv": 1}},
		{name: "braces", command: "{ mv a b; }", want: map[string]int{"mv": 1}},
		{name: "double quoted separator", command: `echo "a; mv b c"`, want: map[string]int{}},
		{name: "single quoted command text", command: `echo 'cp a b'`, want: map[string]int{}},
		{name: "escaped separator", command: `echo a\; mv b c`, want: map[string]int{}},
		{name: "escaped quote in double quotes", command: `echo "\"; mv a b"`, want: map[string]int{}},
		{name: "redirect after command", command: "cp a b > log 2>&1", want: map[string]int{"cp": 1}},
		{name: "redirect before command", command: "> log cp a b", want: map[string]int{"cp": 1}},
		{name: "fd redirect", command: "2>/dev/null rm f", want: map[string]int{"rm": 1}},
		{name: "ampersand redirect", command: "cp a b &> log", want: map[string]int{"cp": 1}},
		{name: "redirect without target", command: "cp a >", want: map[string]int{"cp": 1}},
		{name: "heredoc body skipped", command: "cat <<EOF > f\ncp a b\nEOF\nmv x y", want: map[string]int{"mv": 1}},
		{name: "heredoc dash with tab terminator", command: "cat <<-'EOF'\n\tcp a b\n\tEOF\nmv x y", want: map[string]int{"mv": 1}},
		{name: "heredoc unquoted delimiter", command: "cat <<EOF\nmv a b\nEOF", want: map[string]int{}},
		{name: "heredoc unterminated", command: "cat <<EOF\nmv a b", want: map[string]int{}},
		{name: "here string is not a heredoc", command: "cat <<< x\nmv a b", want: map[string]int{"mv": 1}},
		{name: "multiline", command: "mv a b\ncp -r c d", want: map[string]int{"mv": 1, "cp_recursive": 1}},
		{name: "escaped newline continues command", command: "cp \\\n-r a b", want: map[string]int{"cp_recursive": 1}},
		{name: "unterminated double quote keeps earlier commands", command: `mv a b; cp "x`, want: map[string]int{"mv": 1}},
		{name: "unterminated single quote drops open command", command: "mv a b\ncp 'x", want: map[string]int{"mv": 1}},
		{name: "variable command name not counted", command: "$CMD a b", want: map[string]int{}},
		{name: "bash -c not counted", command: `bash -c "mv a b"`, want: map[string]int{}},
		{name: "empty command", command: "", want: map[string]int{}},
		{name: "only separators", command: ";;|&", want: map[string]int{}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := bashOpsRequested(map[string]any{"command": tt.command})
			if got == nil {
				t.Fatal("bashOpsRequested() = nil, want a non-nil map")
			}
			assertOpCounts(t, got, tt.want)
		})
	}
}

// TestBashOpsRequestedNilInput checks that a command which is absent or not a
// string yields nil, so the record omits ops_requested.
func TestBashOpsRequestedNilInput(t *testing.T) {
	tests := []struct {
		name  string
		input map[string]any
	}{
		{name: "nil input", input: nil},
		{name: "command absent", input: map[string]any{}},
		{name: "command null", input: map[string]any{"command": nil}},
		{name: "command number", input: map[string]any{"command": 42}},
		{name: "command array", input: map[string]any{"command": []any{"cp a b"}}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := bashOpsRequested(tt.input); got != nil {
				t.Fatalf("bashOpsRequested() = %v, want nil", got)
			}
		})
	}
}

// FuzzBashOpsRequested checks the splitter never panics and returns only fixed
// labels. The seed corpus runs under go test.
func FuzzBashOpsRequested(f *testing.F) {
	for _, seed := range []string{
		"cp -r a b",
		"mv a b && rm -rf c",
		"cat <<-'EOF'\n\tmv a b\n\tEOF\ncp x y",
		"echo \"unterminated",
		"echo 'unterminated",
		"env A=1 sudo -u x git -C y mv a b",
		"cp a 2>&1 &> log >> f <<< x",
		"\\",
		"(((;;;|||&&&",
	} {
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, command string) {
		got := bashOpsRequested(map[string]any{"command": command})
		if got == nil {
			t.Fatal("bashOpsRequested() = nil for a string command")
		}
		for label := range got {
			if !slices.Contains(bashTransferLabelSet, label) {
				t.Errorf("label %q is not a fixed transfer label", label)
			}
		}
	})
}

// TestBashOpsRequestedToolStream checks that a bash record carries the transfer
// counts and that neither the command text nor the paths reach the stream.
func TestBashOpsRequestedToolStream(t *testing.T) {
	tests := []struct {
		name    string
		command string
		want    map[string]float64
		secrets []string
	}{
		{
			name:    "transfers",
			command: "cp secret-src.txt secret-dst.txt && rm -rf secret-dir",
			want:    map[string]float64{"cp": 1, "rm_recursive": 1},
			secrets: []string{"secret-src", "secret-dst", "secret-dir"},
		},
		{
			name:    "no transfers",
			command: "echo secret-text",
			want:    map[string]float64{},
			secrets: []string{"secret-text"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			root := t.TempDir()
			executor, diagDir := bashStreamExecutor(t, root)

			_, err := executor.Execute(context.Background(), "bash", "call-1", map[string]any{"command": tt.command})
			if err != nil {
				t.Fatalf("Execute() error = %v, want no error", err)
			}

			payload, line := readMutateRecord(t, diagDir)
			if got := payload["tool"]; got != "bash" {
				t.Errorf("payload[tool] = %v, want \"bash\"", got)
			}
			counts, ok := payload["ops_requested"].(map[string]any)
			if !ok {
				t.Fatalf("ops_requested = %v, want an object", payload["ops_requested"])
			}
			if len(counts) != len(tt.want) {
				t.Fatalf("ops_requested = %v, want %v", counts, tt.want)
			}
			for label, want := range tt.want {
				if counts[label] != want {
					t.Errorf("ops_requested = %v, want %v", counts, tt.want)
				}
			}

			for _, secret := range append(tt.secrets, root) {
				if strings.Contains(line, secret) {
					t.Errorf("tool record contains %q:\n%s", secret, line)
				}
			}
		})
	}
}

// bashStreamExecutor returns a bash executor whose tool stream writes to a fresh
// directory, which it also returns.
func bashStreamExecutor(t *testing.T, root string) (*tool.Executor, string) {
	t.Helper()
	diagDir := t.TempDir()
	writer, err := diagnostics.New(diagnostics.Options{Dir: diagDir, Streams: diagnostics.Streams{Tool: true}})
	if err != nil {
		t.Fatalf("diagnostics.New() error = %v", err)
	}
	t.Cleanup(func() { _ = writer.Close() })

	policy := tool.NewPathPolicy(root, config.PathsConfig{ProjectRootOnly: true})
	def := NewBashTool(Env{WorkDir: root, PathPolicy: &policy})
	executor := tool.NewExecutor(tool.NewRegistry(def), config.Config{Paths: config.PathsConfig{ProjectRootOnly: true}}, nil, root, "", tool.Unsandboxed{})
	executor.WithDiagnostics(writer)
	return executor, diagDir
}
