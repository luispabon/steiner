package provider

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"
)

func claudeSubLookPathOK(string) (string, error) { return "/usr/local/bin/claude", nil }

func claudeSubFixedRunner(version, auth string) claudeSubRunner {
	return func(_ context.Context, _ string, args ...string) ([]byte, error) {
		switch {
		case len(args) == 1 && args[0] == "--version":
			return []byte(version), nil
		case len(args) == 2 && args[0] == "auth" && args[1] == "status":
			return []byte(auth), nil
		default:
			return nil, errors.New("unexpected args: " + strings.Join(args, " "))
		}
	}
}

func TestClaudeSubLocateCLI(t *testing.T) {
	const authOK = `{"loggedIn":true,"authMethod":"claude.ai","apiProvider":"firstParty","subscriptionType":"pro"}`
	tests := []struct {
		name     string
		lookPath func(string) (string, error)
		run      claudeSubRunner
		version  string
		auth     string
		wantErr  string
		wantPath string
		wantVer  string
	}{
		{name: "missing CLI", lookPath: func(string) (string, error) { return "", errors.New("executable file not found in $PATH") }, wantErr: "claude CLI not found on PATH: install Claude Code, then run `claude auth login`"},
		{name: "version below minimum", version: "2.1.200 (Claude Code)", wantErr: "claude CLI 2.1.200 is too old: claude_subscription needs 2.1.299 or newer (run `claude update`)"},
		{name: "version just below minimum", version: "2.1.298 (Claude Code)", wantErr: "claude CLI 2.1.298 is too old: claude_subscription needs 2.1.299 or newer (run `claude update`)"},
		{name: "version equal to minimum", version: "2.1.299 (Claude Code)", auth: authOK, wantPath: "/usr/local/bin/claude", wantVer: "2.1.299"},
		{name: "version above minimum", version: "2.2.0", auth: authOK, wantPath: "/usr/local/bin/claude", wantVer: "2.2.0"},
		{name: "version unparsable", version: "unknown build", wantErr: "could not parse claude CLI version"},
		{name: "version command fails", run: func(context.Context, string, ...string) ([]byte, error) { return nil, errors.New("boom") }, wantErr: "run claude --version"},
		{name: "auth status command fails", run: func(_ context.Context, _ string, args ...string) ([]byte, error) {
			if args[0] == "--version" {
				return []byte("2.1.299"), nil
			}
			return nil, errors.New("auth boom")
		}, wantErr: "run claude auth status"},
		{name: "not signed in", version: "2.1.299", run: func(_ context.Context, _ string, args ...string) ([]byte, error) {
			if args[0] == "--version" {
				return []byte("2.1.299"), nil
			}
			return []byte(`{"loggedIn":false}`), claudeSubTestExitError{code: 1}
		}, wantErr: "claude CLI is signed out: run `claude auth login --claudeai` in a terminal"},
		{name: "API key auth", version: "2.1.299", auth: `{"loggedIn":true,"authMethod":"api_key","apiProvider":"firstParty"}`, wantErr: "claude CLI is signed in with api_key/firstParty, not a Claude subscription: use the anthropic provider with an API key instead, or run `claude auth login --claudeai`"},
		{name: "bedrock api provider", version: "2.1.299", auth: `{"loggedIn":true,"authMethod":"claude.ai","apiProvider":"bedrock"}`, wantErr: "claude CLI is signed in with claude.ai/bedrock, not a Claude subscription: use the anthropic provider with an API key instead, or run `claude auth login --claudeai`"},
		{name: "auth status not json", version: "2.1.299", auth: "not json", wantErr: "parse claude auth status"},
		{name: "valid claude.ai firstParty login", version: "2.3.10", auth: authOK, wantPath: "/usr/local/bin/claude", wantVer: "2.3.10"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			lookPath := tc.lookPath
			if lookPath == nil {
				lookPath = claudeSubLookPathOK
			}
			run := tc.run
			if run == nil {
				run = claudeSubFixedRunner(tc.version, tc.auth)
			}
			cli, err := locateClaudeSubCLI(context.Background(), lookPath, run)
			if tc.wantErr == "" {
				if err != nil {
					t.Fatalf("locateClaudeSubCLI() error = %v, want nil", err)
				}
				if cli.Path != tc.wantPath || cli.Version != tc.wantVer {
					t.Errorf("locateClaudeSubCLI() = %+v, want path %q version %q", cli, tc.wantPath, tc.wantVer)
				}
				return
			}
			if err == nil {
				t.Fatalf("locateClaudeSubCLI() error = nil, want substring %q", tc.wantErr)
			}
			if !strings.Contains(err.Error(), tc.wantErr) {
				t.Errorf("locateClaudeSubCLI() error = %q, want substring %q", err.Error(), tc.wantErr)
			}
		})
	}
}

type claudeSubTestExitError struct{ code int }

func (e claudeSubTestExitError) Error() string { return "exit status" }
func (e claudeSubTestExitError) ExitCode() int { return e.code }

func TestClaudeSubSignedOutExitOneKeepsStdout(t *testing.T) {
	const signedOut = `{"loggedIn":false}`
	run := func(_ context.Context, _ string, args ...string) ([]byte, error) {
		if len(args) == 1 {
			return []byte("2.1.299"), nil
		}
		return []byte(signedOut), claudeSubTestExitError{code: 1}
	}
	_, err := locateClaudeSubCLI(context.Background(), claudeSubLookPathOK, run)
	if !errors.Is(err, errClaudeSubSignedOut) {
		t.Fatalf("locateClaudeSubCLI() = %v, want signed-out error", err)
	}
	if err.Error() != errClaudeSubSignedOut.Error() {
		t.Fatalf("signed-out error = %q, want bounded actionable message", err)
	}
}

func TestClaudeSubAuthStatusDoesNotGuessSignedOut(t *testing.T) {
	tests := []struct {
		name string
		out  []byte
		err  error
	}{
		{name: "missing boolean", out: []byte(`{}`)},
		{name: "malformed boolean", out: []byte(`{"loggedIn":"false"}`)},
		{name: "timeout", out: []byte(`{"loggedIn":false}`), err: context.DeadlineExceeded},
		{name: "unrelated error", out: []byte(`{"loggedIn":false}`), err: errors.New("permission denied")},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if err := claudeSubFreshAuthStatus(tc.out, tc.err); errors.Is(err, errClaudeSubSignedOut) {
				t.Fatalf("claudeSubFreshAuthStatus() = %v, must not classify signed out", err)
			}
		})
	}
}

func TestClaudeSubFreshAuthStatusAcceptsExitOneSignedOut(t *testing.T) {
	if err := claudeSubFreshAuthStatus([]byte(`{"loggedIn":false}`), claudeSubTestExitError{code: 1}); !errors.Is(err, errClaudeSubSignedOut) {
		t.Fatalf("claudeSubFreshAuthStatus() = %v, want signed-out error", err)
	}
}

func TestClaudeSubFreshAuthStatusExitZeroFalseIsSignedOut(t *testing.T) {
	if err := claudeSubFreshAuthStatus([]byte(`{"loggedIn":false}`), nil); !errors.Is(err, errClaudeSubSignedOut) {
		t.Fatalf("claudeSubFreshAuthStatus() = %v, want signed-out error", err)
	}
}

func TestClaudeSubChildEnv(t *testing.T) {
	base := []string{"PATH=/usr/bin:/bin", "ANTHROPIC_API_KEY=sk-secret", "ANTHROPIC_AUTH_TOKEN=auth-token", "CLAUDE_CODE_OAUTH_TOKEN=oauth-token", "CLAUDE_CODE_ENTRYPOINT=cli", "HOME=/home/user"}
	want := []string{"PATH=/usr/bin:/bin", "HOME=/home/user", "CLAUDE_CODE_DISABLE_FAST_MODE=1", "CLAUDE_CODE_RETRY_WATCHDOG=0", "MAX_MCP_OUTPUT_TOKENS=32768", "CLAUDE_CODE_DISABLE_AUTO_MEMORY=1", "CLAUDE_CODE_DISABLE_CLAUDE_MDS=1", "CLAUDE_CODE_SILENT_TURN_REMINDER=0", "CLAUDE_CODE_TOTAL_TOKENS_REMINDER=off", "CLAUDE_CODE_TODO_REMINDER_MODE=off", "CLAUDE_CODE_DISABLE_GIT_INSTRUCTIONS=1", "CLAUDE_CODE_DISABLE_FILE_MENTIONS=1"}
	if got := claudeSubChildEnv(base, 65536); !reflect.DeepEqual(got, want) {
		t.Fatalf("claudeSubChildEnv() = %#v, want %#v", got, want)
	}
	for _, kv := range claudeSubChildEnv(base, 65536) {
		key, _, _ := strings.Cut(kv, "=")
		if _, leaked := claudeSubStrippedEnvKeys[key]; leaked {
			t.Errorf("stripped env key %q still present in child env", key)
		}
	}
	for _, tc := range []struct {
		budget int
		want   string
	}{
		{65536, "MAX_MCP_OUTPUT_TOKENS=32768"},
		{10000, "MAX_MCP_OUTPUT_TOKENS=25000"},
		{200000, "MAX_MCP_OUTPUT_TOKENS=100000"},
	} {
		env := claudeSubChildEnv(nil, tc.budget)
		if got, _ := claudeSubEnvValue(env, "MAX_MCP_OUTPUT_TOKENS"); "MAX_MCP_OUTPUT_TOKENS="+got != tc.want {
			t.Errorf("claudeSubChildEnv(nil, %d) MAX_MCP_OUTPUT_TOKENS entry = %q, want %q", tc.budget, "MAX_MCP_OUTPUT_TOKENS="+got, tc.want)
		}
	}
}

func TestClaudeSubChildEnvFold(t *testing.T) {
	tests := []struct {
		name     string
		base     []string
		foldCase bool
		want     []string
	}{
		{
			name:     "exact mode strips exact names",
			base:     []string{"PATH=/bin", "ANTHROPIC_API_KEY=sk-1", "CLAUDE_CODE_ENTRYPOINT=cli"},
			foldCase: false,
			want:     []string{"PATH=/bin", "CLAUDE_CODE_DISABLE_FAST_MODE=1", "CLAUDE_CODE_RETRY_WATCHDOG=0", "MAX_MCP_OUTPUT_TOKENS=32768", "CLAUDE_CODE_DISABLE_AUTO_MEMORY=1", "CLAUDE_CODE_DISABLE_CLAUDE_MDS=1", "CLAUDE_CODE_SILENT_TURN_REMINDER=0", "CLAUDE_CODE_TOTAL_TOKENS_REMINDER=off", "CLAUDE_CODE_TODO_REMINDER_MODE=off", "CLAUDE_CODE_DISABLE_GIT_INSTRUCTIONS=1", "CLAUDE_CODE_DISABLE_FILE_MENTIONS=1"},
		},
		{
			name:     "exact mode keeps case variants",
			base:     []string{"Anthropic_Api_Key=sk-1", "anthropic_auth_token=t-1", "Max_Mcp_Output_Tokens=7"},
			foldCase: false,
			want:     []string{"Anthropic_Api_Key=sk-1", "anthropic_auth_token=t-1", "Max_Mcp_Output_Tokens=7", "CLAUDE_CODE_DISABLE_FAST_MODE=1", "CLAUDE_CODE_RETRY_WATCHDOG=0", "MAX_MCP_OUTPUT_TOKENS=32768", "CLAUDE_CODE_DISABLE_AUTO_MEMORY=1", "CLAUDE_CODE_DISABLE_CLAUDE_MDS=1", "CLAUDE_CODE_SILENT_TURN_REMINDER=0", "CLAUDE_CODE_TOTAL_TOKENS_REMINDER=off", "CLAUDE_CODE_TODO_REMINDER_MODE=off", "CLAUDE_CODE_DISABLE_GIT_INSTRUCTIONS=1", "CLAUDE_CODE_DISABLE_FILE_MENTIONS=1"},
		},
		{
			name:     "exact mode replaces forced names exactly",
			base:     []string{"CLAUDE_CODE_DISABLE_FAST_MODE=0", "claude_code_retry_watchdog=0", "HOME=/h"},
			foldCase: false,
			want:     []string{"claude_code_retry_watchdog=0", "HOME=/h", "CLAUDE_CODE_DISABLE_FAST_MODE=1", "CLAUDE_CODE_RETRY_WATCHDOG=0", "MAX_MCP_OUTPUT_TOKENS=32768", "CLAUDE_CODE_DISABLE_AUTO_MEMORY=1", "CLAUDE_CODE_DISABLE_CLAUDE_MDS=1", "CLAUDE_CODE_SILENT_TURN_REMINDER=0", "CLAUDE_CODE_TOTAL_TOKENS_REMINDER=off", "CLAUDE_CODE_TODO_REMINDER_MODE=off", "CLAUDE_CODE_DISABLE_GIT_INSTRUCTIONS=1", "CLAUDE_CODE_DISABLE_FILE_MENTIONS=1"},
		},
		{
			name:     "exact mode replaces an inherited retry watchdog",
			base:     []string{"HOME=/h", "CLAUDE_CODE_RETRY_WATCHDOG=1"},
			foldCase: false,
			want:     []string{"HOME=/h", "CLAUDE_CODE_DISABLE_FAST_MODE=1", "CLAUDE_CODE_RETRY_WATCHDOG=0", "MAX_MCP_OUTPUT_TOKENS=32768", "CLAUDE_CODE_DISABLE_AUTO_MEMORY=1", "CLAUDE_CODE_DISABLE_CLAUDE_MDS=1", "CLAUDE_CODE_SILENT_TURN_REMINDER=0", "CLAUDE_CODE_TOTAL_TOKENS_REMINDER=off", "CLAUDE_CODE_TODO_REMINDER_MODE=off", "CLAUDE_CODE_DISABLE_GIT_INSTRUCTIONS=1", "CLAUDE_CODE_DISABLE_FILE_MENTIONS=1"},
		},
		{
			name:     "fold mode strips every case variant",
			base:     []string{"PATH=/bin", "anthropic_api_key=sk-1", "Anthropic_Auth_Token=t-1", "claude_code_oauth_token=o-1", "Claude_Code_Entrypoint=cli"},
			foldCase: true,
			want:     []string{"PATH=/bin", "CLAUDE_CODE_DISABLE_FAST_MODE=1", "CLAUDE_CODE_RETRY_WATCHDOG=0", "MAX_MCP_OUTPUT_TOKENS=32768", "CLAUDE_CODE_DISABLE_AUTO_MEMORY=1", "CLAUDE_CODE_DISABLE_CLAUDE_MDS=1", "CLAUDE_CODE_SILENT_TURN_REMINDER=0", "CLAUDE_CODE_TOTAL_TOKENS_REMINDER=off", "CLAUDE_CODE_TODO_REMINDER_MODE=off", "CLAUDE_CODE_DISABLE_GIT_INSTRUCTIONS=1", "CLAUDE_CODE_DISABLE_FILE_MENTIONS=1"},
		},
		{
			name:     "exact mode replaces launch names exactly",
			base:     []string{"CLAUDE_CODE_DISABLE_AUTO_MEMORY=0", "claude_code_disable_claude_mds=0", "HOME=/h"},
			foldCase: false,
			want:     []string{"claude_code_disable_claude_mds=0", "HOME=/h", "CLAUDE_CODE_DISABLE_FAST_MODE=1", "CLAUDE_CODE_RETRY_WATCHDOG=0", "MAX_MCP_OUTPUT_TOKENS=32768", "CLAUDE_CODE_DISABLE_AUTO_MEMORY=1", "CLAUDE_CODE_DISABLE_CLAUDE_MDS=1", "CLAUDE_CODE_SILENT_TURN_REMINDER=0", "CLAUDE_CODE_TOTAL_TOKENS_REMINDER=off", "CLAUDE_CODE_TODO_REMINDER_MODE=off", "CLAUDE_CODE_DISABLE_GIT_INSTRUCTIONS=1", "CLAUDE_CODE_DISABLE_FILE_MENTIONS=1"},
		},
		{
			name:     "fold mode replaces launch names in any case",
			base:     []string{"PATH=/bin", "claude_code_disable_auto_memory=0", "Claude_Code_Todo_Reminder_Mode=on", "claude_code_silent_turn_reminder=1"},
			foldCase: true,
			want:     []string{"PATH=/bin", "CLAUDE_CODE_DISABLE_FAST_MODE=1", "CLAUDE_CODE_RETRY_WATCHDOG=0", "MAX_MCP_OUTPUT_TOKENS=32768", "CLAUDE_CODE_DISABLE_AUTO_MEMORY=1", "CLAUDE_CODE_DISABLE_CLAUDE_MDS=1", "CLAUDE_CODE_SILENT_TURN_REMINDER=0", "CLAUDE_CODE_TOTAL_TOKENS_REMINDER=off", "CLAUDE_CODE_TODO_REMINDER_MODE=off", "CLAUDE_CODE_DISABLE_GIT_INSTRUCTIONS=1", "CLAUDE_CODE_DISABLE_FILE_MENTIONS=1"},
		},
		{
			name:     "exact mode replaces an inherited file mentions gate",
			base:     []string{"HOME=/h", "CLAUDE_CODE_DISABLE_FILE_MENTIONS=0"},
			foldCase: false,
			want:     []string{"HOME=/h", "CLAUDE_CODE_DISABLE_FAST_MODE=1", "CLAUDE_CODE_RETRY_WATCHDOG=0", "MAX_MCP_OUTPUT_TOKENS=32768", "CLAUDE_CODE_DISABLE_AUTO_MEMORY=1", "CLAUDE_CODE_DISABLE_CLAUDE_MDS=1", "CLAUDE_CODE_SILENT_TURN_REMINDER=0", "CLAUDE_CODE_TOTAL_TOKENS_REMINDER=off", "CLAUDE_CODE_TODO_REMINDER_MODE=off", "CLAUDE_CODE_DISABLE_GIT_INSTRUCTIONS=1", "CLAUDE_CODE_DISABLE_FILE_MENTIONS=1"},
		},
		{
			name:     "fold mode replaces an inherited file mentions gate",
			base:     []string{"PATH=/bin", "claude_code_disable_file_mentions=0"},
			foldCase: true,
			want:     []string{"PATH=/bin", "CLAUDE_CODE_DISABLE_FAST_MODE=1", "CLAUDE_CODE_RETRY_WATCHDOG=0", "MAX_MCP_OUTPUT_TOKENS=32768", "CLAUDE_CODE_DISABLE_AUTO_MEMORY=1", "CLAUDE_CODE_DISABLE_CLAUDE_MDS=1", "CLAUDE_CODE_SILENT_TURN_REMINDER=0", "CLAUDE_CODE_TOTAL_TOKENS_REMINDER=off", "CLAUDE_CODE_TODO_REMINDER_MODE=off", "CLAUDE_CODE_DISABLE_GIT_INSTRUCTIONS=1", "CLAUDE_CODE_DISABLE_FILE_MENTIONS=1"},
		},
		{
			name:     "fold mode replaces forced names in any case",
			base:     []string{"claude_code_disable_fast_mode=0", "Claude_Code_Retry_Watchdog=0", "max_mcp_output_tokens=1", "HOME=/h"},
			foldCase: true,
			want:     []string{"HOME=/h", "CLAUDE_CODE_DISABLE_FAST_MODE=1", "CLAUDE_CODE_RETRY_WATCHDOG=0", "MAX_MCP_OUTPUT_TOKENS=32768", "CLAUDE_CODE_DISABLE_AUTO_MEMORY=1", "CLAUDE_CODE_DISABLE_CLAUDE_MDS=1", "CLAUDE_CODE_SILENT_TURN_REMINDER=0", "CLAUDE_CODE_TOTAL_TOKENS_REMINDER=off", "CLAUDE_CODE_TODO_REMINDER_MODE=off", "CLAUDE_CODE_DISABLE_GIT_INSTRUCTIONS=1", "CLAUDE_CODE_DISABLE_FILE_MENTIONS=1"},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := claudeSubChildEnvFold(tc.base, 65536, tc.foldCase); !reflect.DeepEqual(got, tc.want) {
				t.Errorf("claudeSubChildEnvFold() = %#v, want %#v", got, tc.want)
			}
		})
	}
}

func TestClaudeSubMaxMCPOutputTokens(t *testing.T) {
	tests := []struct {
		name  string
		bytes int
		want  int
	}{
		{"default 65536", 65536, 32768},
		{"small 10000 floors", 10000, 25000},
		{"large 200000", 200000, 100000},
		{"zero floors", 0, 25000},
		{"just below floor", 49998, 25000},
		{"at floor", 49999, 25000},
		{"floor plus one", 50000, 25000},
		{"first above floor", 50002, 25001},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := claudeSubMaxMCPOutputTokens(tc.bytes); got != tc.want {
				t.Errorf("claudeSubMaxMCPOutputTokens(%d) = %d, want %d", tc.bytes, got, tc.want)
			}
		})
	}
}

func TestClaudeSubArgs(t *testing.T) {
	base := []string{"-p", "--input-format", "stream-json", "--output-format", "stream-json", "--verbose", "--include-partial-messages", "--model", "claude-haiku-5-5", "--tools", "", "--strict-mcp-config", "--setting-sources=", "--disable-slash-commands", "--no-session-persistence", "--settings", `{"autoCompactEnabled":false,"fastMode":false}`, "--permission-mode", "dontAsk"}
	adaptive := []string{"--thinking", "adaptive", "--thinking-display", "summarized"}
	withBase := func(extra ...string) []string {
		out := make([]string, 0, len(base)+len(extra))
		out = append(out, base...)
		return append(out, extra...)
	}
	tests := []struct {
		name string
		opts claudeSubSpawnOptions
		want []string
	}{
		{
			name: "mcp, system prompt, adaptive thinking and effort",
			opts: claudeSubSpawnOptions{Model: "claude-haiku-5-5", Effort: "high", SystemPromptFile: "/tmp/session/system.md", MCPConfigFile: "/tmp/session/mcp.json"},
			want: withBase("--mcp-config", "/tmp/session/mcp.json", "--allowedTools", "mcp__steiner__*", "--system-prompt-file", "/tmp/session/system.md", "--thinking", "adaptive", "--thinking-display", "summarized", "--effort", "high"),
		},
		{
			name: "mcp only, default thinking, effort medium",
			opts: claudeSubSpawnOptions{Model: "claude-haiku-5-5", Effort: "medium", MCPConfigFile: "/tmp/mcp.json"},
			want: withBase("--mcp-config", "/tmp/mcp.json", "--allowedTools", "mcp__steiner__*", "--thinking", "adaptive", "--thinking-display", "summarized", "--effort", "medium"),
		},
		{
			name: "system prompt only",
			opts: claudeSubSpawnOptions{Model: "claude-haiku-5-5", SystemPromptFile: "/tmp/system.md"},
			want: withBase(append([]string{"--system-prompt-file", "/tmp/system.md"}, adaptive...)...),
		},
		{
			name: "thinking disabled, no effort",
			opts: claudeSubSpawnOptions{Model: "claude-haiku-5-5", ThinkingDisabled: true},
			want: withBase("--thinking", "disabled"),
		},
		{name: "invalid effort omitted", opts: claudeSubSpawnOptions{Model: "claude-haiku-5-5", Effort: "turbo"}, want: withBase(adaptive...)},
		{name: "effort none disables thinking", opts: claudeSubSpawnOptions{Model: "claude-haiku-5-5", Effort: "none"}, want: withBase("--thinking", "disabled")},
		{name: "effort none with explicit thinking disabled", opts: claudeSubSpawnOptions{Model: "claude-haiku-5-5", Effort: "NONE", ThinkingDisabled: true}, want: withBase("--thinking", "disabled")},
		{name: "thinking disabled with valid effort", opts: claudeSubSpawnOptions{Model: "claude-haiku-5-5", Effort: "low", ThinkingDisabled: true}, want: withBase("--thinking", "disabled", "--effort", "low")},
		{name: "model only", opts: claudeSubSpawnOptions{Model: "claude-haiku-5-5"}, want: withBase(adaptive...)},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := claudeSubArgs(tc.opts); !reflect.DeepEqual(got, tc.want) {
				t.Errorf("claudeSubArgs() = %#v, want %#v", got, tc.want)
			}
		})
	}
}

// TestClaudeSubArgsPersistAndResume checks D4 and the restore flags. Only a
// persisting process omits --no-session-persistence, and a restore adds
// --resume, --resume-session-at and, when forking, --fork-session.
func TestClaudeSubArgsPersistAndResume(t *testing.T) {
	tests := []struct {
		name          string
		opts          claudeSubSpawnOptions
		wantNoPersist bool
		wantResume    string
		wantAt        string
		wantFork      bool
	}{
		{name: "default is ephemeral", opts: claudeSubSpawnOptions{Model: "m"}, wantNoPersist: true},
		{name: "parent persists", opts: claudeSubSpawnOptions{Model: "m", Persist: true}},
		{name: "restore", opts: claudeSubSpawnOptions{Model: "m", Persist: true, Resume: claudeSubResume{SessionID: "sess-1", AtUUID: "u-final"}}, wantResume: "sess-1", wantAt: "u-final"},
		{name: "fork", opts: claudeSubSpawnOptions{Model: "m", Persist: true, Resume: claudeSubResume{SessionID: "sess-1", AtUUID: "u-final", Fork: true}}, wantResume: "sess-1", wantAt: "u-final", wantFork: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			args := claudeSubArgs(tt.opts)
			if got := claudeSubHasArg(args, "--no-session-persistence"); got != tt.wantNoPersist {
				t.Errorf("--no-session-persistence present = %v, want %v", got, tt.wantNoPersist)
			}
			if got, _ := claudeSubArgValue(args, "--resume"); got != tt.wantResume {
				t.Errorf("--resume = %q, want %q", got, tt.wantResume)
			}
			if got, _ := claudeSubArgValue(args, "--resume-session-at"); got != tt.wantAt {
				t.Errorf("--resume-session-at = %q, want %q", got, tt.wantAt)
			}
			if got := claudeSubHasArg(args, "--fork-session"); got != tt.wantFork {
				t.Errorf("--fork-session present = %v, want %v", got, tt.wantFork)
			}
		})
	}
}

func TestClaudeSubEffort(t *testing.T) {
	tests := []struct {
		in      string
		wantCLI string
		wantDis bool
	}{
		{"", "", false},
		{"none", "", true},
		{"NONE", "", true},
		{"  None  ", "", true},
		{"low", "low", false},
		{"medium", "medium", false},
		{"high", "high", false},
		{"xhigh", "xhigh", false},
		{"max", "max", false},
		{" HIGH ", "high", false},
		{"minimal", "", false},
		{"turbo", "", false},
	}
	for _, tc := range tests {
		t.Run(tc.in, func(t *testing.T) {
			cli, disabled := claudeSubEffort(tc.in)
			if cli != tc.wantCLI || disabled != tc.wantDis {
				t.Errorf("claudeSubEffort(%q) = (%q, %v), want (%q, %v)", tc.in, cli, disabled, tc.wantCLI, tc.wantDis)
			}
		})
	}
}
